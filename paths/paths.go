// Package paths turns the folder settings of one machine into one list of names.
package paths

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/pubhond/rlock/match"
)

// The two names with a fixed role.
const (
	Datasets  = "datasets"
	Downloads = "downloads"
)

// Who of the jobs may write a folder.
const (
	WriteNone    = "none"
	WriteShared  = "shared"
	WriteProject = "project"
	WriteJob     = "job"
)

// What a folder was found to be. Any other state is the text of an error.
const (
	OK         = "ok"
	Missing    = "missing"
	NotMounted = "not mounted"
)

// The old settings. Each still names a folder.
const (
	DatasetsDir     = "datasets_dir"
	DownloadsDir    = "downloads_dir"
	DatasetsSetting = "RLOCK_DATASETS"
	CacheSetting    = "RLOCK_CACHE_"
	setting         = "paths.data."
)

var (
	validName     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	validCache    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
	validProject  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	validVariable = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	writes        = []string{WriteNone, WriteShared, WriteProject, WriteJob}
	fixed         = map[string]string{Datasets: WriteNone, Downloads: WriteProject}
)

// Entry is one named folder of this machine.
type Entry struct {
	Name       string   `json:"name"`
	Folder     string   `json:"folder"`
	Write      string   `json:"write"`
	Projects   []string `json:"projects,omitempty"` // empty means all
	Extensions []string `json:"extensions,omitempty"`
	Env        string   `json:"env,omitempty"`
	Source     string   `json:"source"` // the setting that names the folder
	State      string   `json:"state"`

	problem error
	// cache is set for RLOCK_CACHE_<name>. Such a folder never has a fixed role,
	// whatever its name: a cache called downloads is not where downloads go.
	cache bool
}

// Err says why the folder cannot be used, in the words of the setting.
func (e Entry) Err() error {
	switch {
	case e.problem != nil:
		return e.problem
	case e.State != OK:
		return errors.New(e.State)
	}
	return nil
}

// Machine is what one machine says about its folders, in config.json and worker.json.
type Machine struct {
	Home         string
	Paths        match.Paths
	DatasetsDir  string
	DownloadsDir string
	// Worker is worker.json: the settings of each project, and of all under "*".
	Worker map[string]map[string]string

	// device is replaced in tests, which cannot mount a drive.
	device func(string) (uint64, error)
}

// Entries lists every name once, sorted. A cache that differs per project has one entry per folder.
func (m Machine) Entries() []Entry {
	old := m.old()
	var all []Entry
	for _, name := range slices.Sorted(maps.Keys(m.Paths.Data)) {
		e := m.named(name, m.Paths.Data[name])
		same := func(o Entry) bool { return o.Name == name && !o.role() }
		if e.problem == nil {
			e = joined(e, slices.Collect(filtered(old, same)))
		}
		old = slices.DeleteFunc(old, same)
		all = append(all, m.found(e, m.Paths.Data[name].Mount))
	}
	for _, e := range old {
		all = append(all, m.found(e, ""))
	}
	slices.SortStableFunc(all, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return all
}

// role tells whether a cache has the name of a fixed role, which it does not get.
func (e Entry) role() bool {
	_, isFixed := fixed[e.Name]
	return e.cache && isFixed
}

// Find gives the entry of a name with a fixed role.
func Find(all []Entry, name string) (Entry, bool) {
	i := slices.IndexFunc(all, func(e Entry) bool { return e.Name == name && !e.role() })
	if i < 0 {
		return Entry{}, false
	}
	return all[i], true
}

func filtered(all []Entry, keep func(Entry) bool) func(func(Entry) bool) {
	return func(yield func(Entry) bool) {
		for _, e := range all {
			if keep(e) && !yield(e) {
				return
			}
		}
	}
}

// named reads one entry of paths.data.
func (m Machine) named(name string, d match.DataPath) Entry {
	e := Entry{Name: name, Write: d.Write, Projects: d.Projects, Extensions: d.Extensions, Env: d.Env, Source: setting + name}
	if e.Write == "" {
		e.Write = fixed[name]
	}
	if e.Write == "" {
		e.Write = WriteNone
	}
	e.Folder, e.problem = m.folder(setting+name+".dir", d.Dir)
	if err := checked(name, d, e.Write); err != nil {
		e.problem = err
	}
	if e.problem == nil && d.Mount != "" {
		e.problem = m.within(name, e.Folder, d.Mount)
	}
	return e
}

func checked(name string, d match.DataPath, write string) error {
	key := setting + name
	bad := func(list []string, valid *regexp.Regexp) int {
		return slices.IndexFunc(list, func(s string) bool { return !valid.MatchString(s) })
	}
	switch role, isFixed := fixed[name]; {
	case !validName.MatchString(name):
		return fmt.Errorf("%q is not a name: use small letters, digits, _ and -, at most 32, such as weights", name)
	case d.Dir == "":
		return fmt.Errorf("%s needs a dir", key)
	case !slices.Contains(writes, write):
		return fmt.Errorf("%s.write is %q, and has to be one of %s", key, write, strings.Join(writes, ", "))
	case isFixed && write != role:
		return fmt.Errorf("%s.write has to be %q, because rlock uses this name itself", key, role)
	case bad(d.Projects, validProject) >= 0:
		return fmt.Errorf("%s.projects: %q is not a project name", key, d.Projects[bad(d.Projects, validProject)])
	case bad(d.Extensions, validName) >= 0:
		return fmt.Errorf("%s.extensions: %q is not the name of an extension", key, d.Extensions[bad(d.Extensions, validName)])
	case d.Env != "" && (!validVariable.MatchString(d.Env) || strings.HasPrefix(d.Env, "RLOCK_")):
		return fmt.Errorf("%s.env: %q cannot be the name of a variable for jobs", key, d.Env)
	}
	return nil
}

// within says whether the folder is in what has to be mounted for it.
func (m Machine) within(name, dir, mount string) error {
	at, err := m.folder(setting+name+".mount", mount)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(at, dir); err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("%s.mount is %s, and the folder %s is not in it", setting+name, at, dir)
	}
	return nil
}

// old lists what the settings from before paths name.
func (m Machine) old() []Entry {
	var all []Entry
	add := func(name, write, source, value string, projects ...string) {
		if value == "" {
			return
		}
		e := Entry{Name: name, Write: write, Projects: projects, Source: source}
		e.Folder, e.problem = m.folder(source, value)
		all = append(all, e)
	}
	// worker.json wins over config.json, as it always did.
	if dir := m.Worker["*"][DatasetsSetting]; dir != "" {
		add(Datasets, WriteNone, DatasetsSetting, dir)
	} else {
		add(Datasets, WriteNone, DatasetsDir, m.DatasetsDir)
	}
	add(Downloads, WriteProject, DownloadsDir, m.DownloadsDir)
	return append(all, m.caches()...)
}

// caches reads RLOCK_CACHE_<name>. One under a project is for that project only.
func (m Machine) caches() []Entry {
	var all []Entry
	var everyone []bool
	for _, project := range slices.Sorted(maps.Keys(m.Worker)) {
		for _, key := range slices.Sorted(maps.Keys(m.Worker[project])) {
			name, isCache := strings.CutPrefix(key, CacheSetting)
			value := m.Worker[project][key]
			if !isCache || value == "" || !validCache.MatchString(name) {
				continue
			}
			e := Entry{Name: name, Write: WriteShared, Source: key, cache: true}
			e.Folder, e.problem = m.folder(key, value)
			at := slices.IndexFunc(all, func(o Entry) bool { return o.Name == name && o.Folder == e.Folder })
			if at < 0 {
				at = len(all)
				all, everyone = append(all, e), append(everyone, false)
			}
			all[at].Projects = append(all[at].Projects, project)
			everyone[at] = everyone[at] || project == "*"
		}
	}
	for i := range all {
		if everyone[i] {
			all[i].Projects = nil
		}
	}
	return all
}

// joined is an entry of paths.data that old settings name too. They have to agree.
func joined(e Entry, old []Entry) Entry {
	source := e.Source
	for _, o := range old {
		switch {
		case o.problem != nil:
			e.problem = o.problem
		case o.Folder != e.Folder:
			e.problem = fmt.Errorf("%s says %s and %s says %s: one name is one folder, so remove one of the two or make them the same", source, e.Folder, o.Source, o.Folder)
		case o.Write != e.Write:
			e.problem = fmt.Errorf("%s.write has to be %q, because %s names the folder too", source, o.Write, o.Source)
		}
		if e.problem != nil {
			return e
		}
		e.Source += ", " + o.Source
	}
	return e
}

// folder reads a folder setting: a full path, or one that starts with ~/.
func (m Machine) folder(source, value string) (string, error) {
	dir := value
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		dir = filepath.Join(m.Home, rest)
	}
	if !filepath.IsAbs(dir) {
		return value, fmt.Errorf("%s needs a full path or one that starts with ~/, not %q", source, value)
	}
	return filepath.Clean(dir), nil
}

// found looks at the disk. It never makes a folder: one inside a drive that is
// not mounted would then be made on the disk below it.
func (m Machine) found(e Entry, mount string) Entry {
	e.State = OK
	switch info, err := os.Stat(e.Folder); {
	case e.problem != nil:
		e.State = e.problem.Error()
	case mount != "" && !m.mounted(mount):
		e.State = NotMounted
		e.problem = fmt.Errorf("nothing is mounted at %s, which %s needs", mount, e.Source)
	case err != nil || !info.IsDir():
		e.State = Missing
		e.problem = fmt.Errorf("the folder %s from %s is not there", e.Folder, firstSource(e.Source))
	}
	return e
}

func firstSource(source string) string {
	first, _, _ := strings.Cut(source, ", ")
	return first
}

// mounted compares the device of a folder with that of the one above it. They
// differ only when something is mounted there.
func (m Machine) mounted(mount string) bool {
	device := m.device
	if device == nil {
		device = deviceOf
	}
	dir, err := m.folder("", mount)
	if err != nil {
		return false
	}
	here, err := device(dir)
	above, errAbove := device(filepath.Dir(dir))
	return err == nil && errAbove == nil && here != above
}

func deviceOf(dir string) (uint64, error) {
	var stat syscall.Stat_t
	if err := syscall.Stat(dir, &stat); err != nil {
		return 0, err
	}
	return uint64(stat.Dev), nil
}
