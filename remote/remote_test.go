package remote_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pubhond/rlock/remote"
)

func TestResolve(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		target, host, arg string
		want, fail        bool
	}{
		"local override":   {"local", "pc", "./...", false, false},
		"explicit":         {"pc", "pc", "./example", true, false},
		"auto":             {"auto", "pc", "./...", true, false},
		"no matching rule": {"auto", "pc", "./example", true, false},
		"shell string":     {"auto", "pc", "./... && date", true, false},
		"invalid host":     {"pc", "-proxy", "./...", false, true},
		"no PC":            {"auto", "", "./...", false, false},
		"no PC to send to": {"pc", "", "./...", false, true},
		"unknown target":   {"unknown", "pc", "./...", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "remote.json")
			cfg := remote.Config{Host: tc.host, Projects: map[string]remote.Project{root: {Auto: []remote.Rule{{Dir: "api", Args: []string{"go", "test", "./..."}}}}}}
			data, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			plan, err := remote.Resolve(path, filepath.Join(root, "api"), tc.target, []string{"go", "test", tc.arg})
			if (err != nil) != tc.fail || (plan.Host != "") != tc.want {
				t.Errorf("plan = %+v, err = %v", plan, err)
			}
		})
	}
}

func TestSnapshot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	git("init", "-q")
	for name, content := range map[string]string{"keep": "staged", "gone": "unused", ".gitignore": "ignored\n", "ignored": "private", ".npmrc": "secret", "custom": "private"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	if err := os.Remove(filepath.Join(root, "gone")); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"keep": "modified", "new file": "untracked"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	dst := t.TempDir()
	project := remote.Project{Exclude: []string{"custom", "new file"}, Include: []string{"new file", ".npmrc"}}
	if err := project.Snapshot(t.Context(), root, dst); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"keep": "modified", "new file": "untracked", "gone": "", "ignored": "", ".npmrc": "", "custom": "", ".git": ""} {
		data, err := os.ReadFile(filepath.Join(dst, name))
		if want == "" && !os.IsNotExist(err) || string(data) != want {
			t.Errorf("%s: got %q, err %v, want %q", name, data, err, want)
		}
	}
	if err := os.Symlink("../outside", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := project.Snapshot(t.Context(), root, t.TempDir()); err == nil {
		t.Error("accepted escaping link")
	}
}

func TestLinkedWorktree(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	main := filepath.Join(root, "main")
	linked := filepath.Join(root, "linked")
	for _, args := range [][]string{{"init", "-q", main}, {"-C", main, "-c", "user.name=Test", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "fixture"}, {"-C", main, "worktree", "add", "-q", "--detach", linked}} {
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	for name, tc := range map[string]struct {
		enabled bool
		local   string
		want    bool
	}{
		"enabled": {true, "", true}, "disabled": {false, "", false}, "local environment": {true, "PATH", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args := []string{"make", "integration"}
			cfg := remote.Config{Host: "pc", Projects: map[string]remote.Project{main: {Worktrees: tc.enabled, LocalEnv: []string{tc.local}, Auto: []remote.Rule{{Dir: ".", Args: args}}}}}
			data, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(t.TempDir(), "remote.json")
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			plan, err := remote.Resolve(file, linked, "auto", args)
			if err != nil || (plan.Root == linked) != tc.want {
				t.Errorf("plan=%+v err=%v", plan, err)
			}
		})
	}
}

func TestPortableRoutes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "remote.json")
	routes := []remote.Rule{
		{Dir: ".", Args: []string{"make", "ui-e2e-clean"}, Reports: []string{"web/monocart-report"}},
		{Dir: ".", Args: []string{"./scripts/ui-e2e.sh"}, ExtraArg: `e2e/[a-zA-Z0-9_./-]+\.spec\.ts|--retries=[0-9]+`},
		{Dir: "web", Args: []string{"sh", "-c", "set -a; . ./.env.example; set +a; ./checks.sh"}, NpmCI: true},
	}
	data, err := json.Marshal(remote.Config{Host: "pc", Local: []string{`ui-e2e\.sh up\b`}, Projects: map[string]remote.Project{root: {Auto: routes}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		dir         string
		args        []string
		remote, npm bool
		reports     int
	}{
		"clean stack":       {".", []string{"make", "ui-e2e-clean"}, true, false, 1},
		"extra make target": {".", []string{"make", "ui-e2e-clean", "deploy"}, true, false, 0},
		"test file":         {".", []string{"./scripts/ui-e2e.sh", "e2e/journeys/test.spec.ts", "--retries=0"}, true, false, 0},
		"interactive mode":  {".", []string{"./scripts/ui-e2e.sh", "up"}, false, false, 0},
		"outside file":      {".", []string{"./scripts/ui-e2e.sh", "e2e/../../other.spec.ts"}, true, false, 0},
		"web checks":        {"web", routes[2].Args, true, true, 0},
		"temporary script":  {".", []string{"/tmp/run.sh"}, true, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan, err := remote.Resolve(path, filepath.Join(root, tc.dir), "auto", tc.args)
			if err != nil || (plan.Host != "") != tc.remote || plan.NpmCI != tc.npm || len(plan.Project.Artifacts) != tc.reports {
				t.Errorf("plan=%+v err=%v", plan, err)
			}
		})
	}
}

func TestStatusIgnoresNewRoutingFields(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "remote.json")
	if err := os.WriteFile(file, []byte(`{"host":"pc","projects":{"repo":{"future_rule":true}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	status, err := remote.Status(ctx, file)
	if err == nil || status.Host != "pc" || !status.Offline {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	if _, err := remote.Resolve(file, t.TempDir(), "auto", []string{"make", "integration"}); err == nil {
		t.Error("dispatch ignored unsupported fields")
	}
}

func TestStatusAsksTheBinaryThatRunsTheJobs(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nwhile [ \"$1\" != pc ]; do shift; done\nprintf '[{\"resource\":\"%s\",\"beside\":[{\"project\":\"second\"}]}]' \"$2\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for name, tc := range map[string]struct{ config, want string }{
		"system installation":   {`{"host":"pc"}`, "rlock"},
		"binary in the account": {`{"host":"pc","user_binary":true}`, ".local/bin/rlock"},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "remote.json")
			if err := os.WriteFile(file, []byte(tc.config), 0600); err != nil {
				t.Fatal(err)
			}
			status, err := remote.Status(t.Context(), file)
			if err != nil || len(status.Resources) != 1 {
				t.Fatalf("status = %+v, err = %v", status, err)
			}
			got := status.Resources[0]
			if got.Resource != tc.want {
				t.Errorf("asked %q, want %q", got.Resource, tc.want)
			}
			if len(got.Beside) != 1 {
				t.Errorf("jobs beside the holder = %+v, want one", got.Beside)
			}
		})
	}
}

func TestWithoutAPC(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "remote.json")
	if err := os.WriteFile(file, []byte(`{"projects":{"/code/app":{}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if status, err := remote.Status(t.Context(), file); !errors.Is(err, os.ErrNotExist) || status.Offline {
		t.Errorf("status = %+v, err = %v", status, err)
	}
	if _, err := remote.Ask(t.Context(), file, nil, "status"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ask: %v", err)
	}
	if _, err := remote.NewDownloader(file); err == nil || !strings.Contains(err.Error(), "host") {
		t.Errorf("download: %v", err)
	}
}

func TestStatusSaysWhatIsWrong(t *testing.T) {
	for name, tc := range map[string]struct {
		script, want string
		unreachable  bool
	}{
		"ssh refuses":      {"echo 'No host key is known for pc.' >&2; echo 'Host key verification failed.' >&2; exit 255", "pc: not reachable: No host key is known for pc. Host key verification failed.", true},
		"ssh says nothing": {"exit 255", "pc: not reachable", true},
		"no rlock there":   {"echo 'bash: line 1: rlock: command not found' >&2; exit 127", "pc: exit status 127: bash: line 1: rlock: command not found", false},
	} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			file := filepath.Join(t.TempDir(), "remote.json")
			if err := os.WriteFile(file, []byte(`{"host":"pc"}`), 0600); err != nil {
				t.Fatal(err)
			}
			status, err := remote.Status(t.Context(), file)
			if err == nil || err.Error() != tc.want || errors.Is(err, remote.ErrUnavailable) != tc.unreachable || !status.Offline {
				t.Errorf("status = %+v, err = %v, want %s", status, err, tc.want)
			}
		})
	}
}

func TestResolveReadsWrapperScripts(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root, other, plain := filepath.Join(base, "app"), filepath.Join(base, "unlisted"), filepath.Join(base, "plain")
	for _, dir := range []string{filepath.Join(root, ".git"), filepath.Join(root, "docs"), filepath.Join(root, "web", "node_modules"), filepath.Join(other, ".git"), plain} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(base, "remote.json")
	data, err := json.Marshal(remote.Config{Host: "pc", Local: []string{`\bgradlew\b`}, Projects: map[string]remote.Project{root: {Exclude: []string{"docs"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		cwd, body string
		remote    bool
	}{
		"script enters the project":       {plain, "cd " + root + "/api && go test ./... > " + plain + "/out.log", true},
		"script run inside the project":   {root, "go test ./...", true},
		"script without a project":        {plain, "go test ./...", false},
		"project that is not enabled":     {root, "cd " + other + " && go test ./...", false},
		"folder that is never copied":     {root, "ls " + root + "/docs", false},
		"dependencies are reinstalled":    {root, root + "/web/node_modules/.bin/vitest run", true},
		"program that needs this machine": {root, "export JAVA_HOME=/opt/homebrew/opt/openjdk", false},
		"search path is harmless":         {root, "export PATH=/opt/homebrew/bin:$PATH; go test ./...", true},
		"command kept local by config":    {root, "./gradlew test", false},
		"files picked from Git history":   {root, "npx eslint $(git diff --name-only main .)", true},
		"changes the real repository":     {root, "go test ./... && git push", false},
		"calls GitHub":                    {root, "gh pr checks && go test ./...", false},
		"commit name only":                {root, "git rev-parse --short HEAD && go test ./...; git status --short", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := filepath.Join(t.TempDir(), "run.sh")
			if err := os.WriteFile(script, []byte("#!/bin/bash\n"+tc.body+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			plan, err := remote.Resolve(config, tc.cwd, "auto", []string{"bash", script})
			if err != nil {
				t.Fatal(err)
			}
			if got := plan.Host != ""; got != tc.remote {
				t.Errorf("remote = %v, want %v (%s)", got, tc.remote, plan.LocalReason)
			}
			if !tc.remote && plan.LocalReason == "" {
				t.Error("no reason given for staying on this machine")
			}
			if tc.remote && plan.Root != root {
				t.Errorf("root = %s, want %s", plan.Root, root)
			}
		})
	}
}

func TestInstalls(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, dir := range []string{"api", "scripts", "web/node_modules"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{
		"web/package-lock.json": "{}",
		"web/lint.sh":           "#!/bin/bash\ncd \"$(dirname \"$0\")\"\nnpx eslint .\n",
		"web/Makefile":          "lint:\n\tnpx eslint .\n",
		"scripts/all.sh":        "go vet ./...\nweb/lint.sh\n",
		"scripts/with-db.sh":    "#!/bin/bash\n# Not needed for npx vitest.\nexec \"$@\"\n",
		"Makefile": ".PHONY: test check\n" +
			"test:\n\tgo test ./...\n\n" +
			"check: test web-check ## Everything\n\n" +
			"web-check:\n\tcd web && \\\n\t\tnpm run check\n\n" +
			"lint:\n\tcd web && ./lint.sh\n\n" +
			"all:\n\t@$(MAKE) web-check\n\n" +
			"loop:\n\t$(MAKE) loop\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	config := filepath.Join(t.TempDir(), "remote.json")
	data, err := json.Marshal(remote.Config{Host: "pc", Projects: map[string]remote.Project{root: {}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	web := []string{"src/web"}
	for name, tc := range map[string]struct {
		cwd, command string
		want         []string
	}{
		"tool in the command":             {"", "cd web && npx vitest run", web},
		"project script":                  {"", "bash web/lint.sh", web},
		"project script by full path":     {"api", root + "/web/lint.sh", web},
		"project script after cd":         {"", "cd web && ./lint.sh", web},
		"project script above the folder": {"api", "../web/lint.sh", web},
		"script that calls a script":      {"", "sh scripts/all.sh", web},
		"make target":                     {"", "make web-check", web},
		"make target with options":        {"", "make -j4 CI=1 web-check 2>&1 | tail -5", web},
		"make target that needs another":  {"", "make check", web},
		"make target that calls a script": {"", "make lint", web},
		"make target that calls make":     {"", "make all", web},
		"make in another folder":          {"", "make -C web lint", web},
		"make after cd":                   {"api", "cd ../web && make", web},
		"make target for Go only":         {"", "make test", nil},
		"make without a target":           {"", "make", nil},
		"make target that calls itself":   {"", "make loop", nil},
		"script that needs no web tools":  {"api", "../scripts/with-db.sh go test ./...", nil},
		"Go tests":                        {"api", "go test ./...", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan, err := remote.Resolve(config, filepath.Join(root, tc.cwd), "pc", []string{"bash", "-c", tc.command})
			if err != nil {
				t.Fatal(err)
			}
			if got := plan.Installs(t.Context()); !slices.Equal(got, tc.want) {
				t.Errorf("Installs() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSpareSettings(t *testing.T) {
	t.Parallel()
	const settings = `{"*":{"RLOCK_JOBS":"2"},"acme-app":{"PATH":"/bin"},"acme-app:second":{"DB_PORT":"5434"},"acme-app:third":{"DB_PORT":"5435"},"acme-app-2:second":{"DB_PORT":"1"},"tools":{}}`
	for name, tc := range map[string]struct {
		file, project string
		want          map[string]map[string]string
		fails         bool
	}{
		"a project with settings for it": {file: settings, project: "acme-app", want: map[string]map[string]string{"second": {"DB_PORT": "5434"}, "third": {"DB_PORT": "5435"}}},
		"nothing extra to set":           {file: `{"acme-app:second":{}}`, project: "acme-app", want: map[string]map[string]string{"second": {}}},
		"a project without them":         {file: settings, project: "tools"},
		"an unknown project":             {file: settings, project: "other"},
		"no project":                     {file: `{":second":{}}`},
		"no settings file":               {project: "acme-app"},
		"a broken settings file":         {file: "{", project: "acme-app", fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			if tc.file != "" {
				dir := filepath.Join(home, ".config", "rlock")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "worker.json"), []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := remote.SpareSettings(home, tc.project)
			if (err != nil) != tc.fails {
				t.Fatalf("error = %v, want one: %v", err, tc.fails)
			}
			if !maps.EqualFunc(got, tc.want, maps.Equal[map[string]string, map[string]string]) {
				t.Errorf("SpareSettings = %v, want %v", got, tc.want)
			}
		})
	}
}
