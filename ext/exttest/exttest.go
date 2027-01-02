// Package exttest puts an extension into a folder of its own for a test.
package exttest

import (
	"os"
	"path/filepath"
	"testing"
)

// Install copies the extension in from to the place beside a new global
// config, which gets the given text, and points rlock at both. It returns the
// path of the config and the folder of the extension.
func Install(t testing.TB, from, config string) (globalConfig, folder string) {
	t.Helper()
	dir := t.TempDir()
	folder = filepath.Join(dir, "extensions", filepath.Base(from))
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(from, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, f.Name()), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	globalConfig = filepath.Join(dir, "config.json")
	if err := os.WriteFile(globalConfig, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLOCK_CONFIG", globalConfig)
	t.Setenv("RLOCK_DIR", filepath.Join(dir, "state"))
	t.Setenv("HOME", dir)
	return globalConfig, folder
}
