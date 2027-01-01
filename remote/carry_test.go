package remote_test

import (
	"bytes"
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

func TestCarryStaysForAPathInAContainer(t *testing.T) {
	t.Parallel()
	s := newSite(t, nil)
	dir := s.scripts
	put(t, dir, map[string]string{
		"in/check.sh":      "curl -o /tmp/page.html https://example.com\n",
		"in/clean.sh":      "echo ok > /work/out.txt\n",
		"in/calls.sh":      "sh /work/check.sh\n",
		"in/same.sh":       "cat " + dir + "/in/data.txt\n",
		"in/remark.sh":     "# writes to /tmp/page.html\ntrue\n",
		"in/data.txt":      "x",
		"mounts.sh":        "T=" + dir + "/mounts\ndocker run --rm -v " + dir + "/in:/in:ro alpine sh /in/check.sh > /tmp/rlock-test.log 2>&1\n",
		"variable.sh":      "T=" + dir + "/in\ndocker run --rm -v \"$T:/in:ro\" alpine sh /in/check.sh\n",
		"variable-ok.sh":   "T=" + dir + "/in\ndocker run --rm -v \"$T:/in:ro\" alpine true\n",
		"lines.sh":         "docker run --rm \\\n  -v " + dir + "/clean:/in \\\n  alpine touch /tmp/a\n",
		"heredoc.sh":       "docker run --rm -i alpine sh <<'END'\ndate > /tmp/a\nEND\n",
		"after-heredoc.sh": "docker run --rm -i alpine sh <<'END'\ndate\nEND\ndate > /tmp/a\n",
		"quotes.sh":        "docker run --rm alpine sh -c '\n  date > /tmp/a\n'\n",
		"input.sh":         "docker run --rm -i alpine sh < " + dir + "/in/check.sh\n",
		"compose.sh":       "docker compose -f " + dir + "/in/data.txt up -d\ndocker compose -f " + dir + "/in/data.txt exec db psql -f /tmp/a.sql\n",
		"compose-ok.sh":    "docker compose -f " + dir + "/in/data.txt up -d\ndocker compose -f " + dir + "/in/data.txt exec db psql -l > /tmp/a\n",
		"copy.sh":          "docker run -d --name db postgres\ndocker cp " + dir + "/in/data.txt db:/tmp/a\n",
		"copy-ok.sh":       "docker run -d --name db postgres\ndocker cp " + dir + "/in/data.txt db:/srv/a\ndocker cp db:/srv/a " + dir + "/in/b.txt\n",
	})
	for name, tc := range map[string]struct {
		args  []string
		stays bool
	}{
		"script in a mounted folder":          {args: []string{"docker", "run", "--rm", "-v", dir + "/in:/in:ro", "alpine", "sh", "/in/check.sh"}, stays: true},
		"script in a folder by --mount":       {args: []string{"docker", "run", "--mount", "type=bind,source=" + dir + "/in,target=/in", "alpine", "sh", "/in/check.sh"}, stays: true},
		"script as a mounted file":            {args: []string{"docker", "run", "-v=" + dir + "/in/check.sh:/check.sh", "alpine", "sh", "/check.sh"}, stays: true},
		"another script in the folder":        {args: []string{"docker", "run", "-v", dir + "/in:/work", "alpine", "sh", "/work/clean.sh"}},
		"script that calls another":           {args: []string{"docker", "run", "-v", dir + "/in:/work", "alpine", "sh", "/work/calls.sh"}, stays: true},
		"clean script":                        {args: []string{"docker", "run", "-v", dir + "/in/clean.sh:/clean.sh", "alpine", "sh", "/clean.sh"}},
		"path only in a remark":               {args: []string{"docker", "run", "-v", dir + "/in/remark.sh:/r.sh", "alpine", "sh", "/r.sh"}},
		"same path inside and outside":        {args: []string{"docker", "run", "-v", dir + "/in/same.sh:/same.sh", "-v", dir + "/in/data.txt:" + dir + "/in/data.txt", "alpine", "sh", "/same.sh"}},
		"command in the container":            {args: []string{"docker", "run", "alpine", "touch", "/tmp/a"}, stays: true},
		"shell command in the container":      {args: []string{"docker", "run", "alpine", "sh", "-c", "date > /tmp/a"}, stays: true},
		"through bash":                        {args: []string{"bash", "-c", "docker run alpine sh -c 'date > /tmp/a'"}, stays: true},
		"output kept on this side":            {args: []string{"bash", "-c", "docker run alpine date > /tmp/a"}},
		"next command":                        {args: []string{"bash", "-c", "docker run alpine date; touch /tmp/a"}},
		"podman":                              {args: []string{"bash", "-c", "podman run alpine touch /tmp/a"}, stays: true},
		"temporary folder of the container":   {args: []string{"docker", "run", "--tmpfs", "/tmp/a", "alpine", "touch", "/tmp/a/b"}},
		"variable file":                       {args: []string{"docker", "run", "--env-file", dir + "/in/data.txt", "alpine", "date"}},
		"build":                               {args: []string{"docker", "build", "-t", "run", dir + "/in"}},
		"script that mounts":                  {args: []string{"bash", dir + "/mounts.sh"}, stays: true},
		"script that mounts a variable":       {args: []string{"bash", dir + "/variable.sh"}, stays: true},
		"variable mount without the script":   {args: []string{"bash", dir + "/variable-ok.sh"}},
		"command over more lines":             {args: []string{"bash", dir + "/lines.sh"}, stays: true},
		"text given to the container":         {args: []string{"bash", dir + "/heredoc.sh"}, stays: true},
		"path after the text":                 {args: []string{"bash", dir + "/after-heredoc.sh"}},
		"quotes over more lines":              {args: []string{"bash", dir + "/quotes.sh"}, stays: true},
		"script as input":                     {args: []string{"bash", dir + "/input.sh"}, stays: true},
		"compose exec":                        {args: []string{"bash", dir + "/compose.sh"}, stays: true},
		"compose exec with output here":       {args: []string{"bash", dir + "/compose-ok.sh"}},
		"copy into a container":               {args: []string{"bash", dir + "/copy.sh"}, stays: true},
		"copy to a folder that is no problem": {args: []string{"bash", dir + "/copy-ok.sh"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, why := s.carry(t, tc.args...)
			if strings.Contains(why, "inside a container") != tc.stays || (why != "") != tc.stays || (c == nil) != tc.stays {
				t.Errorf("carry = %v, why = %q, want it to stay: %v", c != nil, why, tc.stays)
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

type backCase struct {
	command  string
	settings map[string]any
	here     map[string]string
	links    map[string]string
	later    map[string]string
	back     map[string]string
	linked   map[string]string
	want     map[string]string
	fails    bool
}

func (tc backCase) run(t *testing.T) {
	t.Helper()
	s := newSite(t, tc.settings)
	other, err := os.MkdirTemp("/tmp", "rlock-other-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(other) })
	files, keep := t.TempDir(), filepath.Join(t.TempDir(), "keep")
	at := strings.NewReplacer("REPO", s.repo, "SCRIPTS", s.scripts, "BARE", strings.TrimPrefix(s.scripts, "/"), "OTHER", other, "KEEP", keep, "FILES", files).Replace
	write := func(all map[string]string) {
		for name, body := range all {
			put(t, filepath.Dir(at(name)), map[string]string{filepath.Base(name): body})
		}
	}
	link := func(all map[string]string) {
		for name, to := range all {
			if err := errors.Join(os.MkdirAll(filepath.Dir(at(name)), 0700), os.Symlink(at(to), at(name))); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(tc.here)
	c, _, sent := s.load(t, "bash", "-c", at(tc.command))
	link(tc.links)
	write(tc.later)
	var changes remote.Changes
	for name, body := range tc.back {
		changes.Changed = append(changes.Changed, at(name))
		put(t, files, map[string]string{remote.HeldName(at(name)): body})
	}
	for name := range tc.linked {
		changes.Changed = append(changes.Changed, name)
		link(map[string]string{"FILES/" + name: tc.linked[name]})
	}
	slices.Sort(changes.Changed)
	err = c.Return(t.Context(), remote.Return{Files: files, Sent: sent, Home: workerHome, Keep: keep, Changes: changes})
	if (err != nil) != tc.fails {
		t.Errorf("err = %v, want one: %v", err, tc.fails)
	}
	for name, want := range tc.want {
		if got := read(t, at(name)); got != want {
			t.Errorf("%s = %q, want %q", at(name), got, want)
		}
	}
}

func TestCarryReturnStaysInside(t *testing.T) {
	t.Parallel()
	logs := map[string]string{"SCRIPTS/logs/old.txt": "old"}
	for name, tc := range map[string]backCase{
		"a name that leaves the checkout": {
			command: "true",
			back:    map[string]string{"src/../escaped.txt": "x", "src/web/../../escaped2.txt": "x", "src//web/double.ts": "x", "src/web/page.ts": "two"},
			want:    map[string]string{"REPO/../escaped.txt": "", "REPO/../escaped2.txt": "", "REPO/web/double.ts": "", "REPO/web/page.ts": "two"},
		},
		"a name that leaves a shared folder": {
			command: "ls SCRIPTS/logs", here: logs,
			back: map[string]string{"rootSCRIPTS/logs/../../rlock-carry-escaped/x.txt": "x", "rootSCRIPTS/logs/new.txt": "new"},
			want: map[string]string{"/tmp/rlock-carry-escaped/x.txt": "", "SCRIPTS/logs/new.txt": "new"},
		},
		"a name below neither folder": {
			command: "ls SCRIPTS/logs", here: logs,
			back: map[string]string{"BARE/logs/new.txt": "x"},
			want: map[string]string{"SCRIPTS/logs/new.txt": ""},
		},
		"a linked folder that leaves the checkout": {
			command: "true",
			links:   map[string]string{"REPO/web/out": "OTHER"},
			back:    map[string]string{"src/web/out/x.ts": "x", "src/web/out/deep/y.ts": "y", "src/web/page.ts": "two"},
			want:    map[string]string{"OTHER/x.ts": "", "OTHER/deep/y.ts": "", "KEEP/src/web/out/x.ts": "x", "KEEP/src/web/out/deep/y.ts": "y", "REPO/web/page.ts": "two"},
		},
		"a linked folder inside the checkout": {
			command: "true", here: map[string]string{"REPO/secret/plan.md": "x", "REPO/.claude/settings.json": "mine"},
			links: map[string]string{"REPO/plans": "secret", "REPO/docs": ".claude"},
			back:  map[string]string{"src/plans/plan.md": "theirs", "src/docs/settings.json": "theirs", "src/docs/new.md": "theirs"},
			want:  map[string]string{"REPO/secret/plan.md": "x", "REPO/.claude/settings.json": "mine", "REPO/.claude/new.md": "", "KEEP/src/plans/plan.md": "theirs", "KEEP/src/docs/new.md": "theirs"},
		},
		"a linked folder in a shared folder": {
			command: "ls SCRIPTS/logs", here: logs,
			links: map[string]string{"SCRIPTS/logs/latest": "OTHER"},
			back:  map[string]string{"rootSCRIPTS/logs/latest/x.txt": "x"},
			want:  map[string]string{"OTHER/x.txt": "", "KEEP/rootSCRIPTS/logs/latest/x.txt": "x"},
		},
		"a linked file here": {
			command: "true", here: map[string]string{"OTHER/target.ts": "one"},
			links: map[string]string{"REPO/web/linked.ts": "OTHER/target.ts"},
			back:  map[string]string{"src/web/linked.ts": "x"},
			want:  map[string]string{"OTHER/target.ts": "one", "KEEP/src/web/linked.ts": "x"},
		},
		"a returned link": {
			command: "true", here: map[string]string{"OTHER/private.txt": "secret"}, fails: true,
			linked: map[string]string{"src/web/link.ts": "OTHER/private.txt", "src/web/page.ts": "OTHER/private.txt"},
			back:   map[string]string{"src/web/new.ts": "new"},
			want:   map[string]string{"REPO/web/link.ts": "", "REPO/web/page.ts": "one", "KEEP/src/web/link.ts": "", "KEEP/src/web/page.ts": "", "REPO/web/new.ts": "new"},
		},
		"ignored files beside a name that looks like a pattern": {
			command: "true",
			back:    map[string]string{"src/:(x": "x", "src/web/x.log": "noise", "src/web/new.ts": "new"},
			want:    map[string]string{"REPO/web/x.log": "", "REPO/web/new.ts": "new", "REPO/:(x": "x"},
		},
		"an excluded folder in other letters": {
			command: "true",
			back:    map[string]string{"src/Secret/new.md": "x", "src/\u017fecret/newer.md": "x", "src/.\u017fsh/config": "x", "src/.\u00dfh/config2": "x"},
			want:    map[string]string{"REPO/Secret/new.md": "", "REPO/\u017fecret/newer.md": "", "REPO/.\u017fsh/config": "", "REPO/.\u00dfh/config2": ""},
		},
		"a name with characters that nobody sees": {
			command: "ls SCRIPTS/logs", here: logs,
			back: map[string]string{"src/.g\u200cit/config": "x", "src/C\u200dLAUDE.md": "x", "src/web/.\ufeffenv": "x", "rootSCRIPTS/logs/a\u2060.txt": "x", "src/web/page.ts": "two"},
			want: map[string]string{"REPO/.g\u200cit/config": "", "REPO/C\u200dLAUDE.md": "", "REPO/web/.\ufeffenv": "", "SCRIPTS/logs/a\u2060.txt": "", "KEEP/src/.g\u200cit/config": "", "REPO/web/page.ts": "two"},
		},
		"a new name that a disk can take for another": {
			command: "true", settings: map[string]any{"exclude": []string{"geheim\u00e9"}},
			here: map[string]string{"REPO/.gitignore": "keys/\nr\u00e9sum\u00e9/\n", "REPO/web/caf\u00e9/menu.ts": "one", "REPO/web/caf\u00e9/mine.ts": "one"}, later: map[string]string{"REPO/web/caf\u00e9/mine.ts": "mine"},
			back: map[string]string{
				"src/\u212aeys/x.txt": "x", "src/key\u017f/y.txt": "x", "src/re\u0301sume\u0301/x.txt": "x", "src/geheime\u0301/x.txt": "x", "src/web/cafe\u0301/other.ts": "x", "src/web/\u00e9t\u00e9.ts": "x",
				"src/web/caf\u00e9/menu.ts": "two", "src/web/caf\u00e9/new.ts": "new", "src/web/caf\u00e9/mine.ts": "theirs",
			},
			want: map[string]string{
				"REPO/\u212aeys/x.txt": "", "REPO/key\u017f/y.txt": "", "REPO/re\u0301sume\u0301/x.txt": "", "REPO/geheime\u0301/x.txt": "", "REPO/web/cafe\u0301/other.ts": "", "REPO/web/\u00e9t\u00e9.ts": "",
				"KEEP/src/\u212aeys/x.txt": "x", "KEEP/src/re\u0301sume\u0301/x.txt": "x", "KEEP/src/geheime\u0301/x.txt": "x", "KEEP/src/web/\u00e9t\u00e9.ts": "x",
				"REPO/web/caf\u00e9/menu.ts": "two", "REPO/web/caf\u00e9/new.ts": "new", "REPO/web/caf\u00e9/mine.ts": "mine", "KEEP/src/web/caf\u00e9/mine.ts": "theirs",
			},
		},
		"a shared folder that is a link": {
			command: "tool -d SCRIPTS/out -e SCRIPTS/way/deep -f SCRIPTS/gone", here: map[string]string{"REPO/.claude/settings.json": "mine", "OTHER/deep/x.txt": "x"},
			links: map[string]string{"SCRIPTS/out": "REPO/.claude", "SCRIPTS/way": "OTHER", "SCRIPTS/gone": "OTHER/later"},
			back:  map[string]string{"rootSCRIPTS/out/settings.json": "theirs", "rootSCRIPTS/out/new.txt": "x", "rootSCRIPTS/way/deep/new.txt": "x", "rootSCRIPTS/gone/new.txt": "x"},
			want: map[string]string{
				"REPO/.claude/settings.json": "mine", "REPO/.claude/new.txt": "", "OTHER/deep/new.txt": "", "OTHER/later/new.txt": "",
				"KEEP/rootSCRIPTS/out/settings.json": "theirs", "KEEP/rootSCRIPTS/out/new.txt": "x", "KEEP/rootSCRIPTS/way/deep/new.txt": "x", "KEEP/rootSCRIPTS/gone/new.txt": "x",
			},
		},
		"names that are not clean": {
			command: "true",
			back:    map[string]string{"src/web/./dot.ts": "x", "src/web/two\nlines.ts": "x", "src/web/car\rriage.ts": "x"},
			want:    map[string]string{"REPO/web/dot.ts": "", "REPO/web/two\nlines.ts": "", "REPO/web/car\rriage.ts": ""},
		},
		"secrets in a shared folder": {
			command: "ls SCRIPTS/logs", here: logs,
			back: map[string]string{"rootSCRIPTS/logs/.kube/config": "x", "rootSCRIPTS/logs/.\u017f\u017fh/config": "x", "rootSCRIPTS/logs/.ENV": "x", "rootSCRIPTS/logs/.git-credential\u017f": "x", "rootSCRIPTS/logs/Node_Module\u017f/x.js": "x"},
			want: map[string]string{
				"SCRIPTS/logs/.kube/config": "", "SCRIPTS/logs/.\u017f\u017fh/config": "", "SCRIPTS/logs/.ENV": "", "SCRIPTS/logs/.git-credential\u017f": "", "SCRIPTS/logs/Node_Module\u017f/x.js": "",
				"KEEP/rootSCRIPTS/logs/.kube/config": "", "KEEP/rootSCRIPTS/logs/.\u017f\u017fh/config": "", "KEEP/rootSCRIPTS/logs/.ENV": "", "KEEP/rootSCRIPTS/logs/.git-credential\u017f": "", "KEEP/rootSCRIPTS/logs/Node_Module\u017f/x.js": "",
			},
		},
		"a script that becomes a text": {
			command: "ls SCRIPTS/logs", here: map[string]string{"SCRIPTS/logs/tool": "#!/bin/sh\n"},
			back: map[string]string{"rootSCRIPTS/logs/tool": "text"},
			want: map[string]string{"SCRIPTS/logs/tool": "#!/bin/sh\n", "KEEP/rootSCRIPTS/logs/tool": "text"},
		},
		"another folder of the same name": {
			command: "true",
			back:    map[string]string{"src/web/secret/page.ts": "x"},
			want:    map[string]string{"REPO/web/secret/page.ts": "x"},
		},
		"only the temporary folder is named": {
			command: "ls /tmp SCRIPTS/logs", here: logs,
			back: map[string]string{"rootOTHER/x.txt": "x", "rootSCRIPTS/logs/new.txt": "new"},
			want: map[string]string{"OTHER/x.txt": "", "SCRIPTS/logs/new.txt": "new"},
		},
		"a file and a folder that do not exist yet": {
			command: "tool -o SCRIPTS/out.txt -d SCRIPTS/new/deep",
			back:    map[string]string{"rootSCRIPTS/out.txt": "out", "rootSCRIPTS/new/deep/a/b.txt": "deep", "rootSCRIPTS/else.txt": "x"},
			want:    map[string]string{"SCRIPTS/out.txt": "out", "SCRIPTS/new/deep/a/b.txt": "deep", "SCRIPTS/else.txt": ""},
		},
		"programs outside the checkout": {
			command: "ls SCRIPTS/logs", here: logs,
			back: map[string]string{
				"rootSCRIPTS/logs/run.sh": "x", "rootSCRIPTS/logs/tool": "#!/bin/sh\n", "rootSCRIPTS/logs/built": "\x7fELF...", "rootSCRIPTS/logs/Makefile": "x",
				"rootSCRIPTS/logs/package.json": "{}", "rootSCRIPTS/logs/old.txt": "#!/bin/sh\n", "rootSCRIPTS/logs/report.json": "{}",
			},
			want: map[string]string{
				"SCRIPTS/logs/run.sh": "", "SCRIPTS/logs/tool": "", "SCRIPTS/logs/built": "", "SCRIPTS/logs/Makefile": "", "SCRIPTS/logs/package.json": "",
				"SCRIPTS/logs/old.txt": "old", "SCRIPTS/logs/report.json": "{}", "KEEP/rootSCRIPTS/logs/run.sh": "x", "KEEP/rootSCRIPTS/logs/old.txt": "#!/bin/sh\n",
			},
		},
		"programs in the checkout": {
			command: "true",
			back:    map[string]string{"src/package.json": "{}", "src/Makefile": "all:", "src/web/run.sh": "#!/bin/sh\n"},
			want:    map[string]string{"REPO/package.json": "{}", "REPO/Makefile": "all:", "REPO/web/run.sh": "#!/bin/sh\n"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func TestCarryReturnHoldsAgentFilesBack(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		".claude/settings.json", ".Claude/settings.json", "web/.claude/commands/x.md", ".codex/config.toml", ".agents/a.md", ".cursor/rules/x.mdc", ".vscode/tasks.json", ".idea/x.xml",
		".husky/pre-commit", ".hu\u017fky/pre-push", ".devcontainer/devcontainer.json", ".gemini/settings.json", "CLAUDE.md", "web/Claude.md", "CLAUDE.local.md", "AGENTS.md", "AGENT\u017f.md", "AGENTS.override.md", "GEMINI.md",
		".mcp.json", ".cursorrules", ".envrc", ".rlock.json", ".githooks/pre-commit", ".windsurf/rules.md", ".windsurfrules", ".zed/tasks.json", ".pre-commit-config.yaml", "lefthook.yml", ".lefthook.yml",
		".pnpmfile.cjs", ".yarnrc.yml", ".mise.toml", "mise.toml", "opencode.json", "web/Copilot-Instructions.md",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parts := strings.Split(name, "/")
			for i, part := range parts {
				if part != "web" {
					parts[i] = part + ".held"
					break
				}
			}
			kept := strings.Join(parts, "/")
			backCase{
				command: "ls SCRIPTS/logs", here: map[string]string{"SCRIPTS/logs/old.txt": "old", "REPO/" + name: "mine"}, later: map[string]string{"REPO/" + name: "mine"},
				back: map[string]string{"src/" + name: "theirs", "rootSCRIPTS/logs/" + name: "theirs", "src/new/" + name: "theirs"},
				want: map[string]string{
					"REPO/" + name: "mine", "REPO/new/" + name: "", "SCRIPTS/logs/" + name: "",
					"KEEP/src/" + kept: "theirs", "KEEP/src/new/" + kept: "theirs", "KEEP/rootSCRIPTS/logs/" + kept: "theirs",
				},
			}.run(t)
		})
	}
}

func TestCarryReturnWithoutAnAnswerAboutIgnoredFiles(t *testing.T) {
	t.Parallel()
	s := newSite(t, nil)
	logs := filepath.Join(s.scripts, "logs")
	put(t, logs, map[string]string{"old.txt": "old"})
	c, _, sent := s.load(t, "ls", logs)
	git(t, s.repo, "update-index", "--add", "--cacheinfo", "160000,1111111111111111111111111111111111111111,sub")
	files := t.TempDir()
	put(t, files, map[string]string{"src/sub/x": "x", "src/web/x.log": "noise", "src/web/page.ts": "two", "root" + logs + "/new.txt": "new"})
	changes := remote.Changes{Changed: []string{"src/sub/x", "src/web/page.ts", "src/web/x.log", "root" + logs + "/new.txt"}}
	err := c.Return(t.Context(), remote.Return{Files: files, Sent: sent, Home: workerHome, Keep: t.TempDir(), Changes: changes})
	if err == nil {
		t.Error("nobody is told that files are missing")
	}
	for path, want := range map[string]string{s.repo + "/web/page.ts": "one", s.repo + "/web/x.log": "", s.repo + "/sub/x": "", logs + "/new.txt": "new"} {
		if got := read(t, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestCarryReturnKeepsToOneCheckout(t *testing.T) {
	t.Parallel()
	s := newSite(t, map[string]any{"worktrees": true})
	around := filepath.Join(s.scripts, "around")
	inner := filepath.Join(around, "Inner")
	git(t, s.repo, "worktree", "add", "-q", "-b", "inner", inner)
	c, why, err := remote.NewCarry(s.config, inner, []string{"ls", around}, func(string) bool { return true })
	if err != nil || why != "" {
		t.Fatal(why, err)
	}
	files := t.TempDir()
	names := []string{"root" + inner + "/secret/x.txt", "root" + inner + "/web/x.log", "root" + around + "/INNER/secret/y.txt", "root" + around + "/a.txt"}
	for _, name := range names {
		put(t, files, map[string]string{name: "x"})
	}
	if err := os.Chmod(filepath.Join(files, "root"+around+"/a.txt"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := c.Return(t.Context(), remote.Return{Files: files, Sent: t.TempDir(), Home: workerHome, Keep: t.TempDir(), Changes: remote.Changes{Changed: names}}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(around + "/a.txt"); err != nil || info.Mode().Perm()&0111 != 0 {
		t.Errorf("mode = %v, err = %v, want no program", info, err)
	}
	for path, want := range map[string]string{inner + "/secret/x.txt": "", inner + "/web/x.log": "", around + "/INNER/secret/y.txt": "", around + "/a.txt": "x"} {
		if got := read(t, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestCarryReturnKeepsToTheInnerCheckout(t *testing.T) {
	t.Parallel()
	s := newSite(t, map[string]any{"worktrees": true})
	inner := filepath.Join(s.repo, "trees", "inner")
	git(t, s.repo, "worktree", "add", "-q", "-b", "inner", inner)
	put(t, s.repo, map[string]string{".gitignore": "*.log\ntrees\n"})
	git(t, s.repo, "add", "-f", ".gitignore")
	put(t, s.repo, map[string]string{".gitignore": "*.log\n"})
	c, why, err := remote.NewCarry(s.config, filepath.Join(s.repo, "web"), []string{"ls", inner + "/web"}, func(string) bool { return true })
	if err != nil || why != "" {
		t.Fatal(why, err)
	}
	files, name := t.TempDir(), "root"+strings.TrimPrefix(inner, "/private")+"/secret/x.txt"
	put(t, files, map[string]string{name: "x"})
	if err := c.Return(t.Context(), remote.Return{Files: files, Sent: t.TempDir(), Home: workerHome, Keep: t.TempDir(), Changes: remote.Changes{Changed: []string{name}}}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, inner+"/secret/x.txt"); got != "" {
		t.Errorf("wrote %q into a folder that stays out", got)
	}
}

func TestCarryReturnSaysWhatItLeft(t *testing.T) {
	s := newSite(t, nil)
	c, _, sent := s.load(t, "ls", "/tmp")
	changed := []string{"src/web/a\u200cb.ts"}
	for _, name := range strings.Fields("a b c d e f g") {
		changed = append(changed, "root/tmp/rlock-left-"+name+strings.Repeat("x", 300))
	}
	said, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = said
	err = c.Return(t.Context(), remote.Return{Files: t.TempDir(), Sent: sent, Home: workerHome, Keep: t.TempDir(), Changes: remote.Changes{Changed: changed}})
	os.Stderr = was
	text := read(t, said.Name())
	if err != nil || strings.Count(text, "\n") != 2 || len(text) > 2000 {
		t.Errorf("said %q, err = %v, want two short lines", text, err)
	}
	for _, want := range []string{"/tmp/rlock-left-a", "and 2 more", "everything shares", `a\u200cb.ts"`} {
		if !strings.Contains(text, want) {
			t.Errorf("said %q, want %q", text, want)
		}
	}
}

func TestCarryReturnNamesWhatItWrote(t *testing.T) {
	s := newSite(t, nil)
	c, _, sent := s.load(t, "true")
	files, keep := t.TempDir(), filepath.Join(t.TempDir(), "keep")
	put(t, s.repo, map[string]string{"web/page.ts": "mine"})
	odd := "src/web/a\x1b[2Jb\u202e.ts"
	put(t, files, map[string]string{"src/web/new.ts": "new", odd: "x", "src/web/page.ts": "theirs", remote.HeldName("src/CLAUDE.md"): "theirs"})
	said, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = said
	err = c.Return(t.Context(), remote.Return{Files: files, Sent: sent, Home: workerHome, Keep: keep, Changes: remote.Changes{Changed: []string{"src/web/new.ts", odd, "src/web/page.ts", "src/CLAUDE.md", "src/web/gone\x1b.ts"}, Deleted: []string{"src/web/del\x1b.ts"}}})
	os.Stderr = was
	text := read(t, said.Name())
	if err == nil || strings.Contains(text+err.Error(), "\x1b") || strings.Contains(text, "\u202e") {
		t.Errorf("said %q, err = %q", text, err)
	}
	for _, want := range []string{
		"copied back from EC2: " + s.repo + "/web/new.ts\n", `/web/a\x1b[2Jb\u202e.ts"`, `/web/del\x1b.ts"`,
		"left " + s.repo + "/web/page.ts alone", keep + "/src/web/page.ts\n", "left " + s.repo + "/CLAUDE.md alone", keep + "/src/CLAUDE.md.held\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("said %q, want %q", text, want)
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

func TestCarryStaysForALinkIntoTheHomeFolder(t *testing.T) {
	s := newSite(t, nil)
	home := t.TempDir()
	t.Setenv("HOME", home)
	put(t, home, map[string]string{".config/gh/hosts.yml": "token"})
	for link, target := range map[string]string{"hosts": ".config/gh/hosts.yml", "conf": ".config"} {
		if err := os.Symlink(filepath.Join(home, target), filepath.Join(s.scripts, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"hosts", "conf", "conf/gh/hosts.yml"} {
		if _, why := s.carry(t, "cat", filepath.Join(s.scripts, name)); !strings.Contains(why, "credentials") {
			t.Errorf("%s: why = %q", name, why)
		}
	}
}

func TestCarrySendsPrivatePackages(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("GOPRIVATE", "example.com/ours/*")
	t.Setenv("GOMODCACHE", cache)
	t.Setenv("GOFLAGS", "")
	put(t, cache, map[string]string{
		"cache/download/example.com/ours/!lib/@v/v1.2.3.info":                           "info",
		"cache/download/example.com/ours/!lib/@v/v1.2.3.mod":                            "mod",
		"cache/download/example.com/ours/!lib/@v/v1.2.3.zip":                            "zip",
		"cache/download/example.com/ours/!lib/@v/v1.0.0.zip":                            "an older version",
		"cache/download/example.com/ours/!lib/v2/@v/v2.0.0.zip":                         "zip",
		"cache/download/example.com/ours/old/@v/v3.0.0+incompatible.zip":                "zip",
		"cache/download/example.com/ours/pre/@v/v0.0.0-20261201120000-abcdef012345.zip": "zip",
		"cache/download/example.com/ours/deep/@v/v0.1.0.mod":                            "only its requirements",
		"cache/download/example.com/theirs/lib/@v/v1.0.0.zip":                           "not ours",
		"cache/download/example.com/ours/other/@v/v1.0.0.lock":                          "",
		`cache/download/example.com/ours/x\..\y/@v/v1.0.0.zip`:                          "zip",
	})
	wheels := t.TempDir()
	put(t, wheels, map[string]string{"acme-1.0-py3-none-any.whl": "wheel"})
	secrets := t.TempDir()
	put(t, secrets, map[string]string{"sub/.npmrc": "token"})
	goFiles := map[string]string{
		"api/go.mod": "module app\n\ngo 1.26\n\nrequire (\n\texample.com/ours/Lib v1.2.3\n\texample.com/theirs/lib v1.0.0\n)\n",
		"api/go.sum": "example.com/ours/Lib v1.2.3 h1:x=\nexample.com/ours/Lib v1.2.3/go.mod h1:x=\nexample.com/ours/deep v0.1.0/go.mod h1:x=\nexample.com/theirs/lib v1.0.0 h1:x=\n",
	}
	sent := []string{
		"go-modules/example.com/ours/!lib/@v/v1.2.3.info", "go-modules/example.com/ours/!lib/@v/v1.2.3.mod",
		"go-modules/example.com/ours/!lib/@v/v1.2.3.zip", "go-modules/example.com/ours/deep/@v/v0.1.0.mod",
	}
	ours := []string{"example.com/ours/*"}
	goEnv := map[string]string{"GOPROXY": "file:///job/rlock-packages/go-modules,https://proxy.golang.org,direct", "GONOPROXY": "none", "GONOSUMDB": "example.com/ours/*"}
	gomod := func(lines string) map[string]string {
		return map[string]string{"api/go.mod": "module app\n\ngo 1.26\n\n" + lines + "\n"}
	}
	gosum := func(module, version string) map[string]string {
		return map[string]string{"api/go.mod": "module app\n\ngo 1.26\n", "api/go.sum": module + " " + version + " h1:x=\n"}
	}
	for name, tc := range map[string]struct {
		settings map[string]any
		files    map[string]string
		args     []string
		env      map[string]string
		why      string
		sent     []string
		modules  []string
		wantEnv  map[string]string
		fails    bool
	}{
		"approved": {settings: map[string]any{"send_go_modules": ours}, files: goFiles, args: []string{"go", "test", "./..."}, sent: sent, modules: []string{"example.com/ours/Lib@v1.2.3", "example.com/ours/deep@v0.1.0"}, wantEnv: goEnv},
		"a proxy of its own": {settings: map[string]any{"send_go_modules": ours, "forward_env": []string{"GOPROXY"}}, files: goFiles, args: []string{"go", "test", "./..."}, env: map[string]string{"GOPROXY": "https://proxy.example.com"}, sent: sent, modules: []string{"example.com/ours/Lib@v1.2.3", "example.com/ours/deep@v0.1.0"},
			wantEnv: map[string]string{"GOPROXY": "file:///job/rlock-packages/go-modules,https://proxy.example.com", "GONOPROXY": "none", "GONOSUMDB": "example.com/ours/*"}},
		"not approved":          {settings: map[string]any{"send_go_modules": []string{"example.com/another/*"}}, files: goFiles, args: []string{"go", "test", "./..."}, why: "send_go_modules"},
		"no Go in the job":      {settings: map[string]any{"send_go_modules": ours}, files: goFiles, args: []string{"npx", "vitest", "run"}},
		"not in the cache":      {settings: map[string]any{"send_go_modules": ours}, files: map[string]string{"api/go.mod": "module app\n\ngo 1.26\n\nrequire example.com/ours/other v1.0.0\n"}, args: []string{"go", "vet", "./..."}, why: "go mod download"},
		"a replaced module":     {settings: map[string]any{"send_go_modules": ours}, files: map[string]string{"api/go.mod": "module app\n\ngo 1.26\n\nrequire example.com/public/lib v1.0.0\n\nreplace example.com/public/lib => example.com/ours/Lib v1.2.3\n"}, args: []string{"go", "vet", "./..."}, sent: sent[:3], modules: []string{"example.com/ours/Lib@v1.2.3"}, wantEnv: goEnv},
		"a folder":              {settings: map[string]any{"send_folders": map[string]string{"PIP_FIND_LINKS": wheels}}, args: []string{"pytest"}, sent: []string{"PIP_FIND_LINKS/acme-1.0-py3-none-any.whl"}, wantEnv: map[string]string{"PIP_FIND_LINKS": "/job/rlock-packages/PIP_FIND_LINKS"}},
		"a folder that is gone": {settings: map[string]any{"send_folders": map[string]string{"PIP_FIND_LINKS": "/no/such/folder"}}, args: []string{"pytest"}, why: "no folder"},
		"no variable name":      {settings: map[string]any{"send_folders": map[string]string{"../x": wheels}}, args: []string{"pytest"}, why: "name of a variable"},
		"a folder with a login": {settings: map[string]any{"send_folders": map[string]string{"NPM_CONFIG_CACHE": secrets}}, args: []string{"npm", "test"}, fails: true},
		"other forms of versions": {settings: map[string]any{"send_go_modules": ours}, files: map[string]string{
			"api/go.mod": "module app\n\ngo 1.26\n",
			"api/go.sum": "example.com/ours/Lib/v2 v2.0.0 h1:x=\nexample.com/ours/old v3.0.0+incompatible h1:x=\nexample.com/ours/pre v0.0.0-20261201120000-abcdef012345/go.mod h1:x=\n",
		}, args: []string{"go", "test", "./..."}, wantEnv: goEnv,
			sent:    []string{"go-modules/example.com/ours/!lib/v2/@v/v2.0.0.zip", "go-modules/example.com/ours/old/@v/v3.0.0+incompatible.zip", "go-modules/example.com/ours/pre/@v/v0.0.0-20261201120000-abcdef012345.zip"},
			modules: []string{"example.com/ours/Lib/v2@v2.0.0", "example.com/ours/old@v3.0.0+incompatible", "example.com/ours/pre@v0.0.0-20261201120000-abcdef012345"}},
		"sum that climbs out":         {settings: map[string]any{"send_go_modules": ours}, files: gosum("example.com/ours/../theirs/lib", "v1.0.0"), args: []string{"go", "test", "./..."}},
		"sum with a dot part":         {settings: map[string]any{"send_go_modules": ours}, files: gosum("example.com/ours/./Lib", "v1.2.3"), args: []string{"go", "test", "./..."}},
		"sum with an empty part":      {settings: map[string]any{"send_go_modules": ours}, files: gosum("example.com/ours//Lib", "v1.2.3"), args: []string{"go", "test", "./..."}},
		"sum with a backslash":        {settings: map[string]any{"send_go_modules": ours}, files: gosum(`example.com/ours/x\..\y`, "v1.0.0"), args: []string{"go", "test", "./..."}},
		"sum with a marked letter":    {settings: map[string]any{"send_go_modules": ours}, files: gosum("example.com/ours/!lib", "v1.2.3"), args: []string{"go", "test", "./..."}},
		"sum with a climbing version": {settings: map[string]any{"send_go_modules": ours}, files: gosum("example.com/ours/deep", "../../../theirs/lib/@v/v1.0.0"), args: []string{"go", "test", "./..."}},
		"go.mod that climbs out":      {settings: map[string]any{"send_go_modules": ours}, files: gomod("require example.com/ours/../theirs/lib v1.0.0"), args: []string{"go", "test", "./..."}},
		"replacement that climbs out": {settings: map[string]any{"send_go_modules": ours}, files: gomod("require example.com/public/lib v1.0.0\n\nreplace example.com/public/lib => example.com/ours/../theirs/lib v1.0.0"), args: []string{"go", "test", "./..."}},
	} {
		t.Run(name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			s := newSite(t, tc.settings)
			put(t, s.repo, tc.files)
			c, why := s.carry(t, tc.args...)
			if !strings.Contains(why, tc.why) || (why == "") != (tc.why == "") {
				t.Fatalf("why = %q, want %q", why, tc.why)
			}
			if c == nil {
				return
			}
			dst, env := t.TempDir(), map[string]string{}
			if v, ok := tc.env["GOPROXY"]; ok {
				env["GOPROXY"] = v
			}
			modules, err := c.Packages(dst, "/job", env)
			if (err != nil) != tc.fails {
				t.Fatalf("err = %v, want one: %v", err, tc.fails)
			}
			if tc.fails {
				return
			}
			if !slices.Equal(modules, tc.modules) || !maps.Equal(env, tc.wantEnv) {
				t.Errorf("modules = %q, env = %q, want %q and %q", modules, env, tc.modules, tc.wantEnv)
			}
			var got []string
			root := filepath.Join(dst, "rlock-packages")
			filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					got = append(got, strings.TrimPrefix(p, root+"/"))
				}
				return nil
			})
			if !slices.Equal(got, tc.sent) {
				t.Errorf("sent = %q, want %q", got, tc.sent)
			}
		})
	}
}
