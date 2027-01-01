package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pubhond/rlock/ec2"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
)

// The job commands take the ID of a batch too, so that nobody needs to remember
// where a job went.

const (
	stateUnknown = "unknown"
	listedFresh  = 7 * 24 * time.Hour
	listedAsked  = 10
)

func init() { remote.ExtraJobs = batchJobs }

// batchID picks the ID of a batch out of the words of a job command.
func batchID(args []string) string {
	if len(args) == 0 || !slices.Contains([]string{"status", "logs", "cancel", "collect", "edit"}, args[0]) {
		return ""
	}
	if i := slices.IndexFunc(args[1:], ec2.IsBatch); i >= 0 {
		return args[1+i]
	}
	return ""
}

func loadBatches(target string) (ec2.Config, error) {
	if target == "runpod" {
		return ec2.LoadRunPod(match.GlobalPath())
	}
	return ec2.Load(match.GlobalPath())
}

// findBatch finds where a batch went. Without a record it may only be looked at:
// the ID could be mistyped, and anything else can start a pod, which is paid for.
func findBatch(action, id string) (ec2.Record, ec2.Config, error) {
	r, err := ec2.LoadRecord(match.GlobalPath(), id)
	if errors.Is(err, os.ErrNotExist) {
		if action != "status" && action != "logs" {
			instead := "rlock ec2 " + action + " " + id
			if action == "edit" {
				instead = "rlock job status " + id + " to look at it"
			}
			return r, ec2.Config{}, fmt.Errorf("this machine has no record of batch %s. If an older rlock sent it to EC2, use %s", id, instead)
		}
		// Batches sent before rlock kept records were all on EC2.
		r, err = ec2.Record{ID: id, Target: "ec2"}, nil
	}
	if err != nil {
		return r, ec2.Config{}, err
	}
	c, err := loadBatches(r.Target)
	if _, _, done := r.Collected(); errors.Is(err, ec2.ErrNoWorker) && (r.Lost || done && (action == "status" || action == "collect")) {
		err = nil
	}
	return r, c, err
}

func batchJob(ctx context.Context, args []string) error {
	action, id := args[0], batchID(args)
	fs := flag.NewFlagSet("job "+action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print JSON")
	var tail *int
	var change struct {
		wait            *time.Duration
		cores, memoryMB *int
	}
	switch action {
	case "logs":
		tail = fs.Int("tail", 100, "how many of the last lines to show of each part")
	case "edit":
		change.wait = fs.Duration("wait", 0, "give up after waiting this long, counted from when the batch was sent. At most 72h")
		change.cores = fs.Int("cores", 0, "processor threads that each part needs, for parts that still wait")
		change.memoryMB = fs.Int("memory-mb", 0, "MiB of memory that each part needs, for parts that still wait")
	}
	var words []string
	for rest := args[1:]; ; {
		err := fs.Parse(rest)
		if errors.Is(err, flag.ErrHelp) {
			return remote.HelpError{Flags: fs}
		}
		if err != nil {
			return usageErr("%v. A batch takes fewer flags than other jobs", err)
		}
		if fs.NArg() == 0 {
			break
		}
		words, rest = append(words, fs.Arg(0)), fs.Args()[1:]
	}
	if len(words) != 1 {
		return usageErr("expected one job ID")
	}
	if tail != nil && (*tail < 1 || *tail > 10000) {
		return usageErr("-tail must be between 1 and 10000")
	}
	record, c, err := findBatch(action, id)
	if err != nil {
		return err
	}
	if record.Lost && action != "status" {
		return record.LostError()
	}
	print := func(answer any, text func(io.Writer)) error {
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(answer)
		}
		text(os.Stdout)
		return nil
	}
	describe := func(s remote.JobStatus) error { return print(s, s.Describe) }

	switch action {
	case "status":
		s, err := batchStatus(ctx, c, record)
		if err != nil {
			return err
		}
		return describe(s)
	case "logs":
		return c.Logs(ctx, id, *tail, os.Stdout)
	case "edit":
		e := ec2.Change{Wait: *change.wait, Cores: *change.cores, MemoryMB: *change.memoryMB}
		switch {
		case e == (ec2.Change{}):
			return usageErr("say what to change with -wait, -cores or -memory-mb")
		case e.Wait != 0 && (e.Wait < time.Second || e.Wait > remote.LongestWait) || e.Cores < 0 || e.MemoryMB < 0:
			return usageErr("-wait must be between 1s and %s, and no value below 0", remote.LongestWait)
		}
		state, err := c.Edit(ctx, id, e)
		if err != nil {
			return err
		}
		s := batchFrom(record)
		summarize(&s, record, state)
		return describe(s)
	case "cancel":
		if _, _, done := record.Collected(); done {
			return errors.New("the batch has already finished")
		}
		state, err := c.Cancel(ctx, id)
		if err != nil {
			return err
		}
		for deadline := time.Now().Add(45 * time.Second); !state.Done && time.Now().Before(deadline); {
			time.Sleep(2 * time.Second)
			if state, err = c.Show(ctx, id); err != nil {
				return err
			}
		}
		status := "cancelled"
		if !state.Done {
			status = "cancel requested"
		}
		return print(map[string]any{"job_id": id, "host": record.Target, "status": status, "finished": state.Done}, func(w io.Writer) {
			fmt.Fprintf(w, "%s: %s\n", id, status)
		})
	case "collect":
		s, err := batchStatus(ctx, c, record)
		if err != nil {
			return err
		}
		if s.Status == "queued" || s.Status == "running" {
			return fmt.Errorf("batch %s is still %s, collect it when it has finished, or wait for it with rlock %s collect %s", id, s.Status, record.Target, id)
		}
		root := record.Root
		if root == "" {
			if root, err = os.Getwd(); err != nil {
				return err
			}
		}
		code, _, done := record.Collected()
		if !done || record.Results == "" {
			if code, err = c.Collect(ctx, id, root); err != nil {
				return err
			}
		}
		status := "succeeded"
		if code != 0 {
			status = "failed"
		}
		record.Root = root
		directory := record.Dir()
		return print(map[string]any{"job_id": id, "host": record.Target, "status": status, "exit_code": code, "directory": directory}, func(w io.Writer) {
			fmt.Fprintf(w, "collected %s (%s)\nfiles: %s\n", id, status, directory)
		})
	}
	return usageErr("unknown job command %q", action)
}

func usageErr(format string, a ...any) error {
	return remote.UsageError{Problem: fmt.Sprintf(format, a...)}
}

func batchFrom(r ec2.Record) remote.JobStatus {
	return remote.JobStatus{JobID: r.ID, Host: r.Target, Status: stateUnknown, Detached: true, Project: r.Project, Worktree: r.Worktree, Name: r.Name, Command: r.Command, QueuedAt: r.Queued, WaitLimitSec: r.WaitSec}
}

// batchStatus asks the workers only about batches whose results are not here yet.
func batchStatus(ctx context.Context, c ec2.Config, r ec2.Record) (remote.JobStatus, error) {
	s := batchFrom(r)
	if code, at, ok := r.Collected(); ok {
		s.Status, s.ExitCode, s.FinishedAt = exitState(code, false), &code, at
		return s, nil
	}
	if r.Lost {
		s.Status, s.ErrorSummary = "lost", r.LostError().Error()
		return s, nil
	}
	state, err := c.Show(ctx, r.ID)
	if err != nil {
		return s, err
	}
	summarize(&s, r, state)
	return s, nil
}

func exitState(code int, cancelled bool) string {
	switch {
	case code == 0:
		return "succeeded"
	case code == exitSignal || cancelled:
		return "cancelled"
	}
	return "failed"
}

// summarize makes one status of the states of the parts.
func summarize(s *remote.JobStatus, r ec2.Record, state ec2.State) {
	names := slices.Clone(r.Parts)
	if len(names) == 0 {
		for name := range state.Parts {
			names = append(names, name)
		}
		slices.Sort(names)
	}
	s.Parts = map[string]string{}
	queued, running, done, code := 0, 0, 0, 0
	for _, name := range names {
		part, known := state.Parts[name]
		switch {
		case !known:
			s.Parts[name] = stateUnknown
		case part.State == "done" && part.Code != nil:
			done++
			s.Parts[name] = "exit " + strconv.Itoa(*part.Code)
			if code == 0 {
				code = *part.Code
			}
		case part.State == "running":
			running++
			s.Parts[name] = part.State
		default:
			queued++
			s.Parts[name] = part.State
		}
	}
	s.CancelRequested = state.Cancelled
	if state.Wait > 0 {
		s.WaitLimitSec = state.Wait
	}
	switch {
	case len(names) > 0 && done == len(names):
		s.Status, s.ExitCode = exitState(code, state.Cancelled), &code
		if code == exitTimeout {
			s.ErrorSummary = "a part gave up waiting for its turn, and did not run"
		}
	case queued+running+done < len(names) || len(names) == 0:
		s.Status = stateUnknown
	case running == 0 && done == 0:
		s.Status = "queued"
		if state.Queued > 0 {
			s.GiveUpAt = time.Unix(int64(state.Queued+state.Wait), 0).UTC()
		}
	default:
		s.Status = "running"
	}
	if len(state.Stopped) > 0 {
		s.BlockedReason = fmt.Sprintf("worker %s is stopped, so its parts are not known. %s", strings.Join(state.Stopped, ", "), ec2.WakeHint(r.Target))
	}
	if e := state.ExpectedWait; e != nil && queued > 0 && state.Queued > 0 {
		expected := time.Duration(*e * float64(time.Second))
		s.ExpectedWaitSec = e
		if time.Now().Add(expected).After(time.Unix(int64(state.Queued+state.Wait), 0)) {
			s.Warning = remote.LateWarning(r.ID, expected, time.Duration(state.Wait*float64(time.Second)))
		}
	}
}

// batchJobs adds the batches sent from here to rlock job list. It starts no worker.
func batchJobs(ctx context.Context, limit int, wanted []string) []remote.JobStatus {
	var found []remote.JobStatus
	asked := 0
	configs := map[string]*ec2.Config{}
	for _, r := range ec2.Records(match.GlobalPath()) {
		if len(found) == limit {
			break
		}
		s := batchFrom(r)
		if code, at, ok := r.Collected(); ok {
			s.Status, s.ExitCode, s.FinishedAt = exitState(code, false), &code, at
		} else if r.Lost {
			s.Status, s.ErrorSummary = "lost", r.LostError().Error()
		} else if asked < listedAsked && time.Since(r.Queued) < listedFresh {
			c, loaded := configs[r.Target]
			if !loaded {
				if cfg, err := loadBatches(r.Target); err == nil {
					c = &cfg
				}
				configs[r.Target] = c
			}
			if c != nil {
				asked++
				if now, err := batchStatus(ctx, *c, r); err == nil {
					s = now
				} else {
					s.ErrorSummary = err.Error()
				}
			}
		}
		if len(wanted) == 0 || slices.Contains(wanted, s.Status) {
			found = append(found, s)
		}
	}
	return found
}
