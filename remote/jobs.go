package remote

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/lock"
)

const (
	askTime      = 30 * time.Second
	confirmEvery = 2 * time.Second
	confirmTime  = 30 * time.Second
	noResultCode = 125
)

// ErrUsage marks a mistake in the arguments of a job command.
var ErrUsage = errors.New("expected list, status, logs, cancel, collect or edit")

type UsageError struct{ Problem string }

func (e UsageError) Error() string { return e.Problem }

func (UsageError) Is(target error) bool { return target == ErrUsage }

type HelpError struct{ Flags *flag.FlagSet }

func (HelpError) Error() string { return "help was asked for" }

func usageError(format string, args ...any) error {
	return UsageError{fmt.Sprintf(format, args...)}
}

// JobCommand runs `rlock job ...` and prints the answer to stdout.
func JobCommand(ctx context.Context, configPath string, args []string) error {
	if len(args) == 0 {
		return ErrUsage
	}
	c := jobCommand{ctx: ctx, config: configPath, out: os.Stdout, flags: flag.NewFlagSet("job "+args[0], flag.ContinueOnError)}
	c.flags.SetOutput(io.Discard)
	c.flags.BoolVar(&c.json, "json", false, "print JSON")
	run, ok := map[string]func([]string) error{
		"status": c.status, "logs": c.logs, "cancel": c.cancel, "list": c.list, "collect": c.collect, "edit": c.edit,
	}[args[0]]
	if !ok {
		return usageError("%v, not %q", ErrUsage, args[0])
	}
	return run(args[1:])
}

// ExtraJobs lists jobs that did not go over SSH, for rlock job list. It is set
// by the program, which knows about batches.
var ExtraJobs func(ctx context.Context, limit int, wanted []string) []JobStatus

type jobCommand struct {
	ctx    context.Context
	config string
	out    io.Writer
	flags  *flag.FlagSet
	json   bool
}

// parse takes the flags before and after the job ID.
func (c *jobCommand) parse(args []string, ids int) (string, error) {
	var words []string
	for {
		err := c.flags.Parse(args)
		if errors.Is(err, flag.ErrHelp) {
			return "", HelpError{c.flags}
		}
		if err != nil {
			return "", usageError("%v", err)
		}
		if c.flags.NArg() == 0 {
			break
		}
		words, args = append(words, c.flags.Arg(0)), c.flags.Args()[1:]
	}
	if len(words) != ids {
		return "", usageError("expected %d job ID, got %d", ids, len(words))
	}
	if ids == 0 {
		return "", nil
	}
	if !validID.MatchString(words[0]) {
		return "", usageError("invalid job ID %q", words[0])
	}
	return words[0], nil
}

func (c *jobCommand) given(name string) bool {
	found := false
	c.flags.Visit(func(f *flag.Flag) { found = found || f.Name == name })
	return found
}

// plan prefers the host a job was sent to over the one that is configured now.
func (c *jobCommand) plan(id string) (Plan, error) {
	if id != "" {
		if s, err := recall(id); err == nil {
			return s.Plan, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return Plan{}, err
		}
	}
	var cfg struct {
		Host       string `json:"host"`
		UserBinary bool   `json:"user_binary"`
	}
	if err := readJSON(c.config, &cfg); err != nil {
		return Plan{}, err
	}
	if err := checkHost(cfg.Host); err != nil {
		return Plan{}, err
	}
	return Plan{Host: cfg.Host, UserBinary: cfg.UserBinary}, nil
}

func (p Plan) ask(ctx context.Context, answer any, action string, args ...string) error {
	words := append([]string{action}, args...)
	if err := safeWords(words); err != nil {
		return err
	}
	argv := append(strings.Fields(sshOptions), p.Host, p.binary(), "worker")
	cmd := exec.CommandContext(ctx, "ssh", append(argv, words...)...)
	var problem bytes.Buffer
	cmd.Stderr = &problem
	data, err := cmd.Output()
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", p.Host, ctx.Err())
	}
	if err != nil {
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == sshFailed {
			return fmt.Errorf("%s: %w", p.Host, ErrUnavailable)
		}
		said := strings.TrimPrefix(strings.TrimSpace(problem.String()), "[rlock] ")
		return fmt.Errorf("%s: %s", p.Host, cmp.Or(said, err.Error()))
	}
	return json.Unmarshal(data, answer)
}

func (p Plan) jobStatus(ctx context.Context, id string) (JobStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	var s JobStatus
	err := p.ask(ctx, &s, "job-status", id)
	s.Host = p.Host
	if err == nil && s.JobID != id {
		return JobStatus{}, fmt.Errorf("%s answered about another job than %s", p.Host, id)
	}
	return s, err
}

func (c *jobCommand) print(answer any, text func(io.Writer)) error {
	if c.json {
		return json.NewEncoder(c.out).Encode(answer)
	}
	var b bytes.Buffer
	text(&b)
	_, err := c.out.Write(b.Bytes())
	return err
}

func (c *jobCommand) status(args []string) error {
	id, err := c.parse(args, 1)
	if err != nil {
		return err
	}
	if isLocalJob(id) {
		ans, err := answerJob("job-status", []string{id})
		if err != nil {
			return err
		}
		s := ans.(JobStatus)
		return c.print(s, func(w io.Writer) { s.describe(w) })
	}
	p, err := c.plan(id)
	if err != nil {
		return err
	}
	s, err := p.jobStatus(c.ctx, id)
	if err != nil {
		return err
	}
	return c.print(s, func(w io.Writer) { s.describe(w) })
}

// Describe writes the status for a person.
func (s JobStatus) Describe(w io.Writer) { s.describe(w) }

const describedLimit = 4096

func (s JobStatus) describe(w io.Writer) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	defer tw.Flush()
	line := func(name, value string) {
		if value != "" {
			fmt.Fprintf(tw, "%s:\t%s\n", name, lock.Printable(value, describedLimit))
		}
	}
	when := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Local().Format(time.DateTime)
	}
	line("job", s.JobID)
	line("host", s.Host)
	line("status", s.Status)
	if s.CancelRequested && !s.over() {
		line("note", "a cancellation was requested")
	}
	line("waiting for", s.BlockedReason)
	line("error", s.ErrorSummary)
	line("command", s.Command)
	for _, name := range slices.Sorted(maps.Keys(s.Parts)) {
		line("part "+name, s.Parts[name])
	}
	line("image", s.Image)
	line("tags", strings.Join(s.Tags, ", "))
	if len(s.GPUIndices) > 0 {
		line("GPUs", strings.Trim(fmt.Sprint(s.GPUIndices), "[]"))
	}
	if s.ExitCode != nil {
		line("exit code", strconv.Itoa(*s.ExitCode))
	}
	line("queued", when(s.QueuedAt))
	if s.Status == stateQueued {
		line("gives up", when(s.GiveUpAt))
		if s.ExpectedWaitSec != nil {
			about := "in about "
			if s.ExpectedIsMinimum {
				about = "in no less than "
			}
			line("expected turn", about+seconds(*s.ExpectedWaitSec))
		}
		line("warning", s.Warning)
	}
	line("started", when(s.StartedAt))
	line("finished", when(s.FinishedAt))
	if s.DurationSec > 0 {
		line("ran for", seconds(s.DurationSec))
	}
	if s.Parts == nil {
		line("log", strconv.FormatInt(s.LogBytes, 10)+" bytes")
	}
	for _, a := range s.Artifacts {
		line("artifact", printable(a.Path)+" ("+size(a.SizeBytes)+")")
	}
	if s.ArtifactsTruncated {
		line("artifact", "and more")
	}
}

func seconds(n float64) string {
	return time.Duration(n * float64(time.Second)).Round(time.Second).String()
}

func (c *jobCommand) logs(args []string) error {
	stream := c.flags.String("stream", streamJoined, "what to show: combined, stdout or stderr")
	tail := c.flags.Int64("tail", defaultTail, "how many of the last lines to show")
	offset := c.flags.Int64("offset", 0, "show the output from this byte on, instead of the last lines")
	most := c.flags.Int64("max-bytes", defaultPage, "show at most this many bytes, up to 131072")
	collapsed := c.flags.Bool("collapse", false, "show only the last state of progress bars")
	id, err := c.parse(args, 1)
	if err != nil {
		return err
	}
	from := int64(fromTail)
	if c.given("offset") {
		from = *offset
	}
	switch {
	case logFiles[*stream] == "":
		return usageError("unknown stream %q, expected combined, stdout or stderr", *stream)
	case c.given("offset") && c.given("tail"):
		return usageError("-offset and -tail exclude each other")
	case c.given("offset") && *offset < 0:
		return usageError("-offset must not be negative")
	case *tail < 1:
		return usageError("-tail must be above 0")
	case *most < 1 || *most > largestPage:
		return usageError("-max-bytes must be between 1 and %d", largestPage)
	}
	var page LogPage
	if isLocalJob(id) {
		ans, err := answerJob("job-logs", []string{id, *stream, strconv.FormatInt(from, 10), strconv.FormatInt(*tail, 10), strconv.FormatInt(*most, 10)})
		if err != nil {
			return err
		}
		page = ans.(LogPage)
	} else {
		p, err := c.plan(id)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(c.ctx, askTime)
		defer cancel()
		err = p.ask(ctx, &page, "job-logs", id, *stream, strconv.FormatInt(from, 10), strconv.FormatInt(*tail, 10), strconv.FormatInt(*most, 10))
		if err != nil {
			return err
		}
		page.Host = p.Host
		if s, err := recall(id); err == nil {
			page.Content = s.Plan.bundle.restore(page.Content, s.Home)
		}
	}
	if *collapsed {
		page.Content = collapse(page.Content)
	}
	if page.Truncated && !c.json {
		fmt.Fprintf(os.Stderr, "[rlock] bytes %d to %d of %d. Continue with -offset %d\n", page.ByteOffset, page.NextByteOffset, page.TotalBytes, page.NextByteOffset)
	}
	return c.print(page, func(w io.Writer) { io.WriteString(w, page.Content) })
}

func (c *jobCommand) cancel(args []string) error {
	grace := c.flags.Duration("grace", defaultGrace, "give the job this long to stop by itself, at most 10m")
	force := c.flags.Bool("force", false, "end the job at once")
	id, err := c.parse(args, 1)
	switch {
	case err != nil:
		return err
	case *force && c.given("grace") && *grace != 0:
		return usageError("-force and -grace exclude each other")
	case *grace < 0 || *grace > longestGrace:
		return usageError("-grace must be between 0 and %s", longestGrace)
	}
	if *force {
		*grace = 0
	}
	var r cancelReport
	if isLocalJob(id) {
		ans, err := answerJob("job-cancel", []string{id, strconv.FormatInt(grace.Milliseconds(), 10)})
		if err != nil {
			return err
		}
		r = ans.(cancelReport)
		r.Host = LocalHost
	} else {
		p, err := c.plan(id)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(c.ctx, *grace+cancelSlack+askTime)
		defer cancel()
		if err := p.ask(ctx, &r, "job-cancel", id, strconv.FormatInt(grace.Milliseconds(), 10)); err != nil {
			return err
		}
		r.Host = p.Host
	}
	if err := c.print(r, func(w io.Writer) { fmt.Fprintf(w, "%s: %s (was %s)\n", id, r.Status, r.PreviousStatus) }); err != nil {
		return err
	}
	if !r.Finished {
		return fmt.Errorf("job %s has not stopped yet, check it with rlock job status", id)
	}
	return nil
}

func (c *jobCommand) list(args []string) error {
	states := c.flags.String("status", "", "show only these states, separated by commas (default any)")
	limit := c.flags.Int("limit", 20, "show at most this many jobs, up to 200")
	local := c.flags.Bool("local", false, "show the detached jobs of this machine, not those of the PC")
	noBatches := c.flags.Bool("no-batches", false, "leave out the batches sent from this machine")
	if _, err := c.parse(args, 0); err != nil {
		return err
	}
	wanted := cmp.Or(*states, anyState)
	if _, err := parseStates(wanted); err != nil {
		return usageError("%v", err)
	}
	if *limit < 1 || *limit > mostListed {
		return usageError("-limit must be between 1 and %d", mostListed)
	}
	jobs := []JobStatus{}
	if *local {
		ans, err := answerJob("job-list", []string{strconv.Itoa(*limit), wanted})
		if err != nil {
			return err
		}
		for _, s := range ans.([]JobStatus) {
			if s.Host == LocalHost {
				jobs = append(jobs, s)
			}
		}
	} else {
		var batches []JobStatus
		if ExtraJobs != nil && !*noBatches {
			// parseStates was checked above.
			only, _ := parseStates(wanted)
			batches = ExtraJobs(c.ctx, *limit, only)
		}
		p, err := c.plan("")
		if err == nil {
			ctx, cancel := context.WithTimeout(c.ctx, askTime)
			defer cancel()
			err = p.ask(ctx, &jobs, "job-list", strconv.Itoa(*limit), wanted)
		}
		for i := range jobs {
			jobs[i].Host = p.Host
		}
		switch {
		case err == nil:
		case len(batches) == 0:
			return err
		case !errors.Is(err, os.ErrNotExist):
			fmt.Fprintln(os.Stderr, "[rlock] the jobs on the PC are missing from this list:", err)
		}
		if len(batches) > 0 {
			jobs = append(jobs, batches...)
			slices.SortStableFunc(jobs, func(a, b JobStatus) int { return b.QueuedAt.Compare(a.QueuedAt) })
			jobs = jobs[:min(*limit, len(jobs))]
		}
	}
	return c.print(jobs, func(w io.Writer) {
		if len(jobs) == 0 {
			fmt.Fprintln(w, "no jobs")
			return
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		defer tw.Flush()
		fmt.Fprintln(tw, "JOB\tSTATUS\tQUEUED\tRAN\tPROJECT\tCOMMAND")
		for _, s := range jobs {
			command := strings.Join(strings.Fields(s.Command), " ")
			if s.Name != "" {
				command = s.Name + ": " + command
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.JobID, s.Status, s.QueuedAt.Local().Format("Jan 02 15:04"), seconds(s.DurationSec), lock.Printable(s.Project, 80), lock.Printable(command, 60))
		}
	})
}

type collection struct {
	JobID     string        `json:"job_id"`
	Host      string        `json:"host"`
	Status    string        `json:"status"`
	ExitCode  *int          `json:"exit_code,omitempty"`
	Directory string        `json:"directory,omitempty"`
	Artifacts []JobArtifact `json:"artifacts,omitempty"`
	Removed   bool          `json:"removed,omitempty"`
}

func (c *jobCommand) collect(args []string) error {
	clean := c.flags.Bool("clean", false, "remove the job from the machine that ran it once everything is here")
	id, err := c.parse(args, 1)
	if err != nil {
		return err
	}
	if isLocalJob(id) {
		dir, err := trackedDir(id)
		if err != nil {
			return err
		}
		return fmt.Errorf("job %s ran on this machine, so there is nothing to collect; its artifacts are in %s", id, filepath.Join(dir, artifactsName))
	}
	sub, err := recall(id)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("job %s was not sent from this machine, or it was already collected and removed", id)
	}
	if err != nil {
		return err
	}
	p := sub.Plan
	s, err := p.jobStatus(c.ctx, id)
	if err != nil {
		return err
	}
	if !s.over() {
		return fmt.Errorf("job %s is still %s, collect it when it has finished", id, s.Status)
	}
	if err := sub.checkRoot(); err != nil {
		return err
	}
	var returned error
	rec, err := p.Result(id)
	if err != nil {
		if s.ExitCode != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "[rlock] this job left no result, so the files it changed are not known. Collecting its log and artifacts only.")
		rec = history.Run{Host: p.Host, JobID: id, Command: s.Command, Project: s.Project, Resource: s.Resource, Start: s.QueuedAt, Outcome: history.Interrupted, ExitCode: noResultCode}
	} else {
		returned = sub.bringBack(c.ctx)
	}
	saved := p.collect(c.ctx, id, rec)
	if !p.pullArtifacts(c.ctx, s) || !saved {
		return errors.Join(returned, fmt.Errorf("not everything of job %s could be copied, it is still on %s", id, p.Host))
	}
	r := collection{JobID: id, Host: p.Host, Status: s.Status, ExitCode: s.ExitCode, Artifacts: s.Artifacts}
	if dir := filepath.Join(p.Root, ".rlock-artifacts", id); isDir(dir) {
		r.Directory = dir
	}
	if *clean && returned == nil {
		if err := p.command(c.ctx, "clean", id).Run(); err != nil {
			return fmt.Errorf("everything was copied, but job %s could not be removed from %s: %w", id, p.Host, err)
		}
		forget(id)
		r.Removed = true
	}
	shown := c.print(r, func(w io.Writer) {
		fmt.Fprintf(w, "collected %s (%s)\n", id, r.Status)
		if r.Directory != "" {
			fmt.Fprintln(w, "files:", r.Directory)
		}
	})
	if returned != nil {
		returned = fmt.Errorf("not every file that job %s changed was copied back, it is still on %s: %w", id, p.Host, returned)
	}
	return errors.Join(returned, shown)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (s submission) bringBack(ctx context.Context) error {
	p := s.Plan
	data, err := p.command(ctx, "changes", s.ID).Output()
	if err != nil {
		return fmt.Errorf("list changed files: %w", err)
	}
	var c Changes
	if err := json.Unmarshal(data, &c); err != nil {
		return err
	}
	shipped, err := os.MkdirTemp("", "rlock-sent-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(shipped)
	deleted, err := s.asSent(c.Changed, shipped)
	if err != nil {
		return err
	}
	gone, incomplete := p.wanted(ctx, deleted)
	maps.DeleteFunc(gone, func(_ string, to target) bool { return to.outside })
	kept := slices.Sorted(maps.Keys(gone))
	return errors.Join(incomplete, p.keepApart(ctx, s.ID, kept, gone), p.without(kept).bringBack(ctx, s.ID, s.Home, shipped))
}

// keepApart saves the job's version of files that were deleted here meanwhile.
func (p Plan) keepApart(ctx context.Context, id string, names []string, gone map[string]target) error {
	if len(names) == 0 {
		return nil
	}
	files, done, err := p.pull(ctx, id, names)
	if err != nil {
		return err
	}
	defer done()
	dir, err := p.keptDir(id)
	if err != nil {
		return err
	}
	var failed error
	for _, name := range names {
		here := printable(gone[name].path())
		err := plainFile(files, heldName(name))
		kept := ""
		if err == nil {
			kept, err = keep(filepath.Join(files, heldName(name)), dir, name)
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s was deleted here while the job ran, and keeping the version from %s failed: %s", here, p.Host, printable(err.Error())))
			continue
		}
		fmt.Fprintf(os.Stderr, "[rlock] left %s alone: deleted here while the job ran. The version from %s is in %s\n", here, p.Host, printable(kept))
	}
	return failed
}

// pullArtifacts streams the files through rsync, so their size does not matter.
func (p Plan) pullArtifacts(ctx context.Context, s JobStatus) bool {
	if len(s.Artifacts) == 0 {
		return true
	}
	dir, err := artifactDir(p.Root, s.JobID)
	out := filepath.Join(dir, artifactsName)
	if err == nil {
		err = Receive(s.JobID+"-artifacts", out, func(dir string) error {
			pull := exec.CommandContext(ctx, "rsync", "-rt", "--partial", "-e", "ssh "+sshOptions, p.Host+":"+workspace(s.JobID)+"/"+artifactsName+"/", dir+"/")
			pull.Stderr = os.Stderr
			return pull.Run()
		}, func(name string) string { return name })
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] could not copy the artifacts, retained job", s.JobID, err)
		return false
	}
	fmt.Fprintln(os.Stderr, "[rlock] artifacts:", out)
	return true
}

func (p Plan) attachedArtifacts(ctx context.Context, id string) bool {
	s, err := p.jobStatus(ctx, id)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] could not look for artifacts, retained job", id, err)
		return false
	}
	return p.pullArtifacts(ctx, s)
}

// refused tells a worker that said no from a connection that broke, after which
// the job may or may not have started.
func refused(ctx context.Context, err error) bool {
	exit, ok := errors.AsType[*exec.ExitError](err)
	return ok && ctx.Err() == nil && exit.ExitCode() > 0 && exit.ExitCode() != sshFailed
}

// submitted settles whether a detached job has started. Without an answer it
// leaves the job alone and says so.
func (p Plan) submitted(ctx context.Context, id string, started error) (cleanup bool, err error) {
	if started == nil {
		return false, nil
	}
	if ctx.Err() != nil {
		if e := p.control("cancel", id); e != nil {
			return false, fmt.Errorf("job %s: cancellation unconfirmed, check it with rlock job status on %s: %w", id, p.Host, e)
		}
		if _, e := p.stopped(id, cancelWait+defaultGrace); e != nil {
			return false, fmt.Errorf("job %s: cancellation requested, check it with rlock job status on %s: %w", id, p.Host, e)
		}
		return true, fmt.Errorf("job %s was cancelled on %s", id, p.Host)
	}
	link := Reconnect{Every: confirmEvery, Patience: confirmTime}
	if link.Await(ctx, func(ctx context.Context) bool {
		_, err := p.jobStatus(ctx, id)
		return err == nil
	}) {
		return false, nil
	}
	return false, fmt.Errorf("lost contact with %s while sending job %s, so it may be running. Check it with rlock job status before you send it again: %w", p.Host, id, started)
}
