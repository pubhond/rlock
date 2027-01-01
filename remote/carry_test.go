package remote_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/remote"
)

const workerHome = "/run/rlock-work/job-1"

func put(t *testing.T, dir string, files map[string]string) {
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

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

type site struct{ repo, scripts, config string }

func (s site) carry(t *testing.T, args ...string) (*remote.Carry, string) {
	t.Helper()
	c, why, err := remote.NewCarry(s.config, filepath.Join(s.repo, "web"), args, func(root string) bool { return root == s.repo })
	if err != nil {
		t.Fatal(err)
	}
	return c, why
}

func newSite(t *testing.T, settings map[string]any) site {
	t.Helper()
	scripts, err := os.MkdirTemp("/tmp", "rlock-carry-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scripts) })
	s := site{repo: repoWithOrigin(t, ""), scripts: scripts, config: filepath.Join(t.TempDir(), "remote.json")}
	put(t, s.repo, map[string]string{"web/page.ts": "one", "secret/plan.md": "x", ".gitignore": "*.log\n"})
	git(t, s.repo, "add", ".")
	git(t, s.repo, "commit", "-q", "-m", "files")
	project := map[string]any{"exclude": []string{"secret"}, "local_env": []string{"RLOCK_TEST_DB"}}
	for k, v := range settings {
		project[k] = v
	}
	data, err := json.Marshal(map[string]any{"host": "pc", "local": []string{"only-here"}, "projects": map[string]any{s.repo: project}})
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Dir(s.config), map[string]string{"remote.json": string(data)})
	return s
}

func TestCarryStays(t *testing.T) {
	t.Parallel()
	s := newSite(t, nil)
	other := repoWithOrigin(t, "")
	put(t, s.scripts, map[string]string{
		"check.sh":     "cd " + s.repo + "/web\nsome-unknown-tool --all\n",
		"git.sh":       "cd " + s.repo + "\ngit show HEAD:web/page.ts\n",
		"commit.sh":    "git commit -m x\n",
		"docker.sh":    "docker exec db psql -c 'select 1'\n",
		".kube/config": "x", "application_default_credentials.json": "x",
		"stack.sh":    "docker run -d --name db postgres\ndocker exec db psql -c 'select 1'\n",
		"function.sh": "compose() { docker compose -p test \"$@\"; }\ncompose down || true\ncompose up -d --wait\ndocker exec test-db-1 psql -c 'select 1'\n",
		"remark.sh":   "# compose up must have been run\ndocker exec db psql -c 'select 1'\n",
	})
	for name, tc := range map[string]struct {
		args []string
		why  string
	}{
		"unknown program":       {args: []string{"bash", s.scripts + "/check.sh"}},
		"reads Git":             {args: []string{"bash", s.scripts + "/git.sh"}, why: "Git history"},
		"commits":               {args: []string{"bash", s.scripts + "/commit.sh"}, why: "git commit"},
		"GitHub":                {args: []string{"bash", "-c", "gh pr list"}, why: "GitHub login"},
		"local pattern":         {args: []string{"bash", "-c", "make only-here"}, why: "only-here"},
		"excluded file":         {args: []string{"cat", s.repo + "/secret/plan.md"}, why: "not copied"},
		"another project":       {args: []string{"cat", other + "/file"}, why: "not approved"},
		"container on this Mac": {args: []string{"bash", s.scripts + "/docker.sh"}, why: "container"},
		"its own container":     {args: []string{"bash", s.scripts + "/stack.sh"}},
		"its own by a function": {args: []string{"bash", s.scripts + "/function.sh"}},
		"only a remark":         {args: []string{"bash", s.scripts + "/remark.sh"}, why: "container"},
		"short hash":            {args: []string{"bash", "-c", "V=$(git rev-parse --short HEAD) make"}, why: "Git history"},
		"branch name":           {args: []string{"bash", "-c", "git branch --show-current"}, why: "Git history"},
		"options before log":    {args: []string{"bash", "-c", "git --no-pager log -1"}, why: "Git history"},
		"settings before diff":  {args: []string{"bash", "-c", "git -c core.pager=cat diff HEAD"}, why: "Git history"},
		"options before commit": {args: []string{"bash", "-c", "git -c user.name=x commit -m x"}, why: "Git history"},
		"top folder":            {args: []string{"bash", "-c", "cd $(git rev-parse --show-toplevel) && make"}},
		"only the word":         {args: []string{"bash", "-c", "echo a git repository"}},
		"cluster login":         {args: []string{"cat", s.scripts + "/.kube/config"}, why: "credentials"},
		"cloud login":           {args: []string{"cat", s.scripts + "/application_default_credentials.json"}, why: "credentials"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, why := s.carry(t, tc.args...)
			if !strings.Contains(why, tc.why) || (why == "") != (tc.why == "") || (c == nil) != (why != "") {
				t.Errorf("carry = %v, why = %q, want %q", c != nil, why, tc.why)
			}
		})
	}
}

func TestCarryStaysForAVariable(t *testing.T) {
	s := newSite(t, nil)
	t.Setenv("RLOCK_TEST_DB", "here")
	if _, why := s.carry(t, "true"); !strings.Contains(why, "RLOCK_TEST_DB") {
		t.Errorf("why = %q", why)
	}
}

func TestCarryWithoutAPC(t *testing.T) {
	t.Parallel()
	s := newSite(t, nil)
	data, err := json.Marshal(map[string]any{"projects": map[string]any{s.repo: map[string]any{}}})
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Dir(s.config), map[string]string{"remote.json": string(data)})
	if c, why := s.carry(t, "true"); c == nil || why != "" {
		t.Errorf("carry = %v, why = %q", c != nil, why)
	}
}

func TestCarryNeedsAnEntry(t *testing.T) {
	t.Parallel()
	s := newSite(t, nil)
	other := repoWithOrigin(t, "")
	_, why, err := remote.NewCarry(s.config, other, []string{"true"}, func(string) bool { return true })
	if err != nil || !strings.Contains(why, "remote.json") {
		t.Errorf("why = %q, %v", why, err)
	}
	_, why, err = remote.NewCarry(filepath.Join(s.repo, "none.json"), s.repo, []string{"true"}, func(string) bool { return true })
	if err != nil || !strings.Contains(why, "none.json") {
		t.Errorf("without a file: why = %q, %v", why, err)
	}
}

func (s site) load(t *testing.T, args ...string) (*remote.Carry, remote.Load, string) {
	t.Helper()
	c, why := s.carry(t, args...)
	if why != "" {
		t.Fatal(why)
	}
	sent := t.TempDir()
	load, err := c.Load(t.Context(), sent, workerHome)
	if err != nil {
		t.Fatal(err)
	}
	return c, load, sent
}

func TestCarryLoad(t *testing.T) {
	t.Parallel()
	s := newSite(t, nil)
	put(t, s.scripts, map[string]string{"run.sh": "cd " + s.repo + "/web\ntool > " + s.scripts + "/logs/out.txt\n"})
	if err := os.Mkdir(filepath.Join(s.scripts, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	c, load, sent := s.load(t, "bash", s.scripts+"/run.sh")
	if c.Root() != s.repo || load.Cwd != "src/web" {
		t.Errorf("root = %q, cwd = %q", c.Root(), load.Cwd)
	}
	if want := workerHome + "/root" + s.scripts + "/run.sh"; len(load.Args) != 2 || load.Args[1] != want {
		t.Errorf("args = %q, want %q", load.Args, want)
	}
	want := "cd " + workerHome + "/src/web\ntool > " + workerHome + "/root" + s.scripts + "/logs/out.txt\n"
	if got := read(t, filepath.Join(sent, "root", s.scripts, "run.sh")); got != want {
		t.Errorf("script = %q, want %q", got, want)
	}
	if got := read(t, filepath.Join(sent, "src/web/page.ts")); got != "one" {
		t.Errorf("page = %q", got)
	}
	if _, err := os.Stat(filepath.Join(sent, "src/secret")); !os.IsNotExist(err) {
		t.Errorf("an excluded folder was packed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(sent, "root", s.scripts, "logs")); err != nil || !info.IsDir() {
		t.Errorf("the folder for the output is missing: %v", err)
	}
	var out bytes.Buffer
	w := c.Output(&out, workerHome)
	for _, part := range []string{"in " + workerHome[:9], workerHome[9:] + "/src/web\nand " + workerHome + "/root/tmp/x"} {
		if _, err := w.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	w.Flush()
	if want := "in " + s.repo + "/web\nand /tmp/x"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}

func TestCarryReturn(t *testing.T) {
	t.Parallel()
	s := newSite(t, nil)
	put(t, s.repo, map[string]string{"web/edited.ts": "one", "web/gone.ts": "one"})
	put(t, s.scripts, map[string]string{"run.sh": "ls " + s.scripts + "/logs\n"})
	if err := os.Mkdir(filepath.Join(s.scripts, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	c, _, sent := s.load(t, "bash", s.scripts+"/run.sh")
	put(t, s.repo, map[string]string{"web/edited.ts": "mine"})
	files, keep := t.TempDir(), filepath.Join(t.TempDir(), "keep")
	log := "root" + s.scripts + "/logs/out.txt"
	put(t, files, map[string]string{
		"src/web/page.ts": "two", "src/web/new.ts": "at " + workerHome + "/src/web", "src/web/edited.ts": "theirs", "src/web/x.log": "noise", log: "done",
	})
	changes := remote.Changes{Changed: []string{"src/web/page.ts", "src/web/new.ts", "src/web/edited.ts", "src/web/x.log", log}, Deleted: []string{"src/web/gone.ts"}}
	if err := c.Return(t.Context(), remote.Return{Files: files, Sent: sent, Home: workerHome, Keep: keep, Changes: changes}); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		s.repo + "/web/page.ts":     "two",
		s.repo + "/web/new.ts":      "at " + s.repo + "/web",
		s.repo + "/web/edited.ts":   "mine",
		keep + "/src/web/edited.ts": "theirs",
		s.repo + "/web/x.log":       "",
		s.repo + "/web/gone.ts":     "one",
		s.scripts + "/logs/out.txt": "done",
	} {
		if got := read(t, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestCarryStaysInAGitHook(t *testing.T) {
	s := newSite(t, nil)
	t.Setenv("GIT_DIR", filepath.Join(s.repo, ".git"))
	if _, why := s.carry(t, "true"); !strings.Contains(why, "Git hook") {
		t.Errorf("why = %q", why)
	}
}

func TestCarryLeavesPrivateFilesHere(t *testing.T) {
	t.Parallel()
	s := newSite(t, nil)
	put(t, s.repo, map[string]string{".claude/notes.md": "x", ".codex/log": "x", ".agents/a": "x"})
	put(t, s.scripts, map[string]string{"data/in.txt": "x", "data/.kube/config": "x", "data/.vault-token": "x"})
	_, _, sent := s.load(t, "ls", s.scripts+"/data")
	for path, want := range map[string]string{
		"src/web/page.ts": "one", "src/.claude/notes.md": "", "src/.codex/log": "", "src/.agents/a": "",
		"root" + s.scripts + "/data/in.txt": "x", "root" + s.scripts + "/data/.kube/config": "", "root" + s.scripts + "/data/.vault-token": "",
	} {
		if got := read(t, filepath.Join(sent, path)); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestCarryFailedInstallIsNotTheJobsResult(t *testing.T) {
	t.Parallel()
	s := newSite(t, nil)
	put(t, s.repo, map[string]string{"web/package-lock.json": "{}", "web/node_modules/x/y": "x"})
	git(t, s.repo, "add", "web/package-lock.json")
	_, load, _ := s.load(t, "npm", "test")
	if load.Args[0] != "sh" {
		t.Fatalf("nothing is installed first: %q", load.Args)
	}
	err := exec.CommandContext(t.Context(), load.Args[0], load.Args[1:]...).Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 125 {
		t.Errorf("a failed install ends with %v, want 125", err)
	}
}

func TestCarryStaysForAPrivateModule(t *testing.T) {
	t.Setenv("GOPRIVATE", "example.com/ours/*")
	t.Setenv("GOFLAGS", "")
	const private = "module app\n\ngo 1.26\n\nrequire example.com/ours/lib v1.2.3\n"
	for name, tc := range map[string]struct {
		files map[string]string
		args  []string
		stays bool
	}{
		"Go tests":               {files: map[string]string{"api/go.mod": private}, args: []string{"go", "test", "./..."}, stays: true},
		"a linter that loads Go": {files: map[string]string{"api/go.mod": private}, args: []string{"golangci-lint", "run"}, stays: true},
		"Go inside a command":    {files: map[string]string{"api/go.mod": private}, args: []string{"bash", "-c", "cd api && go vet ./..."}, stays: true},
		"no Go in the command":   {files: map[string]string{"api/go.mod": private}, args: []string{"npx", "vitest", "run"}},
		"vendored":               {files: map[string]string{"api/go.mod": private, "api/vendor/modules.txt": "x"}, args: []string{"go", "test", "./..."}},
		"replaced by a folder":   {files: map[string]string{"api/go.mod": private + "replace example.com/ours/lib => ../lib\n"}, args: []string{"go", "test", "./..."}},
		"only public modules":    {files: map[string]string{"api/go.mod": "module app\n\ngo 1.26\n\nrequire example.com/other v1.0.0\n"}, args: []string{"go", "test", "./..."}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSite(t, nil)
			put(t, s.repo, tc.files)
			c, why := s.carry(t, tc.args...)
			if strings.Contains(why, "example.com/ours/lib") != tc.stays || (c == nil) != tc.stays {
				t.Errorf("carry = %v, why = %q, want it to stay: %v", c != nil, why, tc.stays)
			}
		})
	}
}
