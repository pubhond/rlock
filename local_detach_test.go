package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/history"
)

func buildRLock(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "rlock")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nGORACE=\"${GORACE:-atexit_sleep_ms=0}\" RLOCK_TEST_RUN=1 exec '"+self+"' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func detachEnv(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	writeConfig(t, home, "config.json", `{"features":{"detach":true}}`)
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
	}
}

func runCLI(t *testing.T, bin string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("rlock %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestLocalDetach(t *testing.T) {
	bin := buildRLock(t)
	env := detachEnv(t)

	out := runCLI(t, bin, env, "run", "-detach", "-target", "local", "-tag", "smoke", "--", "sh", "-c", "echo hello-detach; sleep 0.2; echo bye-detach")
	var start struct {
		JobID  string   `json:"job_id"`
		Host   string   `json:"host"`
		Status string   `json:"status"`
		Tags   []string `json:"tags"`
	}
	if err := json.Unmarshal([]byte(out), &start); err != nil {
		t.Fatalf("bad JSON %q: %v", out, err)
	}
	if start.Host != "local" || start.Status != "queued" || len(start.JobID) != 32 || len(start.Tags) != 1 || start.Tags[0] != "smoke" {
		t.Fatalf("unexpected start response: %+v", start)
	}

	deadline := time.Now().Add(15 * time.Second)
	var status struct {
		Status   string `json:"status"`
		ExitCode *int   `json:"exit_code"`
		Host     string `json:"host"`
	}
	for {
		raw := runCLI(t, bin, env, "job", "status", start.JobID, "-json")
		if err := json.Unmarshal([]byte(raw), &status); err != nil {
			t.Fatalf("bad status JSON %q: %v", raw, err)
		}
		if status.Status != "queued" && status.Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s stayed %s", start.JobID, status.Status)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if status.Status != "succeeded" || status.ExitCode == nil || *status.ExitCode != 0 || status.Host != "local" {
		t.Fatalf("unexpected final status: %+v", status)
	}

	logs := runCLI(t, bin, env, "job", "logs", start.JobID)
	if !strings.Contains(logs, "hello-detach") || !strings.Contains(logs, "bye-detach") {
		t.Fatalf("logs missing output: %q", logs)
	}

	listRaw := runCLI(t, bin, env, "job", "list", "-local", "-json")
	var list []struct {
		JobID string `json:"job_id"`
		Host  string `json:"host"`
	}
	if err := json.Unmarshal([]byte(listRaw), &list); err != nil {
		t.Fatalf("bad list JSON %q: %v", listRaw, err)
	}
	found := false
	for _, j := range list {
		if j.JobID == start.JobID && j.Host == "local" {
			found = true
		}
	}
	if !found {
		t.Fatalf("job %s not in local list: %s", start.JobID, listRaw)
	}

	var home string
	for _, kv := range env {
		if strings.HasPrefix(kv, "HOME=") {
			home = strings.TrimPrefix(kv, "HOME=")
		}
	}
	specPath := filepath.Join(home, ".cache", "rlock", "jobs", start.JobID, "spec.json")
	if _, err := os.Stat(specPath); !os.IsNotExist(err) {
		t.Fatalf("spec.json should be deleted after start, got err=%v", err)
	}

	collectCmd := exec.Command(bin, "job", "collect", start.JobID)
	collectCmd.Env = env
	collectOut, err := collectCmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected collect on local job to fail, got: %s", collectOut)
	}
	if !strings.Contains(string(collectOut), "this machine") || !strings.Contains(string(collectOut), "artifacts") {
		t.Fatalf("unexpected collect message: %s", collectOut)
	}
}

func TestLocalDetachCancel(t *testing.T) {
	bin := buildRLock(t)
	env := detachEnv(t)
	started := filepath.Join(t.TempDir(), "started")

	out := runCLI(t, bin, env, "run", "-detach", "-target", "local", "--", "sh", "-c", "touch "+started+"; exec sleep 30")
	var start struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal([]byte(out), &start); err != nil {
		t.Fatalf("bad JSON %q: %v", out, err)
	}

	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the job never started")
		}
	}

	cancelRaw := runCLI(t, bin, env, "job", "cancel", start.JobID, "-grace", "2s", "-json")
	var report struct {
		Status   string `json:"status"`
		Finished bool   `json:"finished"`
		Host     string `json:"host"`
	}
	if err := json.Unmarshal([]byte(cancelRaw), &report); err != nil {
		t.Fatalf("bad cancel JSON %q: %v", cancelRaw, err)
	}
	if report.Host != "local" || report.Status != "cancelled" || !report.Finished {
		t.Fatalf("unexpected cancel report: %+v", report)
	}
	var runs []history.Run
	raw := runCLI(t, bin, env, "history", "-json")
	if err := json.Unmarshal([]byte(raw), &runs); err != nil {
		t.Fatalf("bad history JSON %q: %v", raw, err)
	}
	if len(runs) != 1 || runs[0].Outcome != history.Interrupted || runs[0].ExitCode != exitSignal {
		t.Errorf("history = %+v, want one interrupted run", runs)
	}
}

func TestLocalDetachCancelWhileQueued(t *testing.T) {
	bin := buildRLock(t)
	env := detachEnv(t)
	marker := filepath.Join(t.TempDir(), "ran")

	blockerOut := runCLI(t, bin, env, "run", "-detach", "-target", "local", "--", "sleep", "30")
	var blocker struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal([]byte(blockerOut), &blocker); err != nil {
		t.Fatalf("bad blocker JSON %q: %v", blockerOut, err)
	}
	defer func() {
		cmd := exec.Command(bin, "job", "cancel", blocker.JobID, "-grace", "2s")
		cmd.Env = env
		_ = cmd.Run()
	}()

	// Wait until the blocker is running and holds the lock.
	deadline := time.Now().Add(10 * time.Second)
	for {
		raw := runCLI(t, bin, env, "job", "status", blocker.JobID, "-json")
		var st struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(raw), &st); err == nil && st.Status == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("blocker never entered running state")
		}
		time.Sleep(50 * time.Millisecond)
	}

	queuedOut := runCLI(t, bin, env, "run", "-detach", "-target", "local", "--", "sh", "-c", "touch "+marker)
	var queued struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal([]byte(queuedOut), &queued); err != nil {
		t.Fatalf("bad queued JSON %q: %v", queuedOut, err)
	}

	cancelRaw := runCLI(t, bin, env, "job", "cancel", queued.JobID, "-grace", "2s", "-json")
	var report struct {
		Status   string `json:"status"`
		Finished bool   `json:"finished"`
	}
	if err := json.Unmarshal([]byte(cancelRaw), &report); err != nil {
		t.Fatalf("bad cancel JSON %q: %v", cancelRaw, err)
	}
	if report.Status != "cancelled" || !report.Finished {
		t.Fatalf("unexpected cancel report: %+v", report)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("queued job ran despite being cancelled while queued")
	}
}
