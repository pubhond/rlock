package ec2_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/ec2"
)

func TestUploadExclusions(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	linked := filepath.Join(t.TempDir(), "linked")
	for name, body := range map[string]string{
		"main.go": "package main", "private/data.csv": "1", "private/needed.csv": "2", ".pypirc": "x", ".kube/config": "x", "ci/.docker/config.json": "x", "private/.env": "3", ".claude/notes.md": "4",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-f", "."},
		{"-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "files"},
		{"worktree", "add", "-q", "-b", "linked", linked},
	} {
		if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	clone, other := filepath.Join(t.TempDir(), "clone"), newRepo(t)
	for _, args := range [][]string{
		{"-C", repo, "remote", "add", "origin", "git@example.com:org/repo.git"},
		{"clone", "-q", repo, clone},
		{"-C", clone, "remote", "set-url", "origin", "https://example.com/org/repo"},
	} {
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	projects, err := json.Marshal([]string{repo})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOCK_POOL", root)
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.Mkdir(filepath.Join(root, "ec2"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"ec2.json":   `{"account":"012345678901","region":"us-east-1","profile":"test","hourly_usd":1,"instance":"i-aaaaaaaa","projects":` + string(projects) + `}`,
		"ec2/worker": "", "ec2/i-aaaaaaaa.hosts": "",
		"aws": `#!/bin/sh
case "$*" in
 *get-caller-identity*) echo '{"Account":"012345678901"}';;
 *describe-instances*) echo '{"InstanceId":"i-aaaaaaaa","State":{"Name":"running"},"InstanceLifecycle":"spot","PublicIpAddress":"192.0.2.1"}';;
 *) exit 1;;
esac
`,
		"ssh": "#!/bin/sh\ncase \"$*\" in *'rlock-worker submit'*) cat >\"$MOCK_POOL/job\";; esac\n",
		"rsync": `#!/bin/sh
for arg; do from=$to; to=$arg; done
cd "$from/src" && find . -type f > "$MOCK_POOL/sent"
`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	config, err := ec2.Load(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	all := []string{"main.go", "private/data.csv", "private/needed.csv"}
	for name, tc := range map[string]struct {
		cwd, remote, says string
		want              []string
	}{
		"no remote.json":    {cwd: repo, want: all},
		"no entry":          {cwd: repo, remote: `{"host":"pc","projects":{"/elsewhere":{"exclude":["private"]}}}`, says: "remote.json"},
		"excluded":          {cwd: repo, remote: `{"host":"pc","projects":{"REPO":{"exclude":["private"]}}}`, want: []string{"main.go"}},
		"included again":    {cwd: repo, remote: `{"host":"pc","projects":{"REPO":{"exclude":["private"],"include":["private/needed.csv","private/.env"]}}}`, want: []string{"main.go", "private/needed.csv"}},
		"clone":             {cwd: clone, remote: `{"host":"pc","projects":{"REPO":{"exclude":["private"]}}}`, want: []string{"main.go"}},
		"not approved":      {cwd: other, remote: `{"host":"pc","projects":{"OTHER":{"exclude":[]}}}`, says: "checkout is not enabled in ec2.json"},
		"linked worktree":   {cwd: linked, remote: `{"host":"pc","projects":{"REPO":{"exclude":["private"]}}}`, want: []string{"main.go"}},
		"broken file":       {cwd: repo, remote: `{"host":`},
		"unusable path":     {cwd: repo, remote: `{"host":"pc","projects":{"REPO":{"exclude":["private/"]}}}`},
		"path outside repo": {cwd: linked, remote: `{"host":"pc","projects":{"REPO":{"exclude":["../private"]}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			remote := filepath.Join(root, "remote.json")
			for _, path := range []string{remote, filepath.Join(root, "sent")} {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			if tc.remote != "" {
				if err := os.WriteFile(remote, []byte(strings.NewReplacer("REPO", repo, "OTHER", other).Replace(tc.remote)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			code, err := config.Run(t.Context(), tc.cwd, []string{"true"}, ec2.Options{Wait: time.Hour, Detach: true})
			if (err == nil && code == 0) != (tc.want != nil) {
				t.Errorf("Run() = %d, %v", code, err)
			}
			if tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says)) {
				t.Errorf("error = %v, want %q", err, tc.says)
			}
			data, err := os.ReadFile(filepath.Join(root, "sent"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			got := strings.Fields(strings.ReplaceAll(string(data), "./", ""))
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("sent %q, want %q", got, tc.want)
			}
		})
	}
	if err := os.Remove(filepath.Join(root, "remote.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ dir, want string }{
		"plain":                 {dir: "load-test", want: "load-test"},
		"random end":            {dir: "load-test.x7Yq2A", want: "load-test"},
		"random end of letters": {dir: "load-test.xYqA", want: "load-test.xYqA"},
		"a word at the end":     {dir: "load.integration", want: "load.integration"},
		"no inputs":             {},
	} {
		t.Run("name, "+name, func(t *testing.T) {
			var inputs string
			if tc.dir != "" {
				inputs = filepath.Join(t.TempDir(), tc.dir)
				if err := os.Mkdir(inputs, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if code, err := config.Run(t.Context(), repo, []string{"true"}, ec2.Options{Wait: time.Hour, Detach: true, Inputs: inputs}); code != 0 || err != nil {
				t.Fatalf("Run() = %d, %v", code, err)
			}
			data, err := os.ReadFile(filepath.Join(root, "job"))
			if err != nil {
				t.Fatal(err)
			}
			var job struct{ Name string }
			if err := json.Unmarshal(data, &job); err != nil {
				t.Fatal(err)
			}
			if records := ec2.Records(filepath.Join(root, "config.json")); job.Name != tc.want || len(records) == 0 || records[0].Name != tc.want {
				t.Errorf("name = %q, want %q; records = %+v", job.Name, tc.want, records)
			}
		})
	}
}
