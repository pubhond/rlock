package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// LongestWait is the longest a detached job or a batch may be told to wait for its turn.
const LongestWait = 72 * time.Hour

// LongestTimeout is the longest a tracked job may be told to run.
const LongestTimeout = 24 * time.Hour

const editFile = "edit.json"

// Edit is what rlock job edit changed on a job that is still queued. Zero means unchanged.
type Edit struct {
	WaitMS    int64 `json:"wait_ms,omitempty"`
	TimeoutMS int64 `json:"timeout_ms,omitempty"`
}

func (e Edit) Wait() time.Duration    { return time.Duration(e.WaitMS) * time.Millisecond }
func (e Edit) Timeout() time.Duration { return time.Duration(e.TimeoutMS) * time.Millisecond }

// Edited returns the changes made to a tracked job of this machine.
func Edited(id string) Edit {
	dir, err := trackedDir(id)
	if err != nil {
		return Edit{}
	}
	return editOf(dir)
}

func editOf(dir string) Edit {
	var e Edit
	if readJSON(filepath.Join(dir, editFile), &e) != nil {
		return Edit{}
	}
	return e
}

// Estimate says how long a queued job of this machine should still wait for its
// turn. pid is the process that waits, and unknown counts the runs ahead of it
// that nothing is known about, so that the answer is then a lower bound. It is
// set by the program, which knows the queue and the run history.
var Estimate func(s JobStatus, pid int) (wait time.Duration, unknown int, ok bool)

// expect adds what is only worked out for a job that still waits.
func (s *JobStatus) expect(dir string) {
	if s.Status != stateQueued || Estimate == nil || s.GPUWanted != 0 {
		return
	}
	pid := 0
	if data, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
		pid, _ = strconv.Atoi(string(data))
	}
	wait, unknown, ok := Estimate(*s, pid)
	if !ok {
		return
	}
	seconds := wait.Round(time.Second).Seconds()
	s.ExpectedWaitSec, s.ExpectedIsMinimum = &seconds, unknown > 0
	if !s.GiveUpAt.IsZero() && time.Now().Add(wait).After(s.GiveUpAt) {
		s.Warning = LateWarning(s.JobID, wait, time.Duration(s.WaitLimitSec*float64(time.Second)))
	}
}

// LateWarning tells that a job is likely to give up before its turn comes.
func LateWarning(id string, expected, limit time.Duration) string {
	advice := "rlock job cancel " + id
	if expected < LongestWait {
		suggest := min(LongestWait, (expected*3/2).Truncate(time.Hour)+time.Hour)
		advice = fmt.Sprintf("rlock job edit %s -wait %s, or %s", id, hours(suggest), advice)
	}
	return fmt.Sprintf("it should wait about %s for its turn, longer than its limit of %s, after which it gives up without running. To change that: %s", hours(expected), hours(limit), advice)
}

func hours(d time.Duration) string {
	switch {
	case d >= time.Hour:
		return strconv.FormatFloat(float64(d.Round(6*time.Minute))/float64(time.Hour), 'f', -1, 64) + "h"
	case d >= time.Minute:
		return strconv.Itoa(int(d.Round(time.Minute)/time.Minute)) + "m"
	}
	return strconv.Itoa(int(d.Round(time.Second)/time.Second)) + "s"
}

// editJob changes how long a queued job waits or runs. It writes a file of its
// own, because the waiting process rewrites meta.json.
func editJob(dir, id string, change Edit) (JobStatus, error) {
	var none JobStatus
	if change.WaitMS < 0 || change.Wait() > LongestWait || change.TimeoutMS < 0 || change.Timeout() > LongestTimeout || change == (Edit{}) {
		return none, fmt.Errorf("expected a wait of at most %s or a timeout of at most %s", LongestWait, LongestTimeout)
	}
	// Two edits at once must not undo each other.
	lock, err := os.OpenFile(filepath.Join(dir, editFile+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if errors.Is(err, os.ErrNotExist) {
		return none, errNoMeta
	}
	if err != nil {
		return none, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return none, err
	}
	s, err := loadJob(dir)
	if err != nil {
		return none, err
	}
	if s.Status != stateQueued || s.CancelRequested {
		return none, fmt.Errorf("job %s is no longer waiting for its turn, so it cannot be changed", id)
	}
	// The process of an older rlock would not notice the change.
	if s.WaitLimitSec == 0 {
		return none, fmt.Errorf("job %s was queued by an older rlock, so it cannot be changed. Cancel it and send it again", id)
	}
	e := editOf(dir)
	if change.WaitMS > 0 {
		e.WaitMS = change.WaitMS
	}
	if change.TimeoutMS > 0 {
		e.TimeoutMS = change.TimeoutMS
	}
	if err := writeJSON(filepath.Join(dir, editFile), e); err != nil {
		return none, err
	}
	s, err = loadJob(dir)
	if err == nil {
		s.expect(dir)
	}
	return s, err
}

func (c *jobCommand) edit(args []string) error {
	wait := c.flags.Duration("wait", 0, "give up after waiting this long, counted from when the job was queued. At most 72h")
	timeout := c.flags.Duration("timeout", 0, "stop the command after this long. At most 24h")
	id, err := c.parse(args, 1)
	switch {
	case err != nil:
		return err
	case !c.given("wait") && !c.given("timeout"):
		return usageError("say what to change with -wait or -timeout")
	case c.given("wait") && (*wait < time.Second || *wait > LongestWait):
		return usageError("-wait must be between 1s and %s", LongestWait)
	case c.given("timeout") && (*timeout < time.Second || *timeout > LongestTimeout):
		return usageError("-timeout must be between 1s and %s", LongestTimeout)
	}
	words := []string{id, strconv.FormatInt(wait.Milliseconds(), 10), strconv.FormatInt(timeout.Milliseconds(), 10)}
	var s JobStatus
	if isLocalJob(id) {
		ans, err := answerJob("job-edit", words)
		if err != nil {
			return err
		}
		s = ans.(JobStatus)
	} else {
		p, err := c.plan(id)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(c.ctx, askTime)
		defer cancel()
		if err := p.ask(ctx, &s, "job-edit", words...); err != nil {
			return err
		}
		s.Host = p.Host
	}
	return c.print(s, func(w io.Writer) { s.describe(w) })
}

// Queued asks the machine a job was sent to how it stands.
func (p Plan) Queued(ctx context.Context, id string) (JobStatus, error) {
	return p.jobStatus(ctx, id)
}
