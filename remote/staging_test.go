package remote

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/pubhond/rlock/history"
)

func every(name string) string { return name }

func TestWellFormed(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"src/a.ts": true, "src/caf\u00e9.ts": true, "src/./a.ts": false, "src//a.ts": false, "src/../a.ts": false, "../a.ts": false, "/a.ts": false,
		"src/a\x00b": false, "src/a\nb": false, "src/a\rb": false, "src/.g\u200cit": false, "src/\ufeffa": false, "src/a\u202eb": false,
	} {
		if got := wellFormed(name); got != want {
			t.Errorf("wellFormed(%q) = %v", name, got)
		}
	}
}

func TestReplaceSeesAChangeDuringTheCopy(t *testing.T) {
	t.Parallel()
	dir, from, shipped := t.TempDir(), filepath.Join(t.TempDir(), "a.ts"), filepath.Join(t.TempDir(), "a.ts")
	here := filepath.Join(dir, "a.ts")
	write(t, map[string]string{here: "", from: "theirs", dir + "/mine": "mine"})
	if err := syscall.Mkfifo(shipped, 0600); err != nil {
		t.Skip(err)
	}
	saved := make(chan error, 1)
	go func() {
		pipe, err := os.OpenFile(shipped, os.O_WRONLY, 0)
		if err == nil {
			err = errors.Join(os.Rename(dir+"/mine", here), pipe.Close())
		}
		saved <- err
	}()
	changed, err := Plan{bundle: &bundle{}}.replace(from, shipped, target{root: dir, rel: "a.ts"}, jobDir)
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	if data, e := os.ReadFile(here); changed || err == nil || e != nil || string(data) != "mine" {
		t.Errorf("changed = %v, err = %v, a.ts = %q", changed, err, data)
	}
}

func TestTakeNoticesAFolderThatMoved(t *testing.T) {
	t.Parallel()
	dir, other, from := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "a")
	write(t, map[string]string{from: "x", dir + "/out/keep": ""})
	into, err := openFolder(dir, "out", false)
	if err != nil {
		t.Fatal(err)
	}
	defer into.Close()
	if err := errors.Join(os.Rename(dir+"/out", dir+"/was"), os.Symlink(other, dir+"/out")); err != nil {
		t.Fatal(err)
	}
	if name, err := into.take(from); err == nil {
		t.Errorf("took %q", name)
	}
	if left, err := os.ReadDir(other); err != nil || len(left) > 0 {
		t.Errorf("left %v, err = %v", left, err)
	}
}

func TestReceive(t *testing.T) {
	t.Setenv("RLOCK_DIR", t.TempDir())
	out := t.TempDir()
	bring := func(files ...string) func(string) error {
		return func(dir string) error {
			for _, name := range files {
				write(t, map[string]string{filepath.Join(dir, name): name})
			}
			return nil
		}
	}
	err := Receive("job", out, func(dir string) error {
		if err := errors.Join(bring("first")(dir), Receive("job", out, bring("second"), every)); err != nil {
			t.Error(err)
		}
		if _, err := os.Lstat(out + "/first"); err == nil {
			t.Error("another transfer took a file that was not complete")
		}
		return bring("deep/.git/config", "a\u200cb")(dir)
	}, every)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"first": true, "second": true, "deep/.git.held/config": true, "deep/.git": false, "a\u200cb": false} {
		if _, err := os.Lstat(filepath.Join(out, name)); (err == nil) != want {
			t.Errorf("%q: %v, want it there: %v", name, err, want)
		}
	}
	waiting := filepath.Join(os.Getenv("RLOCK_DIR"), incomingDir)
	if left, err := os.ReadDir(waiting); err != nil || len(left) > 0 {
		t.Errorf("left %v, err = %v", left, err)
	}
	write(t, map[string]string{waiting + "/old/part": "x", waiting + "/fresh/part": "x"})
	before := time.Now().Add(-history.Retention - time.Hour)
	if err := os.Chtimes(waiting+"/old", before, before); err != nil {
		t.Fatal(err)
	}
	if err := Receive("job", out, bring(), every); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(waiting); err != nil || len(left) != 1 || left[0].Name() != "fresh" {
		t.Errorf("left %v, err = %v, want only fresh", left, err)
	}
}
