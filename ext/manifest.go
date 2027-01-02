// Package ext is the contract between rlock and its extensions: the manifest,
// the four calls, and how the ones that are switched on are found.
package ext

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// API is the number of the contract that this rlock speaks.
const API = 1

// ManifestName is the file that describes an extension.
const ManifestName = "extension.json"

type Manifest struct {
	Name    string `json:"name"`
	API     int    `json:"api"`
	Version string `json:"version,omitempty"`
	About   string `json:"about,omitempty"`
	// Run is the program of a third-party extension, inside its folder.
	Run string `json:"run,omitempty"`
	// Needs are the names under "features" that have to be on as well.
	Needs      []string    `json:"needs,omitempty"`
	Commands   []Command   `json:"commands,omitempty"`
	Tools      []Tool      `json:"tools,omitempty"`
	Settings   []Setting   `json:"settings,omitempty"`
	Background *Background `json:"background,omitempty"`
	Dashboard  *Dashboard  `json:"dashboard,omitempty"`
}

// Command is a page of rlock help. The first word of its name is what the
// extension is started with.
type Command struct {
	Name     string    `json:"name"`
	Group    string    `json:"group,omitempty"`
	Short    string    `json:"short"`
	Usage    []string  `json:"usage"`
	Text     []string  `json:"text,omitempty"`
	Examples []Example `json:"examples,omitempty"`
	// PassesOn is for a command that asks another machine, and so also works
	// where the extension is off and a second computer is set up.
	PassesOn bool `json:"passes_on,omitempty"`
	// RemoteFlags are its flags that need a second computer, and HiddenFlags
	// those that the help leaves out.
	RemoteFlags []string `json:"remote_flags,omitempty"`
	HiddenFlags []string `json:"hidden_flags,omitempty"`
}

type Example struct {
	Command string `json:"command"`
	Does    string `json:"does"`
}

// Tool is a tool of rlock mcp.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Input       json.RawMessage `json:"input,omitempty"`
	ReadOnly    bool            `json:"read_only,omitempty"`
	Idempotent  bool            `json:"idempotent,omitempty"`
	// Not said means yes for these two: an agent's program then asks before it calls the tool.
	Destructive *bool `json:"destructive,omitempty"`
	OpenWorld   *bool `json:"open_world,omitempty"`
}

type Setting struct {
	Name    string `json:"name"`
	About   string `json:"about"`
	Example string `json:"example,omitempty"`
}

// Background is a program that runs for as long as the dashboard does.
type Background struct {
	Args []string `json:"args,omitempty"`
}

type Dashboard struct {
	Views  []View  `json:"views,omitempty"`
	Panels []Panel `json:"panels,omitempty"`
	Script string  `json:"script"`
	Style  string  `json:"style,omitempty"`
}

type View struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Panel is a box on one of the dashboard's own pages.
type Panel struct {
	ID    string `json:"id"`
	On    string `json:"on"`
	Title string `json:"title"`
}

var (
	validName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	validTool = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	validWord = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	// Pages are the dashboard's own pages that take panels.
	Pages = []string{"now", "jobs", "waiting", "commands", "machines"}
)

// ValidName tells whether an extension may have this name.
func ValidName(name string) bool { return validName.MatchString(name) }

// Parse reads a manifest and refuses what this rlock does not know, so that
// a mistake shows and a newer manifest says that it needs a newer rlock.
func Parse(data []byte) (Manifest, error) {
	var peek struct {
		API int `json:"api"`
	}
	if err := json.Unmarshal(data, &peek); err != nil {
		return Manifest{}, err
	}
	if peek.API > API {
		return Manifest{}, fmt.Errorf("it needs a newer rlock: it is written for extension API %d, and this rlock has %d", peek.API, API)
	}
	var m Manifest
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return Manifest{}, err
	}
	var all any
	if err := json.Unmarshal(data, &all); err != nil {
		return Manifest{}, err
	}
	if text, bad := unprintable(all); bad {
		return Manifest{}, fmt.Errorf("the text %q has a character that cannot be printed", text)
	}
	return m, m.check()
}

// unprintable finds a text with a control character. Such a text could write
// over what rlock prints in a terminal.
func unprintable(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, strings.ContainsFunc(v, unicode.IsControl)
	case []any:
		for _, e := range v {
			if text, bad := unprintable(e); bad {
				return text, true
			}
		}
	case map[string]any:
		for k, e := range v {
			if strings.ContainsFunc(k, unicode.IsControl) {
				return k, true
			}
			if text, bad := unprintable(e); bad {
				return text, true
			}
		}
	}
	return "", false
}

func (m Manifest) check() error {
	switch {
	case !ValidName(m.Name):
		return fmt.Errorf("name %q needs small letters, digits and dashes, at most 32, and a letter first", m.Name)
	case m.API < 1:
		return errors.New(`"api" is missing`)
	case m.Run != "" && !inside(m.Run):
		return fmt.Errorf("run %q has to be a file inside the folder of the extension", m.Run)
	}
	named := map[string]bool{}
	for _, c := range m.Commands {
		if named[c.Name] {
			return fmt.Errorf("command %q is there twice", c.Name)
		}
		named[c.Name] = true
		words := strings.Split(c.Name, " ")
		for _, w := range words {
			if !validWord.MatchString(w) {
				return fmt.Errorf("command %q needs words of small letters, digits and dashes", c.Name)
			}
		}
		if c.Short == "" || len(c.Usage) == 0 {
			return fmt.Errorf("command %q needs short and usage", c.Name)
		}
	}
	for _, t := range m.Tools {
		if !validTool.MatchString(t.Name) || t.Description == "" {
			return fmt.Errorf("tool %q needs a name of small letters, digits and underscores, and a description", t.Name)
		}
		if named["tool "+t.Name] {
			return fmt.Errorf("tool %q is there twice", t.Name)
		}
		named["tool "+t.Name] = true
		var schema map[string]any
		if len(t.Input) > 0 && (json.Unmarshal(t.Input, &schema) != nil || schema == nil) {
			return fmt.Errorf("input of tool %q is not a JSON schema", t.Name)
		}
	}
	for _, s := range m.Settings {
		if named["setting "+s.Name] {
			return fmt.Errorf("setting %q is there twice", s.Name)
		}
		named["setting "+s.Name] = true
		if !validTool.MatchString(s.Name) || s.Name == "on" || s.About == "" {
			return fmt.Errorf("setting %q needs a name of small letters, digits and underscores other than on, and about", s.Name)
		}
	}
	if d := m.Dashboard; d != nil {
		if !inside(d.Script) || d.Style != "" && !inside(d.Style) {
			return errors.New("script and style of the dashboard have to be files inside the folder of the extension")
		}
		seen := map[string]bool{}
		for _, v := range d.Views {
			if !validWord.MatchString(v.ID) || v.Label == "" || seen[v.ID] {
				return fmt.Errorf("view %q needs an id of its own, of small letters, digits and dashes, and a label", v.ID)
			}
			seen[v.ID] = true
		}
		for _, p := range d.Panels {
			if !validWord.MatchString(p.ID) || p.Title == "" || seen[p.ID] {
				return fmt.Errorf("panel %q needs an id of its own, of small letters, digits and dashes, and a title", p.ID)
			}
			seen[p.ID] = true
			if !slices.Contains(Pages, p.On) {
				return fmt.Errorf("panel %q is on %q, which is not one of %s", p.ID, p.On, strings.Join(Pages, ", "))
			}
		}
		if len(d.Views)+len(d.Panels) == 0 {
			return errors.New("a dashboard part needs a view or a panel")
		}
	}
	return nil
}

// inside tells whether a path of a manifest stays in the folder of the extension.
func inside(file string) bool {
	return file != "" && !path.IsAbs(file) && !strings.Contains(file, `\`) && path.Clean(file) == file && file != "." && file != ".." && !strings.HasPrefix(file, "../")
}

// Words are the first words of the commands, which rlock starts the extension with.
func (m Manifest) Words() []string {
	var words []string
	for _, c := range m.Commands {
		if w, _, _ := strings.Cut(c.Name, " "); !slices.Contains(words, w) {
			words = append(words, w)
		}
	}
	return words
}
