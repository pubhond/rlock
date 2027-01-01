package remote

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/lock"
)

const (
	incomingDir = "incoming"
	maxNamed    = 5
	maxNameLen  = 120
)

func Receive(key, to string, pull func(dir string) error, pick func(name string) string) error {
	if err := CheckRsync(); err != nil {
		return err
	}
	dir, release, err := incoming(key)
	if err != nil {
		return err
	}
	defer release()
	if err := pull(dir); err != nil {
		return err
	}
	if err := place(dir, to, pick); err != nil {
		return err
	}
	return discard(dir)
}

func incoming(key string) (string, func(), error) {
	base := filepath.Join(lock.DefaultRoot(), incomingDir)
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", nil, err
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return "", nil, err
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > history.Retention {
			old := filepath.Join(base, e.Name())
			if release, ok := hold(old); ok {
				discard(old)
				release()
			}
		}
	}
	dir := filepath.Join(base, key)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", nil, err
	}
	if release, ok := hold(dir); ok {
		return dir, release, nil
	}
	if dir, err = os.MkdirTemp(base, key+"-"); err != nil {
		return "", nil, err
	}
	release, ok := hold(dir)
	if !ok {
		return "", nil, errors.New("could not lock " + dir)
	}
	return dir, func() {
		discard(dir)
		release()
	}, nil
}

func hold(dir string) (release func(), ok bool) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, false
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		held, err := f.Stat()
		if now, e := os.Lstat(dir); err == nil && e == nil && os.SameFile(held, now) {
			return func() { f.Close() }, true
		}
	}
	f.Close()
	return nil, false
}

func place(from, to string, pick func(string) string) error {
	var odd []string
	err := filepath.WalkDir(from, func(at string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(from, at)
		if err != nil {
			return err
		}
		name := pick(rel)
		if name == "" {
			return nil
		}
		if !wellFormed(name) {
			odd = append(odd, name)
			return nil
		}
		_, err = keep(at, to, name)
		return err
	})
	leftOut(odd, oddName)
	return err
}

func heldName(name string) string {
	parts := strings.Split(name, "/")
	for i, part := range parts {
		if heldBack[folded(part)] {
			parts[i] += heldSuffix
		}
	}
	return strings.Join(parts, "/")
}

func leftOut(names []string, why string) {
	if len(names) == 0 {
		return
	}
	var shown []string
	for _, name := range names[:min(len(names), maxNamed)] {
		text := []rune(printable(name))
		if len(text) > maxNameLen {
			text = append(text[:maxNameLen], '…')
		}
		shown = append(shown, string(text))
	}
	more := ""
	if len(names) > maxNamed {
		more = fmt.Sprintf(" and %d more", len(names)-maxNamed)
	}
	fmt.Fprintf(os.Stderr, "[rlock] not copied back, because %s: %s%s\n", why, strings.Join(shown, ", "), more)
}

func partial(err error) bool {
	exit, ok := errors.AsType[*exec.ExitError](err)
	return ok && slices.Contains([]int{23, 24}, exit.ExitCode())
}
