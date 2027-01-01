package main

import (
	"encoding/json"
	"flag"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/remote"
)

func settle(t *testing.T, args ...string) (m managedRun, target string, wait time.Duration, err error) {
	t.Helper()
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.StringVar(&target, "target", "auto", "")
	fs.String("resource", "", "")
	fs.DurationVar(&wait, "wait", 30*time.Minute, "")
	m.register(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return m, target, wait, m.settle(fs, &target, &wait)
}

func TestRunWithoutNewFlagsIsUnchanged(t *testing.T) {
	t.Setenv("RLOCK_HELD", "heavy")
	for _, args := range [][]string{nil, {"-target", "auto"}, {"-resource", "db", "-wait", "30m"}} {
		m, target, wait, err := settle(t, args...)
		if err != nil || m.used || target != "auto" || wait != 30*time.Minute {
			t.Errorf("%v: %+v %q %s %v", args, m, target, wait, err)
		}
		if m.local(nil) != nil || m.local(&workerRun{}) != nil {
			t.Errorf("%v: takes the new path", args)
		}
		job := remote.Job{Args: []string{"go", "test"}, Resource: "heavy", Wait: wait, GoChecks: true}
		before, _ := json.Marshal(job)
		after, _ := json.Marshal(m.request(job))
		if string(before) != string(after) {
			t.Errorf("%v: request became %s", args, after)
		}
		for _, name := range []string{"Image", "GPU", "Detach", "Timeout", "Vars", "Caches", "Engine", "ShmSize", "Tags", `"ID"`} {
			if strings.Contains(string(after), name) {
				t.Errorf("%v: %s is in the request: %s", args, name, after)
			}
		}
	}
}

func TestNewFlagsGoToThePC(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, "remote.json", `{"host":"pc","projects":{}}`)
	t.Setenv("RLOCK_CONFIG", filepath.Join(home, ".config", "rlock", "config.json"))
	t.Setenv("RLOCK_HELD", "")
	t.Setenv("RLOCK_WORKER", "")
	m, target, wait, err := settle(t, "-detach", "-image", "ml", "-gpu", "all", "-env", "A=b=c", "-tag", "x", "-cache-mounts", "uv,torch")
	if err != nil {
		t.Fatal(err)
	}
	if target != "pc" || wait != detachedWait || m.Timeout != defaultTimeout {
		t.Errorf("got target %q, wait %s and timeout %s", target, wait, m.Timeout)
	}
	job := m.request(remote.Job{Args: []string{"true"}, Resource: "heavy"})
	if job.ID == "" || job.GPU != lock.AllGPUs || job.Vars["A"] != "b=c" || len(job.Caches) != 2 || job.Args[0] != "true" {
		t.Errorf("got %+v", job)
	}
	if _, target, _, err := settle(t, "-target", "local", "-timeout", "5m"); err != nil || target != "local" {
		t.Errorf("a local timeout became %q, %v", target, err)
	}
	if m, target, wait, err := settle(t, "-target", "local", "-detach", "-tag", "local-t"); err != nil || target != "local" || !m.Detach || wait != detachedWait || m.Timeout != defaultTimeout {
		t.Errorf("local detach became target=%q detach=%v wait=%s timeout=%s err=%v", target, m.Detach, wait, m.Timeout, err)
	}
}

func TestBadFlagsAreRefused(t *testing.T) {
	t.Setenv("RLOCK_WORKER", "")
	for held, all := range map[string][][]string{
		"": {
			{"-shm-size", "1g"}, {"-engine", "docker"}, {"-image", ""},
			{"-timeout", "25h"}, {"-timeout", "0s"}, {"-gpu", "1", "-resource", "db"},
		},
		"heavy": {{"-image", "ml"}, {"-target", "local", "-gpu", "1"}},
	} {
		t.Setenv("RLOCK_HELD", held)
		for _, args := range all {
			if _, _, _, err := settle(t, args...); err == nil {
				t.Errorf("held %q: %v was accepted", held, args)
			}
		}
	}
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(new(strings.Builder))
	new(managedRun).register(fs)
	for _, args := range [][]string{{"-env", "RLOCK_HELD=x"}, {"-env", "A"}, {"-gpu", "-1"}, {"-gpu", "some"}} {
		if err := fs.Parse(args); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}
