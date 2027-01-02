package ec2_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/ec2"
)

const testSettings = `{"profile":"test","account":"012345678901","region":"us-east-1","ami":"ami-0123456789abcdef0","vpc":"vpc-12345678","types":["c7i.8xlarge","c7a.8xlarge"],"slots":24,"projects":["/p"]}`

const bothImages = `{"x86_64":"ami-0123456789abcdef0","arm64":"ami-0000000000000arm6"}`

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
}

func onPath(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func newRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	if out, err := exec.CommandContext(t.Context(), "git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	return repo
}

func TestLoadSettings(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		old, new string
		valid    bool
	}{
		"valid":                     {valid: true},
		"unknown field":             {old: `"slots":24`, new: `"slots":24,"secret":"x"`},
		"account":                   {old: "012345678901", new: "123"},
		"no types":                  {old: `["c7i.8xlarge","c7a.8xlarge"]`, new: `[]`},
		"no slots":                  {old: `"slots":24`, new: `"slots":0`},
		"idle for too short":        {old: `"slots":24`, new: `"slots":24,"idle_minutes":2`},
		"idle for too long":         {old: `"slots":24`, new: `"slots":24,"idle_minutes":31`},
		"too many slots":            {old: `"slots":24`, new: `"slots":33`},
		"no network":                {old: "vpc-12345678", new: ""},
		"no image":                  {old: "ami-0123456789abcdef0", new: ""},
		"something behind":          {old: `"projects":["/p"]}`, new: `"projects":["/p"]} {}`},
		"an image for each":         {old: `"ami-0123456789abcdef0"`, new: bothImages, valid: true},
		"no image for a type":       {old: `"ami-0123456789abcdef0"`, new: `{"arm64":"ami-0000000000000arm6"}`},
		"no image for an arm64 one": {old: `"c7a.8xlarge"`, new: `"c8g.8xlarge"`},
		"an unknown processor":      {old: `"ami-0123456789abcdef0"`, new: `{"x86_64":"ami-1","riscv":"ami-2"}`},
		"an empty image":            {old: `"ami-0123456789abcdef0"`, new: `{"x86_64":""}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"ec2-adhoc.json": strings.Replace(testSettings, tc.old, tc.new, 1)})
			s, err := ec2.LoadSettings(filepath.Join(dir, "config.json"))
			if (err == nil) != tc.valid {
				t.Fatalf("error = %v, want valid %v", err, tc.valid)
			}
			if tc.valid && (s.Slots != 24 || len(s.Types) != 2 || s.VPC != "vpc-12345678") {
				t.Errorf("settings = %+v", s)
			}
		})
	}
}

func TestArch(t *testing.T) {
	t.Parallel()
	for kind, want := range map[string]string{
		"c7i.8xlarge": "x86_64", "c8a.16xlarge": "x86_64", "g4dn.xlarge": "x86_64", "g6.xlarge": "x86_64", "gr6.4xlarge": "x86_64", "p5en.48xlarge": "x86_64",
		"c7g.8xlarge": "arm64", "c8g.8xlarge": "arm64", "c7gn.xlarge": "arm64", "m8gd.large": "arm64", "g5g.xlarge": "arm64", "im4gn.large": "arm64", "a1.large": "arm64",
	} {
		if got := ec2.Arch(kind); got != want {
			t.Errorf("Arch(%q) = %s, want %s", kind, got, want)
		}
	}
}

func TestNoWorker(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files map[string]string
		want  error
	}{
		"set up, none running": {files: map[string]string{"ec2-adhoc.json": testSettings}, want: ec2.ErrNoWorker},
		"not set up":           {want: os.ErrNotExist},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			if _, err := ec2.Load(filepath.Join(dir, "config.json")); !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestStoppedWorkerStaysStopped(t *testing.T) {
	const id = "0123456789abcdef01234567"
	repo := newRepo(t)
	for name, tc := range map[string]struct {
		do     func(ec2.Config) error
		starts bool
	}{
		"run": {do: func(c ec2.Config) error {
			_, err := c.Run(t.Context(), repo, []string{"true"}, ec2.Options{Wait: time.Hour})
			return err
		}},
		"collect": {do: func(c ec2.Config) error {
			_, err := c.Command(t.Context(), []string{"collect", id})
			return err
		}},
		"job collect": {do: func(c ec2.Config) error {
			_, err := c.Collect(t.Context(), id, repo)
			return err
		}},
		"cancel": {do: func(c ec2.Config) error {
			_, err := c.Cancel(t.Context(), id)
			return err
		}},
		"edit": {do: func(c ec2.Config) error {
			_, err := c.Edit(t.Context(), id, ec2.Change{Cores: 1})
			return err
		}},
		"start": {starts: true, do: func(c ec2.Config) error {
			_, err := c.Command(t.Context(), []string{"start", "a"})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("STUB", dir)
			onPath(t, dir)
			writeFiles(t, dir, map[string]string{
				"ec2.json":   `{"account":"012345678901","region":"us-east-1","profile":"test","hourly_usd":1,"instance":"i-aaaaaaaa","projects":["` + repo + `"]}`,
				"ec2/worker": "", "ec2/i-aaaaaaaa.hosts": "",
				"aws": `#!/bin/sh
echo "$*" >> "$STUB/log"
case "$*" in
 *get-caller-identity*) echo '{"Account":"012345678901"}';;
 *start-instances*) touch "$STUB/started";;
 *describe-instances*)
   state=stopped; test -e "$STUB/started" && state=running
   echo '{"InstanceId":"i-aaaaaaaa","State":{"Name":"'$state'"},"InstanceLifecycle":"spot","PublicIpAddress":"192.0.2.1"}';;
 *) exit 1;;
esac
`,
				"ssh": "#!/bin/sh\nexit 0\n",
			})
			c, err := ec2.Load(filepath.Join(dir, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			err = tc.do(c)
			if tc.starts && err != nil || !tc.starts && !errors.Is(err, ec2.ErrNoWorker) {
				t.Errorf("error = %v", err)
			}
			log, err := os.ReadFile(filepath.Join(dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(log), "start-instances"); got != tc.starts {
				t.Errorf("started = %v, want %v:\n%s", got, tc.starts, log)
			}
		})
	}
}
