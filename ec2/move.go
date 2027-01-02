package ec2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/pubhond/rlock/remote"
)

const (
	startWait   = 5 * time.Minute
	fetchTries  = 5
	codeNoTurn  = 75
	codeBroken  = 125
	codeStopped = 130
)

var (
	ErrStays      = errors.New("the job stays on this machine")
	errStillThere = errors.New("the EC2 worker still exists")
	ErrBack       = errors.New("the job comes back from the EC2 worker")
)

type Worker struct {
	Config
	Retry  time.Duration
	Settle time.Duration
	Doubt  time.Duration
	conn   connection
}

type Move struct {
	Carry    *remote.Carry
	Need     Need
	Command  string
	Project  string
	Worktree string
	Again    string
	Reads    bool
}

type Sent struct {
	worker *Worker
	carry  *remote.Carry
	record Record
	stage  string
	home   string
}

type carried struct {
	Request
	Carried bool `json:"carried"`
}

func Running(global string, now time.Time) (*Worker, bool) {
	c, err := Load(global)
	if err != nil || c.Adhoc == nil || c.closing(now) != nil {
		return nil, false
	}
	s, err := loadState(c.dir)
	if err != nil || s == nil || s.IP == "" {
		return nil, false
	}
	return &Worker{Config: c, Retry: 10 * time.Second, Settle: 2 * time.Minute, Doubt: 5 * time.Minute, conn: c.reach(s.IP)}, true
}

func (w *Worker) Send(ctx context.Context, m Move) (*Sent, error) {
	stage, err := os.MkdirTemp("", "rlock-ec2-")
	if err != nil {
		return nil, stays(err)
	}
	id := newID()
	s := &Sent{worker: w, carry: m.Carry, stage: stage, home: "/run/rlock-work/job-" + id}
	if err := s.send(ctx, id, m); err != nil {
		s.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, stays(err)
	}
	return s, nil
}

func stays(err error) error { return fmt.Errorf("%w: %w", ErrStays, err) }

func (s *Sent) send(ctx context.Context, id string, m Move) error {
	w := s.worker
	if err := remote.CheckRsync(); err != nil {
		return err
	}
	load, err := m.Carry.Load(ctx, s.stage, s.home)
	if err != nil {
		return err
	}
	if load.Env == nil {
		load.Env = map[string]string{}
	}
	modules, err := m.Carry.Packages(filepath.Join(s.stage, "root"), uploaded(id), load.Env)
	if err := errors.Join(err, w.noteModules(modules)); err != nil {
		return err
	}
	root := m.Carry.Root()
	snapshot := fmt.Sprintf("%x", sha256.Sum256([]byte(root)))[:24]
	opt := Options{Cores: m.Need.Cores, MemoryMB: m.Need.MemoryMB}
	if m.Need.Ports {
		opt.Resource = hostPorts
	}
	job, err := json.Marshal(carried{
		Request: Request{Options: opt, Snapshot: snapshot, Args: load.Args, Parts: []string{"main"}, Wait: startWait.Seconds(), Cwd: load.Cwd, Project: m.Project, Worktree: m.Worktree, Env: load.Env},
		Carried: true,
	})
	if err != nil {
		return err
	}
	if err := sweepResults(ResultsDir(), time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] could not remove old EC2 results:", err)
	}
	if err := said(w.conn.ssh(ctx, "begin", id, snapshot)); err != nil {
		return err
	}
	if err := w.conn.sync(ctx, s.stage, "incoming/"+id, true); err != nil {
		return errors.Join(fmt.Errorf("the upload failed: %w", err), w.withdraw(ctx, id, 0))
	}
	s.record = Record{ID: id, Target: "ec2", Project: m.Project, Worktree: m.Worktree, Root: root, Command: m.Command, Parts: []string{"main"}, Queued: time.Now().UTC(), WaitSec: startWait.Seconds(), Results: filepath.Join(ResultsDir(), id), Again: m.Again, Moved: true, Reads: m.Reads}
	if err := w.saveRecord(s.record); err != nil {
		return errors.Join(err, w.withdraw(ctx, id, 0))
	}
	submit := w.conn.ssh(ctx, "submit", id)
	submit.Stdin = bytes.NewReader(job)
	err = said(submit)
	if err == nil {
		return nil
	}
	if !w.turnedAway(err) {
		err = errors.Join(err, w.withdraw(ctx, id, w.Settle))
	}
	return errors.Join(err, w.dropRecord(id))
}

func said(cmd *exec.Cmd) error {
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func (w *Worker) withdraw(ctx context.Context, id string, patience time.Duration) error {
	ctx = context.WithoutCancel(ctx)
	for deadline := time.Now().Add(patience); ; {
		limited, cancel := context.WithTimeout(ctx, answerLimit)
		_, err := w.conn.ask(limited, "withdraw", id)
		cancel()
		if err == nil || time.Now().After(deadline) || w.isGone(ctx) == nil {
			return err
		}
		time.Sleep(w.Retry)
	}
}

func (w *Worker) isGone(ctx context.Context) error {
	if time.Now().After(w.Adhoc.Until) {
		return nil
	}
	vm, err := w.instance(ctx)
	if err == nil && !vm.isGone() {
		return errStillThere
	}
	return err
}

func (w *Worker) SameRoot(root string, reads bool) bool {
	return slices.ContainsFunc(Records(w.global()), func(r Record) bool {
		_, _, done := r.Collected()
		return r.Moved && !r.Lost && !done && r.Root == root && !(r.Reads && reads)
	})
}

func (s *Sent) ID() string { return s.record.ID }

func (s *Sent) Close() { os.RemoveAll(s.stage) }

func (s *Sent) Attend(ctx context.Context, out io.Writer) (int, error) {
	shown := s.carry.Output(out, s.home)
	code, err := s.follow(ctx, shown)
	shown.Flush()
	id := s.record.ID
	if ctx.Err() != nil {
		return codeStopped, errors.Join(ctx.Err(), s.worker.withdraw(ctx, id, 0), s.finish(codeStopped))
	}
	if errors.Is(err, ErrBack) {
		return codeBroken, errors.Join(err, s.worker.dropRecord(id), os.RemoveAll(s.record.Dir()))
	}
	if err != nil {
		return codeBroken, err
	}
	return code, errors.Join(s.bringBack(ctx), s.finish(code))
}

func (s *Sent) follow(ctx context.Context, shown io.Writer) (int, error) {
	seen, failed := int64(0), 0
	var lost time.Time
	told := false
	for {
		all, shownBefore := &skipper{to: shown, skip: seen}, seen
		cmd := s.worker.conn.ssh(ctx, "follow", s.record.ID)
		cmd.Stdout, cmd.WaitDelay = all, time.Second
		err := cmd.Run()
		seen = max(seen, all.total)
		if err == nil {
			code, fetched := s.fetch(ctx)
			if fetched == nil {
				return code, s.returns(ctx, code)
			}
			if failed++; failed == fetchTries {
				return codeBroken, fmt.Errorf("the job ended on EC2, but its results could not be copied: %w", fetched)
			}
		}
		if ctx.Err() != nil {
			return codeStopped, ctx.Err()
		}
		if code, _, ok := s.record.Collected(); ok {
			return code, s.returns(ctx, code)
		}
		gone := s.worker.isGone(ctx)
		if s.lost() || gone == nil {
			return codeBroken, fmt.Errorf("%w: the worker is gone", ErrBack)
		}
		if now := time.Now(); lost.IsZero() || all.total > 0 && seen > shownBefore {
			lost, told = now, false
		}
		if since := time.Since(lost); since >= s.worker.Doubt/5 && !told {
			told = true
			fmt.Fprintln(os.Stderr, "[rlock] lost the connection to the EC2 worker, and trying again")
		} else if since >= s.worker.Doubt && signedOut(gone) {
			return codeBroken, fmt.Errorf("%w: it does not answer, and you are signed out of AWS, so rlock cannot tell whether it still exists. To sign in: %s", ErrBack, signIn(gone, s.worker.Profile))
		}
		select {
		case <-ctx.Done():
			return codeStopped, ctx.Err()
		case <-time.After(s.worker.Retry):
		}
	}
}

func (s *Sent) fetch(ctx context.Context) (int, error) {
	code, err := s.worker.conn.exitCode(ctx, s.record.ID)
	if err != nil {
		return code, err
	}
	if err := os.MkdirAll(s.record.Dir(), 0700); err != nil {
		return code, err
	}
	return code, s.worker.conn.results(ctx, s.record.ID, s.record.ID, s.record.Dir())
}

func (s *Sent) returns(ctx context.Context, code int) error {
	switch {
	case code == codeStopped:
		if s.removed(ctx) {
			return fmt.Errorf("%w: the worker is being removed", ErrBack)
		}
	case !s.neverRan():
	case code == codeNoTurn:
		return fmt.Errorf("%w: it did not start there", ErrBack)
	default:
		return fmt.Errorf("%w: the worker could not run it", ErrBack)
	}
	return nil
}

func (s *Sent) neverRan() bool {
	data, err := os.ReadFile(filepath.Join(s.record.Dir(), "main", "result.json"))
	var result struct {
		Seconds *float64 `json:"seconds"`
	}
	return err == nil && json.Unmarshal(data, &result) == nil && result.Seconds != nil && *result.Seconds == 0
}

func (s *Sent) lost() bool {
	r, err := LoadRecord(s.worker.global(), s.record.ID)
	return err == nil && r.Lost
}

func (s *Sent) removed(ctx context.Context) bool {
	if kept, err := loadState(s.worker.dir); s.lost() || err == nil && (kept == nil || kept.Phase != phaseReady) {
		return true
	}
	room, err := s.worker.Room(ctx)
	return err == nil && room.Draining || err != nil && s.worker.isGone(ctx) == nil
}

func (s *Sent) bringBack(ctx context.Context) error {
	dir := filepath.Join(s.record.Dir(), "main")
	data, err := os.ReadFile(filepath.Join(dir, "changes.json"))
	if err != nil {
		return fmt.Errorf("the worker does not say which files the job changed: %w", err)
	}
	var said struct {
		remote.Changes
		Omitted string `json:"omitted"`
	}
	if err := json.Unmarshal(data, &said); err != nil {
		return fmt.Errorf("invalid list of changed files: %w", err)
	}
	if said.Omitted != "" {
		return fmt.Errorf("no files of the job were copied back: %s", said.Omitted)
	}
	returned := filepath.Join(dir, "returned")
	back := remote.Return{Files: returned, Sent: s.stage, Home: s.home, Keep: filepath.Join(dir, "kept"), Changes: said.Changes}
	if err := s.carry.Return(ctx, back); err != nil {
		return err
	}
	return os.RemoveAll(returned)
}

func (s *Sent) finish(code int) error {
	if err := os.MkdirAll(s.record.Dir(), 0700); err != nil {
		return err
	}
	return writeJSON(filepath.Join(s.record.Dir(), "done.json"), map[string]int{"code": code})
}

type skipper struct {
	to    io.Writer
	skip  int64
	total int64
}

func (s *skipper) Write(p []byte) (int, error) {
	fresh := p[min(int64(len(p)), max(0, s.skip-s.total)):]
	s.total += int64(len(p))
	if _, err := s.to.Write(fresh); err != nil {
		return 0, err
	}
	return len(p), nil
}
