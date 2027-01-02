package catalog

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestStorePutGetListDelete(t *testing.T) {
	t.Parallel()
	s := Store{Dir: t.TempDir()}
	made := Entry{
		Name: "resnet", Kind: KindModel, Description: "a model", Provider: "http",
		Source: "https://a.example/resnet.bin", Licence: "mit", Size: 7,
		Files: []File{{Path: "resnet.bin", URL: "https://a.example/resnet.bin", SHA256: "a", Size: 7}},
		Tags:  []string{"vision"}, AddedBy: "who", Added: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	if err := s.Put(made); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get("resnet")
	if err != nil || !reflect.DeepEqual(got, made) {
		t.Fatalf("Get = %+v, %v, want %+v", got, err, made)
	}
	all, err := s.List()
	if err != nil || len(all) != 1 || !reflect.DeepEqual(all[0], made) {
		t.Fatalf("List = %+v, %v, want the one entry", all, err)
	}
	if err := s.Delete("resnet"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("resnet"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Get after Delete = %v, want os.ErrNotExist", err)
	}
	if err := s.Delete("resnet"); err != nil {
		t.Errorf("deleting again = %v, want no error", err)
	}
	if all, err := s.List(); err != nil || len(all) != 0 {
		t.Errorf("List after Delete = %+v, %v, want empty", all, err)
	}
}

func TestStorePutCreatesTheFolder(t *testing.T) {
	t.Parallel()
	s := Store{Dir: filepath.Join(t.TempDir(), "nested", "catalog")}
	if err := s.Put(Entry{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("m"); err != nil {
		t.Errorf("Get = %v", err)
	}
}

func TestStoreRefusesBadNames(t *testing.T) {
	t.Parallel()
	s := Store{Dir: t.TempDir()}
	for name, entry := range map[string]Entry{
		"empty":     {},
		"dot":       {Name: "."},
		"parent":    {Name: "../x"},
		"absolute":  {Name: "/etc/x"},
		"separator": {Name: "a/b"},
		"backslash": {Name: `a\b`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := s.Put(entry); err == nil {
				t.Errorf("Put(%q) was accepted", entry.Name)
			}
			if _, err := s.Get(entry.Name); err == nil {
				t.Errorf("Get(%q) was accepted", entry.Name)
			}
			if err := s.Delete(entry.Name); err == nil {
				t.Errorf("Delete(%q) was accepted", entry.Name)
			}
		})
	}
}

func TestStoreSkipsNonJSONFiles(t *testing.T) {
	t.Parallel()
	s := Store{Dir: t.TempDir()}
	for file, content := range map[string]string{
		"a.json":   `{"name":"a","kind":"model"}`,
		"b.json":   `{"name":"b","kind":"dataset"}`,
		"note.txt": "not an entry",
		".hidden":  "nothing",
	} {
		if err := os.WriteFile(filepath.Join(s.Dir, file), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(s.Dir, "sub.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	all, err := s.List()
	if err != nil || len(all) != 2 || all[0].Name != "a" || all[1].Name != "b" {
		t.Fatalf("List = %+v, %v, want a and b in name order", all, err)
	}
}

func TestStoreReportsACorruptEntry(t *testing.T) {
	t.Parallel()
	s := Store{Dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(s.Dir, "bad.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("bad"); err == nil {
		t.Error("Get read a corrupt entry without an error")
	}
	all, err := s.List()
	if err == nil {
		t.Error("List did not report the corrupt entry")
	}
	if len(all) != 0 {
		t.Errorf("List = %+v, want no entries", all)
	}
}

func TestStoreListSkipsCorruptAndKeepsGood(t *testing.T) {
	t.Parallel()
	s := Store{Dir: t.TempDir()}
	for file, content := range map[string]string{
		"a.json":   `{"name":"a","kind":"model"}`,
		"bad.json": "{not json",
		"b.json":   `{"name":"b","kind":"dataset"}`,
	} {
		if err := os.WriteFile(filepath.Join(s.Dir, file), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.List()
	if err == nil {
		t.Fatal("List did not report the corrupt entry")
	}
	if len(all) != 2 || all[0].Name != "a" || all[1].Name != "b" {
		t.Errorf("List = %+v, want a and b in name order", all)
	}
}

func TestStoreEntryMode0600(t *testing.T) {
	t.Parallel()
	s := Store{Dir: t.TempDir()}
	if err := s.Put(Entry{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(s.Dir, "m.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
}
