package ec2

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/remote"
)

var randomEnd = regexp.MustCompile(`\.[A-Za-z0-9]{6,12}$`)

type Options struct {
	Worker   string        `json:"-"`
	Resource string        `json:"resource,omitempty"`
	Cores    int           `json:"cores"`
	MemoryMB int           `json:"memory_mb"`
	Parts    string        `json:"-"`
	Inputs   string        `json:"-"`
	Wait     time.Duration `json:"-"`
	Detach   bool          `json:"-"`
	Project  string        `json:"-"`
	Worktree string        `json:"-"`
}

type Request struct {
	Options
	Snapshot string   `json:"snapshot"`
	Movable  bool     `json:"movable,omitempty"`
	Args     []string `json:"args"`
	Parts    []string `json:"parts"`
	Wait     float64  `json:"wait"`
	Cwd      string   `json:"cwd"`
	Project  string   `json:"project"`
	Worktree string   `json:"worktree,omitempty"`
	Name     string   `json:"name,omitempty"`

	Env map[string]string `json:"env,omitempty"`
}

func nameOf(inputs string) string {
	if inputs == "" {
		return ""
	}
	dir, err := filepath.Abs(inputs)
	if err != nil {
		return ""
	}
	name := filepath.Base(dir)
	if end := randomEnd.FindString(name); strings.ToLower(end) != end || strings.ContainsAny(end, "0123456789") {
		name = strings.TrimSuffix(name, end)
	}
	return name
}

func (c Config) Run(ctx context.Context, cwd string, args []string, opt Options) (int, error) {
	if opt.Cores < 0 || opt.MemoryMB < 0 || opt.Wait <= 0 {
		return 2, errors.New("invalid EC2 resource or queue time")
	}
	parts, inputs := opt.Parts, opt.Inputs
	var root string
	for dir := cwd; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			root = dir
			break
		}
	}
	if root == "" || !c.Approves(root) {
		return 2, fmt.Errorf("checkout is not enabled in %s.json", c.Name())
	}
	if err := c.closing(time.Now()); err != nil {
		return 2, err
	}
	if err := remote.CheckRsync(); err != nil {
		return 2, err
	}
	rel, err := filepath.Rel(root, cwd)
	if err != nil {
		return 2, err
	}
	if parts == "" {
		parts = "main"
	}
	snapshot := fmt.Sprintf("%x", sha256.Sum256([]byte(root)))[:24]
	job := Request{Snapshot: snapshot, Options: opt, Args: args, Parts: strings.Split(parts, ","), Wait: opt.Wait.Seconds(), Cwd: rel, Project: lock.Printable(cmp.Or(opt.Project, filepath.Base(root)), 80), Worktree: lock.Printable(opt.Worktree, 80), Name: nameOf(inputs)}
	valid := regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	for i, part := range job.Parts {
		if !valid.MatchString(part) || slices.Contains(job.Parts[:i], part) {
			return 2, errors.New("expected distinct alphanumeric part names with optional _ or -")
		}
	}
	source, err := remote.Uploads(filepath.Join(filepath.Dir(c.dir), "remote.json"), root)
	if err != nil && (c.pod == nil || !errors.Is(err, remote.ErrNoEntry)) {
		return 2, err
	}
	source.Exclude = slices.Concat(remote.AgentFolders, source.Exclude)
	stage, err := os.MkdirTemp("", "rlock-ec2-")
	if err != nil {
		return 125, err
	}
	defer os.RemoveAll(stage)
	src := filepath.Join(stage, "src")
	if err = os.Mkdir(src, 0700); err != nil {
		return 125, err
	}
	if err = source.Snapshot(ctx, root, src); err != nil {
		return 125, err
	}
	if inputs != "" {
		if err = remote.CopyInputs(inputs, filepath.Join(stage, "input")); err != nil {
			return 2, err
		}
	}
	key := newID()
	if c.pod == nil {
		job.Env = map[string]string{}
		modules, err := source.Packages(root, filepath.Join(stage, "root"), uploaded(key), job.Env)
		if err := errors.Join(err, c.noteModules(modules)); err != nil {
			return 2, err
		}
	} else {
		c.pod.mayCreate, c.pod.newWork = true, true
		if limit := time.Duration(c.pod.MaxHours * float64(time.Hour)); opt.Wait > limit {
			fmt.Fprintf(os.Stderr, "[rlock] the pod stops %s after the last submission (max_hours), sooner than this batch gives up. What has not run by then runs when the pod is next started.\n", limit)
		}
	}
	pool, assignment, err := c.targets(ctx, root, job)
	if err != nil {
		return 125, err
	}
	job.Movable = opt.Detach && opt.Worker == "" && len(job.Parts) > 1 && len(pool) > 1
	connections := map[string]connection{}
	for _, m := range pool {
		if len(assignment[m.name]) == 0 {
			continue
		}
		conn, _, err := m.config.connect(ctx, true)
		if err != nil {
			return 125, fmt.Errorf("worker %s: %w", m.name, err)
		}
		if err = command(conn.ssh(ctx, "begin", key, snapshot)); m.config.turnedAway(err) {
			return 2, m.config.closed()
		}
		if err != nil {
			return 125, err
		}
		if err = conn.sync(ctx, stage, "incoming/"+key, true); err != nil {
			return 125, err
		}
		connections[m.name] = conn
	}
	if err = c.saveRoute(key, assignment); err != nil {
		return 125, err
	}
	if c.pod == nil {
		if err := sweepResults(ResultsDir(), time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "[rlock] could not remove old EC2 results:", err)
		}
	}
	record := Record{ID: key, Target: c.Name(), Project: job.Project, Worktree: job.Worktree, Name: job.Name, Root: root, Command: strings.Join(args, " "), Parts: job.Parts, Queued: time.Now().UTC(), WaitSec: job.Wait, Again: again(c.Name(), cwd, args, opt)}
	if c.pod == nil {
		record.Results = filepath.Join(ResultsDir(), key)
	}
	if err = c.saveRecord(record); err != nil {
		return 125, err
	}
	fmt.Fprintln(os.Stderr, "[rlock] recover with rlock", c.Name(), "collect", key)
	for _, m := range pool {
		conn, ok := connections[m.name]
		if !ok {
			continue
		}
		job.Parts = assignment[m.name]
		data, err := json.Marshal(job)
		if err != nil {
			return 2, err
		}
		cmd := conn.ssh(ctx, "submit", key)
		cmd.Stdin = bytes.NewReader(data)
		fmt.Fprintf(os.Stderr, "[rlock] %s %s · %d parts\n", c.Name(), m.name, len(job.Parts))
		if err = command(cmd); m.config.turnedAway(err) {
			return 2, errors.Join(m.config.closed(), c.dropRecord(key))
		}
		if err != nil {
			return 125, fmt.Errorf("submission to %s unconfirmed, check batch %s before retrying: %w", m.name, key, err)
		}
	}
	c.warnLate(ctx, key, opt.Wait)
	if opt.Detach {
		fmt.Println(key)
		return 0, nil
	}
	return c.collectPool(ctx, connections, key, root)
}

func (c Config) Command(ctx context.Context, args []string) (int, error) {
	if slices.Equal(args, []string{"status"}) {
		s, err := c.Status(ctx)
		if err != nil {
			return 125, err
		}
		return 0, json.NewEncoder(os.Stdout).Encode(s)
	}
	pool, err := c.members()
	if err != nil {
		return 125, err
	}
	if c.pod != nil {
		switch {
		case slices.Equal(args, []string{"start"}):
			c.pod.mayCreate = true
			return manage(ctx, pool[0], "start")
		case slices.Equal(args, []string{"stop"}):
			state, err := c.stopPod(ctx)
			if err != nil {
				return 125, err
			}
			fmt.Println("runpod ·", state)
			return 0, nil
		case len(args) > 0 && args[0] == "delete":
			if err := c.deletePod(ctx, slices.Equal(args[1:], []string{"-force"})); err != nil {
				return 125, err
			}
			fmt.Println("runpod · deleted")
			return 0, nil
		case len(args) == 0 || !slices.Contains([]string{"list", "collect", "cancel"}, args[0]):
			return 2, errors.New("usage: rlock runpod status | list | collect <id> | cancel <id> | start | stop | delete -force")
		}
	}
	if len(args) == 2 && args[0] == "cancel" {
		if _, err := c.Cancel(ctx, args[1]); err != nil {
			return 125, err
		}
		fmt.Println(args[1] + ": cancellation requested")
		return 0, nil
	}
	if slices.Equal(args, []string{"balance"}) {
		return c.balance(ctx, pool)
	}
	if slices.Equal(args, []string{"list"}) {
		for _, m := range pool {
			conn, state, err := m.config.connect(ctx, false)
			if err != nil {
				return 125, err
			}
			if len(pool) > 1 {
				fmt.Printf("EC2 %s · %s\n", m.name, state)
			}
			if conn.host == "" {
				if c.pod != nil {
					fmt.Println("runpod ·", state)
				}
				continue
			}
			if err = command(conn.ssh(ctx, "list")); err != nil {
				return 125, err
			}
		}
		return 0, nil
	}
	if len(args) == 2 && (args[0] == "start" || args[0] == "stop") {
		if c.Adhoc != nil {
			return 2, errors.New("this worker came with rlock ec2 up. rlock ec2 down collects its results and removes it")
		}
		for _, m := range pool {
			if m.name == args[1] {
				return manage(ctx, m, args[0])
			}
		}
		return 2, errors.New("unknown EC2 worker")
	}
	if len(args) != 2 || args[0] != "collect" || !regexp.MustCompile(`^[0-9a-f]{24}$`).MatchString(args[1]) {
		return 2, errors.New("usage: rlock ec2 status | list | balance | collect <id> | cancel <id> | start <worker> | stop <worker>")
	}
	if code, ok, err := Saved(c.global(), args[1]); ok {
		return code, err
	}
	if err := c.freezeRoute(args[1]); err != nil {
		return 125, err
	}
	owners, err := c.owners(pool, args[1])
	if err != nil {
		return 125, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 125, err
	}
	connections := map[string]connection{}
	for _, m := range owners {
		conn, _, err := m.config.connect(ctx, true)
		if err != nil {
			return 125, err
		}
		connections[m.name] = conn
	}
	return c.collectPool(ctx, connections, args[1], cwd)
}

func command(cmd *exec.Cmd) error {
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func (c connection) collect(ctx context.Context, worker, key, dst string) (int, error) {
	if err := command(c.ssh(ctx, "follow", key)); err != nil {
		return 125, fmt.Errorf("follow interrupted, retry rlock ec2 collect %s: %w", key, err)
	}
	if err := c.results(ctx, key+"-"+worker, key, dst); err != nil {
		return 125, err
	}
	return c.exitCode(ctx, key)
}

func (c connection) exitCode(ctx context.Context, key string) (int, error) {
	data, err := output(exec.CommandContext(ctx, "ssh", slices.Concat(c.options, []string{c.host, "cat", "queue/jobs/" + key + "/results/done.json"})...))
	if err != nil {
		return 125, err
	}
	var result struct {
		Code *int `json:"code"`
	}
	if json.Unmarshal(data, &result) != nil || result.Code == nil {
		return 125, errors.New("invalid completion record")
	}
	return *result.Code, nil
}

// warnLate says when a batch is likely to give up before its turn comes, so
// that whoever sent it can still change its wait.
func (c Config) warnLate(ctx context.Context, id string, wait time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	s, err := c.Show(ctx, id)
	if err != nil || s.ExpectedWait == nil {
		return
	}
	if expected := time.Duration(*s.ExpectedWait * float64(time.Second)); expected > wait {
		fmt.Fprintln(os.Stderr, "[rlock]", remote.LateWarning(id, expected, wait))
	}
}
