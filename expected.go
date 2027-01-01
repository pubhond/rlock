package main

import (
	"cmp"
	"os"
	"time"

	"github.com/pubhond/rlock/fastlane"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
)

func init() { remote.Estimate = estimateJob }

// estimateJob guesses when a queued job gets its turn, from what runs and waits
// now and how long such commands took before. pid is the process of the job, so
// that only the runs ahead of it count; 0 means that it is not queued yet.
func estimateJob(s remote.JobStatus, pid int) (time.Duration, int, bool) {
	res, err := lock.Open(lock.DefaultRoot(), match.DefaultResource)
	if err != nil {
		return 0, 0, false
	}
	cfg, _ := match.Load(match.GlobalPath(), "")
	past, err := historyStore().Since(time.Now().Add(-history.Retention))
	if err != nil {
		return 0, 0, false
	}
	index := fastlane.NewIndex(past, cfg.Isolated)
	state := res.State()
	return expectedWait(state, max(1, cfg.Jobs), cmp.Or(pid, os.Getpid()), index.Longest)
}

// expectedWait shares the time left of the running runs and the whole time of
// the ones ahead over the runs that can go at once. It is rough on purpose: it
// only has to tell hours from minutes.
func expectedWait(state lock.State, jobs, pid int, longest func(project, command string) time.Duration) (time.Duration, int, bool) {
	took := func(i lock.Info) time.Duration {
		if i.ExpectMS > 0 {
			return time.Duration(i.ExpectMS) * time.Millisecond
		}
		return longest(i.Project, i.Command)
	}
	var total time.Duration
	known, unknown := 0, 0
	running := state.Running()
	for _, i := range running {
		if d := took(i); d > 0 {
			total += max(0, d-i.Age())
			known++
		} else {
			unknown++
		}
	}
	ahead := 0
	for _, i := range state.Queue {
		if i.PID == pid {
			break
		}
		ahead++
		if d := took(i); d > 0 {
			total += d
			known++
		} else {
			unknown++
		}
	}
	if len(running) < jobs && ahead == 0 {
		return 0, 0, true // a place is free
	}
	if known == 0 {
		return 0, 0, false
	}
	return total / time.Duration(jobs), unknown, true
}

// outlook tells how long a job that is about to queue on this machine should wait.
func outlook(id string, wait time.Duration, gpu int) remote.JobStatus {
	s := remote.JobStatus{JobID: id, WaitLimitSec: wait.Seconds()}
	if gpu != 0 {
		return s // GPU jobs have a queue of their own
	}
	expected, _, ok := estimateJob(s, 0)
	if !ok {
		return s
	}
	seconds := expected.Round(time.Second).Seconds()
	s.ExpectedWaitSec = &seconds
	if expected > wait {
		s.Warning = remote.LateWarning(id, expected, wait)
	}
	return s
}
