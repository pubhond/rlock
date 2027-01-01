package match_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestProcessDir(t *testing.T) {
	t.Parallel()
	want, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		pid  string
		want string
	}{
		"this process": {pid: strconv.Itoa(os.Getpid()), want: want},
		"empty":        {pid: "", want: ""},
		"not a number": {pid: "1; rm -rf /", want: ""},
		"negative":     {pid: "-1", want: ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.ProcessDir(tc.pid); got != tc.want {
				t.Errorf("ProcessDir(%q) = %q, want %q", tc.pid, got, tc.want)
			}
		})
	}
}

func TestInProject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repo := filepath.Join(root, "repo", "api")
	configured := filepath.Join(root, "configured", "web")
	bare := filepath.Join(root, "scratch", "api")
	for _, d := range []string{filepath.Join(root, "repo", ".git"), repo, configured, bare} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "configured", match.ProjectFile), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		dir  string
		want bool
	}{
		"inside git repo":    {dir: repo, want: true},
		"under project file": {dir: configured, want: true},
		"scratch copy":       {dir: bare, want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.InProject(tc.dir); got != tc.want {
				t.Errorf("InProject(%q) = %v, want %v", tc.dir, got, tc.want)
			}
		})
	}
}

func TestIdentifyRun(t *testing.T) {
	t.Parallel()
	temp, home := t.TempDir(), t.TempDir()
	repo := func(dir string) string {
		git(t, temp, "init", "-q", dir)
		git(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
		return dir
	}
	app := repo(filepath.Join(home, "acme-app"))
	appTree := filepath.Join(home, "trees", "feature")
	git(t, app, "worktree", "add", "-q", appTree)
	fresh := repo(filepath.Join(home, "fresh-app"))
	freshTree := filepath.Join(temp, "fresh-tree")
	git(t, fresh, "worktree", "add", "-q", freshTree)
	archive := repo(filepath.Join(temp, "unpacked"))
	second := repo(filepath.Join(temp, "second"))
	git(t, second, "remote", "add", "origin", archive)
	cloned := repo(filepath.Join(temp, "cloned"))
	git(t, cloned, "remote", "add", "origin", "https://github.com/acme/shop-app.git")
	pinned := repo(filepath.Join(temp, "pinned"))
	if err := os.WriteFile(filepath.Join(pinned, match.ProjectFile), []byte(`{"project": "Pinned Name"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(temp, "scratch", "api")
	for _, d := range []string{plain, filepath.Join(archive, "api")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tests := map[string]struct {
		cwd, session string
		want         match.Identity
	}{
		"scratch folder":                 {cwd: plain, session: app, want: match.Identity{Project: "acme-app"}},
		"scratch folder from a worktree": {cwd: plain, session: appTree, want: match.Identity{Project: "acme-app", Worktree: "feature"}},
		"scratch folder without session": {cwd: plain, want: match.Identity{Project: "api"}},
		"temporary repo":                 {cwd: archive, session: app, want: match.Identity{Project: "acme-app", Worktree: "unpacked"}},
		"temporary repo subdir":          {cwd: filepath.Join(archive, "api"), session: appTree, want: match.Identity{Project: "acme-app", Worktree: "unpacked"}},
		"clone of a temporary repo":      {cwd: second, session: app, want: match.Identity{Project: "acme-app", Worktree: "second"}},
		"session in the same repo":       {cwd: filepath.Join(archive, "api"), session: archive, want: match.Identity{Project: "unpacked"}},
		"session outside any project":    {cwd: archive, session: home, want: match.Identity{Project: "unpacked"}},
		"temporary clone":                {cwd: cloned, session: app, want: match.Identity{Project: "shop-app", Worktree: "cloned"}},
		"temporary repo with a name":     {cwd: pinned, session: app, want: match.Identity{Project: "Pinned Name"}},
		"new repo elsewhere":             {cwd: fresh, session: app, want: match.Identity{Project: "fresh-app"}},
		"its worktree in temp":           {cwd: freshTree, session: app, want: match.Identity{Project: "fresh-app", Worktree: "fresh-tree"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := match.Load(filepath.Join(home, "none.json"), tc.cwd)
			if err != nil {
				t.Fatal(err)
			}
			if got := match.IdentifyRun(tc.cwd, cfg, func() string { return tc.session }, temp); got != tc.want {
				t.Errorf("IdentifyRun(%s) = %+v, want %+v", tc.cwd, got, tc.want)
			}
		})
	}
}
