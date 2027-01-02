package remote

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, parts ...string) string {
	t.Helper()
	file := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

func gone(file string) bool {
	_, err := os.Lstat(file)
	return errors.Is(err, os.ErrNotExist)
}

func TestRemoveFromDeletesOnlyWhatTheEntryBrought(t *testing.T) {
	t.Parallel()
	l := Library{Dir: t.TempDir()}
	d := Dataset{Name: "set", About: "a", Licence: "mit", Sources: []string{"src"}}
	fill := func() string {
		dir, err := l.BeginFrom(d, "p src", []string{"a.bin", "sub/deep/b.bin"})
		if err != nil {
			t.Fatal(err)
		}
		put(t, dir, "a.bin")
		put(t, dir, "sub/deep/b.bin")
		if err := l.End("set", true); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dir := fill()
	if _, _, err := l.RemoveFrom("set", "p other"); err == nil || gone(filepath.Join(dir, "a.bin")) {
		t.Errorf("another entry removed the files: %v", err)
	}
	mine := put(t, dir, "sub/mine.txt")
	removed, left, err := l.RemoveFrom("set", "p src")
	if err != nil || removed != 2 || left != 1 || gone(mine) || !gone(filepath.Join(dir, "sub/deep")) {
		t.Errorf("removed %d, left %d, %v; mine gone: %v", removed, left, err, gone(mine))
	}
	if got, err := l.read("set"); err != nil || got.Files != 1 || got.State != DatasetReady {
		t.Errorf("dataset = %+v, %v", got, err)
	}
	// Synced again, then removed whole once the other file is gone.
	fill()
	os.Remove(mine)
	if removed, left, err := l.RemoveFrom("set", "p src"); err != nil || removed != 2 || left != 0 || !gone(dir) {
		t.Errorf("removed %d, left %d, %v; folder gone: %v", removed, left, err, gone(dir))
	}
	if _, _, err := l.RemoveFrom("set", "p src"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v, want ErrNotExist", err)
	}
}

func TestCatalogLeavesOtherFoldersAlone(t *testing.T) {
	t.Parallel()
	l := Library{Dir: t.TempDir()}
	hand := put(t, l.Dir, "imagenet", "test.tar")
	d := Dataset{Name: "imagenet", About: "a", Licence: "mit", Sources: []string{"datasets/someone/imagenet:main"}}
	if _, err := l.BeginFrom(d, "huggingface x", []string{"a"}); err == nil || !strings.Contains(err.Error(), "another name") {
		t.Errorf("err = %v, want the folder refused", err)
	}
	if _, _, err := l.RemoveFrom("imagenet", "huggingface x"); err == nil || gone(hand) {
		t.Errorf("err = %v, hand-made file gone: %v", err, gone(hand))
	}
	// The same thing downloaded before the catalog knew it is taken over, but
	// what was there is not deleted with the entry.
	d.Name = "known"
	dir, err := l.Begin(d)
	if err != nil {
		t.Fatal(err)
	}
	old := put(t, dir, "old.bin")
	if _, err := l.BeginFrom(d, "huggingface x", []string{"old.bin", "new.bin"}); err != nil {
		t.Fatal(err)
	}
	fresh := put(t, dir, "new.bin")
	if removed, left, err := l.RemoveFrom("known", "huggingface x"); err != nil || removed != 1 || left != 1 || gone(old) || !gone(fresh) {
		t.Errorf("removed %d, left %d, %v", removed, left, err)
	}
}

func TestRemoveFromStaysInTheFolder(t *testing.T) {
	t.Parallel()
	l, outside := Library{Dir: t.TempDir()}, t.TempDir()
	precious := put(t, outside, "f.bin")
	d := Dataset{Name: "set", About: "a", Licence: "mit"}
	dir, err := l.BeginFrom(d, "p src", []string{"link/f.bin", "../../f.bin"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.RemoveFrom("set", "p src"); err == nil {
		t.Error("want an error for a file outside the folder")
	}
	if gone(precious) {
		t.Error("a file outside the library was deleted")
	}
}
