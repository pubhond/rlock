package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/pubhond/rlock/dashboard"
	"github.com/pubhond/rlock/ec2"
	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/fastlane"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/hook"
	"github.com/pubhond/rlock/joblog"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
	"github.com/pubhond/rlock/service"
	"github.com/pubhond/rlock/usage"
)

const (
	exitUsage   = 2
	exitTimeout = 75
	exitSignal  = 130
	exitNoExec  = 127
	exitMemory  = 137
	exitUnknown = 125
	repeatEvery = 60 * time.Second
	sampleFirst = 250 * time.Millisecond
	sampleEvery = 250 * time.Millisecond
	probeEvery  = 20 * time.Second
	memoryEvery = 2 * time.Second
	guardEvery  = time.Second
	guardLimit  = 5
	besideLimit = 2
	localLimit  = 2
	stopGrace   = 10 * time.Second
	limitGrace  = 2 * time.Second
	heatEvery   = 5 * time.Second
	logsEvery   = 250 * time.Millisecond
	loggedEnv   = "RLOCK_LOGGED"
	cancelGrace = 5 * time.Second
	maxProcs    = 2
	extraMemory = 2 << 30
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usageText())
		os.Exit(exitUsage)
	}
	os.Exit(dispatch(os.Args[1], os.Args[2:]))
}

func dispatch(name string, args []string) int {
	if name != "dashboard" {
		// Go starts helper threads for every processor thread and never ends them, which adds up
		// when many commands wait. This is not an environment variable, so jobs do not see it.
		runtime.GOMAXPROCS(maxProcs)
	}
	if name == "help" || isHelpFlag(name) {
		return helpCmd(args)
	}
	args, shown := plainHelp(name, args)
	if shown {
		return 0
	}
	switch name {
	case "run":
		return runCmd(args, nil, nil)
	case "local-worker":
		return localWorkerCmd(args)
	case "ec2", "runpod":
		return cloudCmd(name, args)
	case "worker":
		return workerCmd(args)
	case "status":
		return statusCmd(args)
	case "history":
		return historyCmd(args)
	case "draw":
		return drawCmd(args)
	case "logs":
		return logsCmd(args)
	case joblog.RelayCommand:
		return joblog.Relay()
	case "dashboard":
		return dashboardCmd(args)
	case "service":
		return serviceCmd(args)
	case "init":
		return initCmd(args)
	case "cleanup":
		return cleanupCmd(args)
	case "temperature":
		return temperatureCmd()
	case "hook":
		return hookCmd()
	case "job":
		return jobCmd(args)
	case "targets":
		return targetsCmd(args)
	case "gpu":
		return gpuCmd(args)
	case "images":
		return imagesCmd(args)
	case "download":
		return downloadCmd(args)
	case "datasets":
		return datasetsCmd(args)
	case "mcp":
		return mcpCmd(args)
	case "extensions":
		return extensionsCmd(args)
	case "paths":
		return pathsCmd(args)
	}
	set := loadExtensions(ext.Host{})
	if l, ok := set.Command(name); ok {
		return extensionCmd(l, append([]string{name}, args...))
	}
	warnExtensions(set)
	fmt.Fprintf(os.Stderr, "[rlock] unknown command %q\n\n%s", name, usageText())
	return exitUsage
}

func cloudCmd(name string, args []string) int {
	if len(args) == 0 {
		return misused(name, "expected a command after %s", name)
	}
	if name == "ec2" {
		if code, handled := ec2Cmd(args); handled {
			return code
		}
	}
	if args[0] == "start" && !mayStart(name) {
		return exitUsage
	}
	if name == "ec2" && len(args) == 2 && args[0] == "collect" {
		if code, ok, err := ec2.Saved(match.GlobalPath(), args[1]); ok {
			if err != nil {
				fmt.Fprintln(os.Stderr, "[rlock]", err)
			}
			return code
		}
	}
	return batchCmd(name, func(c ec2.Config) (int, error) { return c.Command(context.Background(), args) })
}

func workerCmd(args []string) int {
	err := remote.Worker(args, func(job remote.Job) history.Run {
		args := []string{"-target", "local", "-resource", job.Resource, "-wait", job.Wait.String(), "--"}
		worker := workerRun{job: job}
		code := runCmd(append(args, job.Args...), &worker, nil)
		if worker.result.Outcome == "" {
			worker.result = history.Run{Outcome: history.Failed, ExitCode: code}
		}
		return worker.result
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	return 0
}

func temperatureCmd() int {
	home, err := os.UserHomeDir()
	if err == nil {
		err = usage.SaveReadings(os.Stdin, home)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	return 0
}

func hookCmd() int {
	h := hook.Handler{GlobalConfig: match.GlobalPath(), LockRoot: lock.DefaultRoot()}
	if err := h.Handle(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "rlock hook:", err)
	}
	return 0
}

type workerRun struct {
	job    remote.Job
	result history.Run
}

func localWorkerCmd(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "[rlock] expected a job ID")
		return exitUsage
	}
	err := remote.RunLocalWorker(args[0], func(spec remote.LocalJobSpec) history.Run {
		argv := []string{"-target", "local", "-resource", spec.Resource, "-wait", spec.Wait.String()}
		if spec.Timeout > 0 {
			argv = append(argv, "-timeout", spec.Timeout.String())
		}
		if spec.Alone {
			argv = append(argv, "-alone")
		}
		if spec.MustFinish {
			argv = append(argv, "-must-finish")
		}
		if spec.Needs != "" {
			argv = append(argv, "-needs", spec.Needs)
		}
		for _, t := range spec.Tags {
			argv = append(argv, "-tag", t)
		}
		for k, v := range spec.Vars {
			argv = append(argv, "-env", k+"="+v)
		}
		argv = append(argv, "--")
		d := workerRun{job: spec.Job}
		code := runCmd(append(argv, spec.Args...), nil, &d)
		if d.result.Outcome == "" {
			d.result = history.Run{Outcome: history.Failed, ExitCode: code}
		}
		return d.result
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	return 0
}

func batchCmd(target string, run func(ec2.Config) (int, error)) int {
	load := ec2.Load
	if target == "runpod" {
		load = ec2.LoadRunPod
	}
	c, err := load(match.GlobalPath())
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return exitUsage
	}
	code, err := run(c)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		if code == 0 {
			return exitUnknown
		}
	}
	return code
}

func runCmd(args []string, worker *workerRun, detached *workerRun) (code int) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	target := fs.String("target", "auto", "where to run it: auto, here, local, pc, ec2 or runpod")
	resource := fs.String("resource", "", "name of the lock (default heavy, or \"resource\" in the config). Most commands never need it")
	wait := fs.Duration("wait", 30*time.Minute, "give up after waiting this long. Nothing is run then")
	alone := fs.Bool("alone", false, "wait until nothing else runs on this machine, and let nothing start meanwhile. For a command that measures time")
	mustFinish := fs.Bool("must-finish", false, "never stop this command when memory runs out. It waits until there is extra room on this machine")
	var said needs
	fs.Var(&said, "needs", needsHelp)
	var opts managedRun
	opts.register(fs)
	var batch ec2Run
	batch.register(fs)
	if code, ok := parse(fs, args, -1); !ok {
		return code
	}
	asked := *target
	if keepsHere(asked) {
		*target = "local"
	}
	err := batch.settle(fs, *target, wait)
	if err == nil && !isBatchTarget(*target) {
		err = opts.settle(fs, target, wait)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return exitUsage
	}
	for name, set := range map[string]bool{"alone": *alone, "must-finish": *mustFinish} {
		if set && *target == "pc" {
			fmt.Fprintf(os.Stderr, "[rlock] -%s is for runs on this machine, so it excludes -target pc and the flags that mean it\n", name)
			return exitUsage
		}
	}
	if *alone || *mustFinish {
		*target = "local"
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		return misused("run", "there is no command to run")
	}
	cwd, _ := os.Getwd()
	cfg, err := match.Load(match.GlobalPath(), cwd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] config:", err)
	}
	if cfg.Refused != "" {
		fmt.Fprintln(os.Stderr, "[rlock] config:", cfg.Refused)
	}
	// What another machine sent here, or what detached here, was checked where it was typed.
	if worker == nil && detached == nil {
		place := *target
		// Only the global config counts, so a broken project file changes nothing here.
		machine, broken := match.Load(match.GlobalPath(), "")
		switch {
		case place == "auto" && (broken != nil || !machine.Allows("pc")):
			*target = "local"
		case place == "local" || place == "auto":
		case broken != nil:
			fmt.Fprintf(os.Stderr, "[rlock] nothing is sent to %s while the config cannot be read\n", place)
			return exitUsage
		case !machine.Allows(place):
			fmt.Fprintf(os.Stderr, "[rlock] %s is off: %s has \"allow\": false for it. See rlock targets.\n", place, match.GlobalPath())
			return exitUsage
		case machine.Targets[place].UseFor != "":
			fmt.Fprintf(os.Stderr, "[rlock] %s is meant for: %s\n", place, machine.Targets[place].UseFor)
		}
	}
	name := cfg.Resource
	if *resource != "" {
		name = *resource
	}
	on := remote.Features(cfg)
	// A job from another machine, or one that detached here, was checked where it was typed.
	// Batches have a switch of their own: ec2.json or runpod.json.
	if worker == nil && detached == nil && !isBatchTarget(*target) {
		if err := opts.allowed(on); err != nil {
			fmt.Fprintln(os.Stderr, "[rlock]", err)
			return exitUsage
		}
	}

	held := os.Getenv("RLOCK_HELD")
	if isBatchTarget(*target) {
		if worker != nil || held != "" || os.Getenv("RLOCK_WORKER") != "" {
			fmt.Fprintln(os.Stderr, "[rlock] a batch requires a top-level run")
			return exitUsage
		}
		id := identify(cwd, cfg)
		batch.Resource, batch.Wait, batch.Detach = *resource, *wait, opts.Detach
		batch.Project, batch.Worktree = id.Project, id.Worktree
		if !opts.Detach && os.Getenv(loggedEnv) == "" {
			listed := joblog.Job{PID: os.Getpid(), Project: id.Project, Worktree: id.Worktree, Command: displayCommand(cmdArgs)}
			entry, err := joblog.Open(joblog.Dir(lock.DefaultRoot()), listed, &os.Stdout, &os.Stderr, func() {})
			if err == nil {
				err = entry.StartAt(*target)
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "[rlock] rlock logs will not show this job's output:", err)
			}
			defer func() {
				if err := entry.Close(code); err != nil {
					fmt.Fprintln(os.Stderr, "[rlock] could not finish the record for rlock logs:", err)
				}
			}()
		}
		return batchCmd(*target, func(c ec2.Config) (int, error) {
			return c.Run(context.Background(), cwd, cmdArgs, batch.Options)
		})
	}
	if *target != "local" && *target != "auto" && *target != "pc" {
		fmt.Fprintln(os.Stderr, "[rlock] invalid target", *target)
		return exitUsage
	}
	if *target == "pc" && (held != "" || os.Getenv("RLOCK_WORKER") != "") {
		fmt.Fprintln(os.Stderr, "[rlock] cannot dispatch from a nested run")
		return exitUsage
	}
	if slices.Contains(strings.Split(held, ","), name) {
		if *mustFinish {
			fmt.Fprintln(os.Stderr, "[rlock] -must-finish has no effect inside another rlock run. Use it on the outer one.")
		}
		return execute(cmdArgs, held, nil, false, limits{}, nil).code
	}

	var plan remote.Plan
	outermost := worker == nil && held == "" && os.Getenv("RLOCK_WORKER") == ""
	if outermost {
		plan, err = remote.Resolve(filepath.Join(filepath.Dir(match.GlobalPath()), "remote.json"), cwd, *target, cmdArgs)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[rlock]", err)
			return exitUsage
		}
		plan.Detachable, plan.Library = on.Detach, on.Datasets
	}
	localName, localHeld := name, name
	if outermost && name != match.DefaultResource {
		localName, localHeld = match.DefaultResource, match.DefaultResource+","+name
	}
	if held != "" {
		localHeld = held + "," + name
	}
	res, err := lock.Open(lock.DefaultRoot(), localName)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return exitUsage
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigc := make(chan os.Signal, 4)
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	var child atomic.Pointer[os.Process]
	go func() {
		for s := range sigc {
			if p := child.Load(); p != nil {
				p.Signal(s)
				if worker != nil {
					cancel()
				}
				continue
			}
			cancel()
		}
	}()

	display := displayCommand(cmdArgs)
	id := identify(cwd, cfg)
	if plan.Root != "" {
		rootCfg, _ := match.Load(match.GlobalPath(), plan.Root)
		id = match.Identify(plan.Root, rootCfg)
	}
	if outermost && opts.Detach && detached == nil && plan.Host == "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, "[rlock]", err)
			return 1
		}
		spec := remote.LocalJobSpec{
			Job: remote.Job{
				Args:     cmdArgs,
				Display:  display,
				Cwd:      cwd,
				Resource: name,
				Wait:     *wait,
				Project:  id.Project,
				Worktree: id.Worktree,
				Detach:   true,
				Timeout:  opts.Timeout,
				Tags:     opts.Tags,
				Image:    opts.Image,
				GPU:      opts.GPU,
				Engine:   opts.Engine,
				ShmSize:  opts.ShmSize,
				Caches:   opts.Caches,
				Vars:     opts.Vars,
			},
			Alone:      *alone,
			MustFinish: *mustFinish,
			Needs:      said.raw,
		}
		sent, err := remote.StartLocal(exe, spec)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[rlock]", err)
			return 1
		}
		opts.announce(sent, nil, outlook(sent.JobID, *wait, opts.GPU))
		return 0
	}
	if worker != nil {
		id.Project, id.Worktree = worker.job.Project, worker.job.Worktree
		os.Setenv("RLOCK_WORKER", "1")
	}
	me := lock.Info{Project: id.Project, Worktree: id.Worktree, Cwd: cwd, Command: display, PID: os.Getpid()}
	start := time.Now()
	rec := history.Run{Start: start, Resource: name, Project: me.Project, Worktree: me.Worktree, Cwd: cwd, Command: display, Outcome: history.OK}
	if match.HidesFailure(display, cwd) {
		rec.Outcome = history.Unknown
	}
	if scripts, steps := match.Describe(display, cwd); len(scripts) > 0 || len(steps) > 0 {
		rec.Steps = steps
		if len(scripts) > 0 {
			rec.Script = scripts[0]
		}
	}
	if worker != nil && worker.job.Display != "" {
		me.Command, rec.Command = worker.job.Display, worker.job.Display
	}
	var entry *joblog.Entry
	me.Logged = os.Getenv(loggedEnv) != ""
	if outermost && !me.Logged {
		listed := joblog.Job{PID: me.PID, Project: me.Project, Worktree: me.Worktree, Command: me.Command}
		entry, err = joblog.Open(joblog.Dir(lock.DefaultRoot()), listed, &os.Stdout, &os.Stderr, func() {
			if child.Load() == nil {
				cancel()
			}
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "[rlock] rlock logs will not show this job's output:", err)
		}
		me.Logged = err == nil
		os.Setenv(loggedEnv, "1")
		defer func() {
			signal.Stop(sigc)
			if err := entry.Close(code); err != nil {
				fmt.Fprintln(os.Stderr, "[rlock] could not finish the record for rlock logs:", err)
			}
		}()
	}
	save := func(r history.Run) {
		if worker != nil {
			worker.result = r
		}
		if detached != nil {
			detached.result = r
		}
		record(r)
	}

	past, err := historyStore().Since(start.Add(-history.Retention))
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] could not read run history:", err)
	}
	index := fastlane.NewIndex(past, cfg.Isolated)
	managed := opts.local(worker)
	if detached != nil {
		managed = &detached.job
	}
	job := localRun{res: res, me: me, rec: &rec, args: cmdArgs, child: &child, protect: outermost, entry: entry, managed: managed, local: worker == nil}
	if job.managed != nil {
		job.cancelled = ctx.Done()
	}
	if worker != nil {
		job.cancelled = ctx.Done()
		if job.limits, err = workerLimits(); err != nil {
			fmt.Fprintln(os.Stderr, "[rlock]", err)
			return exitUsage
		}
	}
	job.limits.say = job.say
	job.need, job.basis = index.Memory(rec.Project, display, rec.Steps)
	cores, coresBasis := index.Cores(rec.Project, display, rec.Steps)
	job.idle = fastlane.IdleNeeded(cores, runtime.NumCPU())
	job.me.Browser = match.UsesBrowser(me.Command, rec.Steps)
	job.me.Alone, job.me.MustFinish = *alone, *mustFinish
	job.limits.mustFinish = *mustFinish
	rec.Alone, rec.MustFinish = *alone, *mustFinish
	job.extra = extraMemory
	if cfg.MustFinishExtra != "" {
		if job.extra, err = parseMemory(cfg.MustFinishExtra); err != nil {
			fmt.Fprintf(os.Stderr, "[rlock] config: must_finish_extra: %v. Using %s.\n", err, gib(extraMemory))
			job.extra = extraMemory
		}
	}
	if outermost && cfg.Jobs > 1 {
		job.together(cfg, cwd)
	}
	if worker != nil && worker.job.GoChecks {
		spare, err := spareSettings(id.Project)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[rlock]", err)
			return exitUsage
		}
		if coresBasis > 0 && cores <= fastlane.MostIdle*float64(runtime.NumCPU()) {
			job.spare = spare
			for name, settings := range spare {
				if len(settings) > 0 {
					job.me.Spare = append(job.me.Spare, name)
				}
			}
			slices.Sort(job.me.Spare)
			job.me.Free = len(spare) > 0 && len(job.me.Spare) == 0
		}
	}
	res.Jobs, res.Room = job.limits.jobs, job.room(usage.NewIdleMeter(usage.SystemCPU()))
	res.Crowded = crowded
	res.FillGaps = cfg.FillGaps == nil || *cfg.FillGaps
	rules := fastlane.RulesFor(cfg)
	if rec.Script == "" {
		job.verdict = fastlane.Decide(cfg, index, rec.Project, rec.Command, rules)
	}
	if outermost && cfg.Jobs > 1 {
		job.me.ExpectMS = cmp.Or(said.time, index.Longest(rec.Project, rec.Command)).Milliseconds()
		said.apply(&job, index, rules, coresBasis > 0)
	}
	if *alone || *mustFinish {
		job.verdict = fastlane.Verdict{}
	}
	if job.managed != nil && job.managed.Image != "" {
		job.verdict = fastlane.Verdict{} // Past runs say nothing about what a container used.
	}
	job.me.LockWhy = lockWhy(job.verdict, rec.Script != "", *alone, *mustFinish)
	if job.managed != nil && job.managed.GPU != 0 && plan.Host == "" {
		defer func() { save(rec) }()
		return job.onGPU(ctx, *wait)
	}

	if plan.Host != "" && *target == "auto" && job.verdict.Small() {
		if code, ran := job.light(held); ran {
			save(rec)
			return code
		}
	}
	if plan.Host != "" && *target == "auto" && !job.verdict.Light() {
		if seat, reason := job.overflow(ctx, plan, name); seat != nil {
			defer seat.Release()
			plan.Host, plan.LocalReason = "", reason
		}
	}
	if outermost {
		moves := &mover{args: cmdArgs, cwd: cwd, command: display, project: rec.Project, worktree: rec.Worktree, reads: job.me.Reads, noPorts: said.noPorts}
		moves.stays = whyHere(asked, name, *alone, *mustFinish, opts.Detach || detached != nil, job.managed != nil)
		moves.need = needOnEC2(said, cores, coresBasis > 0, &job, match.UsesBrowser(display, rec.Steps))
		job.moves, res.Leave = moves, moves.ask
		if plan.Host != "" && *target == "auto" && !job.verdict.Light() && moves.beats(ctx, plan, name) {
			fmt.Fprintf(os.Stderr, "[rlock] %s is busy and the EC2 worker has room, so this run waits here to go to EC2. Add -target pc if this command only works on the PC.\n", plan.Host)
			plan.Host = ""
		}
	}
	var away time.Duration
	goChecks := onlyGoWork(cfg, display, cwd)
	announced := false
	for {
		unreachable := false
		if plan.Host != "" {
			fmt.Fprintf(os.Stderr, "[rlock] sending to %s: %s\n", plan.Host, job.estimate())
			job.startsAt("pc")
			sent, err := plan.Run(ctx, opts.request(remote.Job{Args: cmdArgs, Display: display, Resource: name, Wait: *wait, Project: id.Project, Worktree: id.Worktree, GoChecks: goChecks}))
			if opts.Detach && sent.JobID != "" && ctx.Err() == nil {
				queued, e := plan.Queued(ctx, sent.JobID)
				if e != nil {
					queued = remote.JobStatus{}
				}
				opts.announce(sent, err, queued)
			}
			if sent.Outcome != "" {
				sent.Cwd, sent.Command, sent.Script, sent.Steps = cwd, display, rec.Script, rec.Steps
				if sent.Outcome == history.OK || sent.Outcome == history.Unknown {
					sent.Outcome = rec.Outcome
				}
				record(sent)
			}
			switch {
			case err == nil:
				return sent.ExitCode
			case ctx.Err() != nil:
				fmt.Fprintln(os.Stderr, "[rlock]", err)
				return exitSignal
			case *target == "auto" && errors.Is(err, remote.ErrUnavailable):
				job.waits()
				unreachable = true
				plan.LocalReason = plan.Host + " is not reachable"
				job.say("the PC is not reachable, so it waits for this machine or the PC")
				fmt.Fprintf(os.Stderr, "[rlock] %s is not reachable. Waiting for a turn on this machine instead, and moving to %s if it comes back first.\n", plan.Host, plan.Host)
			case *target == "auto" && errors.Is(err, remote.ErrNotSent):
				job.waits()
				plan.LocalReason = err.Error()
				plan.Host = ""
				fmt.Fprintln(os.Stderr, "[rlock]", err)
			default:
				fmt.Fprintln(os.Stderr, "[rlock]", err)
				return exitUnknown
			}
		}
		if plan.LocalReason != "" && !announced {
			announced = true
			fmt.Fprintln(os.Stderr, "[rlock] running on this machine because", plan.LocalReason)
		}
		if code, ran := job.light(held); ran {
			save(rec)
			if outermost && cfg.Jobs > 1 {
				said.review(&job, rec)
			}
			return code
		}

		if outermost && cfg.Jobs > 1 {
			said.ask(&job)
		}
		if *alone {
			if behind := len(res.State().Queue); behind > 0 {
				fmt.Fprintf(os.Stderr, "[rlock] %d other run(s) are waiting. -alone waits until nothing else runs, and after 30 minutes it holds up the runs behind it. If the timing is not urgent, leave the queue and try again when it is quiet.\n", behind)
			}
		}
		jobID := ""
		if job.managed != nil {
			jobID = job.managed.ID
		}
		waitCtx, stopWaiting := queueWait(ctx, jobID, start.Add(away), *wait)
		var back atomic.Bool
		if unreachable {
			go func() {
				if awaitHost(waitCtx, plan) {
					back.Store(true)
					stopWaiting()
				}
			}()
		}
		lease, err := job.acquire(waitCtx)
		stopWaiting()
		if errors.Is(err, lock.ErrLeft) {
			job.startsAt("ec2")
			job.say("moved to EC2 after %s", (time.Since(start) - away).Round(time.Second))
			ran := time.Now()
			rec.WaitMS = (ran.Sub(start) - away).Milliseconds()
			code, err := job.moves.attend(ctx, ran.Sub(start)-away)
			if errors.Is(err, ec2.ErrBack) {
				away += time.Since(ran)
				job.waits()
				job.me.Arrived = start
				job.say("came back from EC2 and waits again: %v", err)
				fmt.Fprintf(os.Stderr, "[rlock] %v. This run waits on this machine again, at its old place in the queue.\n", err)
				continue
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "[rlock]", err)
				code = cmp.Or(code, exitUnknown)
			}
			rec.Host, rec.JobID = "EC2", job.moves.sent.ID()+"-main"
			finish(&rec, result{code: code, stopped: ctx.Err() != nil}, time.Since(ran))
			save(rec)
			return code
		}
		if err != nil && back.Load() && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "[rlock] %s is reachable again.\n", plan.Host)
			continue
		}
		if err != nil {
			rec.WaitMS = time.Since(start).Milliseconds()
			if ctx.Err() != nil {
				job.say("was cancelled while it waited")
				fmt.Fprintf(os.Stderr, "[rlock] interrupted while queued for %q; left the queue.\n", localName)
				rec.Outcome, rec.ExitCode = history.Interrupted, exitSignal
				save(rec)
				return exitSignal
			}
			job.say("gave up after %s, nothing was run: %v", time.Since(start).Round(time.Second), err)
			fmt.Fprintf(os.Stderr, "[rlock] gave up after %s (exit %d): %v. Nothing was run. Retry later, ideally with run_in_background.\n", time.Since(start).Round(time.Second), exitTimeout, err)
			rec.Outcome, rec.ExitCode = history.GaveUp, exitTimeout
			save(rec)
			return exitTimeout
		}
		if waited := time.Since(start); waited >= time.Second {
			fmt.Fprintf(os.Stderr, "[rlock] your turn: acquired %q after %s. Running: %s\n", localName, waited.Round(time.Second), display)
		}
		if lease.Beside() {
			job.limits.beside = true
			temp, err := job.separate()
			if err != nil {
				lease.Release()
				fmt.Fprintln(os.Stderr, "[rlock]", err)
				return exitUsage
			}
			defer os.RemoveAll(temp)
			fmt.Fprintln(os.Stderr, "[rlock] running next to another run, because this machine has room for both.")
		}
		for name, value := range job.spare[lease.Slot()] {
			os.Setenv(name, value)
		}
		if queued := len(res.State().Queue); queued > 0 {
			fmt.Fprintf(os.Stderr, "[rlock] %d run(s) are queued behind you on %q. The lock is released automatically when this command exits, so keep it as short as you can.\n", queued, localName)
		}
		job.startsAt(joblog.Here())
		ran := time.Now()
		r := job.start(localHeld)
		lease.Release()
		took := time.Since(ran)
		fmt.Fprintf(os.Stderr, "[rlock] released %q after %s (exit %d).\n", localName, took.Round(time.Second), r.code)
		rec.WaitMS = (ran.Sub(start) - away).Milliseconds()
		finish(&rec, r, took)
		if outermost && cfg.Jobs > 1 {
			said.review(&job, rec)
		}
		save(rec)
		return r.code
	}
}

type localRun struct {
	moves     *mover
	res       *lock.Resource
	me        lock.Info
	rec       *history.Run
	args      []string
	child     *atomic.Pointer[os.Process]
	verdict   fastlane.Verdict
	need      int64
	idle      float64
	basis     int
	protect   bool
	limits    limits
	spare     map[string]map[string]string
	cancelled <-chan struct{}
	entry     *joblog.Entry
	managed   *remote.Job
	gpus      []int
	told      bool // need is an estimate of the caller
	local     bool // runs share this machine with everything else on it
	hold      float64
	extra     int64 // kept free on top for a run that must finish
}

// caller names the agent that started this run, so that agents can take turns. It is empty when unknown.
func caller() string {
	return cmp.Or(os.Getenv("RLOCK_OWNER"), os.Getenv("PASEO_AGENT_ID"), os.Getenv("CLAUDE_CODE_SESSION_ID"), os.Getenv("CODEX_THREAD_ID"))
}

// crowded tells why no other job should start in this container now.
func crowded() lock.Reason {
	t, limited := usage.ReadThreads(usage.ThreadDir)
	if !limited || !t.Tight() {
		return lock.Reason{}
	}
	return lock.Reason{Kind: lock.WaitThreads, Text: fmt.Sprintf("this container has %d of at most %d processes and threads, and rlock keeps %d free", t.Used, t.Max, t.Spare())}
}

// together lets this run go next to others on this machine, as the config asks.
func (l *localRun) together(cfg match.Config, cwd string) {
	l.local = true
	l.limits.jobs = cfg.Jobs
	l.me.Fair, l.me.Owner = cfg.Fair, caller()
	if l.hold = cmp.Or(cfg.HoldMemory, 1); l.hold < 0 || l.hold > 1 {
		fmt.Fprintln(os.Stderr, "[rlock] config: hold_memory must be above 0 and at most 1. Using 1.")
		l.hold = 1
	}
	l.limits.yields = func() bool {
		return slices.ContainsFunc(l.res.State().Running(), func(other lock.Info) bool { return other.MustFinish && other.PID != l.me.PID })
	}
	m, err := match.New(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] config:", err)
		return
	}
	if slices.Contains(cfg.ShareWorktrees, l.me.Project) {
		l.me.Shares = true
		l.me.Browser = l.me.Browser || m.UsesPorts(l.rec.Command, match.Scripts(l.rec.Command, cwd))
	}
}

func (l *localRun) startsAt(place string) { l.listed(l.entry.StartAt(place)) }

func (l *localRun) waits() { l.listed(l.entry.SetRunning(false)) }

func (l *localRun) listed(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] could not update the record for rlock logs:", err)
	}
}

func (l *localRun) say(format string, args ...any) {
	if l.entry != nil {
		say(l.me.PID, joblog.Who(l.me.Project, l.me.Worktree), fmt.Sprintf(format, args...))
	}
}

func say(pid int, who, text string) {
	if err := joblog.Say(joblog.Dir(lock.DefaultRoot()), joblog.Event{PID: pid, Who: who, Text: text}); err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] could not write to rlock logs:", err)
	}
}

func (l *localRun) estimate() string {
	if l.told {
		return fmt.Sprintf("it is expected to use %s of memory", gib(l.need))
	}
	if l.basis == 0 {
		return fmt.Sprintf("no past runs to go by, assuming %s of memory", gib(l.need))
	}
	return fmt.Sprintf("it used up to %s of memory in the last %d run(s)", gib(l.need), l.basis)
}

func (l *localRun) fits(need int64) (usage.Memory, bool) {
	if !l.protect {
		return usage.Memory{}, true
	}
	m, err := readMemory()
	return m, err != nil || m.Fits(need)
}

func (l *localRun) separate() (string, error) {
	temp, err := os.MkdirTemp("", "rlock-")
	if err != nil {
		return "", err
	}
	return temp, os.Setenv("TMPDIR", temp)
}

func (l *localRun) overflow(ctx context.Context, plan remote.Plan, resource string) (*lock.LightLease, string) {
	if _, ok := l.fits(l.need); !ok {
		return nil, ""
	}
	seat, ok, err := l.res.TryOverflow(l.me, localLimit)
	if err != nil || !ok {
		return nil, ""
	}
	pc, err := plan.State(ctx, resource)
	if err != nil || len(pc.Running())+len(pc.Queue) == 0 {
		seat.Release()
		return nil, ""
	}
	return seat, fmt.Sprintf("%s is busy (%d waiting there) and there is room here. Add -target pc if this command only works on the PC", plan.Host, len(pc.Queue))
}

func lockWhy(v fastlane.Verdict, script, alone, mustFinish bool) string {
	switch {
	case alone:
		return "it was started with -alone"
	case mustFinish:
		return "it was started with -must-finish"
	case v.Light():
		return ""
	case script:
		return "scripts always take it, because their steps can change from run to run"
	}
	return v.Reason
}

func (l *localRun) light(held string) (int, bool) {
	if !l.verdict.Light() {
		return 0, false
	}
	if m, ok := l.fits(l.verdict.Mem); !ok {
		l.me.LockWhy = fmt.Sprintf("it may skip the lock, but when it was submitted only %s of memory was free", gib(m.Available))
		return 0, false
	}
	if why := crowded(); why != (lock.Reason{}) {
		l.me.LockWhy = "it may skip the lock, but when it was submitted " + why.Text
		fmt.Fprintf(os.Stderr, "[rlock] this command may skip the lock, but it takes a turn because %s.\n", why.Text)
		return 0, false
	}
	l.me.Weight, l.me.MemBytes = l.verdict.Weight(), l.verdict.Mem
	budget := fastlane.Budget(usage.TotalMemory())
	lease, ok, err := l.res.TryLight(l.me, budget)
	if err != nil {
		return 0, false
	}
	if !ok {
		l.me.LockWhy = "it may skip the lock, but when it was submitted the other runs outside the lock left no room for it"
		fmt.Fprintf(os.Stderr, "[rlock] this command may skip the lock, but it does not fit in the budget for runs outside the lock right now (%.1f cores, %d MB in total).\n", budget.Cores, budget.MemBytes>>20)
		return 0, false
	}
	if match.UsesGolangciLint(l.rec.Command) {
		temp, err := l.separate()
		if err != nil {
			lease.Release()
			return 0, false
		}
		defer os.RemoveAll(temp)
	}
	fmt.Fprintf(os.Stderr, "[rlock] running now without waiting for %q: %s.\n", l.res.Name, l.verdict.Reason)
	l.startsAt(joblog.Here())
	ran := time.Now()
	r := l.start(held)
	lease.Release()
	l.rec.FastLane = true
	finish(l.rec, r, time.Since(ran))
	return r.code, true
}

var readMemory usage.MemoryReader = usage.ReadMemory

// room tells why this run cannot start next to the running ones, or nothing if it can.
func (l *localRun) room(idle *usage.IdleMeter) func([]lock.Info) lock.Reason {
	return func(running []lock.Info) lock.Reason {
		share, ready := idle.Share(time.Now())
		if !ready {
			return lock.Reason{Kind: lock.WaitPause, Text: "rlock is measuring for 10 seconds how busy the processor is"}
		}
		if share < l.idle {
			threads := float64(runtime.NumCPU())
			return lock.Reason{Kind: lock.WaitCores, Text: fmt.Sprintf("it needs %.1f idle processor threads, and %.1f of %.0f were idle in the last 10 seconds", l.idle*threads, share*threads, threads)}
		}
		var expected int64
		for _, other := range running {
			if time.Since(other.Since) < usage.IdleWindow {
				return lock.Reason{Kind: lock.WaitPause, Text: "another run started less than 10 seconds ago"}
			}
			expected += cmp.Or(other.MemBytes, fastlane.AssumedMem)
		}
		m, err := readMemory()
		if err != nil {
			return lock.Reason{Kind: lock.WaitOther, Text: "the free memory cannot be read"}
		}
		if l.local {
			hold := l.hold
			if l.me.MustFinish {
				hold = 1
			}
			return noMemory(m, l.wanted(), held(running, memoryOf(running), hold, l.extra))
		}
		if !m.HoldsBoth(l.need, expected) {
			return lock.Reason{Kind: lock.WaitMemory, Text: fmt.Sprintf("this machine has no room for its %s of memory next to the %s of the running jobs", gib(l.need), gib(expected))}
		}
		return lock.Reason{}
	}
}

func noMemory(m usage.Memory, need, held int64) lock.Reason {
	if !m.Exhausted() && m.Available >= need+held+usage.Reserve {
		return lock.Reason{}
	}
	return lock.Reason{Kind: lock.WaitMemory, Text: fmt.Sprintf("it needs %s of memory. %s is free, but rlock keeps %s of that for what the running jobs may still use and %s for the machine", gib(need), gib(m.Available), gib(held), gib(usage.Reserve))}
}

// wanted is the memory that must be free before this run starts.
func (l *localRun) wanted() int64 {
	if l.me.MustFinish {
		return l.need + l.extra
	}
	return l.need
}

func (l *localRun) lacking(m usage.Memory, running int) string {
	if m.Exhausted() {
		return fmt.Sprintf("this machine is out of memory, with %s of swap in use, so smaller runs go first", gib(m.SwapUsed))
	}
	need := min(l.need, m.Total/3)
	switch {
	case l.me.MustFinish:
		need = l.wanted()
	case l.local && running == 0 && l.basis == 0 && !l.told:
		need = min(need, fastlane.UsualMem)
	}
	need += usage.Reserve
	if m.Available >= need {
		return ""
	}
	return fmt.Sprintf("it needs %s of free memory, counting %s for the machine, and %s is free, so smaller runs go first", gib(need), gib(usage.Reserve), gib(m.Available))
}

// memoryOf is what each running job uses now.
func memoryOf(running []lock.Info) []int64 {
	procs, err := usage.Processes()
	if err != nil {
		procs = nil
	}
	now := make([]int64, len(running))
	for i, other := range running {
		used, _ := usage.Tree(procs, other.PID, nil)
		now[i] = used.MemBytes
	}
	return now
}

// held is the memory to keep free for the running jobs: a share of what they asked for and
// do not use yet, or all of it and some extra for one that must finish.
func held(running []lock.Info, now []int64, share float64, extra int64) int64 {
	var total int64
	for i, other := range running {
		asked := cmp.Or(other.MemBytes, fastlane.AssumedMem)
		if other.MustFinish {
			total += max(0, asked+extra-now[i])
			continue
		}
		total += int64(share * float64(max(0, asked-now[i])))
	}
	return total
}

func (l *localRun) acquire(ctx context.Context) (*lock.Lease, error) {
	l.me.Weight, l.me.MemBytes = 0, l.need
	last := lock.Wait{Position: -1}
	var printed, warned, checked time.Time
	var lacks lock.Reason
	short := false
	l.res.Enough = func() lock.Reason {
		if lacks != (lock.Reason{}) && time.Since(checked) < memoryEvery {
			return lacks
		}
		checked, lacks = time.Now(), lock.Reason{}
		if !l.protect {
			return lacks
		}
		m, err := readMemory()
		if err != nil {
			return lacks
		}
		why := l.lacking(m, len(l.res.State().Running()))
		if why == "" {
			return lacks
		}
		short = true
		lacks = lock.Reason{Kind: lock.WaitMemory, Text: why}
		if time.Since(warned) >= repeatEvery {
			warned = time.Now()
			fmt.Fprintf(os.Stderr, "[rlock] it is your turn, but %s: %s.\n", why, l.estimate())
		}
		return lacks
	}
	defer func() { l.res.Enough = nil }()
	looked := time.Now()
	var said time.Time
	var saidWhy string
	var saidPlace int
	lease, err := l.res.Acquire(ctx, l.me, func(w lock.Wait) {
		if l.rec.WaitedFor == nil {
			l.rec.WaitedFor = map[string]int64{}
		}
		l.rec.WaitedFor[w.Why.Kind] += time.Since(looked).Milliseconds()
		looked = time.Now()
		if w.Why.Text != "" && w.Why.Kind != lock.WaitPause && time.Since(said) >= repeatEvery && (w.Why.Kind != saidWhy || w.Position != saidPlace) {
			said, saidWhy, saidPlace = time.Now(), w.Why.Kind, w.Position
			l.say("waits at #%d because %s", w.Position+1, w.Why.Text)
		}
		if w.Holder == nil && lacks != (lock.Reason{}) || (short || w.Position == last.Position) && time.Since(printed) < repeatEvery {
			return
		}
		last, printed = w, time.Now()
		fmt.Fprintln(os.Stderr, waitMessage(l.res.Name, w))
		if l.managed != nil && l.managed.ID != "" {
			_ = remote.MarkBlocked(l.managed.ID, w.Why.Text)
		}
	})
	switch {
	case err == nil && l.me.Fair:
		if err := l.res.TookTurn(l.me); err != nil {
			fmt.Fprintln(os.Stderr, "[rlock] could not record this turn:", err)
		}
	case errors.Is(err, lock.ErrLeft):
		return nil, err
	case err != nil && lacks != (lock.Reason{}):
		return nil, fmt.Errorf("this machine never had enough free memory (%s needed)", gib(l.wanted()))
	case err != nil:
		return nil, fmt.Errorf("%q is still busy", l.res.Name)
	}
	return lease, err
}

func awaitHost(ctx context.Context, plan remote.Plan) bool {
	tick := time.NewTicker(probeEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
			if plan.Reachable(ctx) {
				return true
			}
		}
	}
}

func onlyGoWork(cfg match.Config, command, cwd string) bool {
	m, err := match.New(cfg)
	return err == nil && m.OnlyGoWork(command, cwd)
}

func spareSettings(project string) (map[string]map[string]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return remote.SpareSettings(home, project)
}

type limits struct {
	jobs   int
	beside bool
	// mustFinish keeps a run going when memory is short. yields tells whether another such run is going.
	mustFinish bool
	yields     func() bool
	say        func(format string, args ...any)
	memory     int64
	cpus       string
	hotCPUs    string
	heat       usage.Thermometer
	grace      func() (first, last time.Duration)
}

func workerLimits() (limits, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return limits{}, err
	}
	l := limits{cpus: os.Getenv("RLOCK_CPUS"), hotCPUs: os.Getenv("RLOCK_HOT_CPUS"), heat: usage.ReadTemperature(usage.TemperatureFile(home))}
	if l.jobs, err = jobLimit(os.Getenv("RLOCK_JOBS")); err != nil {
		return limits{}, err
	}
	l.memory, err = memoryLimit(os.Getenv("RLOCK_MEMORY_GB"))
	return l, err
}

func jobLimit(setting string) (int, error) {
	if setting == "" {
		return 1, nil
	}
	jobs, err := strconv.Atoi(setting)
	if err != nil || jobs < 1 {
		return 0, fmt.Errorf("RLOCK_JOBS must be a whole number above 0, not %q", setting)
	}
	return jobs, nil
}

func memoryLimit(setting string) (int64, error) {
	if setting == "" {
		return 0, nil
	}
	gb, err := strconv.ParseFloat(setting, 64)
	if err != nil || gb <= 0 {
		return 0, fmt.Errorf("RLOCK_MEMORY_GB must be a number above 0, not %q", setting)
	}
	return int64(gb * (1 << 30)), nil
}

func gib(n int64) string {
	if n < 1<<30 {
		return mib(n)
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

func identify(cwd string, cfg match.Config) match.Identity {
	return match.IdentifyRun(cwd, cfg, match.SessionDir, match.TempDirs()...)
}

func finish(rec *history.Run, r result, took time.Duration) {
	rec.RunMS, rec.ExitCode = took.Milliseconds(), r.code
	if r.code != 0 {
		rec.Outcome = history.Failed
	}
	if r.stopped {
		rec.Outcome = history.Interrupted
	}
	if r.state != nil {
		t := usage.FromState(r.state)
		if r.peak.CPU() > t.User+t.Sys {
			t.User, t.Sys = r.peak.User, r.peak.Sys
		}
		rec.UserCPUMS, rec.SysCPUMS = t.User.Milliseconds(), t.Sys.Milliseconds()
		rec.MaxProcBytes = t.MaxProcBytes
		rec.PeakMemBytes = max(r.peak.MemBytes, t.MaxProcBytes)
		rec.PeakProcs = max(r.peak.Procs, 1)
	}
}

type result struct {
	code    int
	state   *os.ProcessState
	peak    usage.Peak
	stopped bool
}

func (l limits) tell(format string, args ...any) {
	if l.say != nil {
		l.say(format, args...)
	}
}

// guard is what stops a run when memory is short, and after how many looks. It is nil for a run that nothing stops.
func (l limits) guard(protect bool, read usage.MemoryReader) (usage.MemoryReader, int) {
	switch {
	case l.mustFinish || !protect && !l.beside:
		return nil, 0
	case l.beside:
		return usage.CriticalBelow(usage.Reserve, read), besideLimit
	case l.yields == nil:
		return read, guardLimit
	}
	// The first run normally carries on, but not at the cost of one that must finish.
	return func() (usage.Memory, error) {
		m, err := read()
		m.Critical = m.Critical || err == nil && m.Available < usage.Reserve && l.yields()
		return m, err
	}, guardLimit
}

func execute(args []string, held string, child *atomic.Pointer[os.Process], protect bool, limit limits, cancelled <-chan struct{}) result {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "RLOCK_HELD="+held)
	before, limited := usage.ReadThreads(usage.ThreadDir)
	if err := cmd.Start(); err != nil {
		if errors.Is(err, syscall.EAGAIN) {
			reason := "the system refused another process"
			if limited && before.Tight() {
				reason = fmt.Sprintf("this container is at its limit of %d processes and threads (%d in use)", before.Max, before.Used)
			}
			fmt.Fprintf(os.Stderr, "[rlock] this command could not start: %s. Nothing was run and the command itself may be fine. Try again later.\n", reason)
			return result{code: exitTimeout}
		}
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return result{code: exitNoExec}
	}
	var watcher *usage.Watcher
	if child != nil {
		child.Store(cmd.Process)
		watcher = usage.Watch(usage.Processes, cmd.Process.Pid, sampleFirst, sampleEvery)
	}
	exited := make(chan struct{})
	var guard sync.WaitGroup
	var stopped, tooBig atomic.Bool
	memory, strikes := limit.guard(protect, readMemory)
	if watcher != nil && memory != nil {
		hint := ""
		if limit.yields != nil {
			hint = " If it must not be stopped, use rlock run -must-finish, which waits for more room first."
		}
		guard.Go(func() {
			select {
			case <-exited:
			case m := <-usage.Guard(memory, guardEvery, strikes, exited):
				stopped.Store(true)
				limit.tell("is stopped, because the machine is out of memory")
				fmt.Fprintf(os.Stderr, "[rlock] stopping this run: the machine is out of memory (%s free, %s of swap in use). The command itself may be fine; run it again later.%s\n", gib(m.Available), gib(m.SwapUsed), hint)
				watcher.Terminate(stopGrace)
			}
		})
	}
	if watcher != nil && limit.memory > 0 {
		guard.Go(func() {
			select {
			case <-exited:
			case used := <-watcher.Limit(limit.memory):
				tooBig.Store(true)
				limit.tell("is stopped, because it uses %s of memory and a run may use %s", gib(used), gib(limit.memory))
				fmt.Fprintf(os.Stderr, "[rlock] stopping this run: it is using %s of memory and a run may use %s on this machine. Running it again will not help until it needs less.\n", gib(used), gib(limit.memory))
				watcher.Terminate(limitGrace)
			}
		})
	}
	if watcher != nil && limit.cpus != "" && limit.hotCPUs != "" {
		guard.Go(func() {
			usage.WatchHeat(limit.heat, heatEvery, exited, func(celsius int, hot bool) {
				cpus, message := limit.cpus, fmt.Sprintf("the processor has cooled to %d °C, so this run uses threads %s again", celsius, limit.cpus)
				if hot {
					cpus, message = limit.hotCPUs, fmt.Sprintf("the processor is at %d °C, so this run only uses threads %s until it is below %d °C", celsius, limit.hotCPUs, usage.CoolAt)
				}
				if err := watcher.Pin(cpus); err != nil {
					message = fmt.Sprintf("the processor is at %d °C, but changing this run to threads %s failed: %v", celsius, cpus, err)
				}
				fmt.Fprintf(os.Stderr, "[rlock] %s.\n", message)
			})
		})
	}
	if watcher != nil && cancelled != nil {
		guard.Go(func() {
			select {
			case <-exited:
			case <-cancelled:
				first, last := cancelGrace, stopGrace
				if limit.grace != nil {
					first, last = limit.grace()
				}
				select {
				case <-exited:
				case <-time.After(first):
				}
				watcher.Terminate(last)
			}
		})
	}
	err := cmd.Wait()
	close(exited)
	guard.Wait()
	r := result{state: cmd.ProcessState, stopped: stopped.Load()}
	if watcher != nil {
		r.peak = watcher.Stop()
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		r.code = ee.ExitCode()
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			r.code = 128 + int(ws.Signal())
		}
	}
	if r.stopped || tooBig.Load() {
		r.code = exitMemory
	}
	if after, ok := usage.ReadThreads(usage.ThreadDir); limited && ok && r.code != 0 && after.Refused > before.Refused {
		fmt.Fprintf(os.Stderr, "[rlock] while this ran, the container was at its limit of %d processes and threads %d times, so something could not start. The failure may come from that and not from the command.\n", after.Max, after.Refused-before.Refused)
	}
	select {
	case <-cancelled:
		r.code, r.stopped = exitSignal, true
	default:
	}
	return r
}

func record(r history.Run) {
	if err := historyStore().Append(r); err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] could not record run history:", err)
	}
}

func historyStore() history.Store {
	return history.Store{Dir: history.DefaultDir(lock.DefaultRoot())}
}

func displayCommand(args []string) string {
	if len(args) == 3 && (args[0] == "bash" || args[0] == "sh" || args[0] == "zsh") && args[1] == "-c" {
		return args[2]
	}
	return match.Join(args)
}

func waitMessage(name string, w lock.Wait) string {
	who := "another run"
	if w.Holder != nil {
		who = fmt.Sprintf("%s, running for %s", w.Holder.Label(), w.Holder.Age())
	}
	why := ""
	if w.Why.Text != "" {
		why = "It waits because " + w.Why.Text + ". "
	}
	return fmt.Sprintf("[rlock] %q is busy: held by %s. You are #%d in the queue and will start automatically when it is your turn. %sHeavy runs are serialised so concurrent tests do not fight over ports and CPU. Waiting is expected: do not kill this, bypass it, or start other heavy commands.", name, who, w.Position+1, why)
}

func statusCmd(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	pc := fs.Bool("pc", false, "show the queue of the PC")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	var states []lock.State
	var err error
	if *pc {
		var worker remote.WorkerStatus
		worker, err = remote.Status(context.Background(), filepath.Join(filepath.Dir(match.GlobalPath()), "remote.json"))
		states = worker.Resources
		for i := range states {
			states[i].Resource = worker.Host + " / " + lock.Printable(states[i].Resource, 80)
		}
	} else {
		states, err = lock.List(lock.DefaultRoot())
		states = currentSetup().on.Shown(states)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(states)
		return 0
	}
	if len(states) == 0 {
		fmt.Println("no resources in use yet")
		return 0
	}
	for _, s := range states {
		if s.Holder == nil {
			fmt.Printf("%s: free\n", s.Resource)
		} else {
			fmt.Printf("%s: HELD by %s for %s\n", s.Resource, s.Holder.Label(), s.Holder.Age())
		}
		for _, b := range s.Beside {
			fmt.Printf("  also running for %s: %s\n", b.Age(), b.Label())
		}
		for i, q := range s.Queue {
			fmt.Printf("  #%d waiting %s: %s\n", i+1, q.Age(), q.Label())
			if q.Why != "" {
				fmt.Printf("     because %s\n", lock.Printable(q.Why, 500))
			}
			if q.Stays != "" {
				fmt.Printf("     not on EC2 because %s\n", lock.Printable(q.Stays, 500))
			}
		}
		for _, l := range s.Light {
			fmt.Printf("  running without the lock for %s (%.1f cores, %d MB): %s\n", l.Age(), l.Weight, l.MemBytes>>20, l.Label())
		}
	}
	return 0
}

func logsCmd(args []string) int {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	if code, ok := parse(fs, args, 1); !ok {
		return code
	}
	pid := 0
	if fs.NArg() > 0 {
		n, err := strconv.Atoi(fs.Arg(0))
		if err != nil || n < 1 {
			return misused("logs", "%q is not the process number of a job", fs.Arg(0))
		}
		pid = n
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	dir := joblog.Dir(lock.DefaultRoot())
	info, statErr := os.Stdout.Stat()
	color := statErr == nil && info.Mode()&os.ModeCharDevice != 0 && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	err := joblog.Follower{
		Dir: dir, Locks: lock.DefaultRoot(), Out: os.Stdout,
		PID: pid, Poll: logsEvery, Color: color,
	}.Run(ctx)
	switch {
	case errors.Is(err, joblog.ErrNoJob):
		fmt.Fprintf(os.Stderr, "[rlock] no job with pid %d. Running jobs: %s\n", pid, followable(dir))
		return 1
	case err != nil:
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	return 0
}

func followable(dir string) string {
	jobs, err := joblog.Live(dir, lock.DefaultRoot())
	if err != nil {
		return err.Error()
	}
	var live []string
	for _, job := range jobs {
		live = append(live, fmt.Sprintf("%d %s", job.PID, joblog.Who(job.Project, "")))
	}
	return cmp.Or(strings.Join(live, ", "), "none")
}

func historyCmd(args []string) int {
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	n := fs.Int("n", 20, "how many runs to show")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	runs, err := historyStore().Since(time.Time{})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	runs = runs[max(0, len(runs)-*n):]
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(runs)
		return 0
	}
	if len(runs) == 0 {
		fmt.Println("no runs recorded yet")
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STARTED\tPROJECT\tRESULT\tWAITED\tRAN\tCPU\tPEAK MEM\tCOMMAND")
	for _, r := range runs {
		cores := "-"
		if r.RunMS > 0 {
			cores = fmt.Sprintf("%.1f", float64(r.UserCPUMS+r.SysCPUMS)/float64(r.RunMS))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Start.Local().Format("Jan 02 15:04"), projectLabel(r), outcome(r),
			waited(r), ms(r.RunMS), cores, mib(r.PeakMemBytes), short(r.Command, 70))
	}
	tw.Flush()
	fmt.Printf("\nDashboard: rlock dashboard (or rlock service install to keep it running)\n")
	return 0
}

func short(cmd string, n int) string {
	return lock.Printable(strings.Join(strings.Fields(cmd), " "), n)
}

func projectLabel(r history.Run) string {
	who := lock.Printable(r.Project, 80)
	if r.Host != "" {
		who += "@" + lock.Printable(r.Host, 80)
	}
	if r.Worktree != "" {
		who += " [" + lock.Printable(r.Worktree, 80) + "]"
	}
	return who
}

func waited(r history.Run) string {
	if r.FastLane {
		return "no lock"
	}
	return ms(r.WaitMS)
}

func outcome(r history.Run) string {
	if r.Outcome == history.Failed {
		return fmt.Sprintf("failed (%d)", r.ExitCode)
	}
	return r.Outcome
}

func ms(v int64) string {
	return (time.Duration(v) * time.Millisecond).Round(time.Second).String()
}

func mib(b int64) string {
	switch {
	case b == 0:
		return "-"
	case b < 1<<20:
		return "<1 MB"
	}
	return fmt.Sprintf("%d MB", b/(1<<20))
}

// loginOn tells whether the dashboard asks for a login, which only the global config can switch off.
func loginOn() bool {
	cfg, _ := match.Load(match.GlobalPath(), "")
	return cfg.DashboardLogin == nil || *cfg.DashboardLogin
}

// dashboardLink prints the link that signs a browser in, or replaces the key behind it.
func dashboardLink(args []string) int {
	fs := flag.NewFlagSet("dashboard link", flag.ContinueOnError)
	addr := fs.String("addr", dashboard.DefaultAddr, "address and port of the page")
	fresh := fs.Bool("new", false, "replace the key, which signs every browser out")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	if !loginOn() {
		fmt.Fprintf(os.Stderr, "[rlock] the login is switched off with \"dashboard_login\": false in %s, so there is no link\n", match.GlobalPath())
		return 1
	}
	file := dashboard.KeyFile(match.GlobalPath())
	read := dashboard.Key
	if *fresh {
		read = dashboard.NewKey
	}
	key, err := read(file)
	if err != nil {
		fmt.Fprintln(os.Stderr, "rlock dashboard link:", err)
		return 1
	}
	fmt.Println(dashboard.Link(dashboard.URL(*addr), key))
	if *fresh {
		fmt.Fprintln(os.Stderr, "[rlock] every browser is signed out now")
	}
	fmt.Fprintln(os.Stderr, "[rlock] open the link in the browser once. It is a key: whoever has it can use the dashboard.")
	return 0
}

func dashboardCmd(args []string) int {
	if len(args) > 0 && args[0] == "link" {
		return dashboardLink(args[1:])
	}
	fs := flag.NewFlagSet("dashboard", flag.ContinueOnError)
	addr := fs.String("addr", dashboard.DefaultAddr, "address and port of the page")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rlock dashboard: %v\nIf the background service is running, open %s instead (rlock service status).\n", err, dashboard.URL(*addr))
		return 1
	}
	srv := dashboard.Server{Store: historyStore(), LockRoot: lock.DefaultRoot(), GlobalConfig: match.GlobalPath(), Extensions: loadExtensions}
	fmt.Fprintf(os.Stderr, "rlock dashboard on %s\n", dashboard.URL(ln.Addr().String()))
	switch info, statErr := os.Stderr.Stat(); {
	case !loginOn():
		fmt.Fprintln(os.Stderr, "[rlock] the login is switched off (dashboard_login): everyone who reaches this address can read and change things")
	default:
		key, err := dashboard.Key(dashboard.KeyFile(match.GlobalPath()))
		if err != nil {
			ln.Close()
			fmt.Fprintln(os.Stderr, "rlock dashboard:", err)
			return 1
		}
		// The link is a key, so it goes to a terminal only, and never into a log.
		if statErr == nil && info.Mode()&os.ModeCharDevice != 0 {
			fmt.Fprintf(os.Stderr, "Sign in once with %s\n", dashboard.Link(dashboard.URL(ln.Addr().String()), key))
		} else {
			fmt.Fprintln(os.Stderr, "To sign a browser in, run: rlock dashboard link")
		}
	}
	// The background work of extensions ends with the dashboard, so a signal is waited for here.
	ctx, stop := interruptible()
	defer stop()
	background := make(chan struct{})
	go func() {
		defer close(background)
		srv.Background(ctx)
	}()
	handler := srv.Handler()
	// localhost may mean ::1 to a browser. Nobody else should be able to answer there.
	var also net.Listener
	if host, port, splitErr := net.SplitHostPort(ln.Addr().String()); splitErr == nil && host == "127.0.0.1" {
		if also, err = net.Listen("tcp6", net.JoinHostPort("::1", port)); err == nil {
			go http.Serve(also, handler)
		} else if errors.Is(err, syscall.EADDRINUSE) {
			fmt.Fprintf(os.Stderr, "[rlock] another program listens on [::1]:%s, so open the dashboard as 127.0.0.1 and not as localhost\n", port)
		}
	}
	go func() {
		<-ctx.Done()
		ln.Close()
		if also != nil {
			also.Close()
		}
	}()
	err = http.Serve(ln, handler)
	stop()
	<-background
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "rlock dashboard:", err)
		return 1
	}
	return 0
}

func serviceCmd(args []string) int {
	if len(args) == 0 {
		return misused("service", "expected install, uninstall or status")
	}
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	addr := fs.String("addr", dashboard.DefaultAddr, "address and port of the page")
	if code, ok := parse(fs, args[1:], 0); !ok {
		return code
	}
	switch args[0] {
	case "install":
		bin, err := installedBinary()
		if err != nil {
			fmt.Fprintln(os.Stderr, "rlock service:", err)
			return 1
		}
		env := map[string]string{}
		for _, k := range []string{"RLOCK_DIR", "RLOCK_CONFIG"} {
			if v := os.Getenv(k); v != "" {
				env[k] = v
			}
		}
		path, err := service.Install(service.Config{Binary: bin, Addr: *addr, LogDir: lock.DefaultRoot(), Env: env})
		if err != nil {
			fmt.Fprintln(os.Stderr, "rlock service:", err)
			return 1
		}
		fmt.Printf("installed %s\nThe dashboard starts at login and restarts if it stops: %s\n", path, dashboard.URL(*addr))
		if loginOn() {
			fmt.Println("Sign a browser in with the link from: rlock dashboard link")
		}
	case "uninstall":
		if err := service.Uninstall(); err != nil {
			fmt.Fprintln(os.Stderr, "rlock service:", err)
			return 1
		}
		fmt.Println("dashboard service stopped and removed")
	case "status":
		s, err := service.Current()
		if err != nil {
			fmt.Fprintln(os.Stderr, "rlock service:", err)
			return 1
		}
		switch {
		case !s.Installed:
			fmt.Println("not installed (rlock service install)")
		case s.Running:
			fmt.Printf("running (pid %s): %s\n", s.PID, dashboard.URL(*addr))
		default:
			fmt.Printf("installed but not running; see %s\n", filepath.Join(lock.DefaultRoot(), "dashboard.log"))
			return 1
		}
	default:
		return misused("service", "expected install, uninstall or status, not %q", args[0])
	}
	return 0
}

func installedBinary() (string, error) {
	bin, err := os.Executable()
	if err != nil {
		return "", err
	}
	if bin, err = filepath.EvalSymlinks(bin); err != nil {
		return "", err
	}
	if strings.Contains(bin, string(filepath.Separator)+"go-build") {
		return "", fmt.Errorf("this is a temporary `go run` binary; install rlock first (go install github.com/pubhond/rlock@latest) and run that one")
	}
	return bin, nil
}

var makeTarget = regexp.MustCompile(`^([A-Za-z0-9_.-]*(?:test|e2e|integration|fuzz|check)[A-Za-z0-9_.-]*):($|[^=])`)
var longLived = regexp.MustCompile(`(^|-)(up|down|stop|logs|watch|user|status)$`)

func initCmd(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	force := fs.Bool("f", false, "overwrite an existing "+match.ProjectFile)
	if code, ok := parse(fs, args, 1); !ok {
		return code
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	path := filepath.Join(dir, match.ProjectFile)
	if _, err := os.Stat(path); err == nil && !*force {
		fmt.Fprintf(os.Stderr, "%s exists (use -f to overwrite)\n", path)
		return 1
	}
	cfg := match.Config{Project: match.Identify(dir, match.Config{}).Project}
	if targets := makeTargets(filepath.Join(dir, "Makefile")); len(targets) > 0 {
		cfg.Match = []string{"make (" + strings.Join(targets, "|") + `)(\s|$)`}
	}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("wrote %s\n%s\n", path, data)
	return 0
}

func cleanupCmd(args []string) int {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	apply := fs.Bool("apply", false, "remove what the list shows")
	daily := fs.Bool("daily", false, "what rlock itself runs after a job: remove at most once a day, if worker.json allows it, and write to cleanup.log")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	c, automatic, err := remote.NewCleanup(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	ctx := context.Background()
	switch {
	case *daily && !automatic:
		return 0
	case *daily:
		err = logCleanup(ctx, c)
	case *apply:
		err = c.Apply(ctx, func(line string) { fmt.Println(line) })
	default:
		err = listCleanup(ctx, c)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	return 0
}

func listCleanup(ctx context.Context, c remote.Cleanup) error {
	found, err := c.Find(ctx)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		fmt.Println("nothing to clean up")
	}
	for _, l := range found {
		fmt.Println("would remove", l)
	}
	return nil
}

func logCleanup(ctx context.Context, c remote.Cleanup) error {
	f, err := os.OpenFile(filepath.Join(lock.DefaultRoot(), "cleanup.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	say := func(line string) { fmt.Fprintln(f, time.Now().Format(time.DateTime), line) }
	if err := c.Daily(ctx, say); err != nil {
		say("cleanup failed: " + err.Error())
		return err
	}
	return nil
}

func makeTargets(makefile string) []string {
	data, err := os.ReadFile(makefile)
	if err != nil {
		return nil
	}
	var targets []string
	for line := range strings.SplitSeq(string(data), "\n") {
		m := makeTarget.FindStringSubmatch(line)
		if m == nil || longLived.MatchString(m[1]) || slices.Contains(targets, m[1]) {
			continue
		}
		targets = append(targets, m[1])
	}
	return targets
}
