package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/joblog"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/mcp"
	"github.com/pubhond/rlock/remote"
)

// Everything in this file applies only to runs with one of the flags of
// managedRun, and to the commands job, gpu, images and mcp.

const (
	defaultTimeout = time.Hour
	longestTimeout = 24 * time.Hour
	detachedWait   = 24 * time.Hour
	exitExpired    = 124
	leftPatience   = 10 * time.Minute
	gpuResource    = "gpu"
)

var (
	errExpired = errors.New("it ran longer than its timeout")
	errStopped = errors.New("it was interrupted")
	envName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

type managedRun struct {
	remote.Job
	used bool
}

func (m *managedRun) register(fs *flag.FlagSet) {
	fs.BoolVar(&m.Detach, "detach", false, "send the command as a job, print its ID and return at once")
	fs.DurationVar(&m.Timeout, "timeout", 0, "stop the command after this long, at most 24h")
	fs.StringVar(&m.Image, "image", "", "run in a container of this image: a name from worker.json or a full image name")
	fs.StringVar(&m.Engine, "engine", "", "podman or docker (default from worker.json, else the one that is installed)")
	fs.StringVar(&m.ShmSize, "shm-size", "", "shared memory of the container, such as 2g (default 8g with a GPU)")
	fs.Func("gpu", "how many GPUs it needs: a number, all or none", func(s string) (err error) {
		switch s {
		case "none":
			m.GPU = 0
		case "all":
			m.GPU = lock.AllGPUs
		default:
			if m.GPU, err = strconv.Atoi(s); err != nil || m.GPU < 0 {
				return errors.New("expected a number, all or none")
			}
		}
		return nil
	})
	fs.Func("cache-mounts", "folders named in worker.json that the container sees as /cache/<name>, separated by commas", func(s string) error {
		m.Caches = append(m.Caches, strings.Split(s, ",")...)
		return nil
	})
	fs.Func("env", "NAME=value for the command. May be repeated. The process list shows it, so pass no secrets", func(s string) error {
		name, value, ok := strings.Cut(s, "=")
		if !ok || !envName.MatchString(name) || strings.HasPrefix(name, "RLOCK_") {
			return errors.New("expected NAME=value, and not a name that starts with RLOCK_")
		}
		if m.Vars == nil {
			m.Vars = map[string]string{}
		}
		m.Vars[name] = value
		return nil
	})
	fs.Func("tag", "a label that rlock job status shows. May be repeated", func(s string) error {
		m.Tags = append(m.Tags, s)
		return nil
	})
}

// allowed refuses the flags of a part of rlock that is off.
func (m *managedRun) allowed(on remote.Enabled) error {
	switch {
	case (m.Detach || len(m.Tags) > 0) && !on.Detach:
		return offError("detached jobs are", "detach")
	case m.Image != "" && !on.Containers:
		return offError("container jobs are", "containers")
	case m.GPU != 0 && !on.GPU:
		return offError("GPU jobs are", "gpu")
	}
	return nil
}

// settle checks the flags after parsing. It changes nothing for a run without them.
func (m *managedRun) settle(fs *flag.FlagSet, target *string, wait *time.Duration) error {
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for name := range given {
		m.used = m.used || name != "target" && name != "resource" && name != "wait" && name != "alone" && name != "must-finish" && name != "needs"
	}
	if !m.used {
		return nil
	}
	if os.Getenv("RLOCK_HELD") != "" || os.Getenv("RLOCK_WORKER") != "" {
		return errors.New("a nested run cannot be detached or have a timeout, container or GPU of its own")
	}
	// Without a remote.json there is no other machine to send it to.
	if *target == "auto" {
		*target = "local"
		if hasRemote() && pcAllowed() {
			*target = "pc"
		}
	}
	switch {
	case m.Image == "" && (m.Engine != "" || m.ShmSize != "" || len(m.Caches) > 0):
		return errors.New("-engine, -shm-size and -cache-mounts need -image")
	case m.Image == "" && given["image"]:
		return errors.New("-image needs a name")
	case m.GPU != 0 && given["resource"]:
		return errors.New("-gpu has a queue of its own, so it excludes -resource")
	case given["timeout"] && (m.Timeout <= 0 || m.Timeout > longestTimeout):
		return fmt.Errorf("-timeout must be above 0 and at most %s", longestTimeout)
	}
	if m.Detach {
		if !given["timeout"] {
			m.Timeout = defaultTimeout
		}
		if given["wait"] && (*wait <= 0 || *wait > remote.LongestWait) {
			return fmt.Errorf("-wait of a detached job must be above 0 and at most %s", remote.LongestWait)
		}
		if !given["wait"] {
			*wait = detachedWait
		}
	}
	return nil
}

// request adds the flags to a job that is about to be sent.
func (m *managedRun) request(job remote.Job) remote.Job {
	if !m.used {
		return job
	}
	r := m.Job
	r.Args, r.Display, r.Resource, r.Wait = job.Args, job.Display, job.Resource, job.Wait
	r.Project, r.Worktree, r.GoChecks = job.Project, job.Worktree, job.GoChecks
	r.ID = "new" // Any ID makes it a tracked job. Plan.Run fills in the real one.
	return r
}

// announce tells the caller where a detached job went. A job that may or may not
// have started is announced too, so that nobody sends it twice.
func (m *managedRun) announce(sent history.Run, err error, queued remote.JobStatus) {
	status := "queued"
	if err != nil {
		status = "unknown"
	}
	if queued.Warning != "" {
		fmt.Fprintln(os.Stderr, "[rlock]", queued.Warning)
	}
	json.NewEncoder(os.Stdout).Encode(struct {
		JobID           string   `json:"job_id"`
		Host            string   `json:"host"`
		Status          string   `json:"status"`
		Tags            []string `json:"tags,omitempty"`
		WaitLimitSec    float64  `json:"wait_limit_sec,omitempty"`
		ExpectedWaitSec *float64 `json:"expected_wait_sec,omitempty"`
		Warning         string   `json:"warning,omitempty"`
	}{sent.JobID, sent.Host, status, m.Tags, queued.WaitLimitSec, queued.ExpectedWaitSec, queued.Warning})
}

// local describes a run with these flags on this machine, or nil without them.
func (m *managedRun) local(worker *workerRun) *remote.Job {
	switch {
	case worker != nil && worker.job.ID != "":
		return &worker.job
	case worker == nil && m.used:
		return &m.Job
	}
	return nil
}

// start runs the command once it is its turn. held names the locks it has.
func (l *localRun) start(held string) result {
	if l.managed == nil {
		return execute(l.args, held, l.child, l.protect, l.limits, l.cancelled)
	}
	job := l.managed
	if err := remote.MarkRunning(job.ID, l.gpus); errors.Is(err, remote.ErrCancelled) {
		return result{code: exitSignal, stopped: true}
	} else if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] rlock job status will not show that this job runs:", err)
	}
	if edited := remote.Edited(job.ID).Timeout(); edited > 0 {
		job.Timeout = edited
	}
	l.rec.GPUIndices = l.gpus
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		select {
		case <-l.cancelled:
			cancel(errStopped)
		case <-ctx.Done():
		}
	}()
	if job.Timeout > 0 {
		expire := time.AfterFunc(job.Timeout, func() {
			fmt.Fprintf(os.Stderr, "[rlock] stopping this run: it reached its timeout of %s.\n", job.Timeout)
			cancel(errExpired)
		})
		defer expire.Stop()
	}
	var r result
	if job.Image != "" {
		r = l.contain(ctx)
	} else {
		r = l.plain(ctx, held)
	}
	if r.stopped && errors.Is(context.Cause(ctx), errExpired) {
		r.code, l.rec.TimedOut = exitExpired, true
	}
	if r.code == exitSignal && remote.CancelRequested(job.ID) {
		r.stopped = true
	}
	return r
}

func (l *localRun) plain(ctx context.Context, held string) result {
	for name, value := range l.managed.Vars {
		os.Setenv(name, value)
	}
	if len(l.gpus) > 0 {
		os.Setenv("CUDA_DEVICE_ORDER", "PCI_BUS_ID")
		os.Setenv("CUDA_VISIBLE_DEVICES", joinInts(l.gpus))
	}
	limits := l.limits
	limits.grace = func() (time.Duration, time.Duration) {
		grace := remote.CancelGrace(l.managed.ID)
		if errors.Is(context.Cause(ctx), errExpired) {
			// Nobody has asked the command to stop yet.
			return 0, grace
		}
		first := min(cancelGrace, grace/3)
		return first, grace - first
	}
	return execute(l.args, held, l.child, l.protect, limits, ctx.Done())
}

func (l *localRun) contain(ctx context.Context) result {
	c, err := l.managed.Container(l.id(), l.args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return result{code: exitUnknown}
	}
	c.Slots, c.Memory = l.gpus, l.limits.memory
	c.Grace = func() time.Duration { return remote.CancelGrace(l.managed.ID) }
	code, oom, err := remote.RunContainer(ctx, c)
	l.rec.OOMKilled = oom
	r := result{code: code}
	if cause := context.Cause(ctx); cause != nil && errors.Is(err, cause) {
		r.stopped = true
	} else if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
	}
	if oom {
		fmt.Fprintln(os.Stderr, "[rlock] the container ran out of memory.")
	}
	if errors.Is(err, remote.ErrContainerLeft) {
		fmt.Fprintf(os.Stderr, "[rlock] keeping the lock while trying to remove the container, for at most %s.\n", leftPatience)
		if err := c.Reclaim(leftPatience); err != nil {
			fmt.Fprintln(os.Stderr, "[rlock] giving up, remove it by hand:", err)
		}
	}
	return r
}

// id names the container and the GPU lease of a run.
func (l *localRun) id() string {
	return cmp.Or(l.managed.ID, fmt.Sprintf("local-%d-%d", os.Getpid(), l.rec.Start.UnixNano()))
}

// onGPU waits for the GPUs of a run instead of for the lock, because runs on
// different cards do not get in each other's way.
func (l *localRun) onGPU(ctx context.Context, wait time.Duration) int {
	l.rec.Resource = gpuResource
	waiting, stop := queueWait(ctx, l.id(), l.rec.Start, wait)
	defer stop()
	lease, err := lock.AcquireGPU(waiting, lock.DefaultRoot(), l.id(), l.managed.GPU, func(reason string) {
		fmt.Fprintln(os.Stderr, "[rlock] waiting for a GPU:", reason)
		if err := remote.MarkBlocked(l.managed.ID, reason); err != nil {
			fmt.Fprintln(os.Stderr, "[rlock] rlock job status will not show why this job waits:", err)
		}
	})
	ran := time.Now()
	l.rec.WaitMS = ran.Sub(l.rec.Start).Milliseconds()
	switch {
	case err == nil:
	case ctx.Err() != nil:
		fmt.Fprintln(os.Stderr, "[rlock] interrupted while waiting for a GPU; left the queue.")
		l.rec.Outcome, l.rec.ExitCode = history.Interrupted, exitSignal
		return exitSignal
	case waiting.Err() != nil:
		fmt.Fprintf(os.Stderr, "[rlock] gave up waiting for a GPU after %s (exit %d). Nothing was run.\n", ran.Sub(l.rec.Start).Round(time.Second), exitTimeout)
		l.rec.Outcome, l.rec.ExitCode = history.GaveUp, exitTimeout
		return exitTimeout
	default:
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		l.rec.Outcome, l.rec.ExitCode = history.Failed, exitUnknown
		return exitUnknown
	}
	defer lease.Release()
	l.gpus = lease.Indices
	fmt.Fprintf(os.Stderr, "[rlock] your turn: running on GPU %s.\n", joinInts(l.gpus))
	l.startsAt(joblog.Here())
	r := l.start(gpuResource)
	finish(l.rec, r, time.Since(ran))
	return r.code
}

func joinInts(all []int) string {
	return strings.Trim(strings.Join(strings.Fields(fmt.Sprint(all)), ","), "[]")
}

func remoteConfig() string {
	return filepath.Join(filepath.Dir(match.GlobalPath()), "remote.json")
}

func interruptible() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
}

func jobCmd(args []string) int {
	ctx, stop := interruptible()
	defer stop()
	run := func() error {
		if batchID(args) != "" {
			return batchJob(ctx, args)
		}
		return remote.JobCommand(ctx, remoteConfig(), args)
	}
	var help remote.HelpError
	switch err := run(); {
	case errors.As(err, &help):
		printPage(os.Stdout, help.Flags.Name(), help.Flags)
	case errors.Is(err, remote.ErrUsage):
		return misused(strings.Join(append([]string{"job"}, args[:min(1, len(args))]...), " "), "%v", err)
	case err != nil:
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	return 0
}

type gpuStatus struct {
	Host string `json:"host,omitempty"`
	lock.GPUReport
	DiskFree uint64 `json:"disk_free_bytes,omitempty"`
}

func gpuCmd(args []string) int {
	fs := flag.NewFlagSet("gpu status", flag.ContinueOnError)
	pc := fs.Bool("pc", false, "ask the PC")
	asJSON := fs.Bool("json", false, "print JSON")
	if len(args) == 0 || args[0] != "status" {
		return misused("gpu", "expected status")
	}
	if code, ok := parse(fs, args[1:], 0); !ok {
		return code
	}
	if !currentSetup().on.GPU {
		fmt.Fprintln(os.Stderr, "[rlock]", offError("GPU jobs are", "gpu"))
		return exitUsage
	}
	ctx, stop := interruptible()
	defer stop()
	var s gpuStatus
	var err error
	if *pc {
		var host string
		host, err = remote.Ask(ctx, remoteConfig(), &s, "gpu", "status", "-json")
		s.Host = host
	} else {
		s.GPUReport, err = lock.GPUStatus(ctx, lock.DefaultRoot())
		if free, e := remote.JobDiskFree(); e == nil {
			s.DiskFree = free
		} else {
			err = errors.Join(err, e)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(s)
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "GPU\tNAME\tMEMORY\tJOB\tNOTE")
	for _, g := range s.GPUs {
		fmt.Fprintf(tw, "%d\t%s\t%d of %d MB\t%s\t%s\n", g.Index, g.Name, g.VRAMUsedMB, g.VRAMTotalMB, cmp.Or(g.JobID, "-"), g.BlockedReason)
	}
	tw.Flush()
	fmt.Printf("%d job(s) waiting, %s of disk free for jobs\n", s.QueueDepth, gib(int64(s.DiskFree)))
	return 0
}

func imagesCmd(args []string) int {
	fs := flag.NewFlagSet("images", flag.ContinueOnError)
	pc := fs.Bool("pc", false, "ask the PC")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	if !currentSetup().on.Containers {
		fmt.Fprintln(os.Stderr, "[rlock]", offError("container jobs are", "containers"))
		return exitUsage
	}
	ctx, stop := interruptible()
	defer stop()
	var found any
	var err error
	if *pc {
		var answer map[string]any
		var host string
		if host, err = remote.Ask(ctx, remoteConfig(), &answer, "images", "-json"); err == nil && answer != nil {
			answer["host"] = host
		}
		found = answer
	} else {
		found, err = remote.BaseImages(ctx, "")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	data, err := json.Marshal(found)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	if *asJSON {
		fmt.Println(string(data))
		return 0
	}
	var list struct {
		Images []struct {
			Alias, Ref, Error string
			Present           bool
		}
	}
	if err := json.Unmarshal(data, &list); err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tIMAGE\tSTATE")
	for _, i := range list.Images {
		state := map[bool]string{true: "ready", false: "not downloaded"}[i.Present]
		fmt.Fprintf(tw, "%s\t%s\t%s\n", i.Alias, i.Ref, cmp.Or(i.Error, state))
	}
	tw.Flush()
	return 0
}

func mcpCmd(args []string) int {
	if len(args) > 0 {
		return misused("mcp", "unexpected %q", args[0])
	}
	s := currentSetup()
	if !s.remote || !s.on.Containers || !s.on.Detach {
		fmt.Fprintf(os.Stderr, "[rlock] the MCP server sends detached container jobs to another machine. It needs a remote.json, and \"features\": {\"containers\": true, \"detach\": true} in %s\n", match.GlobalPath())
		return exitUsage
	}
	ctx, stop := interruptible()
	defer stop()
	if err := mcp.Serve(ctx, os.Stdin, os.Stdout, mcp.Options{GPU: s.on.GPU, Extensions: loadExtensions(ext.Host{}).Enabled()}); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	return 0
}
