package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/lock"
)

// The leading dot keeps this folder from ever being taken for a lock.
const submissionsDir = ".jobs"

// submission is what this machine has to remember about a job to collect its
// files later: where they belong, and what they looked like when they were sent.
type submission struct {
	ID     string            `json:"id"`
	Home   string            `json:"home"`
	Plan   Plan              `json:"plan"`
	Config Config            `json:"config"`
	Trees  []sentTree        `json:"trees"`
	Extras []string          `json:"extras,omitempty"`
	Shared []string          `json:"shared,omitempty"`
	Sent   map[string]string `json:"sent"`
}

type sentTree struct {
	Root    string  `json:"root"`
	At      string  `json:"at"`
	Project Project `json:"project"`
}

func submissionFile(id string) string {
	return filepath.Join(lock.DefaultRoot(), submissionsDir, id+".json")
}

func (p Plan) remember(id, home, shipped string) error {
	sent, err := digests(shipped)
	if err != nil {
		return err
	}
	s := submission{ID: id, Home: home, Plan: p, Config: p.bundle.cfg, Shared: p.bundle.shared, Sent: sent}
	for _, t := range p.bundle.trees {
		s.Trees = append(s.Trees, sentTree{Root: t.root, At: t.at, Project: t.project})
	}
	for path := range p.bundle.extras {
		s.Extras = append(s.Extras, path)
	}
	file := submissionFile(id)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return err
	}
	forgetOld(filepath.Dir(file))
	return writeJSON(file, s)
}

func forget(id string) {
	os.Remove(submissionFile(id))
}

func forgetOld(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > history.Retention {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func recall(id string) (submission, error) {
	var s submission
	if err := readJSON(submissionFile(id), &s); err != nil {
		return s, err
	}
	if s.ID != id || !validHost.MatchString(s.Plan.Host) || !filepath.IsAbs(s.Home) || len(s.Trees) == 0 {
		return s, errors.New("the record of this job is damaged")
	}
	b := &bundle{cfg: s.Config, shared: s.Shared, extras: map[string]os.FileInfo{}}
	for _, t := range s.Trees {
		b.trees = append(b.trees, tree{root: t.Root, at: t.At, project: t.Project})
	}
	for _, path := range s.Extras {
		b.extras[path], _ = os.Stat(path)
	}
	s.Plan.bundle = b
	return s, nil
}

func digests(shipped string) (map[string]string, error) {
	sent := map[string]string{}
	for _, top := range []string{sourceDir, outsideDir} {
		err := filepath.WalkDir(filepath.Join(shipped, top), func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == ".git" {
				return fs.SkipDir
			}
			if !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(shipped, p)
			if err != nil {
				return err
			}
			sent[rel], err = digest(p, io.Discard)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return sent, nil
}

func digest(path string, copyTo io.Writer) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(sum, copyTo), f); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// asSent rebuilds what bringBack compares against. Only files that still are what
// was sent are put there, so every other file counts as changed here and is kept.
// It returns the files that were sent but have been deleted here since.
func (s submission) asSent(changed []string, dst string) (deleted []string, err error) {
	for name := range s.Sent {
		if dir := filepath.Dir(name); !plainLetters(dir) && filepath.IsLocal(dir) {
			if err := os.MkdirAll(filepath.Join(dst, dir), 0700); err != nil {
				return nil, err
			}
		}
	}
	for _, name := range changed {
		want, known := s.Sent[name]
		if !known || !filepath.IsLocal(name) {
			continue
		}
		here := s.Plan.local(name)
		info, err := os.Lstat(here)
		if errors.Is(err, os.ErrNotExist) {
			deleted = append(deleted, name)
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		out := filepath.Join(dst, name)
		if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		got, unreadable := digest(here, f)
		if err := f.Close(); err != nil {
			return nil, err
		}
		if unreadable != nil || got != want {

			if err := os.Remove(out); err != nil {
				return nil, err
			}
		}
	}
	return deleted, nil
}

// without makes bringBack pass over files of a tree, by excluding them from it.
func (p Plan) without(names []string) Plan {
	b := *p.bundle
	b.trees = slices.Clone(b.trees)
	for i, t := range b.trees {
		exclude := slices.Clone(t.project.Exclude)
		for _, name := range names {
			if owner, rel, ok := b.owner(name); ok && owner.at == t.at {
				exclude = append(exclude, rel)
			}
		}
		b.trees[i].project.Exclude = exclude
	}
	p.bundle = &b
	return p
}

func (s submission) checkRoot() error {
	if info, err := os.Stat(s.Plan.Root); err != nil || !info.IsDir() {
		return fmt.Errorf("the worktree %s is gone, so there is no place to put the files. They are still on %s in ~/%s", s.Plan.Root, s.Plan.Host, workspace(s.ID))
	}
	return nil
}

func safeWords(words []string) error {
	for _, word := range words {
		if word == "" || strings.Trim(word, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_,.-") != "" {
			return fmt.Errorf("invalid argument %q", word)
		}
	}
	return nil
}
