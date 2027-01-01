package remote

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestPruneLocalJobs(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	old := now.Add(-keepJobs - time.Hour)
	recent := now.Add(-time.Minute)

	makeJob := func(id string, s JobStatus) string {
		dir := filepath.Join(home, workspace(id))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(dir, metaFile), s); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	oldLocal := makeJob("00000000000000000000000000000001", JobStatus{
		JobID: "00000000000000000000000000000001", Host: LocalHost, Status: stateSucceeded, FinishedAt: old,
	})
	recentLocal := makeJob("00000000000000000000000000000002", JobStatus{
		JobID: "00000000000000000000000000000002", Host: LocalHost, Status: stateSucceeded, FinishedAt: recent,
	})
	runningLocal := makeJob("00000000000000000000000000000003", JobStatus{
		JobID: "00000000000000000000000000000003", Host: LocalHost, Status: stateRunning, QueuedAt: old,
	})
	oldNonLocal := makeJob("00000000000000000000000000000004", JobStatus{
		JobID: "00000000000000000000000000000004", Host: "", Status: stateSucceeded, FinishedAt: old,
	})

	// Hold the alive flock so runningLocal is genuinely live.
	aliveF, err := os.OpenFile(filepath.Join(runningLocal, aliveFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer aliveF.Close()
	if err := syscall.Flock(int(aliveF.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	// Backdate runningLocal's meta.json to confirm age alone never removes a running job.
	_ = os.Chtimes(filepath.Join(runningLocal, metaFile), old, old)

	pruneLocalJobs(home, now)

	if _, err := os.Stat(oldLocal); !os.IsNotExist(err) {
		t.Errorf("expected old finished local job to be removed, err=%v", err)
	}
	for name, dir := range map[string]string{
		"recentLocal":  recentLocal,
		"runningLocal": runningLocal,
		"oldNonLocal":  oldNonLocal,
	} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("expected %s to be kept, err=%v", name, err)
		}
	}
}
