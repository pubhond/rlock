package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Store keeps one JSON file per entry, named <name>.json, like the dataset
// library keeps one dataset.json per dataset.
type Store struct {
	Dir string
}

// List reads every entry in the store, in name order. A file that fails to
// decode is skipped and its error is returned, joined with any others, so one
// corrupt entry no longer hides the rest.
func (s Store) List() ([]Entry, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil, err
	}
	all := []Entry{}
	var errs []error
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || name == "" || e.IsDir() {
			continue
		}
		entry, err := s.Get(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		all = append(all, entry)
	}
	return all, errors.Join(errs...)
}

// Get reads one entry.
func (s Store) Get(name string) (Entry, error) {
	if err := checkName(name); err != nil {
		return Entry{}, err
	}
	data, err := os.ReadFile(s.file(name))
	if err != nil {
		return Entry{}, err
	}
	var entry Entry
	if err := json.Unmarshal(data, &entry); err != nil {
		return Entry{}, fmt.Errorf("%s: %w", name, err)
	}
	return entry, nil
}

// Put writes one entry, replacing any with the same name, with mode 0600 so a
// stored source or file URL is not readable by others.
func (s Store) Put(entry Entry) error {
	if err := checkName(entry.Name); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}
	file := s.file(entry.Name)
	if err := os.WriteFile(file+".new", append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// ErrTaken means that an entry from somewhere else has the name.
var ErrTaken = errors.New("the catalog already has another entry with this name")

// Add writes a new entry, or updates the one from the same origin. It never
// replaces an entry from somewhere else.
func (s Store) Add(entry Entry) error {
	old, err := s.Get(entry.Name)
	if errors.Is(err, os.ErrNotExist) {
		// Creating the file fails when another process added the name just now.
		if err = s.create(entry); !errors.Is(err, os.ErrExist) {
			return err
		}
		old, err = s.Get(entry.Name)
	}
	if err != nil {
		return err
	}
	if old.Origin() != entry.Origin() {
		return fmt.Errorf("%s: %w, from %s: give this one another name, or remove that one first", entry.Name, ErrTaken, old.Source)
	}
	return s.Put(entry)
}

func (s Store) create(entry Entry) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, "add-*.new") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(data, '\n'))
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Link(tmp.Name(), s.file(entry.Name))
}

// Delete removes one entry. Deleting a name that is not there is fine.
func (s Store) Delete(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if err := os.Remove(s.file(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s Store) file(name string) string { return filepath.Join(s.Dir, name+".json") }

// checkName refuses names that could leave the store or collide with its files.
func checkName(name string) error {
	switch {
	case name == "":
		return errors.New("an entry needs a name")
	case !filepath.IsLocal(name) || filepath.Clean(name) != name || name == "." || strings.ContainsAny(name, `/\`):
		return fmt.Errorf("%q is not a usable entry name: use plain letters, digits, dots, dashes and underscores", name)
	}
	return nil
}
