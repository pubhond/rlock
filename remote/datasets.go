package remote

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pubhond/rlock/download"
)

const (
	datasetsSetting = "RLOCK_DATASETS"
	inDatasets      = "/datasets"
	datasetFile     = "dataset.json"

	DatasetReady      = "ready"
	DatasetLoading    = "downloading"
	DatasetIncomplete = "incomplete"
)

var validDataset = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)

// Dataset describes a folder of the library, in dataset.json.
type Dataset struct {
	Name    string    `json:"name"`
	About   string    `json:"about"`
	Licence string    `json:"licence"`
	State   string    `json:"state"`
	Files   int       `json:"files"`
	Bytes   int64     `json:"bytes"`
	Sources []string  `json:"sources"`
	AddedBy string    `json:"added_by"`
	Added   time.Time `json:"added"`
	Updated time.Time `json:"updated"`

	// DiskBytes is measured for a report. dataset.json does not have it.
	DiskBytes int64 `json:"disk_bytes,omitempty"`
}

// Library is the folder of datasets that every container job sees read-only in /datasets.
type Library struct {
	Dir string `json:"folder"`
}

// ErrNoLibrary means that this machine keeps no datasets, so another one may be asked.
var ErrNoLibrary = errors.New("this machine has no dataset library")

// OpenLibrary opens the folder that worker.json or else config.json names.
func OpenLibrary(home string) (Library, error) {
	settings, err := workerSettings(home, "")
	if err != nil {
		return Library{}, err
	}
	cfg, err := machineConfig(home)
	if err != nil {
		return Library{}, err
	}
	setting, value := datasetsSetting, settings[datasetsSetting]
	if value == "" {
		setting, value = "datasets_dir", cfg.DatasetsDir
	}
	switch {
	case value == "":
		return Library{}, fmt.Errorf("%w: set datasets_dir in config.json, or %s in worker.json", ErrNoLibrary, datasetsSetting)
	case !features(home, cfg).Datasets:
		return Library{}, fmt.Errorf("%w: features.datasets is not on in config.json", ErrNoLibrary)
	}
	dir, err := Folder(home, setting, value)
	if err != nil {
		return Library{}, err
	}
	return Library{Dir: dir}, nil
}

// Local turns a path that a job sees into the one on this machine.
func (l Library) Local(seen string) string {
	if rest, ok := strings.CutPrefix(seen, inDatasets+"/"); ok {
		return filepath.Join(l.Dir, rest)
	}
	return seen
}

// List reads the description of every dataset. A folder without one is listed too.
func (l Library) List() ([]Dataset, error) {
	entries, err := os.ReadDir(l.Dir)
	if err != nil {
		return nil, err
	}
	all := []Dataset{}
	for _, e := range entries {
		if !e.IsDir() || !validDataset.MatchString(e.Name()) {
			continue
		}
		d, err := l.read(e.Name())
		if err != nil {
			d = Dataset{Name: e.Name(), State: "not described"}
		}
		all = append(all, l.settled(d))
	}
	return all, nil
}

func (l Library) read(name string) (Dataset, error) {
	var d Dataset
	data, err := os.ReadFile(filepath.Join(l.Dir, name, datasetFile))
	if err == nil {
		err = json.Unmarshal(data, &d)
	}
	d.Name = name
	return d, err
}

// Begin makes the folder of a dataset, or continues one that is there.
func (l Library) Begin(d Dataset) (string, error) {
	if !validDataset.MatchString(d.Name) {
		return "", fmt.Errorf("%q is not a dataset name: use small letters, digits, dots and dashes, such as wikitext-103", d.Name)
	}
	old, err := l.read(d.Name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	d.About, d.Licence = cmp.Or(d.About, old.About), cmp.Or(d.Licence, old.Licence)
	if d.About == "" || d.Licence == "" {
		return "", fmt.Errorf("%s is new, so say what it is and under which licence: -about \"...\" -licence \"...\"", d.Name)
	}
	d.AddedBy, d.Files, d.Bytes = cmp.Or(old.AddedBy, d.AddedBy), old.Files, old.Bytes
	d.Added, d.Updated = old.Added, time.Now()
	if d.Added.IsZero() {
		d.Added = d.Updated
	}
	for _, s := range old.Sources {
		if !slices.Contains(d.Sources, s) {
			d.Sources = append(d.Sources, s)
		}
	}
	slices.Sort(d.Sources)
	d.State = DatasetLoading
	dir := filepath.Join(l.Dir, d.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, l.write(d)
}

// End counts what is there and says whether the last download was complete.
func (l Library) End(name string, complete bool) error {
	d, err := l.read(name)
	if err != nil {
		return err
	}
	d.State, d.Updated, d.Files, d.Bytes = DatasetIncomplete, time.Now(), 0, 0
	if complete {
		d.State = DatasetReady
	}
	err = l.walk(name, func(_ string, size int64) { d.Files, d.Bytes = d.Files+1, d.Bytes+size })
	return errors.Join(err, l.write(d))
}

// Files lists up to limit files of a dataset, by the path that a job sees.
func (l Library) Files(name string, limit int) ([]string, error) {
	if !validDataset.MatchString(name) {
		return nil, fmt.Errorf("%q is not a dataset name", name)
	}
	files := []string{}
	err := l.walk(name, func(file string, size int64) {
		if len(files) < limit {
			files = append(files, fmt.Sprintf("%s  %s", path.Join(inDatasets, name, filepath.ToSlash(file)), download.Bytes(size)))
		}
	})
	return files, err
}

func (l Library) walk(name string, found func(string, int64)) error {
	dir := filepath.Join(l.Dir, name)
	return filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		if base := e.Name(); strings.HasPrefix(base, ".rlock-") || base == datasetFile || strings.HasSuffix(base, ".part") || strings.HasSuffix(base, ".part.json") {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		found(rel, info.Size())
		return err
	})
}

func (l Library) write(d Dataset) error {
	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	file := filepath.Join(l.Dir, d.Name, datasetFile)
	if err := os.WriteFile(file+".new", append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// Known maps the address of every file in the library to its records.
func (l Library) Known() map[string][]download.Record {
	known := map[string][]download.Record{}
	all, _ := l.List()
	for _, d := range all {
		dir := filepath.Join(l.Dir, d.Name)
		last := map[string]download.Record{}
		for _, r := range download.Records(dir) {
			last[r.Name] = r
		}
		for _, name := range slices.Sorted(maps.Keys(last)) {
			r := last[name]
			if info, err := os.Stat(filepath.Join(dir, name)); err == nil && info.Size() == r.Size {
				r.Name = path.Join(inDatasets, d.Name, filepath.ToSlash(name))
				known[r.URL] = append(known[r.URL], r)
			}
		}
	}
	return known
}

func ValidDataset(name string) bool { return validDataset.MatchString(name) }
