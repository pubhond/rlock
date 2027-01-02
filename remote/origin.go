package remote

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pubhond/rlock/download"
)

// originFile says which catalog entry filled a dataset and with which files, so
// that removing the entry removes those and nothing else.
const originFile = ".rlock-catalog.json"

type filling struct {
	From  string   `json:"from"`
	Files []string `json:"files"`
}

func (l Library) origin(name string) (filling, error) {
	var o filling
	data, err := os.ReadFile(filepath.Join(l.Dir, name, originFile))
	if err == nil {
		err = json.Unmarshal(data, &o)
	}
	return o, err
}

// Free fails when the library has another dataset with this name. One that was
// downloaded from a source of d counts as the same.
func (l Library) Free(d Dataset, from string) error {
	_, err := l.free(d, from)
	return err
}

func (l Library) free(d Dataset, from string) (filling, error) {
	if !validDataset.MatchString(d.Name) {
		return filling{}, fmt.Errorf("%q is not a dataset name: use small letters, digits, dots and dashes", d.Name)
	}
	taken := func(by string) error {
		return fmt.Errorf("the library already has another %s, %s. It was left alone: add this one under another name", d.Name, by)
	}
	o, err := l.origin(d.Name)
	if err == nil && o.From != from {
		return o, taken("from " + o.From)
	}
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return o, err
	}
	o.From = from
	there, err := os.ReadDir(filepath.Join(l.Dir, d.Name))
	if errors.Is(err, os.ErrNotExist) || err == nil && len(there) == 0 {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	old, err := l.read(d.Name)
	if err != nil || !slices.ContainsFunc(old.Sources, func(s string) bool { return slices.Contains(d.Sources, s) }) {
		return o, taken("which the catalog did not make")
	}
	return o, nil
}

// BeginFrom is Begin for a dataset that a catalog entry fills with files. Files
// that are there already, and that the entry did not bring, stay the user's.
func (l Library) BeginFrom(d Dataset, from string, files []string) (string, error) {
	o, err := l.free(d, from)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(l.Dir, d.Name)
	for _, f := range files {
		if _, err := os.Lstat(filepath.Join(dir, f)); errors.Is(err, os.ErrNotExist) && !slices.Contains(o.Files, f) {
			o.Files = append(o.Files, f)
		}
	}
	if _, err := l.Begin(d); err != nil {
		return "", err
	}
	data, err := json.Marshal(o)
	if err != nil {
		return "", err
	}
	file := filepath.Join(dir, originFile)
	if err := os.WriteFile(file+".new", append(data, '\n'), 0o644); err != nil {
		return "", err
	}
	return dir, os.Rename(file+".new", file)
}

// RemoveFrom deletes the files that a catalog entry brought into a dataset, and
// the dataset once nothing else is in it. It says how many files it deleted and
// how many it left. Without the dataset, the error is os.ErrNotExist.
func (l Library) RemoveFrom(name, from string) (removed, left int, err error) {
	dir := filepath.Join(l.Dir, name)
	if !validDataset.MatchString(name) {
		return 0, 0, os.ErrNotExist
	}
	if _, err := os.Stat(dir); err != nil {
		return 0, 0, err
	}
	o, err := l.origin(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return 0, 0, fmt.Errorf("the catalog did not make the %s in the library, so nothing was deleted", name)
	case err != nil:
		return 0, 0, err
	case o.From != from:
		return 0, 0, fmt.Errorf("the %s in the library is from %s, so nothing was deleted", name, o.From)
	case download.Busy(dir):
		return 0, 0, fmt.Errorf("%s is being downloaded, so nothing was deleted", name)
	}
	// A root keeps every deletion inside the folder, also behind a symlink.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, 0, err
	}
	defer root.Close()
	// The folder of an archive exists only because the archive was unpacked.
	for _, a := range Unpacked(dir) {
		if slices.Contains(o.Files, a.Name) && a.Into != "" {
			_, files := folderSize(filepath.Join(dir, filepath.FromSlash(a.Into)))
			if err := root.RemoveAll(a.Into); err != nil {
				return removed, 0, err
			}
			removed += files
		}
	}
	for _, f := range o.Files {
		for _, p := range []string{f, f + ".part", f + ".part.json"} {
			err := root.Remove(p)
			if err == nil && p == f {
				removed++
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, 0, err
			}
		}
		for p := path.Dir(f); p != "."; p = path.Dir(p) {
			if info, err := root.Lstat(p); err != nil || !info.IsDir() || root.Remove(p) != nil {
				break
			}
		}
	}
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		own := filepath.Dir(p) == dir && (e.Name() == datasetFile || strings.HasPrefix(e.Name(), ".rlock-"))
		if err == nil && !e.IsDir() && !own {
			left++
		}
		return err
	})
	if err != nil {
		return removed, left, err
	}
	if left == 0 {
		return removed, 0, os.RemoveAll(dir)
	}
	d, err := l.read(name)
	if err != nil {
		return removed, left, err
	}
	return removed, left, errors.Join(root.Remove(originFile), l.End(name, d.State == DatasetReady))
}
