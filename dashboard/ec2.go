package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/pubhond/rlock/ec2"
	"github.com/pubhond/rlock/history"
)

func (s Server) workerHistory(c ec2.Config) history.Store {
	return history.Store{Dir: filepath.Join(s.Store.Dir, "ec2", c.Account), Now: s.Now, Cache: s.Store.Cache}
}

func (s Server) recordJobs(c ec2.Config, jobs []ec2.JobStatus) error {
	store := s.workerHistory(c)
	since := s.now().Add(-history.Retention)
	prior, err := store.Since(since)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(prior))
	for _, r := range prior {
		seen[r.JobID] = true
	}
	for _, j := range jobs {
		key := j.Batch + "-" + j.Part
		start := time.UnixMilli(int64(math.Round(j.Queued * 1000)))
		if j.Code == nil || seen[key] || start.Before(since) {
			continue
		}
		outcome := history.Failed
		switch *j.Code {
		case 0:
			outcome = history.OK
		case 75:
			if j.Started == 0 {
				outcome = history.GaveUp
			}
		case 130:
			outcome = history.Interrupted
		}
		began := j.Started
		if began == 0 {
			began = j.Ended
		}
		run := history.Run{
			Host: "EC2", JobID: key, Project: j.Project, Worktree: j.Worktree, Name: j.Name, Resource: j.Resource,
			Command: j.Command, Cwd: j.Cwd, Start: start,
			WaitMS: max(0, int64(math.Round(began*1000))-start.UnixMilli()),
			RunMS:  int64(math.Round(j.Seconds * 1000)), ExitCode: *j.Code, Outcome: outcome,
		}
		if err := store.Append(run); err != nil {
			return err
		}
		seen[key] = true
	}
	return nil
}

func (s Server) interruptionHistory(c ec2.Config, status *ec2.Status) error {
	if len(status.Workers) > 0 {
		status.Interruptions = nil
		for i := range status.Workers {
			worker := &status.Workers[i]
			if err := s.interruptionHistory(c, worker); err != nil {
				return err
			}
			status.Interruptions = append(status.Interruptions, worker.Interruptions...)
		}
		return nil
	}
	dir := s.workerHistory(c).Dir
	name := "interruptions.json"
	if status.Name != "" && status.Name != "a" {
		name = "interruptions-" + filepath.Base(status.Name) + ".json"
	}
	file := filepath.Join(dir, name)
	old, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(status.Interruptions) == 0 {
		if len(old) > 0 {
			return json.Unmarshal(old, &status.Interruptions)
		}
		return nil
	}
	data, err := json.Marshal(status.Interruptions)
	if err != nil || bytes.Equal(old, data) {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := os.WriteFile(file+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(file+".tmp", file)
}
