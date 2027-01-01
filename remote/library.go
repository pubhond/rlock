package remote

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// LibraryReport is the dataset library with the disk it is on. The dashboard shows it.
type LibraryReport struct {
	Off      bool        `json:"off,omitempty"` // datasets are not switched on
	Host     string      `json:"host,omitempty"`
	Folder   string      `json:"folder"`
	Datasets []Dataset   `json:"datasets"`
	Files    []string    `json:"files,omitempty"`
	Disk     *Disk       `json:"disk,omitempty"`
	Caches   []JobFolder `json:"caches,omitempty"`
	Error    string      `json:"error,omitempty"`
}

type Disk struct {
	Bytes int64 `json:"bytes"`
	Free  int64 `json:"free"`
}

// JobFolder is a folder outside the library that jobs can write to, from RLOCK_CACHE_<name>.
type JobFolder struct {
	Name     string   `json:"name"`
	Projects []string `json:"projects,omitempty"`
	Folder   string   `json:"folder"`
	Bytes    int64    `json:"bytes"`
	Files    int      `json:"files"`
}

// Report measures the folders, so a download that is not complete counts too.
func (l Library) Report(home string) (LibraryReport, error) {
	r := LibraryReport{Folder: l.Dir}
	var err error
	if r.Datasets, err = l.List(); err != nil {
		return r, err
	}
	for i, d := range r.Datasets {
		r.Datasets[i].DiskBytes, _ = folderSize(filepath.Join(l.Dir, d.Name))
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(l.Dir, &disk); err == nil {
		block := int64(disk.Bsize)
		r.Disk = &Disk{Bytes: int64(disk.Blocks) * block, Free: int64(disk.Bavail) * block}
	}
	r.Caches, err = jobFolders(home)
	return r, err
}

func jobFolders(home string) ([]JobFolder, error) {
	all, err := readSettings(home)
	if err != nil {
		return nil, err
	}
	var found []JobFolder
	for project, settings := range all {
		for key, dir := range settings {
			name, ok := strings.CutPrefix(key, cacheSetting)
			if !ok || dir == "" {
				continue
			}
			if rest, ok := strings.CutPrefix(dir, "~/"); ok {
				dir = filepath.Join(home, rest)
			}
			at := slices.IndexFunc(found, func(f JobFolder) bool { return f.Folder == dir })
			if at < 0 {
				at = len(found)
				found = append(found, JobFolder{Name: name, Folder: dir})
				found[at].Bytes, found[at].Files = folderSize(dir)
			}
			if project != "*" {
				found[at].Projects = append(found[at].Projects, project)
			}
		}
	}
	for _, f := range found {
		slices.Sort(f.Projects)
	}
	slices.SortFunc(found, func(a, b JobFolder) int { return strings.Compare(a.Folder, b.Folder) })
	return found, nil
}

// folderSize leaves out what it cannot read.
func folderSize(dir string) (size int64, files int) {
	filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return nil
		}
		if info, err := e.Info(); err == nil {
			size, files = size+info.Size(), files+1
		}
		return nil
	})
	return size, files
}

// ReadLibrary reports on the library of this machine, or else on that of the configured host.
func ReadLibrary(ctx context.Context, home, configPath string) (LibraryReport, error) {
	lib, err := OpenLibrary(home)
	if err == nil {
		return lib.Report(home)
	}
	if !errors.Is(err, ErrNoLibrary) {
		return LibraryReport{}, err
	}
	var r LibraryReport
	host, err := Ask(ctx, configPath, &r, "datasets", "-json")
	r.Host = host
	return r, err
}
