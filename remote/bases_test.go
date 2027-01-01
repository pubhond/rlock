package remote

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEveryWorktreeHasItsOwnBase(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=T", "-c", "user.email=t@example.org", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q", "main")
	dir = filepath.Join(dir, "main")
	git("commit", "-q", "--allow-empty", "-m", "x")
	git("worktree", "add", "-q", "../two")
	name := func(root string, own bool) string {
		return Plan{Root: root, bundle: &bundle{cfg: Config{MLSync: own}}}.baseName(t.Context())
	}
	two := filepath.Join(filepath.Dir(dir), "two")
	if a, b := name(dir, false), name(two, false); a != b || !validBase.MatchString(a) {
		t.Errorf("without ml_sync the worktrees must share a base as before: %s %s", a, b)
	}
	if a, b := name(dir, true), name(two, true); a == b || !validBase.MatchString(a) || !validBase.MatchString(b) || name(dir, true) != a {
		t.Errorf("with ml_sync every worktree needs a base of its own: %s %s", a, b)
	}
}

func TestDropOldBases(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("needs flock")
	}
	home := t.TempDir()
	dir := filepath.Join(home, baseCache)
	at := func(name string) string { return filepath.Join(dir, name) }
	used, old, recent, shared := "w0000000000000001", "w0000000000000002", "w0000000000000003", "0000000000000004"
	for name, age := range map[string]time.Duration{used: 90 * 24 * time.Hour, old: 31 * 24 * time.Hour, recent: 24 * time.Hour, shared: 90 * 24 * time.Hour} {
		if err := os.MkdirAll(filepath.Join(at(name), "src"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at(name+".lock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		os.Chtimes(at(name+".lock"), when, when)
	}
	if err := dropOldBases(home, used); err != nil {
		t.Fatal(err)
	}
	for name, stays := range map[string]bool{used: true, old: false, recent: true, shared: true} {
		if isDir(at(name)) != stays {
			t.Errorf("%s is there: %v, want %v", name, !stays, stays)
		}
	}
}

func TestNotSent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for name, size := range map[string]int{".gitignore": 0, "ml/datasets/a/big.bin": 3 << 20, "node_modules/x.js": 5 << 20, "ml/small.bin": 100, "ml/sent.dat": 4 << 20, "ml/weights.bin": 2 << 20} {
		p := filepath.Join(dir, name)
		data := make([]byte, size)
		if name == ".gitignore" {
			data = []byte("datasets/\nnode_modules/\n*.bin\n")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := notSent(t.Context(), dir), "ml/datasets (3 MB), ml/weights.bin (2 MB)"; got != want {
		t.Errorf("notSent = %q, want %q", got, want)
	}
	if got := notSent(t.Context(), filepath.Join(dir, "ml", "datasets", "a")); strings.Contains(got, "node_modules") {
		t.Errorf("notSent = %q", got)
	}
}
