package remote

import (
	"os"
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
	if err := b.shipGit(t.Context(), "pc", sent, filepath.Join(pc, workspace(strings.Repeat("1", 32)))); err != nil {
		t.Fatal(err)
	}
	stores, err := filepath.Glob(filepath.Join(pc, gitStores, "*"))
	if err != nil || len(stores) != 1 {
		t.Fatalf("stores %v, %v", stores, err)
	}
	store := stores[0]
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

func TestContainerSeesTheHistoryOfItsProjectOnly(t *testing.T) {
	pc, bin, here := t.TempDir(), t.TempDir(), t.TempDir()
	ssh := "#!/bin/sh\nwhile [ \"$1\" != fixture ]; do shift; done\nshift\ncd \"$FIXTURE_PC\" && exec sh -c \"$*\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", pc)
	t.Setenv("FIXTURE_PC", pc)
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	project := func(name string) string {
		t.Helper()
		dir := filepath.Join(here, name)
		git(here, "init", "--quiet", name)
		if err := os.WriteFile(filepath.Join(dir, "file"), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		git(dir, "add", "file")
		git(dir, "commit", "--quiet", "-m", name)
		return dir
	}
	send := func(id, root string, more ...tree) (string, ContainerRun) {
		t.Helper()
		job, staged := filepath.Join(pc, workspace(id)), t.TempDir()
		if err := os.MkdirAll(filepath.Join(staged, sourceDir), 0o700); err != nil {
			t.Fatal(err)
		}
		b := &bundle{git: true, trees: append([]tree{{root: root, at: sourceDir}}, more...)}
		if err := b.shipGit(t.Context(), "fixture", staged, job); err != nil {
			t.Fatal(err)
		}
		if err := os.CopyFS(job, os.DirFS(staged)); err != nil {
			t.Fatal(err)
		}
		c, err := Job{ID: id, Project: filepath.Base(root), Image: "localhost/x:1", Cwd: sourceDir}.Container(id, []string{"true"})
		if err != nil {
			t.Fatal(err)
		}
		return job, c
	}
	one, two := project("one"), project("two")
	git(one, "worktree", "add", "--quiet", "--detach", filepath.Join(here, "tree"))
	_, first := send(strings.Repeat("1", 32), one)
	job, second := send(strings.Repeat("2", 32), two)
	_, linked := send(strings.Repeat("3", 32), filepath.Join(here, "tree"))
	if first.History == "" || second.History == "" || first.History == second.History {
		t.Fatalf("history of one %q, of two %q", first.History, second.History)
	}
	if linked.History != first.History {
		t.Errorf("a worktree has the history %q, its project %q", linked.History, first.History)
	}
	if shared := filepath.Join(pc, ".cache/rlock/git/objects") + "/"; !strings.HasPrefix(first.History, shared) {
		t.Errorf("an older rlock on the PC does not mount %q", first.History)
	}
	_, both := send(strings.Repeat("4", 32), one, tree{root: two, at: outsideDir})
	if both.History == "" || both.History == first.History || both.History == second.History {
		t.Errorf("a job with two projects has the history %q", both.History)
	}
	has := func(c ContainerRun, commit string) bool {
		return exec.Command("git", "--git-dir="+filepath.Dir(c.History), "cat-file", "-e", commit).Run() == nil
	}
	if commit := git(two, "rev-parse", "HEAD"); !has(second, commit) || has(first, commit) {
		t.Error("a commit of two is not only in its own history")
	}
	alternates := filepath.Join(job, sourceDir, ".git", "objects", "info", "alternates")
	for name, listed := range map[string]string{
		"the store that all projects shared": filepath.Join(pc, ".cache/rlock/git/objects"),
		"all stores":                         filepath.Join(pc, ".cache/rlock/git/objects/repos"),
		"a path that climbs out":             filepath.Dir(second.History) + "/../../../..",
		"another folder":                     here,
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.MkdirAll(listed, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(alternates, []byte(listed+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			id := strings.Repeat("2", 32)
			c, err := Job{ID: id, Project: "two", Image: "localhost/x:1", Cwd: sourceDir}.Container(id, []string{"true"})
			if err != nil || c.History != "" {
				t.Errorf("history %q, %v", c.History, err)
			}
		})
	}
}
