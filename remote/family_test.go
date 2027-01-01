package remote_test

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/remote"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)
	if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
}

func repoWithOrigin(t *testing.T, origin string) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	if origin != "" {
		git(t, dir, "remote", "add", "origin", origin)
	}
	return dir
}

func TestSameProject(t *testing.T) {
	t.Parallel()
	main := repoWithOrigin(t, "git@example.com:org/repo.git")
	linked := filepath.Join(t.TempDir(), "linked")
	git(t, main, "worktree", "add", "-q", "-b", "linked", linked)
	local := repoWithOrigin(t, "")
	inside := filepath.Join(main, "inside")
	put(t, inside, map[string]string{"file": "x"})
	for name, tc := range map[string]struct {
		main, root string
		want       bool
	}{
		"itself":                 {main: main, root: main, want: true},
		"linked worktree":        {main: main, root: linked, want: true},
		"worktree of a worktree": {main: linked, root: main, want: true},
		"clone over https":       {main: main, root: repoWithOrigin(t, "https://user@Example.com/org/repo"), want: true},
		"clone over ssh":         {main: main, root: repoWithOrigin(t, "ssh://git@example.com:22/org/repo.git/"), want: true},
		"another repository":     {main: main, root: repoWithOrigin(t, "git@example.com:org/other.git")},
		"another host":           {main: main, root: repoWithOrigin(t, "git@example.org:org/repo.git")},
		"no origin":              {main: local, root: repoWithOrigin(t, "")},
		"origin on one side":     {main: main, root: local},
		"missing folder":         {main: filepath.Join(main, "gone"), root: linked},
		"folder in it":           {main: inside, root: linked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := remote.SameProject(tc.main, tc.root); got != tc.want {
				t.Errorf("SameProject = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSameProjectInAGitHook(t *testing.T) {
	main, other := repoWithOrigin(t, "git@example.com:org/repo.git"), repoWithOrigin(t, "git@example.com:org/other.git")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	if remote.SameProject(main, other) {
		t.Error("a Git hook makes every repository the same project")
	}
}
