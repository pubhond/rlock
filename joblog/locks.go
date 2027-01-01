package joblog

import (
	"errors"
	"fmt"
	"slices"
	"syscall"

	"github.com/pubhond/rlock/lock"
)

const unrecorded = "unrecorded"

func Live(dir, locks string) ([]Job, error) {
	jobs, err := all(dir, locks)
	return slices.DeleteFunc(jobs, func(job Job) bool { return job.Done || job.Lost }), err
}

func all(dir, locks string) ([]Job, error) {
	states, err := lock.List(locks)
	if err != nil {
		return nil, err
	}
	jobs, err := List(dir)
	if err != nil {
		return nil, err
	}
	known := map[int]bool{0: true}
	for _, job := range jobs {
		known[job.PID] = true
	}
	add := func(infos []lock.Info, running bool) {
		for _, info := range infos {
			if info.Logged || known[info.PID] {
				continue
			}
			known[info.PID] = true
			jobs = append(jobs, Job{
				ID:       fmt.Sprintf("%s-%d", unrecorded, info.PID),
				PID:      info.PID,
				Project:  info.Project,
				Worktree: info.Worktree,
				Command:  info.Command,
				Blind:    unrecorded,
				Running:  running,
				Place:    Here(),
				Started:  info.Since,
			})
		}
	}
	for _, state := range states {
		add(state.Running(), true)
		add(state.Light, true)
	}
	for _, state := range states {
		add(state.Queue, false)
	}
	return jobs, nil
}

func exited(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
