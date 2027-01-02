package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pubhond/rlock/ext/exttest"
)

func extensionsConfig(t *testing.T, config string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "config.json")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLOCK_CONFIG", path)
	return home
}

func TestExtensionSwitch(t *testing.T) {
	tests := map[string]struct {
		config string
		on     bool
	}{
		"nothing":              {`{}`, false},
		"extensions":           {`{"extensions":{"catalog":true}}`, true},
		"with settings":        {`{"extensions":{"catalog":{"on":true}}}`, true},
		"the older switch":     {`{"features":{"catalog":true}}`, true},
		"extensions wins":      {`{"extensions":{"catalog":false},"features":{"catalog":true}}`, false},
		"an unknown setting":   {`{"extensions":{"catalog":{"on":true,"colour":"red"}}}`, false},
		"neither true nor off": {`{"extensions":{"catalog":"yes"}}`, false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			extensionsConfig(t, tc.config)
			code, _, errOut := capture(t, func() int { return dispatch("catalog", []string{"list"}) })
			if on := code == 0; on != tc.on {
				t.Errorf("rlock catalog list = %d, on %v, want on %v: %s", code, on, tc.on, errOut)
			}
			_, help, _ := capture(t, func() int { return dispatch("help", nil) })
			if shown := strings.Contains(help, "rlock catalog"); shown != tc.on {
				t.Errorf("rlock help shows the catalog: %v, want %v", shown, tc.on)
			}
		})
	}
}

// A project folder is not trusted, so it cannot switch an extension on.
func TestProjectCannotSwitchAnExtensionOn(t *testing.T) {
	extensionsConfig(t, `{}`)
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, ".rlock.json"), []byte(`{"extensions":{"catalog":true},"features":{"catalog":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	code, _, errOut := capture(t, func() int { return dispatch("catalog", []string{"list"}) })
	if code != 1 || !strings.Contains(errOut, "off") {
		t.Errorf("rlock catalog list = %d, %q, want 1 and that it is off", code, errOut)
	}
}

func TestExtensionsList(t *testing.T) {
	extensionsConfig(t, `{"extensions":{"catalog":true,"missing":true,"unused":false}}`)
	code, out, _ := capture(t, func() int { return dispatch("extensions", nil) })
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"catalog", "bundled", "on", "missing", "broken", "there is no folder"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "unused") {
		t.Errorf("one that is off and not installed is listed:\n%s", out)
	}
}

// Every command of the core is one that no extension may take.
func TestCoreCommandsAreReserved(t *testing.T) {
	extensionsConfig(t, `{}`)
	for _, p := range pages(everySetup(), everySetup()) {
		word, _, _ := strings.Cut(p.name, " ")
		if word != "catalog" && !slices.Contains(coreCommands, word) {
			t.Errorf("%q is not in coreCommands", word)
		}
	}
}

// A third-party extension is a program in a folder. Its command runs with the
// terminal, and its help comes from the manifest without starting it.
func TestThirdPartyCommand(t *testing.T) {
	exttest.Install(t, "examples/extensions/hello", `{"extensions":{"hello":{"on":true,"greeting":"Good day"}}}`)
	code, out, errOut := capture(t, func() int { return dispatch("hello", []string{"rlock"}) })
	if code != 0 || strings.TrimSpace(out) != "Good day, rlock!" {
		t.Errorf("rlock hello rlock = %d %q %q", code, out, errOut)
	}
	// The exit code of the program is that of rlock.
	if code, _, errOut := capture(t, func() int { return dispatch("hello", []string{"<b>"}) }); code != 2 || !strings.Contains(errOut, "letters, digits") {
		t.Errorf("a bad name = %d %q", code, errOut)
	}
	code, out, _ = capture(t, func() int { return dispatch("hello", []string{"-h"}) })
	for _, want := range []string{"rlock hello: greet someone", "rlock hello [-json] [name]", "rlock hello rlock"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("rlock hello -h = %d, no %q in:\n%s", code, want, out)
		}
	}
	_, help, _ := capture(t, func() int { return dispatch("help", nil) })
	if !strings.Contains(help, "Examples\n  rlock hello [-json] [name]") {
		t.Errorf("rlock help does not list it under its group:\n%s", help)
	}
	_, list, _ := capture(t, func() int { return dispatch("extensions", nil) })
	if !strings.Contains(list, "hello") || !strings.Contains(list, "third-party") {
		t.Errorf("rlock extensions:\n%s", list)
	}
}

// One that is there but not named in the config is not a command, and not in the help.
func TestThirdPartyIsOffUntilNamed(t *testing.T) {
	for name, config := range map[string]string{"not named": `{}`, "named and off": `{"extensions":{"hello":false}}`} {
		t.Run(name, func(t *testing.T) {
			exttest.Install(t, "examples/extensions/hello", config)
			code, out, errOut := capture(t, func() int { return dispatch("hello", []string{"rlock"}) })
			if code != exitUsage || out != "" || !strings.Contains(errOut, "unknown command") {
				t.Errorf("rlock hello = %d %q %q", code, out, errOut)
			}
			if _, help, _ := capture(t, func() int { return dispatch("help", []string{"all"}) }); strings.Contains(help, "hello") {
				t.Error("rlock help all names it")
			}
		})
	}
}

// One that is broken says why, and everything else works.
func TestBrokenThirdPartyIsLeftOut(t *testing.T) {
	_, folder := exttest.Install(t, "examples/extensions/hello", `{"extensions":{"hello":true,"catalog":true}}`)
	if err := os.WriteFile(filepath.Join(folder, "extension.json"), []byte(`{"name":"hello","api":99}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := capture(t, func() int { return dispatch("hello", nil) })
	if code != exitUsage || !strings.Contains(errOut, "needs a newer rlock") {
		t.Errorf("rlock hello = %d %q", code, errOut)
	}
	if code, _, errOut := capture(t, func() int { return dispatch("catalog", []string{"list"}) }); code != 0 {
		t.Errorf("rlock catalog list = %d %q", code, errOut)
	}
	if code, _, _ := capture(t, func() int { return dispatch("status", nil) }); code != 0 {
		t.Errorf("rlock status = %d", code)
	}
}
