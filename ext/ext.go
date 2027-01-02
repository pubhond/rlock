package ext

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
)

// Extension is what rlock asks of an extension. One that is compiled in has
// these as methods. One in a folder is a program that is started for each call.
type Extension interface {
	// Command runs one of its commands. args begin with the first word.
	Command(ctx context.Context, args []string) int
	// Tool answers a tool of rlock mcp with a value that becomes JSON.
	Tool(ctx context.Context, name string, arguments json.RawMessage) (any, error)
	// Serve answers a request of its part of the dashboard.
	Serve(ctx context.Context, r Request) Response
	// Background runs until ctx ends.
	Background(ctx context.Context) error
}

// Request is a request of the dashboard to /api/ext/<name>/<Path>.
type Request struct {
	Method      string     `json:"method"`
	Path        string     `json:"path"`
	Query       url.Values `json:"query,omitempty"`
	ContentType string     `json:"content_type,omitempty"`
	Body        []byte     `json:"-"`
}

// Response is the answer: JSON in Body, or what went wrong in Error.
type Response struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Host is what the core gives an extension that is compiled in.
type Host struct {
	// GlobalConfig is the path of the global config.json.
	GlobalConfig string
	// Parse reads the flags of a command and shows its help page when asked.
	Parse func(fs *flag.FlagSet, args []string, most int) (code int, ok bool)
	// Misused reports wrong use of a command and returns the exit code.
	Misused func(name, format string, args ...any) int
	// Library is what the dashboard knows of the dataset libraries, and Forget
	// makes it look again. Both are only there under the dashboard.
	Library func(context.Context) remote.LibraryReport
	Forget  func()
}

// Bundled is an extension that is compiled in. New runs at the first call.
// Files holds the script and style of its dashboard part.
type Bundled struct {
	Manifest []byte
	Files    fs.FS
	New      func(Host, map[string]json.RawMessage) Extension
}

// Loaded is an extension of this machine.
type Loaded struct {
	Manifest
	// Dir is the folder of a third-party extension. A bundled one has none.
	Dir      string
	On       bool
	Settings map[string]json.RawMessage

	files fs.FS
	once  sync.Once
	made  Extension
	make  func() Extension
}

// File reads a file that the manifest names, such as the script of the dashboard part.
func (l *Loaded) File(name string) ([]byte, error) {
	if !inside(name) {
		return nil, fs.ErrNotExist
	}
	return fs.ReadFile(l.files, name)
}

// Bundled tells whether it is compiled in.
func (l *Loaded) Bundled() bool { return l.Dir == "" }

// Ext is the extension itself, made at the first call.
func (l *Loaded) Ext() Extension {
	l.once.Do(func() { l.made = l.make() })
	return l.made
}

// Problem says why an extension that the config names does not work.
type Problem struct {
	Name string `json:"name"`
	Text string `json:"problem"`
}

// Set is every bundled extension, on or off, and the third-party ones that are on.
type Set struct {
	All      []*Loaded
	Problems []Problem
}

// Taken are the names of the core, which no extension may use.
type Taken struct {
	Commands []string
	Tools    []string
}

// Dir is where third-party extensions are, beside the global config.
func Dir(globalConfig string) string {
	return filepath.Join(filepath.Dir(globalConfig), "extensions")
}

// Load finds the extensions. Only the global config switches one on, and
// nothing of one that is off is read or run.
func Load(cfg match.Config, globalConfig string, bundled []Bundled, host Host, taken Taken) *Set {
	set := &Set{}
	fail := func(name string, err error) {
		set.Problems = append(set.Problems, Problem{name, err.Error()})
	}
	commands, tools := map[string]string{}, map[string]string{}
	for _, c := range taken.Commands {
		commands[c] = "rlock"
	}
	for _, t := range taken.Tools {
		tools[t] = "rlock"
	}
	claim := func(m Manifest) error {
		for _, w := range m.Words() {
			if by := commands[w]; by != "" {
				return fmt.Errorf("its command %q is already one of %s", w, by)
			}
		}
		for _, t := range m.Tools {
			if by := tools[t.Name]; by != "" {
				return fmt.Errorf("its tool %q is already one of %s", t.Name, by)
			}
		}
		for _, w := range m.Words() {
			commands[w] = "the extension " + m.Name
		}
		for _, t := range m.Tools {
			tools[t.Name] = "the extension " + m.Name
		}
		return nil
	}
	settle := func(l *Loaded) error {
		on, settings, err := cfg.Extension(l.Name)
		if err != nil {
			return err
		}
		for name := range settings {
			if !slices.ContainsFunc(l.Manifest.Settings, func(s Setting) bool { return s.Name == name }) {
				return fmt.Errorf("it has no setting %q", name)
			}
		}
		l.On, l.Settings = on, settings
		return nil
	}
	own := map[string]bool{}
	for _, b := range bundled {
		m, err := Parse(b.Manifest)
		if err == nil {
			err = claim(m)
		}
		if err != nil {
			fail(cmp.Or(m.Name, "bundled"), err)
			continue
		}
		own[m.Name] = true
		l := &Loaded{Manifest: m, files: b.Files}
		if err := settle(l); err != nil {
			fail(m.Name, err)
		}
		l.make = func() Extension { return b.New(host, l.Settings) }
		set.All = append(set.All, l)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Extensions)) {
		if own[name] {
			continue
		}
		on, _, err := cfg.Extension(name)
		if err != nil {
			fail(name, err)
			continue
		}
		if !on {
			continue
		}
		l, err := open(Dir(globalConfig), name)
		if err == nil {
			err = settle(l)
		}
		if err == nil {
			err = claim(l.Manifest)
		}
		if err != nil {
			fail(name, err)
			continue
		}
		l.make = func() Extension { return process{l} }
		set.All = append(set.All, l)
	}
	return set
}

// open reads a third-party extension, after checking that nobody else can change it.
func open(dir, name string) (*Loaded, error) {
	if !ValidName(name) {
		return nil, errors.New("a name needs small letters, digits and dashes, and a letter first")
	}
	folder := filepath.Join(dir, name)
	if _, err := os.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("there is no folder %s", folder)
	}
	if err := own(dir, name+"/"+ManifestName); err != nil {
		return nil, err
	}
	file := filepath.Join(folder, ManifestName)
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	m, err := Parse(data)
	switch {
	case err != nil:
		return nil, fmt.Errorf("%s: %w", file, err)
	case m.Name != name:
		return nil, fmt.Errorf("%s says name %q, and the folder is %q", file, m.Name, name)
	case m.Run == "":
		return nil, fmt.Errorf(`%s needs "run", the program of the extension`, file)
	}
	files := []string{m.Run}
	if d := m.Dashboard; d != nil {
		files = append(files, d.Script)
		if d.Style != "" {
			files = append(files, d.Style)
		}
	}
	for _, f := range files {
		if err := own(dir, name+"/"+f); err != nil {
			return nil, err
		}
	}
	return &Loaded{Manifest: m, Dir: folder, files: os.DirFS(folder)}, nil
}

// own checks a file of an extension and every folder on the way to it, from
// the folder of all extensions down: each is yours or root's, no one else can
// write it, and none is a link, so that the path stays where it was checked.
func own(dir, file string) error {
	path, parts := dir, strings.Split(file, "/")
	for i := -1; i < len(parts); i++ {
		last := i == len(parts)-1
		if i >= 0 {
			path = filepath.Join(path, parts[i])
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		switch {
		case last && !info.Mode().IsRegular():
			return fmt.Errorf("%s has to be a file, not a link or something else", path)
		case !last && !info.IsDir():
			return fmt.Errorf("%s has to be a folder, not a link or something else", path)
		case !ok || stat.Uid != 0 && int(stat.Uid) != os.Geteuid():
			return fmt.Errorf("%s belongs to another user", path)
		case info.Mode().Perm()&0o022 != 0:
			return fmt.Errorf("%s can be changed by others. Take that away with: chmod go-w %s", path, path)
		}
	}
	return nil
}

// Enabled are the extensions that are on.
func (s *Set) Enabled() []*Loaded {
	var on []*Loaded
	for _, l := range s.All {
		if l.On {
			on = append(on, l)
		}
	}
	return on
}

// Find is the extension with this name, when it is on.
func (s *Set) Find(name string) (*Loaded, bool) {
	for _, l := range s.Enabled() {
		if l.Name == name {
			return l, true
		}
	}
	return nil, false
}

// Command is the extension that has a command with this first word, on or off.
func (s *Set) Command(word string) (*Loaded, bool) {
	for _, l := range s.All {
		if slices.Contains(l.Words(), word) {
			return l, true
		}
	}
	return nil, false
}

// PassesOn tells whether args name a command that also works where the extension is off.
func (l *Loaded) PassesOn(args []string) bool {
	for n := len(args); n > 0; n-- {
		name := strings.Join(args[:n], " ")
		for _, c := range l.Commands {
			if c.Name == name {
				return c.PassesOn
			}
		}
	}
	return false
}

// SwitchOn is what to put in the config to turn it on.
func (l *Loaded) SwitchOn() string {
	return fmt.Sprintf(`"extensions": {%q: true}`, l.Name)
}
