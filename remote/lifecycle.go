package remote

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pubhond/rlock/history"
)

const (
	stateQueued    = "queued"
	stateRunning   = "running"
	stateSucceeded = "succeeded"
	stateFailed    = "failed"
	stateCancelled = "cancelled"
	stateTimedOut  = "timed_out"
)

const (
	metaFile      = "meta.json"
	aliveFile     = "alive"
	cancelFile    = "cancel"
	artifactsName = "artifacts"
	aliveFD       = 3

	defaultGrace  = 15 * time.Second
	longestGrace  = 10 * time.Minute
	cancelSlack   = 30 * time.Second
	cancelPoll    = 100 * time.Millisecond
	remindEvery   = 500 * time.Millisecond
	anyState      = "any"
	mostArtifacts = 1000
	mostListed    = 200
)

var (
	allStates = []string{stateQueued, stateRunning, stateSucceeded, stateFailed, stateCancelled, stateTimedOut}
	errNoMeta = errors.New("no such job on this machine, or it is still being sent")
	metaMutex sync.Mutex
)

// JobStatus is what meta.json holds, plus what is worked out when it is read.
type JobStatus struct {
	JobID              string        `json:"job_id"`
	Host               string        `json:"host,omitempty"`
	Status             string        `json:"status"`
	BlockedReason      string        `json:"blocked_reason,omitempty"`
	CancelRequested    bool          `json:"cancel_requested,omitempty"`
	Resource           string        `json:"resource,omitempty"`
	Project            string        `json:"project,omitempty"`
	Worktree           string        `json:"worktree,omitempty"`
	Name               string        `json:"name,omitempty"`
	Command            string        `json:"command,omitempty"`
	Image              string        `json:"image,omitempty"`
	Tags               []string      `json:"tags,omitempty"`
	Detached           bool          `json:"detached,omitempty"`
	GPUIndices         []int         `json:"gpu_indices,omitempty"`
	GPUWanted          int           `json:"gpu_wanted,omitempty"`
	ExitCode           *int          `json:"exit_code,omitempty"`
	OOMKilled          bool          `json:"oom_killed,omitempty"`
	TimeoutSec         float64       `json:"timeout_sec,omitempty"`
	QueuedAt           time.Time     `json:"queued_at,omitzero"`
	StartedAt          time.Time     `json:"started_at,omitzero"`
	FinishedAt         time.Time     `json:"finished_at,omitzero"`
	DurationSec        float64       `json:"duration_sec,omitempty"`
	LogBytes           int64         `json:"log_bytes"`
	Artifacts          []JobArtifact `json:"artifacts,omitempty"`
	ArtifactsTruncated bool          `json:"artifacts_truncated,omitempty"`
	ErrorSummary       string        `json:"error_summary,omitempty"`
	WaitLimitSec       float64       `json:"wait_limit_sec,omitempty"`
	GiveUpAt           time.Time     `json:"give_up_at,omitzero"`
	ExpectedWaitSec    *float64      `json:"expected_wait_sec,omitempty"`
	ExpectedIsMinimum  bool          `json:"expected_wait_is_minimum,omitempty"`
	Warning            string        `json:"warning,omitempty"`
	// Parts is set for a batch: how each of its parts stands.
	Parts map[string]string `json:"parts,omitempty"`
}

type JobArtifact struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

type cancelRequest struct {
	GraceMS int64 `json:"grace_ms"`
}

func (j Job) tracked() bool {
	return j.Detach || j.Timeout != 0 || j.Image != "" || len(j.Tags) > 0 || j.ID != ""
}

func (s JobStatus) over() bool {
	return s.Status != stateQueued && s.Status != stateRunning
}

// ErrCancelled says that a job must not start, because it was cancelled.
var ErrCancelled = errors.New("the job was cancelled before it started")

// MarkRunning records that a job has its turn and starts now, on these GPUs. A
// cancellation can arrive before the run listens for signals. Then this returns
// ErrCancelled, and also repeats the signal, now that somebody does listen.
func MarkRunning(id string, slots []int) error {
	refused := false
	err := updateJob(id, func(s *JobStatus) bool {
		if s.Status != stateQueued {
			return false
		}
		if dir, err := trackedDir(id); err == nil && cancelRequested(dir) {
			refused = true
			return false
		}
		s.Status, s.StartedAt, s.BlockedReason = stateRunning, time.Now().UTC(), ""
		s.GPUIndices = slices.Clone(slots)
		return true
	})
	if refused {
		syscall.Kill(os.Getpid(), syscall.SIGINT)
		return ErrCancelled
	}
	return err
}

// MarkBlocked records why a queued job cannot start yet.
func MarkBlocked(id, reason string) error {
	return updateJob(id, func(s *JobStatus) bool {
		if s.Status != stateQueued || s.BlockedReason == reason {
			return false
		}
		s.BlockedReason = reason
		return true
	})
}

func CancelRequested(id string) bool {
	dir, err := trackedDir(id)
	return err == nil && cancelRequested(dir)
}

// CancelGrace is how long a cancelled job may take to stop by itself.
func CancelGrace(id string) time.Duration {
	dir, err := trackedDir(id)
	if err != nil {
		return defaultGrace
	}
	return graceOf(dir)
}

func graceOf(dir string) time.Duration {
	var c cancelRequest
	if readJSON(filepath.Join(dir, cancelFile), &c) != nil || c.GraceMS < 0 {
		return defaultGrace
	}
	return time.Duration(c.GraceMS) * time.Millisecond
}

func trackedDir(id string) (string, error) {
	if !validID.MatchString(id) {
		return "", errors.New("invalid job id")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, workspace(id)), nil
}

func updateJob(id string, change func(*JobStatus) bool) error {
	if id == "" {
		return nil
	}
	dir, err := trackedDir(id)
	if err != nil {
		return err
	}
	return updateMeta(dir, change)
}

func updateMeta(dir string, change func(*JobStatus) bool) error {
	metaMutex.Lock()
	defer metaMutex.Unlock()
	var s JobStatus
	if err := readJSON(filepath.Join(dir, metaFile), &s); err != nil {
		return err
	}
	if !change(&s) {
		return nil
	}
	return writeJSON(filepath.Join(dir, metaFile), s)
}

func readJSON(path string, to any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, to)
}

func writeJSON(path string, from any) error {
	data, err := json.Marshal(from)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func isTracked(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, metaFile))
	return err == nil
}

// enqueue makes a tracked job visible as queued. The returned file is locked, and
// the worker process inherits it, so the lock lasts exactly as long as the job
// has a process. That holds before the pid file exists and after a reboot too.
func enqueue(dir, id string, job Job, cmd *exec.Cmd) (*os.File, error) {
	if job.Timeout < 0 {
		return nil, errors.New("invalid job timeout")
	}
	artifacts := filepath.Join(dir, artifactsName)
	if err := os.MkdirAll(artifacts, 0700); err != nil {
		return nil, err
	}
	alive, err := os.OpenFile(filepath.Join(dir, aliveFile), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(alive.Fd()), syscall.LOCK_EX)
	if err == nil {
		err = writeJSON(filepath.Join(dir, metaFile), JobStatus{
			JobID: id, Status: stateQueued, QueuedAt: time.Now().UTC(), Detached: job.Detach,
			Resource: job.Resource, Project: job.Project, Worktree: job.Worktree, Command: job.Display,
			Image: job.Image, Tags: job.Tags, TimeoutSec: job.Timeout.Seconds(),
			WaitLimitSec: job.Wait.Seconds(), GPUWanted: job.GPU,
		})
	}
	if err != nil {
		alive.Close()
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{alive}
	cmd.Env = append(cmd.Env, "RLOCK_ARTIFACTS="+artifacts)
	return alive, nil
}

// The job's own processes must not inherit the lock, or one that is left behind
// would make the job look alive.
func claim() {
	syscall.CloseOnExec(aliveFD)
}

func alive(dir string) bool {
	f, err := os.Open(filepath.Join(dir, aliveFile))
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}

// living trusts the lock of a tracked job, because a pid can belong to another
// process by now.
func living(dir string) bool {
	if isTracked(dir) {
		return alive(dir)
	}
	return running(filepath.Join(dir, "pid"))
}

func cancelRequested(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, cancelFile))
	return err == nil
}

// remind repeats a cancellation that arrived while the run was still being set up
// and nobody listened. It only signals the worker itself, and only until the
// command starts, so the command never gets the signal twice because of it.
func remind(dir string, finished <-chan struct{}) {
	for {
		select {
		case <-finished:
			return
		case <-time.After(remindEvery):
		}
		var s JobStatus
		if err := readJSON(filepath.Join(dir, metaFile), &s); err != nil || s.Status != stateQueued {
			return
		}
		if cancelRequested(dir) {
			syscall.Kill(os.Getpid(), syscall.SIGINT)
		}
	}
}

func finishJob(dir string, rec history.Run) error {
	cancelled := cancelRequested(dir)
	return updateMeta(dir, func(s *JobStatus) bool {
		s.FinishedAt = time.Now().UTC()
		s.settle(rec, cancelled)
		return true
	})
}

func (s *JobStatus) settle(rec history.Run, cancelled bool) {
	code := rec.ExitCode
	s.ExitCode, s.OOMKilled, s.BlockedReason = &code, rec.OOMKilled, ""
	if len(rec.GPUIndices) > 0 {
		s.GPUIndices = rec.GPUIndices
	}
	switch {
	case rec.TimedOut:
		s.Status, s.ErrorSummary = stateTimedOut, "it ran longer than its timeout"
	// A cancellation reaches the command as well, which can end before the worker
	// has seen the signal itself. Then it only shows in the exit code.
	case cancelled && code == 130, rec.Outcome == history.Interrupted && (cancelled || code == 130):
		s.Status, s.ErrorSummary = stateCancelled, ""
	case rec.OOMKilled:
		s.Status, s.ErrorSummary = stateFailed, "it ran out of memory"
	case rec.Outcome == history.GaveUp:
		s.Status, s.ErrorSummary = stateFailed, "it gave up waiting for its turn, nothing was run"
	case code == 0 && rec.Outcome != history.Failed && rec.Outcome != history.Interrupted:
		s.Status, s.ErrorSummary = stateSucceeded, ""
	default:
		s.Status, s.ErrorSummary = stateFailed, fmt.Sprintf("exit code %d", code)
	}
}

// loadJob looks for a process before it looks for the result: the result is
// written while the process still lives, so a job with neither really is lost.
func loadJob(dir string) (JobStatus, error) {
	alive := alive(dir)
	var s JobStatus
	err := readJSON(filepath.Join(dir, metaFile), &s)
	if errors.Is(err, os.ErrNotExist) {
		return s, errNoMeta
	}
	if err != nil {
		return s, err
	}
	s.CancelRequested = cancelRequested(dir)
	if !s.over() {
		var rec history.Run
		result := filepath.Join(dir, "result")
		if err := readJSON(result, &rec); err == nil {
			s.settle(rec, s.CancelRequested)
			if info, err := os.Stat(result); err == nil {
				s.FinishedAt = info.ModTime().UTC()
			}
		} else if !alive {
			s.Status, s.ErrorSummary, s.BlockedReason = stateFailed, "the worker stopped before the job finished", ""
			if s.CancelRequested {
				s.Status, s.ErrorSummary = stateCancelled, ""
			}
		}
	}
	e := editOf(dir)
	if e.WaitMS > 0 {
		s.WaitLimitSec = e.Wait().Seconds()
	}
	if e.TimeoutMS > 0 {
		s.TimeoutSec = e.Timeout().Seconds()
	}
	if s.Status == stateQueued && s.WaitLimitSec > 0 && !s.QueuedAt.IsZero() {
		s.GiveUpAt = s.QueuedAt.Add(time.Duration(s.WaitLimitSec * float64(time.Second)))
	}
	if end := s.FinishedAt; !s.StartedAt.IsZero() {
		if end.IsZero() && !s.over() {
			end = time.Now()
		}
		if !end.IsZero() {
			s.DurationSec = end.Sub(s.StartedAt).Round(time.Millisecond).Seconds()
		}
	}
	if info, err := os.Stat(filepath.Join(dir, "log")); err == nil {
		s.LogBytes = info.Size()
	}
	return s, nil
}

func listArtifacts(dir string) (found []JobArtifact, more bool) {
	root := filepath.Join(dir, artifactsName)
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if len(found) == mostArtifacts {
			more = true
			return fs.SkipAll
		}
		info, err := d.Info()
		rel, e := filepath.Rel(root, p)
		if err == nil && e == nil {
			found = append(found, JobArtifact{Path: rel, SizeBytes: info.Size()})
		}
		return nil
	})
	return found, more
}

// requestCancel leaves the request on disk before it looks for a pid, and the
// worker writes its pid before it looks for a request. One of them always sees
// the other, however early the cancellation comes.
func requestCancel(dir string, grace time.Duration) error {
	s, err := loadJob(dir)
	if err != nil || s.over() {
		return err
	}
	if err := writeJSON(filepath.Join(dir, cancelFile), cancelRequest{GraceMS: grace.Milliseconds()}); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, "pid"))
	if errors.Is(err, os.ErrNotExist) || !alive(dir) {
		return nil
	}
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		// The pid is being written right now, so the worker has yet to look.
		return nil
	}
	if pid < 2 {
		return errors.New("invalid worker pid")
	}
	if err := syscall.Kill(-pid, syscall.SIGINT); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

type cancelReport struct {
	JobID          string `json:"job_id"`
	Host           string `json:"host,omitempty"`
	PreviousStatus string `json:"previous_status"`
	Status         string `json:"status"`
	Finished       bool   `json:"finished"`
}

func cancelJob(dir, id string, grace time.Duration) (cancelReport, error) {
	before, err := loadJob(dir)
	if err != nil {
		return cancelReport{}, err
	}
	if err := requestCancel(dir, grace); err != nil {
		return cancelReport{}, err
	}
	for deadline := time.Now().Add(grace + cancelSlack); alive(dir) && time.Now().Before(deadline); {
		time.Sleep(cancelPoll)
	}
	stopped := !alive(dir)
	after, err := loadJob(dir)
	return cancelReport{JobID: id, PreviousStatus: before.Status, Status: after.Status, Finished: after.over() && stopped}, err

}

func listJobs(home string, limit int, wanted []string) ([]JobStatus, error) {
	dirs, err := Cleanup{Home: home}.jobDirs()
	if err != nil {
		return nil, err
	}
	found := []JobStatus{}
	for _, dir := range dirs {
		s, err := loadJob(dir)
		if err != nil || len(wanted) > 0 && !slices.Contains(wanted, s.Status) {
			continue
		}
		found = append(found, s)
	}
	slices.SortFunc(found, func(a, b JobStatus) int { return b.QueuedAt.Compare(a.QueuedAt) })
	return found[:min(limit, len(found))], nil
}

// jobAction answers the worker requests that tracked jobs add. It leaves every
// other request alone.
func jobAction(args []string) (bool, error) {
	if len(args) == 0 || !strings.HasPrefix(args[0], "job-") {
		return false, nil
	}
	answer, err := answerJob(args[0], args[1:])
	if err != nil {
		return true, err
	}
	return true, json.NewEncoder(os.Stdout).Encode(answer)
}

func answerJob(action string, args []string) (any, error) {
	invalid := errors.New("invalid worker request")
	if action == "job-list" {
		if len(args) != 2 {
			return nil, invalid
		}
		limit, err := strconv.Atoi(args[0])
		wanted, e := parseStates(args[1])
		if err != nil || e != nil || limit < 1 || limit > mostListed {
			return nil, invalid
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		return listJobs(home, limit, wanted)
	}
	if len(args) == 0 {
		return nil, invalid
	}
	id := args[0]
	dir, err := trackedDir(id)
	if err != nil {
		return nil, err
	}
	var numbers []int64
	rest := args[1:]
	if action == "job-logs" && len(rest) > 0 {
		rest = rest[1:]
	}
	for _, arg := range rest {
		n, err := strconv.ParseInt(arg, 10, 64)
		if err != nil {
			return nil, invalid
		}
		numbers = append(numbers, n)
	}
	switch {
	case action == "job-status" && len(args) == 1:
		s, err := loadJob(dir)
		if err != nil {
			return nil, err
		}
		s.Artifacts, s.ArtifactsTruncated = listArtifacts(dir)
		s.expect(dir)
		return s, nil
	case action == "job-cancel" && len(args) == 2:
		grace := time.Duration(numbers[0]) * time.Millisecond
		if numbers[0] < 0 || numbers[0] > longestGrace.Milliseconds() {
			return nil, invalid
		}
		return cancelJob(dir, id, grace)
	case action == "job-logs" && len(args) == 5:
		return readLog(dir, id, args[1], numbers[0], numbers[1], numbers[2])
	case action == "job-edit" && len(args) == 3:
		return editJob(dir, id, Edit{WaitMS: numbers[0], TimeoutMS: numbers[1]})
	}
	return nil, invalid
}

func parseStates(list string) ([]string, error) {
	if list == anyState {
		return nil, nil
	}
	wanted := strings.Split(list, ",")
	for _, s := range wanted {
		if !slices.Contains(allStates, s) {
			return nil, fmt.Errorf("unknown status %q, expected %s", s, strings.Join(allStates, ", "))
		}
	}
	return wanted, nil
}
