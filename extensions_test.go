package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
