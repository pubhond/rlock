package ext

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/match"
)

const small = `{"name":"hello","api":1,"run":"hello.sh","commands":[{"name":"hello","short":"say hello","usage":["hello [name]"]}],"tools":[{"name":"hello_say","description":"Greets."}],"settings":[{"name":"greeting","about":"the word before the name"}]}`

func TestParseRefuses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct{ manifest, want string }{
		"a newer contract":       {`{"name":"hello","api":2}`, "needs a newer rlock"},
		"a tool twice":           {`{"name":"hello","api":1,"tools":[{"name":"hello_say","description":"Greets."},{"name":"hello_say","description":"Greets again."}]}`, "there twice"},
		"a command twice":        {`{"name":"hello","api":1,"commands":[{"name":"hello","short":"a","usage":["hello"]},{"name":"hello","short":"b","usage":["hello"]}]}`, "there twice"},
		"a schema that is null":  {`{"name":"hello","api":1,"tools":[{"name":"hello_say","description":"Greets.","input":null}]}`, "not a JSON schema"},
		"an escape in a text":    {`{"name":"hello","api":1,"about":"fine\u001b[31m"}`, "cannot be printed"},
		"a second line":          {`{"name":"hello","api":1,"commands":[{"name":"hello","short":"a\nb","usage":["hello"]}]}`, "cannot be printed"},
		"an unknown field":       {`{"name":"hello","api":1,"hooks":[]}`, "unknown field"},
		"no api":                 {`{"name":"hello"}`, `"api" is missing`},
		"a name with capitals":   {`{"name":"Hello","api":1}`, "small letters"},
		"a name that is a path":  {`{"name":"../x","api":1}`, "small letters"},
		"a program outside":      {`{"name":"hello","api":1,"run":"../hello.sh"}`, "inside the folder"},
		"a full path":            {`{"name":"hello","api":1,"run":"/bin/sh"}`, "inside the folder"},
		"a command with a flag":  {`{"name":"hello","api":1,"commands":[{"name":"-x","short":"s","usage":["u"]}]}`, "words of small letters"},
		"a command without use":  {`{"name":"hello","api":1,"commands":[{"name":"hello","short":"s"}]}`, "short and usage"},
		"a tool with a dash":     {`{"name":"hello","api":1,"tools":[{"name":"say-it","description":"d"}]}`, "underscores"},
		"a setting named on":     {`{"name":"hello","api":1,"settings":[{"name":"on","about":"a"}]}`, "other than on"},
		"a script outside":       {`{"name":"hello","api":1,"dashboard":{"script":"../ui.js","views":[{"id":"a","label":"A"}]}}`, "inside the folder"},
		"a panel on no page":     {`{"name":"hello","api":1,"dashboard":{"script":"ui.js","panels":[{"id":"a","on":"nowhere","title":"A"}]}}`, "not one of"},
		"a dashboard of nothing": {`{"name":"hello","api":1,"dashboard":{"script":"ui.js"}}`, "a view or a panel"},
		"two views of one id":    {`{"name":"hello","api":1,"dashboard":{"script":"ui.js","views":[{"id":"a","label":"A"},{"id":"a","label":"B"}]}}`, "id of its own"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := Parse([]byte(tc.manifest)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Parse = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := Parse([]byte(small)); err != nil {
		t.Errorf("a good manifest: %v", err)
	}
}

// install puts an extension beside a config that names it, and returns the config.
func install(t *testing.T, name, manifest, config string) (globalConfig, folder string) {
	t.Helper()
	dir := t.TempDir()
	folder = filepath.Join(dir, "extensions", name)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{ManifestName: manifest, "hello.sh": "#!/bin/sh\n"} {
		if err := os.WriteFile(filepath.Join(folder, file), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	globalConfig = filepath.Join(dir, "config.json")
	if err := os.WriteFile(globalConfig, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return globalConfig, folder
}

func load(t *testing.T, globalConfig string, bundled ...Bundled) *Set {
	t.Helper()
	cfg, err := match.Load(globalConfig, "")
	if err != nil {
		t.Fatal(err)
	}
	return Load(cfg, globalConfig, bundled, Host{}, Taken{Commands: []string{"run", "status"}, Tools: []string{"submit_job"}})
}

func TestLoadThirdParty(t *testing.T) {
	t.Parallel()
	named := `{"extensions":{"hello":true}}`
	tests := map[string]struct {
		config, manifest string
		spoil            func(t *testing.T, folder string)
		on               bool
		problem          string
	}{
		"named":                 {config: named, on: true},
		"with a setting":        {config: `{"extensions":{"hello":{"on":true,"greeting":"Hi"}}}`, on: true},
		"there but not named":   {config: `{}`},
		"named but off":         {config: `{"extensions":{"hello":false}}`},
		"settings but off":      {config: `{"extensions":{"hello":{"on":false,"greeting":"Hi"}}}`},
		"a setting it has not":  {config: `{"extensions":{"hello":{"on":true,"colour":"red"}}}`, problem: `no setting "colour"`},
		"settings without on":   {config: `{"extensions":{"hello":{"greeting":"Hi"}}}`, problem: `"on"`},
		"another name inside":   {config: named, manifest: strings.Replace(small, `"hello"`, `"other"`, 1), problem: "the folder is"},
		"no program":            {config: named, manifest: strings.Replace(small, `"run":"hello.sh",`, "", 1), problem: `needs "run"`},
		"a command of the core": {config: named, manifest: strings.Replace(small, `"name":"hello","short"`, `"name":"status","short"`, 1), problem: `"status" is already one of rlock`},
		"a tool of the core":    {config: named, manifest: strings.Replace(small, "hello_say", "submit_job", 1), problem: `"submit_job" is already one of rlock`},
		"a folder others can write": {config: named, problem: "can be changed by others", spoil: func(t *testing.T, folder string) {
			if err := os.Chmod(folder, 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		"a program others can write": {config: named, problem: "can be changed by others", spoil: func(t *testing.T, folder string) {
			if err := os.Chmod(filepath.Join(folder, "hello.sh"), 0o775); err != nil {
				t.Fatal(err)
			}
		}},
		"a program that is a link": {config: named, problem: "not a link", spoil: func(t *testing.T, folder string) {
			os.Remove(filepath.Join(folder, "hello.sh"))
			if err := os.Symlink("/bin/sh", filepath.Join(folder, "hello.sh")); err != nil {
				t.Fatal(err)
			}
		}},
		"the folder of all extensions open to others": {config: named, problem: "can be changed by others", spoil: func(t *testing.T, folder string) {
			if err := os.Chmod(filepath.Dir(folder), 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		"a folder that is a link": {config: named, problem: "not a link", spoil: func(t *testing.T, folder string) {
			elsewhere := filepath.Join(t.TempDir(), "hello")
			if err := os.Rename(folder, elsewhere); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, folder); err != nil {
				t.Fatal(err)
			}
		}},
		"a program behind a link to a folder outside": {config: named, manifest: strings.Replace(small, `"run":"hello.sh"`, `"run":"bin/hello.sh"`, 1), problem: "not a link", spoil: func(t *testing.T, folder string) {
			outside := t.TempDir()
			if err := os.WriteFile(filepath.Join(outside, "hello.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(folder, "bin")); err != nil {
				t.Fatal(err)
			}
		}},
		"a program in a folder others can write": {config: named, manifest: strings.Replace(small, `"run":"hello.sh"`, `"run":"bin/hello.sh"`, 1), problem: "can be changed by others", spoil: func(t *testing.T, folder string) {
			bin := filepath.Join(folder, "bin")
			if err := os.Mkdir(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "hello.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(bin, 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		"a program in a folder of its own": {config: named, manifest: strings.Replace(small, `"run":"hello.sh"`, `"run":"bin/hello.sh"`, 1), on: true, spoil: func(t *testing.T, folder string) {
			bin := filepath.Join(folder, "bin")
			if err := os.Mkdir(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "hello.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		"no manifest": {config: named, problem: "no such file", spoil: func(t *testing.T, folder string) {
			os.Remove(filepath.Join(folder, ManifestName))
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			manifest := tc.manifest
			if manifest == "" {
				manifest = small
			}
			globalConfig, folder := install(t, "hello", manifest, tc.config)
			if tc.spoil != nil {
				tc.spoil(t, folder)
			}
			set := load(t, globalConfig)
			_, on := set.Find("hello")
			if on != tc.on {
				t.Errorf("on = %v, want %v: %+v", on, tc.on, set.Problems)
			}
			switch {
			case tc.problem == "" && len(set.Problems) > 0:
				t.Errorf("problems = %+v, want none", set.Problems)
			case tc.problem != "" && (len(set.Problems) != 1 || !strings.Contains(set.Problems[0].Text, tc.problem)):
				t.Errorf("problems = %+v, want %q", set.Problems, tc.problem)
			}
		})
	}
}

// One that is off is not read: a broken manifest in its folder is nobody's problem.
func TestOffIsNotRead(t *testing.T) {
	t.Parallel()
	globalConfig, _ := install(t, "hello", `{broken`, `{"extensions":{"hello":false}}`)
	if set := load(t, globalConfig); len(set.All) != 0 || len(set.Problems) != 0 {
		t.Errorf("set = %+v", set)
	}
}

func TestBundledComesFirst(t *testing.T) {
	t.Parallel()
	made := 0
	own := Bundled{Manifest: []byte(strings.Replace(small, `"run":"hello.sh",`, "", 1)), New: func(Host, map[string]json.RawMessage) Extension {
		made++
		return nil
	}}
	// A folder with the name of a bundled one is never used in its place.
	globalConfig, _ := install(t, "hello", small, `{"extensions":{"hello":true}}`)
	set := load(t, globalConfig, own)
	l, on := set.Find("hello")
	if !on || !l.Bundled() || len(set.All) != 1 {
		t.Fatalf("set = %+v, %+v", set.All, set.Problems)
	}
	if made != 0 {
		t.Error("it was made before anything asked for it")
	}
	l.Ext()
	l.Ext()
	if made != 1 {
		t.Errorf("made %d times, want once", made)
	}
	// Off, it is still known, so that its command can say how to switch it on.
	globalConfig, _ = install(t, "hello", small, `{}`)
	set = load(t, globalConfig, own)
	if _, on := set.Find("hello"); on {
		t.Error("on without being named")
	}
	if l, ok := set.Command("hello"); !ok || l.On {
		t.Errorf("Command = %+v, %v", l, ok)
	}
}
