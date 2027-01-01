package ec2

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type member struct {
	name   string
	config Config
	status Status
	err    error
}

var workerName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

func (c Config) members() ([]member, error) {
	pool := []member{{name: "a", config: c}}
	if c.dir == "" || c.Adhoc != nil {
		return pool, nil
	}
	raw, err := os.ReadFile(filepath.Join(c.dir, "pool.json"))
	if errors.Is(err, os.ErrNotExist) {
		return pool, nil
	}
	if err != nil {
		return nil, err
	}
	var settings struct {
		Workers []string `json:"workers"`
	}
	if json.Unmarshal(raw, &settings) != nil || settings.Workers == nil {
		return nil, errors.New("invalid EC2 pool.json")
	}
	seen := map[string]bool{c.Instance: true}
	for _, name := range settings.Workers {
		if !workerName.MatchString(name) || name == "a" {
			return nil, fmt.Errorf("invalid additional worker %q", name)
		}
		peer, err := Load(filepath.Join(c.dir, "workers", name, "config.json"))
		if err != nil {
			return nil, err
		}
		if peer.Account != c.Account || peer.Region != c.Region || peer.Profile != c.Profile || seen[peer.Instance] {
			return nil, fmt.Errorf("worker %s has a duplicate instance or different AWS identity", name)
		}
		seen[peer.Instance] = true
		pool = append(pool, member{name: name, config: peer})
	}
	return pool, nil
}

func inspect(ctx context.Context, pool []member, pricing bool) {
	var wg sync.WaitGroup
	for i := range pool {
		wg.Go(func() {
			m := &pool[i]
			s, err := m.config.workerStatus(ctx)
			if err != nil {
				s.State = "unavailable"
			}
			if pricing {
				m.config.TrackSpotCost(ctx, &s)
			}
			s.Name = m.name
			s.Workers = nil
			for k := range s.Jobs {
				s.Jobs[k].Worker = m.name
			}
			m.status, m.err = s, err
		})
	}
	wg.Wait()
}

func (c Config) Status(ctx context.Context) (Status, error) {
	return c.status(ctx, false)
}

func (c Config) Dashboard(ctx context.Context) (Status, error) {
	return c.status(ctx, true)
}

func (c Config) status(ctx context.Context, pricing bool) (Status, error) {
	pool, err := c.members()
	if err != nil {
		return Status{}, err
	}
	if len(pool) == 1 {
		s, err := c.workerStatus(ctx)
		if pricing {
			c.TrackSpotCost(ctx, &s)
		}
		return s, err
	}
	inspect(ctx, pool, pricing)
	result := Status{State: "stopped", Market: "spot"}
	var total ComputeCost
	var incomplete bool
	for _, m := range pool {
		s := m.status
		result.Jobs = append(result.Jobs, s.Jobs...)
		s.Jobs = nil
		s.Periods = nil
		result.Workers = append(result.Workers, s)
		result.Interruptions = append(result.Interruptions, s.Interruptions...)
		result.Interrupted = result.Interrupted || s.Interrupted
		if s.Compute != nil {
			cost := s.Compute
			if total.Since == 0 || cost.Since < total.Since {
				total.Since = cost.Since
			}
			total.AsOf = max(total.AsOf, cost.AsOf)
			total.Spot += cost.Spot
			total.Seconds += cost.Seconds
			incomplete = incomplete || cost.Partial
		} else if s.State != "stopped" {
			incomplete = true
		}
		if s.State != "running" {
			if result.State != "running" && s.State != "stopped" {
				result.State = s.State
			}
			continue
		}
		result.State = "running"
		result.Running += s.Running
		result.Queued += s.Queued
		result.Slots += s.Slots
		result.Cores += s.Cores
		result.ReservedCores += s.ReservedCores
		result.ReservedMB += s.ReservedMB
		result.CPU += s.CPU * float64(s.Cores)
		result.Used += s.Used
		result.Memory += s.Memory
		result.Free += s.Free
		result.Hourly += s.Hourly
		result.Spend += s.Spend
		result.Observed = max(result.Observed, s.Observed)
	}
	if result.State == "running" {
		result.Interrupted = false
	}
	if result.Cores > 0 {
		result.CPU /= float64(result.Cores)
	}
	if total.Since > 0 {
		total.Partial = incomplete
		result.Compute = &total
	}
	slices.SortStableFunc(result.Jobs, func(a, b JobStatus) int { return cmp.Compare(a.Queued, b.Queued) })
	return result, nil
}

func estimates(job Request) (int, int, string) {
	cpu, ram, res := job.Cores, job.MemoryMB, job.Resource
	cmd := strings.Join(job.Args, " ")
	browser := strings.Contains(cmd, "playwright") || strings.Contains(cmd, "e2e")
	if browser {
		if cpu == 0 {
			cpu = 8
		}
		if ram == 0 {
			ram = 16384
		}
	}
	if res == "" && (browser || strings.Contains(cmd, "docker compose")) {
		res = "host-ports"
	}
	if cpu == 0 {
		cpu = 2
	}
	if ram == 0 {
		ram = 3072
	}
	return cpu, ram, res
}

func plan(pool []member, job Request) map[string][]string {
	type capacity struct {
		free, queued, parallel int
	}
	budgets := make([]capacity, len(pool))
	cpu, ram, res := estimates(job)
	for i, m := range pool {
		st := m.status
		budget := &budgets[i]
		if st.State != "running" {
			continue
		}
		limit := st.Memory - max(1024, st.Memory/16)
		budget.parallel = min(st.Slots, st.Cores/cpu, limit/ram)
		budget.free = max(0, min(st.Slots-st.Running, (st.Cores-st.ReservedCores)/cpu, (limit-max(st.Used, st.ReservedMB))/ram))
		budget.queued = st.Queued
		if res != "" {
			budget.parallel = min(1, budget.parallel)
			budget.free = min(1, budget.free)
			for _, j := range st.Jobs {
				if j.Code == nil && j.Started > 0 && j.Resource == res {
					budget.free = 0
				}
			}
		}
	}
	assignment := map[string][]string{}
	for _, part := range job.Parts {
		best := -1
		for i, b := range budgets {
			if b.free <= 0 {
				continue
			}
			if best < 0 || b.free > budgets[best].free {
				best = i
			}
		}
		if best < 0 {
			for i, b := range budgets {
				if b.parallel > 0 && (best < 0 || b.queued*budgets[best].parallel < budgets[best].queued*b.parallel) {
					best = i
				}
			}
		}
		if best < 0 {
			return nil
		}
		b := &budgets[best]
		if b.free > 0 {
			b.free--
		} else {
			b.queued++
		}
		name := pool[best].name
		assignment[name] = append(assignment[name], part)
	}
	return assignment
}

func (c Config) targets(ctx context.Context, root string, job Request) ([]member, map[string][]string, error) {
	pool, err := c.members()
	if err != nil {
		return nil, nil, err
	}
	pool = slices.DeleteFunc(pool, func(m member) bool {
		return !m.config.Approves(root) || job.Worker != "" && job.Worker != m.name
	})
	if len(pool) == 0 {
		return nil, nil, errors.New("unknown worker or checkout not enabled for this worker")
	}
	if len(pool) == 1 {
		return pool, map[string][]string{pool[0].name: job.Parts}, nil
	}
	probe, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	inspect(probe, pool, false)
	if assignment := plan(pool, job); len(assignment) > 0 {
		return pool, assignment, nil
	}
	reason := errors.New("no EC2 worker available for the requested capacity")
	for _, m := range pool {
		if m.err != nil {
			reason = errors.Join(reason, fmt.Errorf("worker %s: %w", m.name, m.err))
		} else if m.status.State == "stopped" {
			reason = errors.Join(reason, fmt.Errorf("worker %s is stopped, and only rlock ec2 start wakes it: %w", m.name, ErrNoWorker))
		}
	}
	return nil, nil, reason
}

func (c Config) saveRoute(key string, assignment map[string][]string) error {
	if len(assignment) == 1 && len(assignment["a"]) > 0 {
		return nil
	}
	dir := filepath.Join(c.dir, "routes")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(assignment)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, key+".json")
	if err = os.WriteFile(path+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (c Config) owners(pool []member, key string) ([]member, error) {
	raw, err := os.ReadFile(filepath.Join(c.dir, "routes", key+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return pool[:1], nil
	}
	if err != nil {
		return nil, err
	}
	var route map[string][]string
	if json.Unmarshal(raw, &route) != nil || len(route) == 0 {
		return nil, errors.New("invalid batch route")
	}
	var owners []member
	for _, m := range pool {
		if len(route[m.name]) > 0 {
			owners = append(owners, m)
		}
	}
	if len(owners) != len(route) {
		return nil, errors.New("batch belongs to an unconfigured EC2 worker")
	}
	return owners, nil
}

func (c Config) collectPool(ctx context.Context, connections map[string]connection, key, root string) (int, error) {
	record, err := LoadRecord(c.global(), key)
	if err != nil {
		record = Record{ID: key, Root: root}
	}
	dst := record.Dir()
	if err := os.MkdirAll(dst, 0700); err != nil {
		return 125, err
	}
	if len(connections) == 0 {
		return 125, errors.New("no assigned workers")
	}
	var wg sync.WaitGroup
	type outcome struct {
		code int
		err  error
	}
	results := make([]outcome, len(connections))
	var names []string
	for name := range connections {
		names = append(names, name)
	}
	slices.Sort(names)
	for i, name := range names {
		conn := connections[name]
		result := &results[i]
		wg.Go(func() {
			result.code, result.err = conn.collect(ctx, name, key, dst)
			if result.err != nil {
				result.err = fmt.Errorf("worker %s: %w", name, result.err)
			}
		})
	}
	wg.Wait()
	code := 0
	if now, err := LoadRecord(c.global(), key); err == nil && now.Lost {
		return 125, now.LostError()
	}
	for _, r := range results {
		if saved, _, ok := record.Collected(); r.err != nil && c.Adhoc != nil && ok {
			fmt.Fprintln(os.Stderr, "[rlock] results in", dst)
			return saved, nil
		}
		if r.err != nil && c.gone(ctx) {
			return 125, errors.Join(c.markLost(record), record.LostError())
		}
		if r.err != nil {
			return 125, r.err
		}
		if code == 0 {
			code = r.code
		}
	}
	data, err := json.Marshal(struct {
		Code int `json:"code"`
	}{code})
	if err != nil {
		return 125, err
	}
	if err = os.WriteFile(filepath.Join(dst, "done.json"), data, 0600); err != nil {
		return 125, err
	}
	fmt.Fprintln(os.Stderr, "[rlock] results in", dst)
	return code, nil
}

func manage(ctx context.Context, m member, action string) (int, error) {
	m.config.mayStart = action == "start"
	conn, state, err := m.config.connect(ctx, m.config.mayStart)
	if err != nil {
		return 125, err
	}
	if action == "stop" && state != "stopped" {
		if state != "running" {
			return 125, fmt.Errorf("worker %s is %s", m.name, state)
		}
		cmd := exec.CommandContext(ctx, "ssh", slices.Concat(conn.options, []string{conn.host, "python3", "-"})...)
		cmd.Stdin = strings.NewReader(stopScript)
		if err = command(cmd); err != nil {
			return 125, err
		}
		state = "stopping"
	}
	if m.config.pod != nil {
		fmt.Println("runpod ·", state)
		return 0, nil
	}
	fmt.Printf("EC2 %s · %s\n", m.name, state)
	return 0, nil
}

const stopScript = `
import fcntl, json, subprocess, time
from pathlib import Path
root=Path.home()/"queue"
with (root/"lock").open("a") as lock, (root/"transfer").open("a") as transfer:
    fcntl.flock(lock,fcntl.LOCK_EX)
    try:
        fcntl.flock(transfer,fcntl.LOCK_EX|fcntl.LOCK_NB)
    except BlockingIOError:
        raise SystemExit("worker has an active transfer")
    status=json.loads(subprocess.check_output(["/usr/local/bin/rlock-worker","status"]))
    if status["running"] or status["queued"] or any(not (p/"results/done.json").exists() for p in (root/"jobs").iterdir()):
        raise SystemExit("worker has unfinished jobs")
    if any(time.time()-p.stat().st_mtime<600 for p in (root/"incoming").iterdir()):
        raise SystemExit("worker is receiving a batch")
    marker=root/"stopping"
    marker.touch()
    try:
        subprocess.run(["sudo","-n","/usr/bin/systemctl","poweroff"],check=True)
    except subprocess.CalledProcessError:
        marker.unlink()
        raise
`
