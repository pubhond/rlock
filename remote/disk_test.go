package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJobDiskOptIn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RLOCK_MIN_FREE_GB", "")
	if err := checkJobDisk(home); err != nil {
		t.Fatal(err)
	}
	free, err := jobDiskFree(home)
	if err != nil || free == 0 {
		t.Fatalf("new job storage: %d, %v", free, err)
	}
	dir := filepath.Join(home, ".config", "rlock")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "worker.json"), []byte(`{"*":{"RLOCK_MIN_FREE_GB":"999999999"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkJobDisk(home); err == nil || !strings.Contains(err.Error(), "insufficient disk") {
		t.Fatalf("configured guard: %v", err)
	}
	t.Setenv("RLOCK_MIN_FREE_GB", "-1")
	if err := checkJobDisk(home); err == nil || !strings.Contains(err.Error(), "RLOCK_MIN_FREE_GB") {
		t.Fatalf("invalid watermark: %v", err)
	}
}
