package catalog

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeZip(t *testing.T, file string, files map[string]string) {
	t.Helper()
	out, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	z := zip.NewWriter(out)
	for name, body := range files {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestUnpack(t *testing.T) {
	dir := t.TempDir()
	writeZip(t, filepath.Join(dir, "a.zip"), map[string]string{"x/one.txt": "one", "two.txt": "two"})
	into, err := Unpack(context.Background(), dir, "a.zip", 100)
	if err != nil || into != "a" {
		t.Fatalf("into %q, err %v", into, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "a", "x", "one.txt")); string(got) != "one" {
		t.Errorf("one.txt = %q", got)
	}
	if _, err := Unpack(context.Background(), dir, "a.zip", 100); err == nil {
		t.Error("unpacked over a folder that was there")
	}
}

func TestUnpackRefuses(t *testing.T) {
	for name, make := range map[string]func(t *testing.T, file string){
		"a name that leaves the folder": func(t *testing.T, file string) { writeZip(t, file, map[string]string{"../out.txt": "x"}) },
		"an absolute name":              func(t *testing.T, file string) { writeZip(t, file, map[string]string{"/out.txt": "x"}) },
		"more than there is room for":   func(t *testing.T, file string) { writeZip(t, file, map[string]string{"big": "0123456789"}) },
	} {
		t.Run(name, func(t *testing.T) {
			top := t.TempDir()
			dir := filepath.Join(top, "set")
			os.Mkdir(dir, 0o755)
			make(t, filepath.Join(dir, "a.zip"))
			if _, err := Unpack(context.Background(), dir, "a.zip", 5); err == nil {
				t.Fatal("was unpacked")
			}
			for _, p := range []string{filepath.Join(top, "out.txt"), filepath.Join(dir, "a"), filepath.Join(dir, ".rlock-unpack-a")} {
				if _, err := os.Lstat(p); err == nil {
					t.Errorf("%s was left behind", p)
				}
			}
		})
	}
}

func TestUnpackTar(t *testing.T) {
	write := func(t *testing.T, dir string, h tar.Header, body string) {
		out, err := os.Create(filepath.Join(dir, "a.tar.gz"))
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		z := gzip.NewWriter(out)
		w := tar.NewWriter(z)
		h.Size, h.Mode = int64(len(body)), 0o644
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
		w.Close()
		z.Close()
	}
	dir := t.TempDir()
	write(t, dir, tar.Header{Name: "f", Typeflag: tar.TypeReg}, "hello")
	if _, err := Unpack(context.Background(), dir, "a.tar.gz", 4); !errors.Is(err, ErrTooBig) {
		t.Errorf("err = %v, want too big", err)
	}
	if _, err := Unpack(context.Background(), dir, "a.tar.gz", 5); err != nil {
		t.Fatal(err)
	}
	linked := t.TempDir()
	write(t, linked, tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}, "")
	if _, err := Unpack(context.Background(), linked, "a.tar.gz", 100); err == nil {
		t.Error("a link was unpacked")
	}
}
