package remote

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const jobDir = "/home/pc/.cache/rlock/jobs/0123456789abcdef0123456789abcdef"

func linuxDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "rlock-mlsync-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func write(t *testing.T, files map[string]string) {
	t.Helper()
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func repository(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		write(t, map[string]string{filepath.Join(root, name): content})
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A", "-f"}} {
		if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
}

func resolve(t *testing.T, cfg Config, cwd, command string) Plan {
	t.Helper()
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "remote.json")
	write(t, map[string]string{file: string(data)})
	plan, err := Resolve(file, cwd, "auto", []string{"sh", "-c", command})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestMLSyncIsOptional(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(Config{Host: "pc"})
	if err != nil || string(data) != `{"host":"pc","projects":null}` {
		t.Errorf("config = %s, err = %v", data, err)
	}
	for name, tc := range map[string]struct {
		config    string
		on, fails bool
	}{
		"left out": {config: `{"host":"pc","projects":{}}`},
		"on":       {config: `{"host":"pc","ml_sync":true,"projects":{}}`, on: true},
		"misspelt": {config: `{"host":"pc","mlsync":true,"projects":{}}`, fails: true},
	} {
		file := filepath.Join(t.TempDir(), "remote.json")
		write(t, map[string]string{file: tc.config})
		cfg, err := readConfig(file)
		if cfg.MLSync != tc.on || (err != nil) != tc.fails {
			t.Errorf("%s: ml_sync = %v, err = %v", name, cfg.MLSync, err)
		}
	}
}

func TestLinuxPaths(t *testing.T) {
	t.Parallel()
	base := linuxDir(t)
	root := filepath.Join(base, "app")
	repository(t, root, map[string]string{"train.py": "", ".venv/bin/python": "", "venv/pyvenv.cfg": "", "venv/bin/python": ""})
	repository(t, filepath.Join(base, "other"), map[string]string{"x": ""})
	write(t, map[string]string{
		base + "/data/a.csv":               "1",
		base + "/data/.hidden/x":           "1",
		base + "/data/.env":                "1",
		base + "/data/__pycache__/x.pyc":   "1",
		base + "/data/sub/b.csv":           "1",
		base + "/data/env/pyvenv.cfg":      "1",
		base + "/data/env/lib/module.py":   "1",
		base + "/.config/gh/hosts.yml":     "token",
		base + "/keys/id_ed25519":          "key",
		base + "/keys/.docker/config.json": "key",
		base + "/conda/conda-meta/x":       "1",
		base + "/conda/bin/python":         "1",
		base + "/.local/bin/uv":            "1",
		base + "/wrap.sh":                  "cd " + root + " && python train.py --data " + base + "/data",
	})
	for link, target := range map[string]string{"innocent": "keys/id_ed25519", "dataset": "data"} {
		if err := os.Symlink(filepath.Join(base, target), filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	data := []string{base + "/data/a.csv", base + "/data/sub/b.csv"}
	src := jobDir + "/src"
	for name, tc := range map[string]struct {
		command, sent string
		extras        []string
		reason        string
	}{
		"file in the project":           {command: "python " + root + "/train.py", sent: "python " + src + "/train.py"},
		"new file in the project":       {command: "python x --out=" + root + "/runs/1", sent: "python x --out=" + src + "/runs/1"},
		"data folder":                   {command: "ls " + base + "/data", sent: "ls " + jobDir + "/root" + base + "/data", extras: data},
		"script outside the project":    {command: "sh " + base + "/wrap.sh", sent: "sh " + jobDir + "/root" + base + "/wrap.sh", extras: append([]string{base + "/wrap.sh"}, data...)},
		"new file beside the project":   {command: "x > " + base + "/keys/new.log", sent: "x > " + jobDir + "/root" + base + "/keys/new.log"},
		"path in a container":           {command: "python /workspace/no-such-file.py /artifacts/x /cache/uv", sent: "python /workspace/no-such-file.py /artifacts/x /cache/uv"},
		"path on the PC":                {command: "ls /home/no-such-user/data /root/no/such /data/imagenet", sent: "ls /home/no-such-user/data /root/no/such /data/imagenet"},
		"system program":                {command: "/usr/bin/env python", sent: "/usr/bin/env python"},
		"broad folders":                 {command: "ls /home /workspace /var/tmp /root", sent: "ls /home /workspace /var/tmp /root"},
		"folder above the project":      {command: "ls " + base, sent: "ls " + base},
		"web address":                   {command: "curl https://example.org/home/x s3://b/workspace/y", sent: "curl https://example.org/home/x s3://b/workspace/y"},
		"search path":                   {command: "PATH=" + base + "/conda/bin:" + base + "/.local/bin:$PATH x", sent: "PATH=" + base + "/conda/bin:" + base + "/.local/bin:$PATH x"},
		"environment of the project":    {command: root + "/.venv/bin/python x", reason: "Python environment"},
		"environment with another name": {command: root + "/venv/bin/python x", reason: "Python environment"},
		"conda":                         {command: base + "/conda/bin/python x", reason: "Python environment"},
		"hidden folder":                 {command: "cat " + base + "/.config/gh/hosts.yml", reason: "hidden folder"},
		"key":                           {command: "cat " + base + "/keys/id_ed25519", reason: "credentials"},
		"registry login":                {command: "cat " + base + "/keys/.docker/config.json", reason: "credentials"},
		"link to a key":                 {command: "cat " + base + "/innocent", reason: "credentials"},
		"link to a folder":              {command: "ls " + base + "/dataset", reason: "a link to the folder"},
		"project that is not enabled":   {command: "ls " + base + "/other", reason: "not enabled"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := Config{Host: "pc", MLSync: true, Projects: map[string]Project{root: {}}}
			plan := resolve(t, cfg, root, tc.command)
			if tc.reason != "" {
				if plan.Host != "" || !strings.Contains(plan.LocalReason, tc.reason) {
					t.Errorf("host = %q, reason = %q, want %q", plan.Host, plan.LocalReason, tc.reason)
				}
				return
			}
			if plan.Host == "" {
				t.Fatal(plan.LocalReason)
			}
			if got := plan.bundle.rewrite(tc.command, jobDir); got != tc.sent {
				t.Errorf("sent %q, want %q", got, tc.sent)
			}
			if got := slices.Sorted(maps.Keys(plan.bundle.extras)); !slices.Equal(got, slices.Sorted(slices.Values(tc.extras))) {
				t.Errorf("copied %v, want %v", got, tc.extras)
			}
			if tc.sent != tc.command {
				if got := plan.bundle.restore(tc.sent, jobDir); got != tc.command {
					t.Errorf("restored %q, want %q", got, tc.command)
				}
			}
			cfg.MLSync = false
			plan = resolve(t, cfg, root, tc.command)
			if got := plan.bundle.rewrite(tc.command, jobDir); plan.Host == "" || got != tc.command || len(plan.bundle.extras) > 0 {
				t.Errorf("without ml_sync: sent %q, copied %v, reason %q", got, plan.bundle.extras, plan.LocalReason)
			}
		})
	}
}

func TestCredentialFilesOutsideTheProjectStayHere(t *testing.T) {
	t.Parallel()
	base, err := os.MkdirTemp("/tmp", "rlock-leftout-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	root := filepath.Join(base, "app")
	repository(t, root, map[string]string{"main.py": ""})
	data := base + "/data"
	for _, name := range []string{"a.csv", ".docker/daemon.json", ".docker/config.json", ".kube/config", ".git-credentials", ".pypirc", ".gnupg/key", "id_ecdsa"} {
		write(t, map[string]string{filepath.Join(data, name): "x"})
	}
	write(t, map[string]string{base + "/wrap.sh": "cat " + data + "/.pypirc"})
	for link, target := range map[string]string{"innocent": "data/id_ecdsa", "settings": "data/.kube"} {
		if err := os.Symlink(filepath.Join(base, target), filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	kept := []string{data + "/.docker/daemon.json", data + "/a.csv"}
	for name, tc := range map[string]struct {
		command string
		extras  []string
		reason  string
	}{
		"folder":          {command: "ls " + data, extras: kept},
		"Docker folder":   {command: "ls " + data + "/.docker", extras: kept[:1]},
		"cluster login":   {command: "cat " + data + "/.kube/config", reason: "credentials"},
		"registry login":  {command: "cat " + data + "/.docker/config.json", reason: "credentials"},
		"git login":       {command: "cat " + data + "/.git-credentials", reason: "credentials"},
		"package login":   {command: "cat " + data + "/.pypirc", reason: "credentials"},
		"keyring":         {command: "ls " + data + "/.gnupg", reason: "credentials"},
		"key":             {command: "cat " + data + "/id_ecdsa", reason: "credentials"},
		"key in a script": {command: "sh " + base + "/wrap.sh", reason: "credentials"},
		"link to a key":   {command: "cat " + base + "/innocent", reason: "credentials"},
		"through a link":  {command: "cat " + base + "/settings/config", reason: "credentials"},
	} {
		for mode, mlSync := range map[string]bool{"": false, " with ml_sync": true} {
			t.Run(name+mode, func(t *testing.T) {
				t.Parallel()
				cfg := Config{Host: "pc", MLSync: mlSync, Projects: map[string]Project{root: {}}}
				plan := resolve(t, cfg, root, tc.command)
				if tc.reason != "" {
					if plan.Host != "" || !strings.Contains(plan.LocalReason, tc.reason) {
						t.Errorf("host = %q, reason = %q, want %q", plan.Host, plan.LocalReason, tc.reason)
					}
					return
				}
				if plan.Host == "" {
					t.Fatal(plan.LocalReason)
				}
				if got := slices.Sorted(maps.Keys(plan.bundle.extras)); !slices.Equal(got, tc.extras) {
					t.Errorf("copied %v, want %v", got, tc.extras)
				}
			})
		}
	}
}

func TestNamedCredentialFileInIncludeStaysHere(t *testing.T) {
	t.Parallel()
	for name, file := range map[string]string{"login": ".kube/config", "key": "fixtures/id_ecdsa", "environment": ".env"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "app")
			repository(t, root, map[string]string{file: "x"})
			cfg := Config{Host: "pc", Projects: map[string]Project{root: {Include: []string{file}}}}
			if plan := resolve(t, cfg, root, "cat "+filepath.Join(root, file)); plan.Host != "" || !strings.Contains(plan.LocalReason, "not copied") {
				t.Errorf("host = %q, reason = %q", plan.Host, plan.LocalReason)
			}
		})
	}
}

func TestPathsOfOtherMachinesStayTheSame(t *testing.T) {
	t.Parallel()
	text := "cat /tmp/rlock-none/a:/private/tmp/b $X/tmp/c /Users/me/x, /var/folders/a/b/ '/opt/homebrew/bin' x=/Volumes/D/y http://h/tmp/z"
	var got [2]string
	for i, on := range []bool{false, true} {
		b := &bundle{cfg: Config{MLSync: on}}
		got[i] = b.rewrite(text, jobDir)
	}
	if got[0] != got[1] || got[0] == text {
		t.Errorf("without ml_sync %q\nwith ml_sync %q", got[0], got[1])
	}
}

func TestPythonFoldersAreNotCopied(t *testing.T) {
	t.Parallel()
	root := linuxDir(t)
	built := []string{".venv/lib/a.py", "pkg/__pycache__/a.pyc", ".pytest_cache/x", "src/app.egg-info/PKG-INFO"}
	files := map[string]string{"train.py": "x", "venv.py": "x", "tests/fixture.egg-info/PKG-INFO": "x", ".git-credentials": "x"}
	for _, name := range built {
		files[name] = "x"
	}
	repository(t, root, files)
	for _, on := range []bool{false, true} {
		project := Project{Include: []string{"tests/fixture.egg-info/PKG-INFO", ".git-credentials"}}
		plan := resolve(t, Config{Host: "pc", MLSync: on, Projects: map[string]Project{root: project}}, root, "true")
		dst := t.TempDir()
		if err := plan.bundle.stage(t.Context(), dst, jobDir, root); err != nil {
			t.Fatal(err)
		}
		for name := range files {
			_, err := os.Stat(filepath.Join(dst, "src", name))
			if sent, want := err == nil, name != ".git-credentials" && (!on || !slices.Contains(built, name)); sent != want {
				t.Errorf("ml_sync %v: %s sent = %v, want %v", on, name, sent, want)
			}
		}
		changed := []string{"src/new.py", "src/.venv/new.py", "src/made/pyvenv.cfg", "src/made/lib/new.py", "src/__pycache__/new.pyc"}
		want := len(changed)
		if on {
			want = 1
		}
		if got, err := plan.wanted(t.Context(), changed); err != nil || len(got) != want || got["src/new.py"].path() != root+"/new.py" {
			t.Errorf("ml_sync %v: wanted %v, want %d", on, got, want)
		}
		if got, err := plan.wanted(t.Context(), []string{"src/pyvenv.cfg", "src/new.py"}); err != nil || len(got) != 2 {
			t.Errorf("ml_sync %v: an environment in the project folder hides the project: %v", on, got)
		}
	}
}

func TestReplace(t *testing.T) {
	t.Parallel()
	path := jobDir + "/src/x"
	long := strings.Repeat("line\n", maxRewrite/5+1) + path
	for name, tc := range map[string]struct {
		returned, sent, here string
		missing              bool
		want                 string
		changed, conflict    bool
		onlyML               bool
	}{
		"new file":                {returned: "a", missing: true, want: "a", changed: true},
		"changed by the job":      {returned: "new", sent: "old", here: "old", want: "new", changed: true},
		"same size":               {returned: "new", sent: "old", here: "own", want: "own", conflict: true},
		"changed on both sides":   {returned: "new", sent: "old", here: "mine!", want: "mine!", conflict: true},
		"same change on both":     {returned: "new", sent: "old", here: "new", want: "new"},
		"paths in text":           {returned: "at " + path, sent: "old", here: "old", want: "at ROOT/x", changed: true},
		"text here already":       {returned: "at " + path, sent: "old", here: "at ROOT/x", want: "at ROOT/x"},
		"emptied by the job":      {returned: "", sent: "old", here: "old", want: "", changed: true},
		"binary":                  {returned: "\x00" + path, sent: "old", here: "old", want: "\x00" + path, changed: true},
		"binary without a zero":   {returned: "\xff\xfe" + path, sent: "old", here: "old", want: "\xff\xfe" + path, changed: true, onlyML: true},
		"large text":              {returned: long, sent: "old", here: "old", want: long, changed: true, onlyML: true},
		"large file changed here": {returned: "small", sent: long, here: long + "!", want: long + "!", conflict: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, on := range []bool{false, true} {
				if tc.onlyML && !on {
					continue
				}
				dir := linuxDir(t)
				local := strings.NewReplacer("ROOT", dir).Replace
				from, shipped, dst := dir+"/from", dir+"/shipped", dir+"/deep/dst"
				write(t, map[string]string{from: tc.returned, shipped: tc.sent})
				if err := os.Chmod(from, 0755); err != nil {
					t.Fatal(err)
				}
				if tc.missing {
					os.Remove(shipped)
				} else {
					write(t, map[string]string{dst: local(tc.here)})
				}
				p := Plan{bundle: &bundle{cfg: Config{MLSync: on}, trees: []tree{{root: dir, at: sourceDir}}}}
				changed, err := p.replace(from, shipped, target{root: dir, rel: "deep/dst"}, jobDir)
				if changed != tc.changed || (err != nil) != tc.conflict {
					t.Errorf("ml_sync %v: changed = %v, err = %v", on, changed, err)
				}
				data, err := os.ReadFile(dst)
				if err != nil || string(data) != local(tc.want) {
					t.Errorf("ml_sync %v: %d bytes, err %v, want %d", on, len(data), err, len(tc.want))
				}
				if info, err := os.Stat(dst); err != nil || changed && info.Mode().Perm() != 0755 {
					t.Errorf("ml_sync %v: mode = %v, err = %v", on, info.Mode(), err)
				}
				if kept, err := os.ReadFile(from); err != nil || string(kept) != tc.returned {
					t.Errorf("ml_sync %v: the returned file changed, err = %v", on, err)
				}
				if left, _ := filepath.Glob(dir + "/deep/.rlock-*"); len(left) > 0 {
					t.Errorf("ml_sync %v: left %v", on, left)
				}
			}
		})
	}
}

func TestReplaceRefusesLinks(t *testing.T) {
	t.Parallel()
	dir := linuxDir(t)
	write(t, map[string]string{dir + "/file": "x", dir + "/other": "y"})
	if err := os.Symlink(dir+"/file", dir+"/link"); err != nil {
		t.Fatal(err)
	}
	p := Plan{bundle: &bundle{cfg: Config{MLSync: true}}}
	for _, pair := range [][2]string{{dir + "/link", "new"}, {dir + "/other", "link"}} {
		if changed, err := p.replace(pair[0], dir+"/file", target{root: dir, rel: pair[1]}, jobDir); changed || err == nil {
			t.Errorf("replaced %s with %s", pair[1], pair[0])
		}
	}
	if _, err := keep(dir+"/link", dir, "kept"); err == nil {
		t.Error("kept a link")
	}
}

func TestUntouched(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "x")
	write(t, map[string]string{file: "abc"})
	before, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	if !untouched(nil, nil) || !untouched(before, before) || untouched(before, nil) || untouched(nil, before) {
		t.Error("wrong answer for an unchanged, removed or new file")
	}
	if err := os.Chtimes(file, time.Time{}, before.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Lstat(file); err != nil || untouched(before, after) {
		t.Errorf("missed an edit, err = %v", err)
	}
}

func sparse(t *testing.T, name string, size int64, tail string) {
	t.Helper()
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte(tail), size-int64(len(tail))); err != nil {
		t.Fatal(err)
	}
}

func TestLargeFilesStayOutOfMemory(t *testing.T) {
	const size = 256 << 20
	dir := linuxDir(t)
	sparse(t, dir+"/from", size, "new")
	sparse(t, dir+"/shipped", size, "old")
	sparse(t, dir+"/dst", size, "old")
	sparse(t, dir+"/edited", size, "own")
	p := Plan{bundle: &bundle{cfg: Config{MLSync: true}}}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	changed, err := p.replace(dir+"/from", dir+"/shipped", target{root: dir, rel: "dst"}, jobDir)
	if !changed || err != nil {
		t.Errorf("changed = %v, err = %v", changed, err)
	}
	if changed, err := p.replace(dir+"/from", dir+"/shipped", target{root: dir, rel: "edited"}, jobDir); changed || err == nil {
		t.Error("overwrote a large file that changed here")
	}
	if _, err := keep(dir+"/from", dir, "kept"); err != nil {
		t.Error(err)
	}
	into, err := openFolder(dir, ".", false)
	if err != nil {
		t.Fatal(err)
	}
	defer into.Close()
	if err := streamCopy(dir+"/kept", into, "copied"); err != nil {
		t.Error(err)
	}
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > 8<<20 {
		t.Errorf("allocated %d MB for files of %d MB", used>>20, size>>20)
	}
	for _, name := range []string{"dst", "kept", "copied"} {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		tail := make([]byte, 3)
		if _, err := f.ReadAt(tail, size-3); err != nil && err != io.EOF || string(tail) != "new" {
			t.Errorf("%s ends in %q, err = %v", name, tail, err)
		}
		f.Close()
	}
}

func TestBringBack(t *testing.T) {
	bin, err := filepath.Abs("testdata/mlsync")
	if err != nil {
		t.Fatal(err)
	}
	fixture, root, scratch := linuxDir(t), linuxDir(t), t.TempDir()
	t.Setenv("FIXTURE", fixture)
	t.Setenv("TMPDIR", scratch)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	repository(t, root, map[string]string{"notes": "old", "edited": "mine", "gone": "x"})
	plan := resolve(t, Config{Host: "fixture", MLSync: true, Projects: map[string]Project{root: {}}}, root, "true")
	shipped := t.TempDir()
	if err := plan.bundle.stage(t.Context(), shipped, jobDir, root); err != nil {
		t.Fatal(err)
	}
	id := filepath.Base(jobDir)
	job := filepath.Join(fixture, "pc", workspace(id))
	changes, err := json.Marshal(Changes{Changed: []string{"src/notes", "src/edited", "src/run/last.pt", "src/.venv/x"}, Deleted: []string{"src/gone"}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, map[string]string{
		job + "/changes":     string(changes),
		job + "/src/notes":   "in " + jobDir + "/src",
		job + "/src/edited":  "theirs",
		job + "/src/.venv/x": "x",
		root + "/edited":     "mine, later",
	})
	if err := os.MkdirAll(job+"/src/run", 0700); err != nil {
		t.Fatal(err)
	}
	sparse(t, job+"/src/run/last.pt", 64<<20, jobDir+"/src")
	if err := plan.bringBack(t.Context(), id, jobDir, shipped); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"notes": "in " + root, "edited": "mine, later", "gone": "x", ".rlock-artifacts/" + id + "/returned/src/edited": "theirs"} {
		if data, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(data) != want {
			t.Errorf("%s = %q, err = %v, want %q", name, data, err, want)
		}
	}
	data, err := os.ReadFile(root + "/run/last.pt")
	if err != nil || len(data) != 64<<20 || !bytes.HasSuffix(data, []byte(jobDir+"/src")) {
		t.Errorf("checkpoint: %d bytes, err = %v", len(data), err)
	}
	if _, err := os.Stat(root + "/.venv"); !os.IsNotExist(err) {
		t.Errorf("the environment of the job came back: %v", err)
	}
	left, _ := filepath.Glob(root + "/.rlock-artifacts/incoming-*")
	temporary, _ := os.ReadDir(scratch)
	if len(left) > 0 || len(temporary) > 0 {
		t.Errorf("left %v and %v", left, temporary)
	}
}

func TestReplaceFromAnotherDrive(t *testing.T) {
	t.Parallel()
	from, err := os.MkdirTemp("/dev/shm", "rlock-mlsync-")
	if err != nil {
		t.Skip(err)
	}
	defer os.RemoveAll(from)
	dir := linuxDir(t)
	write(t, map[string]string{from + "/a": "\x00new", from + "/b": "\x00new"})
	if err := os.Link(from+"/a", dir+"/probe"); err == nil {
		t.Skip("one drive")
	}
	p := Plan{bundle: &bundle{cfg: Config{MLSync: true}}}
	if changed, err := p.replace(from+"/a", dir+"/none", target{root: dir, rel: "a"}, jobDir); !changed || err != nil {
		t.Errorf("changed = %v, err = %v", changed, err)
	}
	if _, err := keep(from+"/b", dir, "b"); err != nil {
		t.Error(err)
	}
	for _, name := range []string{"/a", "/b"} {
		if data, err := os.ReadFile(dir + name); err != nil || string(data) != "\x00new" {
			t.Errorf("%s = %q, err = %v", name, data, err)
		}
	}
}

func linkTo(t *testing.T, to, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(to, name); err != nil {
		t.Fatal(err)
	}
}

func TestBringBackOnlyPlainFiles(t *testing.T) {
	bin, err := filepath.Abs("testdata/mlsync")
	if err != nil {
		t.Fatal(err)
	}
	for name, on := range map[string]bool{"usual": false, "ml_sync": true} {
		t.Run(name, func(t *testing.T) {
			fixture, root, other := linuxDir(t), linuxDir(t), linuxDir(t)
			t.Setenv("FIXTURE", fixture)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			repository(t, root, map[string]string{"a.ts": "old", "gone.ts": "x", "gone-link.ts": "x", "AGENTS.md": "mine"})
			write(t, map[string]string{other + "/private": "secret"})
			plan := resolve(t, Config{Host: "fixture", MLSync: on, Projects: map[string]Project{root: {}}}, root, "true")
			sent := map[string]string{}
			for _, name := range []string{"a.ts", "gone.ts", "gone-link.ts", "AGENTS.md"} {
				if sent["src/"+name], err = digest(filepath.Join(root, name), io.Discard); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"gone.ts", "gone-link.ts"} {
				if err := os.Remove(filepath.Join(root, name)); err != nil {
					t.Fatal(err)
				}
			}
			linkTo(t, other, root+"/out")
			id := filepath.Base(jobDir)
			job := filepath.Join(fixture, "pc", workspace(id))
			changes, err := json.Marshal(Changes{Changed: []string{"src/a.ts", "src/AGENTS.md", "src/gone.ts", "src/gone-link.ts", "src/link.ts", "src/out/x.ts", "src/../escaped.ts"}})
			if err != nil {
				t.Fatal(err)
			}
			write(t, map[string]string{job + "/changes": string(changes), job + "/src/a.ts": "new", job + "/src/AGENTS.md": "theirs", job + "/src/gone.ts": "theirs", job + "/src/out/x.ts": "x", job + "/escaped.ts": "x"})
			linkTo(t, other+"/private", job+"/src/link.ts")
			linkTo(t, other+"/private", job+"/src/gone-link.ts")
			s := submission{ID: id, Home: jobDir, Plan: plan, Sent: sent}
			if err := s.bringBack(t.Context()); err == nil {
				t.Error("nobody is told that files are missing")
			}
			kept := root + "/.rlock-artifacts/" + id + "/returned/src"
			for path, want := range map[string]string{
				root + "/a.ts": "new", root + "/AGENTS.md": "mine", kept + "/AGENTS.md.held": "theirs", kept + "/gone.ts": "theirs", kept + "/out/x.ts": "x",
				root + "/link.ts": "", kept + "/link.ts": "", kept + "/gone-link.ts": "", other + "/x.ts": "", filepath.Dir(root) + "/escaped.ts": "",
			} {
				if data, err := os.ReadFile(path); string(data) != want || err != nil && !os.IsNotExist(err) {
					t.Errorf("%s = %q, err = %v, want %q", path, data, err, want)
				}
			}
		})
	}
}

func stub(t *testing.T, scripts map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestBringBackGoesOnWithoutAFile(t *testing.T) {
	bin, err := filepath.Abs("testdata/mlsync")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ rsync, want string }{
		"a file is gone":  {rsync: `exec "$REAL" "$@"`, want: "new"},
		"a file vanished": {rsync: `"$REAL" "$@"; exit 24`, want: "new"},
		"it breaks off":   {rsync: `"$REAL" "$@"; exit 12`, want: "old"},
	} {
		t.Run(name, func(t *testing.T) {
			fixture, root := linuxDir(t), linuxDir(t)
			t.Setenv("FIXTURE", fixture)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("REAL", bin+"/rsync")
			stub(t, map[string]string{"rsync": tc.rsync})
			repository(t, root, map[string]string{"a.ts": "old"})
			plan := resolve(t, Config{Host: "fixture", Projects: map[string]Project{root: {}}}, root, "true")
			shipped := t.TempDir()
			write(t, map[string]string{shipped + "/src/a.ts": "old"})
			id := filepath.Base(jobDir)
			job := filepath.Join(fixture, "pc", workspace(id))
			write(t, map[string]string{job + "/changes": `{"Changed":["src/a.ts","src/0-gone.ts"]}`, job + "/src/a.ts": "new"})
			if err := plan.bringBack(t.Context(), id, jobDir, shipped); err == nil {
				t.Error("nobody is told that a file is missing")
			}
			if data, err := os.ReadFile(root + "/a.ts"); err != nil || string(data) != tc.want {
				t.Errorf("a.ts = %q, err = %v, want %q", data, err, tc.want)
			}
		})
	}
}

func TestAgentFilesNeverWaitInTheCheckout(t *testing.T) {
	bin, err := filepath.Abs("testdata/mlsync")
	if err != nil {
		t.Fatal(err)
	}
	fixture, root := linuxDir(t), linuxDir(t)
	t.Setenv("FIXTURE", fixture)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REAL", bin+"/rsync")
	t.Setenv("CHECKOUT", root)
	stub(t, map[string]string{"rsync": `"$REAL" "$@"; find "$CHECKOUT" -name AGENTS.md >> "$FIXTURE/seen"`})
	repository(t, root, map[string]string{"a.ts": "old"})
	plan := resolve(t, Config{Host: "fixture", MLSync: true, Projects: map[string]Project{root: {}}}, root, "true")
	id := filepath.Base(jobDir)
	job := filepath.Join(fixture, "pc", workspace(id))
	write(t, map[string]string{job + "/changes": `{"Changed":["src/b.ts","src/AGENTS.md","src/dir"]}`, job + "/src/b.ts": "b", job + "/src/AGENTS.md": "x", job + "/src/dir/AGENTS.md": "x"})
	if err := plan.bringBack(t.Context(), id, jobDir, t.TempDir()); err == nil {
		t.Error("a folder came back as a file")
	}
	if seen, err := os.ReadFile(fixture + "/seen"); err != nil || len(seen) > 0 {
		t.Errorf("seen in the checkout: %s, err = %v", seen, err)
	}
	if data, err := os.ReadFile(root + "/b.ts"); err != nil || string(data) != "b" {
		t.Errorf("b.ts = %q, %v", data, err)
	}
}

func TestIgnoredFilesThatTheWorkerCannotTell(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip(err)
	}
	for name, tc := range map[string]struct{ git, tmp string }{
		"the check fails":     {git: `case "$*" in *check-ignore*) exit 128;; esac; `},
		"no repository":       {git: `case "$1" in init) exit 1;; esac; `},
		"no temporary folder": {tmp: "/no/such/folder"},
	} {
		t.Run(name, func(t *testing.T) { ignoredFilesThatTheWorkerCannotTell(t, real, tc.git, tc.tmp) })
	}
}

func ignoredFilesThatTheWorkerCannotTell(t *testing.T, real, broken, tmp string) {
	root, job := linuxDir(t), t.TempDir()
	repository(t, root, map[string]string{"a.ts": "old"})
	plan := resolve(t, Config{Host: "pc", Projects: map[string]Project{root: {}}}, root, "true")
	write(t, map[string]string{job + "/src/.gitignore": "*.log\n", job + "/src/x.log": "noise"})
	c := Changes{Changed: []string{"src/.gitignore", "src/x.log"}}
	stub(t, map[string]string{"git": broken + `exec ` + real + ` "$@"`})
	before := os.Getenv("TMPDIR")
	if tmp != "" {
		t.Setenv("TMPDIR", tmp)
	}
	if err := c.dropIgnored(job, []string{sourceDir}, nil); err == nil {
		t.Error("the worker says nothing")
	}
	t.Setenv("TMPDIR", before)
	stub(t, map[string]string{"git": `exec ` + real + ` "$@"`})
	if names, _, err := plan.returning(t.Context(), c); err == nil || len(names) != 0 {
		t.Errorf("returning %q, err = %v", names, err)
	}
}

func TestArtifactsOfAnotherJob(t *testing.T) {
	root, id := t.TempDir(), filepath.Base(jobDir)
	stub(t, map[string]string{
		"ssh":   `echo '{"job_id":"../../escaped","artifacts":[{"path":"x","size_bytes":1}]}'`,
		"rsync": `for to; do :; done; mkdir -p "$to"; echo x > "$to/x"`,
	})
	p := Plan{Host: "pc", Root: root}
	if p.attachedArtifacts(t.Context(), id) {
		t.Error("accepted the answer about another job")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(root), "escaped*")); len(left) > 0 {
		t.Errorf("wrote %v", left)
	}
}

func TestArtifactNamesInAStatus(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	JobStatus{Artifacts: []JobArtifact{{Path: "a\x1b[2J.txt"}}}.Describe(&out)
	if strings.Contains(out.String(), "\x1b") || !strings.Contains(out.String(), `"a\x1b[2J.txt"`) {
		t.Errorf("status = %q", out.String())
	}
}

func TestPythonFoldersInOtherLetters(t *testing.T) {
	t.Parallel()
	root := linuxDir(t)
	repository(t, root, map[string]string{"a.py": "x"})
	plan := resolve(t, Config{Host: "pc", MLSync: true, Projects: map[string]Project{root: {}}}, root, "true")
	wanted, err := plan.wanted(t.Context(), []string{"src/b.py", "src/__PyCache__/a.pyc", "src/.Venv/bin/python", "src/.git-credential\u017f"})
	if err != nil || len(wanted) != 1 {
		t.Errorf("wanted = %v, err = %v, want only b.py", wanted, err)
	}
}

func TestArtifactDir(t *testing.T) {
	t.Parallel()
	id := filepath.Base(jobDir)
	for name, want := range map[string]bool{id: true, "": false, "..": false, "../x": false, id + "/x": false, strings.ToUpper(id): false} {
		root := filepath.Join(t.TempDir(), "root")
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
		dir, err := artifactDir(root, name)
		if (err == nil) != want || want && dir != filepath.Join(root, ".rlock-artifacts", id) {
			t.Errorf("artifactDir(%q) = %q, %v", name, dir, err)
		}
	}
}

func TestBroadFoldersAreNotReturnedTo(t *testing.T) {
	home := "/home/someone"
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", "/tmp/own")
	for p, want := range map[string]bool{
		"/": false, "/tmp": false, "/tmp/own": false, "/var": false, "/var/tmp": false, "/var/folders": false, "/var/folders/ab/cd": false, "/var/folders/ab/cd/T": false, "/home": false, home: false, "/Users": false, "/Users/Shared": false, "/srv": false, "/code": false,
		"/tmp/logs": true, "/var/tmp/logs": true, "/var/folders/ab/cd/T/logs": true, home + "/logs": true, home + "/.config/tool": false,
	} {
		b := &bundle{cfg: Config{Projects: map[string]Project{"/code/app": {}}}, shared: []string{p}}
		plan := Plan{bundle: b}
		names := []string{"root" + strings.TrimSuffix(p, "/") + "/x.txt"}
		wanted, err := plan.wanted(t.Context(), names)
		if err != nil {
			t.Fatal(err)
		}
		to, ok := wanted[names[0]]
		if got := ok && to.held == ""; got != want {
			t.Errorf("below %s: returned = %v, want %v", p, got, want)
		}
	}
}
