package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLibraryReport(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	for file, content := range map[string]string{
		".config/rlock/worker.json":     `{"*":{"RLOCK_DATASETS":"~/sets","RLOCK_CACHE_uv":"~/uv","RLOCK_CACHE_gone":"~/gone"},"b":{"RLOCK_CACHE_data":"~/shared"},"a":{"RLOCK_CACHE_data":"~/shared"}}`,
		"sets/known/dataset.json":       `{"state":"downloading","about":"x"}`,
		"sets/known/big.zip.part":       strings.Repeat("x", 5000),
		"sets/by-hand/deep/picture.png": strings.Repeat("x", 300),
		"uv/wheel":                      strings.Repeat("x", 70),
		"shared/cut/1":                  strings.Repeat("x", 10),
		"shared/cut/2":                  strings.Repeat("x", 20),
	} {
		path := filepath.Join(home, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadLibrary(t.Context(), home, filepath.Join(home, "no-remote.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Datasets) != 2 || got.Datasets[0].DiskBytes != 300 || got.Datasets[1].DiskBytes < 5000 {
		t.Errorf("datasets = %+v, want by-hand with 300 bytes and known with its unfinished download", got.Datasets)
	}
	if got.Disk == nil || got.Disk.Free < 1 || got.Disk.Free > got.Disk.Bytes {
		t.Errorf("disk = %+v", got.Disk)
	}
	if len(got.Caches) != 3 {
		t.Fatalf("caches = %+v, want gone, shared once, and uv", got.Caches)
	}
	if c := got.Caches[1]; c.Name != "data" || strings.Join(c.Projects, " ") != "a b" || c.Bytes != 30 || c.Files != 2 {
		t.Errorf("shared folder = %+v, want 30 bytes in 2 files for a and b", c)
	}
	if c := got.Caches[2]; c.Name != "uv" || len(c.Projects) != 0 || c.Bytes != 70 {
		t.Errorf("uv = %+v, want 70 bytes for every project", c)
	}
	// The local library also appears as one per-host availability entry, so the
	// catalog can show this machine as having its datasets.
	if len(got.Hosts) != 1 || got.Hosts[0].Host == "" || len(got.Hosts[0].Datasets) != 2 || got.Hosts[0].Folder != got.Folder {
		t.Errorf("hosts = %+v, want one entry for this machine with its datasets", got.Hosts)
	}
}
