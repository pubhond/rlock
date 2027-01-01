package remote

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	heldSuffix   = ".held"
	compareChunk = 256 << 10
)

var (
	heldBack    = setOfNames(strings.Join(AgentFolders, " ") + " .git .gemini .cursor .windsurf .zed .vscode .idea .husky .githooks .devcontainer claude.md claude.local.md agents.md agents.override.md gemini.md copilot-instructions.md opencode.json .mcp.json .cursorrules .windsurfrules .envrc .mise.toml mise.toml .pre-commit-config.yaml lefthook.yml .lefthook.yml .pnpmfile.cjs .yarnrc.yml .rlock.json")
	sameLetters = strings.NewReplacer("\u00df", "ss", "\u1e9e", "ss", "\u017f", "s", "\ufb00", "ff", "\ufb01", "fi", "\ufb02", "fl", "\ufb03", "ffi", "\ufb04", "ffl", "\ufb05", "st", "\ufb06", "st")
	sharedByAll = regexp.MustCompile(`^/(?:[^/]*|(?:home|Users)/[^/]+|var/(?:tmp|folders(?:/[^/]+){0,3}))$`)
	buildFiles  = setOfNames("makefile gnumakefile justfile rakefile gemfile dockerfile package.json go.mod cargo.toml pyproject.toml setup.cfg pom.xml build.gradle cmakelists.txt taskfile.yml taskfile.yaml compose.yml compose.yaml docker-compose.yml docker-compose.yaml")
	programExt  = setOfNames(".cts .mts .jsx .tsx .rb .pl .php .fish .command .ps1 .mk")
)

type target struct {
	root, rel string
	held      string
	outside   bool
}

func (t target) path() string { return filepath.Join(t.root, t.rel) }

type folder struct {
	*os.Root
	path string
}

func openFolder(root, dir string, create bool) (folder, error) {
	if create {
		if err := os.MkdirAll(root, 0755); err != nil {
			return folder{}, err
		}
	}
	top, err := os.OpenRoot(root)
	if err != nil {
		return folder{}, err
	}
	at := folder{top, root}
	if dir == "." {
		return at, nil
	}
	for part := range strings.SplitSeq(dir, "/") {
		if at, err = at.enter(part, create); err != nil {
			return folder{}, err
		}
	}
	return at, nil
}

func (f folder) enter(part string, create bool) (folder, error) {
	defer f.Close()
	if create {
		if err := f.Mkdir(part, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
			return folder{}, err
		}
	}
	info, err := f.Lstat(part)
	if err != nil {
		return folder{}, err
	}
	at := filepath.Join(f.path, part)
	if !info.IsDir() {
		return folder{}, errors.New(at + " is a link or a file, not a folder")
	}
	next, err := f.OpenRoot(part)
	if err != nil {
		return folder{}, err
	}
	if opened, err := next.Stat("."); err != nil || !os.SameFile(info, opened) {
		next.Close()
		return folder{}, errors.New(at + " changed meanwhile")
	}
	return folder{next, at}, nil
}

func (f folder) take(from string) (string, error) {
	info, err := os.Lstat(from)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a regular file: " + from)
	}
	name := ".rlock-" + rand.Text()
	if os.Link(from, filepath.Join(f.path, name)) != nil {
		if err := streamCopy(from, f, name); err != nil {
			return "", err
		}
	} else if linked, err := f.Lstat(name); err != nil || !os.SameFile(info, linked) {
		os.Remove(filepath.Join(f.path, name))
		return "", errors.New(f.path + " changed meanwhile")
	}
	if err := errors.Join(f.Chmod(name, info.Mode().Perm()|0600), f.Chtimes(name, info.ModTime(), info.ModTime())); err != nil {
		f.Remove(name)
		return "", err
	}
	return name, nil
}

func streamCopy(from string, into folder, name string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := into.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		into.Remove(name)
	}
	return err
}

func plainFile(root, name string) error {
	in, err := openFolder(root, path.Dir(name), false)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Lstat(path.Base(name))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	return nil
}

func (p Plan) putBack(names []string, wanted map[string]target, files, shipped, job string, apart func() (string, error)) error {
	var failed error
	for _, name := range names {
		to := wanted[name]
		from := filepath.Join(files, heldName(name))
		if err := plainFile(files, heldName(name)); err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s was not copied back: %s", printable(to.path()), printable(err.Error())))
			continue
		}
		changed, err := p.replace(from, filepath.Join(shipped, name), to, job)
		if err != nil {
			dir, e := apart()
			kept := ""
			if e == nil {
				kept, e = keep(from, dir, name)
			}
			if e != nil {
				failed = errors.Join(failed, fmt.Errorf("%s was not copied back: %s, and keeping it apart failed: %s", printable(to.path()), printable(err.Error()), printable(e.Error())))
				continue
			}
			fmt.Fprintf(os.Stderr, "[rlock] left %s alone: %s. The version from %s is in %s\n", printable(to.path()), printable(err.Error()), p.Host, printable(kept))
			continue
		}
		if changed {
			fmt.Fprintf(os.Stderr, "[rlock] copied back from %s: %s\n", p.Host, printable(to.path()))
		}
	}
	return failed
}

func (p Plan) replace(from, shipped string, to target, job string) (bool, error) {
	info, err := os.Lstat(from)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("not a regular file")
	}
	fresh, err := p.localized(from, info.Size(), job)
	if err != nil {
		return false, err
	}
	if fresh != from {
		defer os.Remove(fresh)
	}
	dir, name := path.Split(to.rel)
	dir = path.Clean(dir)
	before, same, err := compareHere(to.root, dir, name, fresh, shipped)
	switch {
	case same:
		return false, nil
	case to.held != "":
		return false, errors.New(to.held)
	case to.outside && (runs(from) || runs(to.path())):
		return false, errors.New("rlock does not write programs and build files outside a project")
	case err != nil:
		return false, err
	case !sentAs(strings.TrimSuffix(shipped, "/"+to.rel), to.rel):
		return false, errors.New("its name has letters that a disk can read in more than one way, and nothing of that name was sent")
	}
	into, err := openFolder(to.root, dir, true)
	if err != nil {
		return false, err
	}
	defer into.Close()
	tmp, err := into.take(fresh)
	if err != nil {
		return false, err
	}
	defer into.Remove(tmp)
	mode := info.Mode().Perm() | 0600
	if to.outside {
		mode &^= 0111
	}
	now := time.Now()
	if err := errors.Join(into.Chmod(tmp, mode), into.Chtimes(tmp, now, now)); err != nil {
		return false, err
	}
	// Comparing and copying a large file takes long enough for someone to edit it.
	if after, err := into.Lstat(name); !untouched(before, after) || err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, errors.New("changed here while it was copied back")
	}
	return true, into.Rename(tmp, name)
}

func compareHere(root, dir, name, fresh, shipped string) (before os.FileInfo, same bool, err error) {
	in, err := openFolder(root, dir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer in.Close()
	before, err = in.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !before.Mode().IsRegular() {
		return before, false, errors.New("not a regular file here")
	}
	here := filepath.Join(in.path, name)
	if same, err := sameContent(here, fresh); err != nil || same {
		return before, same, err
	}
	if same, err := sameContent(here, shipped); err != nil || !same {
		return before, false, errors.New("changed here while the job ran")
	}
	return before, false, nil
}

// localized returns a file with the paths of this machine: from itself, or a rewritten copy of a small text file.
func (p Plan) localized(from string, size int64, job string) (string, error) {
	most := int64(math.MaxInt64 - 1)
	if p.bundle.cfg.MLSync {
		most = maxRewrite
	}
	if size > most {
		return from, nil
	}
	f, err := os.Open(from)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, most+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > most || bytes.IndexByte(data, 0) >= 0 || p.bundle.cfg.MLSync && !utf8.Valid(data) {
		return from, nil
	}
	text := p.bundle.restore(string(data), job)
	if text == string(data) {
		return from, nil
	}
	out, err := os.CreateTemp(filepath.Dir(from), ".rlock-")
	if err != nil {
		return "", err
	}
	_, err = out.WriteString(text)
	if err = errors.Join(err, out.Close()); err != nil {
		os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}

func untouched(before, after os.FileInfo) bool {
	if before == nil || after == nil {
		return before == nil && after == nil
	}
	return os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

func sameContent(a, b string) (bool, error) {
	var files [2]*os.File
	var sizes [2]int64
	for i, name := range []string{a, b} {
		f, err := os.Open(name)
		if err != nil {
			return false, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return false, err
		}
		files[i], sizes[i] = f, info.Size()
	}
	if sizes[0] != sizes[1] {
		return false, nil
	}
	left, right := make([]byte, compareChunk), make([]byte, compareChunk)
	for {
		n, errA := io.ReadFull(files[0], left)
		m, errB := io.ReadFull(files[1], right)
		if !bytes.Equal(left[:n], right[:m]) {
			return false, nil
		}
		for _, err := range []error{errA, errB} {
			if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
				return false, err
			}
		}
		if errA != nil || errB != nil {
			return errA != nil && errB != nil, nil
		}
	}
}

func sentAs(root, rel string) bool {
	for part := range strings.SplitSeq(rel, "/") {
		if !plainLetters(part) {
			entries, err := os.ReadDir(root)
			if err != nil || !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == part }) {
				return false
			}
		}
		root = filepath.Join(root, part)
	}
	return true
}

func plainLetters(name string) bool {
	return !strings.ContainsFunc(name, func(r rune) bool { return r > unicode.MaxASCII })
}

func throughLink(dir string) bool {
	for ; path.Dir(dir) != "/" && dir != "/"; dir = path.Dir(dir) {
		if info, err := os.Lstat(dir); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

func keep(from, dir, name string) (string, error) {
	name = heldName(name)
	into, err := openFolder(dir, path.Dir(name), true)
	if err != nil {
		return "", err
	}
	defer into.Close()
	tmp, err := into.take(from)
	if err != nil {
		return "", err
	}
	defer into.Remove(tmp)
	return filepath.Join(dir, name), into.Rename(tmp, path.Base(name))
}

func folded(name string) string {
	return strings.ToLower(sameLetters.Replace(name))
}

func instructs(name string) bool {
	for part := range strings.SplitSeq(folded(name), "/") {
		if heldBack[part] {
			return true
		}
	}
	return false
}

func runs(file string) bool {
	name := folded(filepath.Base(file))
	if ext := filepath.Ext(name); scriptExt[ext] || programExt[ext] || buildFiles[name] {
		return true
	}
	info, err := os.Lstat(file)
	return err == nil && info.Mode().IsRegular() && (bytes.HasPrefix(fileHead(file), []byte("#!")) || bytes.HasPrefix(fileHead(file), []byte("\x7fELF")) || nativeBinary(file))
}

func hiddenAtHome(p string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return true
	}
	rel, inHome := strings.CutPrefix(p, canonical(home)+"/")
	return inHome && hidden("/"+rel)
}

func printable(text string) string {
	if !strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return text
	}
	return strconv.Quote(text)
}
