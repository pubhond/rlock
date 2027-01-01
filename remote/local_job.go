package remote

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pubhond/rlock/history"
)

// LocalHost marks a tracked job that runs on this machine rather than over SSH.
const LocalHost = "local"

const specFile = "spec.json"

// LocalJobSpec holds everything a detached local worker needs to run the job.
type LocalJobSpec struct {
	Job
	Alone      bool   `json:"alone,omitempty"`
	MustFinish bool   `json:"must_finish,omitempty"`
	Needs      string `json:"needs,omitempty"`
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func isLocalJob(id string) bool {
	dir, err := trackedDir(id)
	if err != nil {
		return false
	}
	var s JobStatus
	if err := readJSON(filepath.Join(dir, metaFile), &s); err != nil {
		return false
	}
	return s.Host == LocalHost
}

// StartLocal records a detached job on this machine, spawns `exe local-worker <id>`
// in its own session (setsid), and returns at once.
func StartLocal(exe string, spec LocalJobSpec) (history.Run, error) {
	if spec.Timeout < 0 {
		return history.Run{}, errors.New("invalid job timeout")
	}
	if home, err := os.UserHomeDir(); err == nil {
		pruneLocalJobs(home, time.Now())
	}
	id, err := newID()
	if err != nil {
		return history.Run{}, err
	}
	spec.ID = id
	spec.Detach = true
	dir, err := trackedDir(id)
	if err != nil {
		return history.Run{}, err
	}
	artifacts := filepath.Join(dir, artifactsName)
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		return history.Run{}, err
	}
	started := false
	defer func() {
		if !started {
			os.Remove(filepath.Join(dir, specFile))
		}
	}()
	alive, err := os.OpenFile(filepath.Join(dir, aliveFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return history.Run{}, err
	}
	if err := syscall.Flock(int(alive.Fd()), syscall.LOCK_EX); err != nil {
		alive.Close()
		return history.Run{}, err
	}
	now := time.Now().UTC()
	meta := JobStatus{
		JobID:        id,
		Host:         LocalHost,
		Status:       stateQueued,
		QueuedAt:     now,
		Detached:     true,
		Resource:     spec.Resource,
		Project:      spec.Project,
		Worktree:     spec.Worktree,
		Command:      spec.Display,
		Image:        spec.Image,
		Tags:         spec.Tags,
		TimeoutSec:   spec.Timeout.Seconds(),
		WaitLimitSec: spec.Wait.Seconds(),
		GPUWanted:    spec.GPU,
	}
	if err := writeJSON(filepath.Join(dir, metaFile), meta); err != nil {
		alive.Close()
		return history.Run{}, err
	}
	if err := writeJSON(filepath.Join(dir, specFile), spec); err != nil {
		alive.Close()
		return history.Run{}, err
	}
	logFile, err := os.OpenFile(filepath.Join(dir, "log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		alive.Close()
		return history.Run{}, err
	}
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		logFile.Close()
		alive.Close()
		return history.Run{}, err
	}
	cmd := exec.Command(exe, "local-worker", id)
	cmd.Dir = spec.Cwd
	cmd.Stdin = devNull
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.ExtraFiles = []*os.File{alive}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "RLOCK_LOGGED=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, "RLOCK_ARTIFACTS="+artifacts)
	err = cmd.Start()
	devNull.Close()
	logFile.Close()
	alive.Close()
	if err != nil {
		return history.Run{}, err
	}
	started = true
	if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] could not write pid file:", err)
	}
	cmd.Process.Release()
	return history.Run{JobID: id, Host: LocalHost, Start: now}, nil
}

// RunLocalWorker executes a detached job previously started by StartLocal.
func RunLocalWorker(id string, run func(LocalJobSpec) history.Run) error {
	claim()
	dir, err := trackedDir(id)
	if err != nil {
		return err
	}
	specPath := filepath.Join(dir, specFile)
	var spec LocalJobSpec
	readErr := readJSON(specPath, &spec)
	os.Remove(specPath)
	if readErr != nil {
		return readErr
	}
	finished := make(chan struct{})
	defer close(finished)
	go remind(dir, finished)
	var rec history.Run
	if cancelRequested(dir) {
		rec = history.Run{Outcome: history.Interrupted, ExitCode: 130}
	} else {
		rec = run(spec)
	}
	if err := writeJSON(filepath.Join(dir, "result"), rec); err != nil {
		return err
	}
	return finishJob(dir, rec)
}

// pruneLocalJobs removes finished local job folders older than keepJobs.
// It never touches non-local folders or jobs that are still queued, running, or alive.
func pruneLocalJobs(home string, now time.Time) {
	dirs, err := Cleanup{Home: home}.jobDirs()
	if err != nil {
		return
	}
	for _, dir := range dirs {
		var meta JobStatus
		if err := readJSON(filepath.Join(dir, metaFile), &meta); err != nil || meta.Host != LocalHost {
			continue
		}
		if alive(dir) {
			continue
		}
		s, err := loadJob(dir)
		if err != nil || !s.over() {
			continue
		}
		ended := s.FinishedAt
		if ended.IsZero() {
			info, err := os.Stat(filepath.Join(dir, metaFile))
			if err != nil {
				continue
			}
			ended = info.ModTime()
		}
		if now.Sub(ended) < keepJobs {
			continue
		}
		os.RemoveAll(dir)
	}
}
