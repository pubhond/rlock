package remote

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStagedCredentialsStayHere(t *testing.T) {
	root, pc, sent := filepath.Join(t.TempDir(), "app"), t.TempDir(), t.TempDir()
	repository(t, root, map[string]string{"main.py": "one", "ci/.pypirc": "committed"})
	git := func(dir string, args ...string) string {
		out, _ := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).Output()
		return strings.TrimSpace(string(out))
	}
	git(root, "add", "-f", "-A")
	git(root, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-qm", "one")
	write(t, map[string]string{root + "/main.py": "two", root + "/ci/.pypirc": "new token", root + "/[a]/.git-credentials": "token"})
	git(root, "add", "-f", "-A")
	before := git(root, "ls-files", "--stage")
	t.Setenv("PC", pc)
	stub(t, map[string]string{"ssh": `while [ "$1" != pc ]; do shift; done; shift; cd "$PC" && HOME="$PC" exec sh -c "$*"`})
	b := bundle{git: true, trees: []tree{{root: root, at: sourceDir}}}
	if err := b.shipGit(t.Context(), "pc", sent, "/job"); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(pc, gitCache)
	ref := git(store, "for-each-ref", "--format=%(refname)", "refs/rlock/*/staged")
	for name, want := range map[string]string{"main.py": "two", "ci/.pypirc": "committed", "[a]/.git-credentials": ""} {
		if got := git(store, "show", ref+":"+name); got != want {
			t.Errorf("staged %s = %q, want %q", name, got, want)
		}
	}
	if after := git(root, "ls-files", "--stage"); after != before || before == "" {
		t.Errorf("the index here changed from %q to %q", before, after)
	}
}
