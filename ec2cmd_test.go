package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestEC2Cmd(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, []byte(`{"targets":{"ec2":{"allow":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLOCK_CONFIG", config)
	for name, tc := range map[string]struct {
		args    []string
		code    int
		handled bool
	}{
		"no hours":             {args: []string{"up", "-hours", "0"}, code: exitUsage, handled: true},
		"too many hours":       {args: []string{"up", "-hours", "25"}, code: exitUsage, handled: true},
		"up with a word":       {args: []string{"up", "x"}, code: exitUsage, handled: true},
		"ec2 is off":           {args: []string{"up"}, code: exitUsage, handled: true},
		"down with a word":     {args: []string{"down", "x"}, code: exitUsage, handled: true},
		"down, unknown flag":   {args: []string{"down", "-now"}, code: exitUsage, handled: true},
		"tidy with a word":     {args: []string{"tidy", "x"}, code: exitUsage, handled: true},
		"down without a setup": {args: []string{"down", "-force"}, code: exitUnknown, handled: true},
		"status":               {args: []string{"status"}},
		"nothing":              {},
	} {
		t.Run(name, func(t *testing.T) {
			code, handled := ec2Cmd(tc.args)
			if code != tc.code || handled != tc.handled {
				t.Errorf("ec2Cmd(%q) = %d, %v, want %d, %v", tc.args, code, handled, tc.code, tc.handled)
			}
		})
	}
}

func TestJobsCannotStartAWorker(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLOCK_CONFIG", config)
	for name, env := range map[string][2]string{"on this machine": {"heavy", ""}, "on a worker": {"", "ec2"}} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("RLOCK_HELD", env[0])
			t.Setenv("RLOCK_WORKER", env[1])
			if code, _ := ec2Cmd([]string{"up"}); code != exitUsage {
				t.Errorf("up = %d, want %d", code, exitUsage)
			}
			if mayStart("ec2") {
				t.Error("start is allowed")
			}
		})
	}
	t.Setenv("RLOCK_HELD", "")
	t.Setenv("RLOCK_WORKER", "")
	if !mayStart("ec2") {
		t.Error("the user may not start one")
	}
}

func TestCleanupJob(t *testing.T) {
	t.Setenv("RLOCK_DIR", "/state")
	t.Setenv("RLOCK_CONFIG", "/c/config.json")
	t.Setenv("PATH", "/tools:/bin")
	t.Setenv("AWS_CONFIG_FILE", "/aws/config")
	job := cleanupJob("/bin/rlock")
	if job.Label != "dev.rlock.ec2-cleanup" || job.Interval != time.Minute || job.Log != "/state/ec2-cleanup.log" {
		t.Errorf("job %+v", job)
	}
	for k, want := range map[string]string{"RLOCK_DIR": "/state", "RLOCK_CONFIG": "/c/config.json", "PATH": "/tools:/bin", "AWS_CONFIG_FILE": "/aws/config"} {
		if job.Env[k] != want {
			t.Errorf("%s = %q, want %q", k, job.Env[k], want)
		}
	}
}
