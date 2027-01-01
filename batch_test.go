package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A batch needs ec2.json only, not the switch of detached jobs, and goes past the queue here.
func TestEC2Run(t *testing.T) {
	bin, home := buildRLock(t), t.TempDir()
	repo, tools := filepath.Join(home, "app"), filepath.Join(home, "tools")
	for _, dir := range []string{repo, tools} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q", repo}, {"-C", repo, "remote", "add", "origin", "https://github.com/acme/shop-app.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	for name, script := range map[string]string{
		"aws": `#!/bin/sh
case "$*" in
  *get-caller-identity*) echo '{"Account":"012345678901"}' ;;
  *describe-instances*) echo '{"InstanceId":"i-12345678","State":{"Name":"running"},"PublicIpAddress":"192.0.2.1"}' ;;
  *) exit 1 ;;
esac
`,
		"ssh": `#!/bin/sh
case "$*" in
  *'rlock-worker submit'*) cat > "$HOME/submitted" ;;
  *'rlock-worker begin'*|*'rlock-worker status'*) ;;
  *) exit 1 ;;
esac
`,
		"rsync": "#!/bin/sh\n",
	} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (stdout, stderr string, code int) {
		cmd := exec.Command(bin, args...)
		var out, errs strings.Builder
		cmd.Dir, cmd.Stdout, cmd.Stderr = repo, &out, &errs
		cmd.Env = []string{"HOME=" + home, "PATH=" + tools + string(os.PathListSeparator) + os.Getenv("PATH")}
		_ = cmd.Run()
		return out.String(), errs.String(), cmd.ProcessState.ExitCode()
	}

	batch := []string{"run", "-target", "ec2", "-detach", "-parts", "a,b", "-cores", "4", "-memory-mb", "4096", "--", "go", "test", "./..."}
	for _, args := range [][]string{batch, {"ec2", "status"}} {
		if _, errs, code := run(args...); code != exitUsage || !strings.Contains(errs, "ec2.json") {
			t.Errorf("without ec2.json, rlock %v = %d %q", args, code, errs)
		}
	}

	config, err := json.Marshal(map[string]any{"profile": "test", "region": "us-east-1", "account": "012345678901", "instance": "i-12345678", "hourly_usd": 1, "projects": []string{repo}})
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, home, "ec2.json", string(config))
	out, errs, code := run(batch...)
	if code != 0 || !regexp.MustCompile(`^[0-9a-f]{24}\n$`).MatchString(out) {
		t.Fatalf("detached batch = %d %q %q", code, out, errs)
	}
	data, err := os.ReadFile(filepath.Join(home, "submitted"))
	if err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Args   []string `json:"args"`
		Parts  []string `json:"parts"`
		Cores  int      `json:"cores"`
		Memory int      `json:"memory_mb"`
		Wait   float64  `json:"wait"`

		Project, Worktree string
	}
	if err := json.Unmarshal(data, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Project != "shop-app" || sent.Worktree != "app" {
		t.Errorf("sent as %q [%q], want shop-app [app]", sent.Project, sent.Worktree)
	}
	// A detached batch waits a day, like other detached jobs.
	if strings.Join(sent.Args, " ") != "go test ./..." || strings.Join(sent.Parts, ",") != "a,b" || sent.Cores != 4 || sent.Memory != 4096 || sent.Wait != 86400 {
		t.Errorf("sent %s", data)
	}

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-parts", "a"}, "-parts requires -target ec2"},
		{[]string{"-target", "local", "-cores", "2"}, "-cores requires -target ec2"},
		{[]string{"-target", "ec2", "-image", "ml"}, "-image does not work with -target ec2"},
		{[]string{"-target", "ec2", "-alone"}, "-alone does not work with -target ec2"},
		{[]string{"-target", "ec2", "-needs", "cores=2"}, "-needs does not work with -target ec2"},
		{[]string{"-target", "ec2", "-timeout", "5m"}, "-timeout does not work with -target ec2"},
		{[]string{"-detach"}, "features"},
	} {
		args := append(append([]string{"run"}, tc.args...), "--", "true")
		if _, errs, code := run(args...); code != exitUsage || !strings.Contains(errs, tc.want) {
			t.Errorf("rlock %v = %d %q, want %q", args, code, errs, tc.want)
		}
	}
}

func TestBatchesWithoutAWorker(t *testing.T) {
	bin, home := buildRLock(t), t.TempDir()
	writeConfig(t, home, "ec2-adhoc.json", `{"profile":"test","account":"012345678901","region":"us-east-1","ami":"ami-1","vpc":"vpc-1","types":["c7i.8xlarge"],"slots":24,"projects":[]}`)
	const lost, done = "aaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbb"
	results := filepath.Join(home, "results")
	if err := os.MkdirAll(results, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(results, "done.json"), []byte(`{"code":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".config", "rlock", "batches"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, home, "batches/"+lost+".json", `{"id":"`+lost+`","target":"ec2","lost":true,"again":"cd '/w' && rlock run -target ec2 -- make check"}`)
	writeConfig(t, home, "batches/"+done+".json", `{"id":"`+done+`","target":"ec2","results":"`+results+`"}`)
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"status of a lost one":      {args: []string{"job", "status", lost}, want: "lost"},
		"how to repeat it":          {args: []string{"job", "status", lost}, want: "Send it again: cd '/w' && rlock run -target ec2 -- make check"},
		"collecting a lost one":     {args: []string{"job", "collect", lost}, code: 1, want: "Send it again"},
		"status of a finished one":  {args: []string{"job", "status", done}, want: "failed"},
		"collecting a finished one": {args: []string{"job", "collect", done}, want: results},
		"logs of a finished one":    {args: []string{"job", "logs", done}, code: 1, want: "no EC2 worker is up"},
		"changing a finished one":   {args: []string{"job", "edit", done, "-wait", "1h"}, code: 1, want: "no EC2 worker is up"},
		"the same through ec2":      {args: []string{"ec2", "collect", done}, code: 3, want: results},
		"a new one":                 {args: []string{"run", "-target", "ec2", "--", "true"}, code: exitUsage, want: "no EC2 worker is up"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(bin, tc.args...)
			cmd.Dir, cmd.Env = home, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
			out, _ := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != tc.code || !strings.Contains(string(out), tc.want) {
				t.Errorf("rlock %v = %d %q, want %d and %q", tc.args, code, out, tc.code, tc.want)
			}
		})
	}
}
