package remote

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestJobsSeeTheDatasetLibrary(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	for _, dir := range []string{"work", "sets", ".config/rlock"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sets, err := filepath.EvalSymlinks(filepath.Join(home, "sets"))
	if err != nil {
		t.Fatal(err)
	}
	for config, want := range map[string]bool{
		`{}`:                                false,
		`{"*":{"RLOCK_DATASETS":"~/sets"}}`: true,
		`{"*":{"RLOCK_DATASETS":"~/gone"}}`: false,
	} {
		if err := os.WriteFile(filepath.Join(home, ".config/rlock/worker.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		settings, err := workerSettings(home, "p")
		if err != nil {
			t.Fatal(err)
		}
		c := ContainerRun{ID: "0123456789abcdef0123456789abcdef", Project: "p", Image: "localhost/x:1", Workspace: filepath.Join(home, "work"), Args: []string{"true"}}
		args, _, err := c.command(home, settings)
		if err != nil {
			t.Fatalf("%s: %v", config, err)
		}
		if got := slices.Contains(args, "--volume="+sets+":/datasets:ro"); got != want {
			t.Errorf("%s: mounted read-only = %v, want %v: %q", config, got, want, args)
		}
	}
}

func TestLibraryFromConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RLOCK_CONFIG", "")
	for _, dir := range []string{".config/rlock", "from-config", "from-worker"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(home, ".config", "rlock", name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, config := range []string{`{}`, `{"datasets_dir": "~/from-config"}`} {
		write("config.json", config)
		if _, err := OpenLibrary(home); !errors.Is(err, ErrNoLibrary) {
			t.Errorf("%s: %v", config, err)
		}
	}
	write("config.json", `{"datasets_dir": "~/from-config", "features": {"datasets": true}}`)
	if lib, err := OpenLibrary(home); err != nil || lib.Dir != filepath.Join(home, "from-config") {
		t.Errorf("config.json: %v %v", lib, err)
	}
	// worker.json wins, and a worker needs no switch.
	write("worker.json", `{"*": {"RLOCK_DATASETS": "~/from-worker"}}`)
	write("config.json", `{"datasets_dir": "~/from-config"}`)
	if lib, err := OpenLibrary(home); err != nil || lib.Dir != filepath.Join(home, "from-worker") {
		t.Errorf("worker.json: %v %v", lib, err)
	}
	write("config.json", `{"features": {"datasets": false}}`)
	if _, err := OpenLibrary(home); !errors.Is(err, ErrNoLibrary) {
		t.Errorf("switched off: %v", err)
	}
}
