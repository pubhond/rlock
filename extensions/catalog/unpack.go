package catalog

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var archiveSuffixes = []string{".tar.gz", ".tar.bz2", ".tgz", ".tar", ".zip"}

// ArchiveFolder is the folder that an archive unpacks into: its name without
// the ending. ok is false for a file that cannot be unpacked.
func ArchiveFolder(name string) (string, bool) {
	for _, s := range archiveSuffixes {
		if n := len(name) - len(s); n > 0 && strings.EqualFold(name[n:], s) && path.Base(name[:n]) != "." {
			return name[:n], true
		}
	}
	return "", false
}

// ErrTooBig means that the content of an archive does not fit.
var ErrTooBig = errors.New("the unpacked files do not fit")

// Unpack writes the content of the archive at dir/name into a new folder next
// to it, and returns that folder relative to dir. At most room bytes are
// written. Nothing outside the folder is touched, and links are refused. The
// folder appears only once everything is in it. The archive is left in place.
func Unpack(ctx context.Context, dir, name string, room int64) (string, error) {
	into, ok := ArchiveFolder(name)
	if !ok || !filepath.IsLocal(name) {
		return "", fmt.Errorf("%s is not an archive that can be unpacked (zip, tar, tar.gz, tgz, tar.bz2)", name)
	}
	final := filepath.Join(dir, filepath.FromSlash(into))
	if _, err := os.Lstat(final); err == nil {
		return "", fmt.Errorf("%s is already there, so %s was not unpacked over it", into, name)
	}
	// The dot keeps a half unpacked folder out of the file counts.
	work := filepath.Join(filepath.Dir(final), ".rlock-unpack-"+filepath.Base(final))
	if err := os.RemoveAll(work); err != nil {
		return "", err
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	root, err := os.OpenRoot(work)
	if err != nil {
		return "", err
	}
	defer root.Close()
	out := &unpacking{ctx: ctx, root: root, room: room}
	archive := filepath.Join(dir, filepath.FromSlash(name))
	if strings.EqualFold(filepath.Ext(name), ".zip") {
		err = out.zip(archive)
	} else {
		err = out.tar(archive)
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return into, os.Rename(work, final)
}

type unpacking struct {
	ctx  context.Context
	root *os.Root
	room int64
}

func (u *unpacking) zip(archive string) error {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer z.Close()
	var total uint64
	for _, f := range z.File {
		total += f.UncompressedSize64
		if total > uint64(max(u.room, 0)) {
			return ErrTooBig
		}
	}
	for _, f := range z.File {
		switch mode := f.Mode(); {
		case mode.IsDir():
			err = u.folder(f.Name)
		case mode.IsRegular():
			var in io.ReadCloser
			if in, err = f.Open(); err == nil {
				err = u.file(f.Name, in)
				in.Close()
			}
		default:
			err = fmt.Errorf("%s is a link or a device, which is not unpacked", f.Name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (u *unpacking) tar(archive string) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	var in io.Reader = file
	switch lower := strings.ToLower(archive); {
	case strings.HasSuffix(lower, "gz"):
		if in, err = gzip.NewReader(file); err != nil {
			return err
		}
	case strings.HasSuffix(lower, ".bz2"):
		in = bzip2.NewReader(file)
	}
	for r := tar.NewReader(in); ; {
		h, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = u.folder(h.Name)
		case tar.TypeReg:
			err = u.file(h.Name, r)
		case tar.TypeXGlobalHeader:
		default:
			err = fmt.Errorf("%s is a link or a device, which is not unpacked", h.Name)
		}
		if err != nil {
			return err
		}
	}
}

// inside turns a name from an archive into one below the folder, or refuses it.
func inside(name string) (string, error) {
	clean := path.Clean(name)
	if !fs.ValidPath(clean) || !filepath.IsLocal(clean) {
		return "", fmt.Errorf("%q would be written outside the folder", name)
	}
	return clean, nil
}

func (u *unpacking) folder(name string) error {
	clean, err := inside(name)
	if err != nil || clean == "." {
		return err
	}
	return u.root.MkdirAll(clean, 0o755)
}

func (u *unpacking) file(name string, in io.Reader) error {
	if err := u.ctx.Err(); err != nil {
		return err
	}
	clean, err := inside(name)
	if err != nil {
		return err
	}
	if err := u.root.MkdirAll(path.Dir(clean), 0o755); err != nil {
		return err
	}
	out, err := u.root.OpenFile(clean, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	// The sizes in an archive can lie, so count what is really written.
	n, err := io.Copy(out, io.LimitReader(contextReader{u.ctx, in}, max(u.room, 0)+1))
	if u.room -= n; u.room < 0 {
		return ErrTooBig
	}
	if err != nil {
		return err
	}
	return out.Close()
}

type contextReader struct {
	ctx context.Context
	in  io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.in.Read(p)
}
