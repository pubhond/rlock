package main

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// A detached job that will not get its turn in time says so, and can be given
// more while it waits.
func TestEditQueuedJob(t *testing.T) {
	bin := buildRLock(t)
	env := detachEnv(t)
	// How long this command takes is what the estimate comes from.
	runCLI(t, bin, env, "run", "--", "sleep", "4")
	holder := exec.Command(bin, "run", "--", "sleep", "4")
	holder.Env = env
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer holder.Wait()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(runCLI(t, bin, env, "status"), "HELD"); {
		if time.Now().After(deadline) {
			t.Fatal("the lock was not taken")
		}
		time.Sleep(100 * time.Millisecond)
	}

	type answer struct {
		JobID    string   `json:"job_id"`
		Status   string   `json:"status"`
		Limit    float64  `json:"wait_limit_sec"`
		Expected *float64 `json:"expected_wait_sec"`
		Warning  string   `json:"warning"`
		Timeout  float64  `json:"timeout_sec"`
	}
	read := func(args ...string) (a answer) {
		t.Helper()
		out := runCLI(t, bin, env, args...)
		// The warning on stderr comes before the JSON.
		if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &a); err != nil {
			t.Fatal(err, out)
		}
		return a
	}
	sent := read("run", "-detach", "-wait", "2s", "--", "echo", "got-a-turn")
	if sent.Limit != 2 || sent.Expected == nil || !strings.Contains(sent.Warning, "rlock job edit "+sent.JobID) {
		t.Fatalf("submission %+v", sent)
	}
	edited := read("job", "edit", sent.JobID, "-wait", "1h", "-timeout", "5m", "-json")
	if edited.Limit != 3600 || edited.Timeout != 300 || edited.Warning != "" {
		t.Errorf("after the edit %+v", edited)
	}
	// A run that gives up still says why.
	short := exec.Command(bin, "run", "-wait", "1s", "--", "true")
	short.Env = env
	if out, err := short.CombinedOutput(); err == nil || !strings.Contains(string(out), "is still busy") {
		t.Errorf("run that gave up: %v %s", err, out)
	}
	// Past the first limit, it must still be waiting or have had its turn.
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		now := read("job", "status", sent.JobID, "-json")
		if now.Status == "succeeded" {
			break
		}
		if now.Status == "failed" || time.Now().After(deadline) {
			t.Fatalf("job ended as %+v: %s", now, runCLI(t, bin, env, "job", "logs", sent.JobID))
		}
	}
	for _, args := range [][]string{
		{"job", "edit", sent.JobID, "-wait", "2h"},       // it has finished
		{"run", "-detach", "-wait", "73h", "--", "true"}, // too long
		{"job", "edit", sent.JobID},                      // nothing to change
	} {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("rlock %v was accepted: %s", args, out)
		}
	}
}

func TestTargetThatIsOff(t *testing.T) {
	bin := buildRLock(t)
	env := detachEnv(t)
	home := strings.TrimPrefix(env[1], "HOME=")
	writeConfig(t, home, "config.json", `{"features":{"detach":true},"targets":{"ec2":{"allow":false},"pc":{"allow":false},"runpod":{"allow":false}}}`)
	writeConfig(t, home, "ec2.json", `{}`)
	writeConfig(t, home, "remote.json", `{"host":"box","projects":{}}`)
	for _, target := range []string{"ec2", "pc"} {
		cmd := exec.Command(bin, "run", "-target", target, "--", "true")
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), target+" is off") {
			t.Errorf("-target %s: %v %s", target, err, out)
		}
	}
	// Starting workers by hand is paid for too.
	for _, args := range [][]string{{"ec2", "start", "main"}, {"runpod", "start"}} {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), args[0]+" is off") {
			t.Errorf("rlock %v: %v %s", args, err, out)
		}
	}
	// A batch that this machine never sent starts no worker.
	for _, action := range []string{"cancel", "edit", "collect"} {
		cmd := exec.Command(bin, "job", action, "0123456789abcdef01234567")
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "no record of batch") {
			t.Errorf("job %s of an unknown batch: %v %s", action, err, out)
		}
	}
	// A detached job then runs here rather than on the PC.
	out := runCLI(t, bin, env, "run", "-detach", "--", "true")
	var sent struct {
		JobID string `json:"job_id"`
	}
	if !strings.Contains(out, `"host":"local"`) || json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &sent) != nil {
		t.Fatalf("detached job went elsewhere: %s", out)
	}
	// It writes below the test's folder until it has finished.
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(runCLI(t, bin, env, "job", "status", sent.JobID, "-json"), `"succeeded"`); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the detached job did not finish")
		}
	}
	if out := runCLI(t, bin, env, "targets"); !strings.Contains(out, "off") {
		t.Errorf("targets = %s", out)
	}
}
