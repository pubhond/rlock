package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/history"
)

func TestDraw(t *testing.T) {
	t.Parallel()
	bin, home := buildRLock(t), t.TempDir()
	state := filepath.Join(home, "state")
	run := func(args ...string) (string, int) {
		cmd := exec.Command(bin, append([]string{"draw"}, args...)...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "RLOCK_DIR=" + state, "PATH=" + home}
		out, _ := cmd.CombinedOutput()
		return string(out), cmd.ProcessState.ExitCode()
	}
	if out, code := run("-o", "jobs.html"); code != 0 || !strings.Contains(out, "no runs recorded yet") {
		t.Errorf("without history = %d %q", code, out)
	}
	if out, code := run("extra"); code != exitUsage {
		t.Errorf("with an argument = %d %q", code, out)
	}
	r := history.Run{Start: time.Now(), Project: "shop-app", Command: "go test ./...", Outcome: history.OK, RunMS: 2000, UserCPUMS: 1000, PeakMemBytes: 1 << 28}
	if err := (history.Store{Dir: history.DefaultDir(state)}).Append(r); err != nil {
		t.Fatal(err)
	}
	r.Host, r.JobID = "EC2", "b-main"
	if err := (history.Store{Dir: filepath.Join(history.DefaultDir(state), "ec2", "012345678901")}).Append(r); err != nil {
		t.Fatal(err)
	}
	out, code := run("-o", "jobs.html")
	if code != 0 || !strings.Contains(out, filepath.Join(home, "jobs.html")) {
		t.Fatalf("draw = %d %q", code, out)
	}
	page, err := os.ReadFile(filepath.Join(home, "jobs.html"))
	if err != nil || !strings.Contains(string(page), "2 of 2 jobs") {
		t.Errorf("page = %v, %d bytes", err, len(page))
	}
	info, err := os.Stat(filepath.Join(home, "jobs.html"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
}
