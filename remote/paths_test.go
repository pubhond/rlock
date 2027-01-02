package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFoldersWithAName(t *testing.T) {
	const on = `"features":{"datasets":true}`
	for name, tc := range map[string]struct {
		config, worker     string
		library, downloads string // a folder in the home folder, or part of the error
	}{
		"nothing":            {config: `{` + on + `}`, library: "no dataset library"},
		"old":                {config: `{` + on + `,"datasets_dir":"~/sets","downloads_dir":"~/saved"}`, library: "sets", downloads: "saved"},
		"new":                {config: `{` + on + `,"paths":{"data":{"datasets":{"dir":"~/sets"},"downloads":{"dir":"~/saved"}}}}`, library: "sets", downloads: "saved"},
		"new, not on":        {config: `{"paths":{"data":{"datasets":{"dir":"~/sets"}}}}`, library: "features.datasets is not on"},
		"new on a worker":    {config: `{"paths":{"data":{"datasets":{"dir":"~/sets"}}}}`, worker: `{"*":{}}`, library: "sets"},
		"both, the same":     {config: `{` + on + `,"datasets_dir":"~/sets","paths":{"data":{"datasets":{"dir":"~/sets"}}}}`, library: "sets"},
		"both, not the same": {config: `{` + on + `,"downloads_dir":"~/sets","paths":{"data":{"downloads":{"dir":"~/saved"}}}}`, library: "no dataset library", downloads: "paths.data.downloads says"},
		"worker.json wins":   {config: `{"datasets_dir":"~/saved"}`, worker: `{"*":{"RLOCK_DATASETS":"~/sets"}}`, library: "sets"},
		"worker.json differs": {
			config: `{"paths":{"data":{"datasets":{"dir":"~/saved"}}}}`, worker: `{"*":{"RLOCK_DATASETS":"~/sets"}}`,
			library: "paths.data.datasets says",
		},
		"missing": {
			config:  `{` + on + `,"paths":{"data":{"datasets":{"dir":"~/gone"},"downloads":{"dir":"~/gone"}}}}`,
			library: "/gone from paths.data.datasets is not there", downloads: "/gone from paths.data.downloads is not there",
		},
		"not mounted": {config: `{` + on + `,"paths":{"data":{"datasets":{"dir":"~/sets","mount":"~/sets"}}}}`, library: "nothing is mounted at ~/sets"},
		"old, wrong":  {config: `{` + on + `,"datasets_dir":"sets","downloads_dir":"saved"}`, library: `datasets_dir needs a full path or one that starts with ~/, not "sets"`, downloads: "downloads_dir needs a full path"},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("RLOCK_CONFIG", "")
			for _, dir := range []string{".config/rlock", "sets", "saved"} {
				if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for file, content := range map[string]string{"config.json": tc.config, "worker.json": tc.worker} {
				if content == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(home, ".config", "rlock", file), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			is := func(what, dir string, err error, want string) {
				t.Helper()
				switch {
				case err != nil && (want == "" || !strings.Contains(err.Error(), want)):
					t.Errorf("%s: %v, want %q", what, err, want)
				case err == nil && want == "" && dir != "", err == nil && want != "" && dir != filepath.Join(home, want):
					t.Errorf("%s = %q, want %q", what, dir, want)
				}
			}
			lib, err := OpenLibrary(home)
			is("library", lib.Dir, err, tc.library)
			dir, err := DownloadsFolder(home)
			is("downloads", dir, err, tc.downloads)
			if _, err := os.Stat(filepath.Join(home, "gone")); err == nil {
				t.Error("a missing folder was made")
			}
		})
	}
}

func TestPathsReport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RLOCK_CONFIG", "")
	if r, err := Paths(home); err != nil || r.Paths == nil || len(r.Paths) != 0 || r.Problems != nil {
		t.Errorf("without files: %+v %v", r, err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".config", "rlock"), 0o755); err != nil {
		t.Fatal(err)
	}
	for file, content := range map[string]string{
		"config.json": `{"downloads_dir":"~","paths":{"project_roots":["~/work"],"data":{"weights":{"dir":"~/gone"}}}}`,
		"worker.json": `{"*":{"RLOCK_CACHE_uv":"~/.config"}}`,
	} {
		if err := os.WriteFile(filepath.Join(home, ".config", "rlock", file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Paths(home)
	if err != nil || len(r.Paths) != 3 || len(r.Problems) != 1 {
		t.Fatalf("report = %+v %v, want downloads, uv, weights and one problem", r, err)
	}
	if uv := r.Paths[1]; uv.Name != "uv" || uv.Folder != filepath.Join(home, ".config") || uv.Write != "shared" || uv.Source != "RLOCK_CACHE_uv" || uv.State != "ok" {
		t.Errorf("uv = %+v", uv)
	}
}
