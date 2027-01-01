package remote_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/remote"
)

// The test binary also plays rlock on both machines.
func TestMain(m *testing.M) {
	var err error
	switch {
	case len(os.Args) > 1 && os.Args[1] == "worker":
		err = remote.Worker(os.Args[2:], standInRun)
	case len(os.Args) > 1 && os.Args[1] == "job":
		err = remote.JobCommand(context.Background(), filepath.Join(os.Getenv("FIXTURE"), "remote.json"), os.Args[2:])
	default:
		dir, err := os.MkdirTemp("", "rlock-test-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Setenv("RLOCK_DIR", dir)
		code := m.Run()
		os.RemoveAll(dir)
		os.Exit(code)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		os.Exit(1)
	}
}

func exists(name string) bool {
	_, err := os.Stat(filepath.Join(os.Getenv("FIXTURE"), name))
	return err == nil
}

// standInRun does what main does with a job, as far as the lifecycle is concerned.
func standInRun(job remote.Job) history.Run {
	rec := history.Run{Start: time.Now(), Command: job.Display, Outcome: history.OK}
	os.WriteFile(filepath.Join(os.Getenv("FIXTURE"), "job-id"), []byte("id="+job.ID), 0600)
	for exists("deaf") {
		time.Sleep(10 * time.Millisecond)
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT)
	if exists("late") {
		signals = nil
	}
	stopped := func() history.Run {
		rec.Outcome, rec.ExitCode = history.Interrupted, 130
		return rec
	}
	for exists("blocked") {
		remote.MarkBlocked(job.ID, "GPU 1 is in use")
		select {
		case <-signals:
			return stopped()
		case <-time.After(20 * time.Millisecond):
		}
	}
	slots := []int{1}
	if err := remote.MarkRunning(job.ID, slots); errors.Is(err, remote.ErrCancelled) {
		return stopped()
	}
	cmd := exec.Command(job.Args[0], job.Args[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		rec.Outcome, rec.ExitCode = history.Failed, 127
		return rec
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var timeout <-chan time.Time
	if job.Timeout > 0 {
		timeout = time.After(job.Timeout)
		rec.GPUIndices = slots
	}
	select {
	case <-timeout:
		rec.TimedOut = true
		cmd.Process.Kill()
		<-done
		return stopped()
	case <-signals:
		select {
		case <-done:
		case <-time.After(remote.CancelGrace(job.ID)):
			cmd.Process.Kill()
			<-done
		}
		return stopped()
	case <-done:
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		rec.Outcome, rec.ExitCode = history.Failed, 128+int(ws.Signal())
	} else if rec.ExitCode = cmd.ProcessState.ExitCode(); rec.ExitCode != 0 {
		rec.Outcome = history.Failed
	}
	if rec.ExitCode == 130 && remote.CancelRequested(job.ID) {
		return stopped()
	}
	rec.OOMKilled = rec.ExitCode == 137
	return rec
}

type pc struct {
	*testing.T
	dir, src string
}

func newPC(t *testing.T) pc {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := pc{T: t, dir: dir, src: filepath.Join(dir, "work", "app")}
	fakes, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"bin", "pc", "tmp", "work/app", "local"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(dir, "bin", "rlock")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FIXTURE", dir)
	t.Setenv("RLOCK_DIR", filepath.Join(dir, "local"))
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	t.Setenv("PATH", strings.Join([]string{filepath.Join(dir, "bin"), filepath.Join(fakes, "jobs"), os.Getenv("PATH"), filepath.Join(fakes, "missing")}, ":"))
	p.write("remote.json", fmt.Sprintf(`{"host":"fixture","projects":{%q:{}}}`, p.src))
	p.write("work/app/keep", "sent\n")
	p.write("work/app/edited", "sent\n")
	p.write("work/app/gone", "sent\n")
	p.write("work/app/.gitignore", ".rlock-artifacts\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture"}} {
		if out, err := exec.Command("git", append([]string{"-C", p.src}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	return p
}

func (p pc) write(name, content string) {
	p.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, name), []byte(content), 0600); err != nil {
		p.Fatal(err)
	}
}

func (p pc) remove(name string) {
	p.Helper()
	if err := os.Remove(filepath.Join(p.dir, name)); err != nil {
		p.Fatal(err)
	}
}

func (p pc) read(name string) string {
	data, err := os.ReadFile(filepath.Join(p.dir, name))
	if err != nil {
		return "missing"
	}
	return string(data)
}

func (p pc) send(ctx context.Context, job remote.Job, script string) (history.Run, error) {
	p.Helper()
	args := []string{"bash", "-c", script}
	plan, err := remote.Resolve(filepath.Join(p.dir, "remote.json"), p.src, "pc", args)
	if err != nil {
		p.Fatal(err)
	}
	job.Args, job.Display, job.Resource, job.Project = args, script, "heavy", "app"
	return plan.Run(ctx, job)
}

func (p pc) detach(job remote.Job, script string) string {
	p.Helper()
	job.Detach = true
	rec, err := p.send(p.Context(), job, script)
	if err != nil {
		p.Fatal(err)
	}
	if rec.JobID == "" || rec.Host != "fixture" || rec.Outcome != "" {
		p.Fatalf("submission = %+v", rec)
	}
	p.Cleanup(func() {
		exec.Command(filepath.Join(p.dir, "bin", "rlock"), "job", "cancel", rec.JobID, "-force").Run()
	})
	return rec.JobID
}

func (p pc) ask(args ...string) (string, error) {
	cmd := exec.Command(filepath.Join(p.dir, "bin", "rlock"), append([]string{"job"}, args...)...)
	var problem bytes.Buffer
	cmd.Stderr = &problem
	out, err := cmd.Output()
	if err != nil {
		err = errors.New(problem.String())
	}
	return string(out), err
}

func (p pc) status(id string) remote.JobStatus {
	p.Helper()
	out, err := p.ask("status", id, "-json")
	if err != nil {
		p.Fatal(err)
	}
	var s remote.JobStatus
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		p.Fatal(err)
	}
	return s
}

func (p pc) await(id string, ready func(remote.JobStatus) bool) remote.JobStatus {
	p.Helper()
	var s remote.JobStatus
	for range 200 {
		if s = p.status(id); ready(s) {
			return s
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.Fatalf("never got there: %+v", s)
	return s
}

func (p pc) awaitStatus(id, want string) remote.JobStatus {
	p.Helper()
	return p.await(id, func(s remote.JobStatus) bool { return s.Status == want })
}

func (p pc) awaitFile(name string) {
	p.Helper()
	for range 200 {
		if exists(name) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.Fatalf("%s never appeared", name)
}

func (p pc) jobDir(id string) string {
	return filepath.Join("pc/.cache/rlock/jobs", id)
}

func TestLegacyRecordsAreUnchanged(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value any
		want  string
	}{
		"job": {remote.Job{Args: []string{"make"}, Attended: true}, `{"Args":["make"],"Display":"","Cwd":"","Env":null,"Resource":"","Wait":0,"Project":"","Worktree":"","Branch":"","Commit":"","Base":"","Trees":null,"Attended":true,"GoChecks":false}`},
		"run": {history.Run{}, `{"start":"0001-01-01T00:00:00Z","wait_ms":0,"run_ms":0,"resource":"","project":"","cwd":"","command":"","outcome":"","exit_code":0,"user_cpu_ms":0,"sys_cpu_ms":0,"peak_mem_bytes":0,"max_proc_bytes":0,"peak_procs":0}`},
	} {
		data, err := json.Marshal(tc.value)
		if err != nil || string(data) != tc.want {
			t.Errorf("%s = %s, err %v, want %s", name, data, err, tc.want)
		}
	}
}

func TestAttachedJobWithoutNewOptionsLeavesNoTrace(t *testing.T) {
	p := newPC(t)
	rec, err := p.send(t.Context(), remote.Job{}, `ls "$RLOCK_SOURCE/.." > "$FIXTURE/files"; echo "artifacts=$RLOCK_ARTIFACTS" >> "$FIXTURE/files"; echo new > keep; exit 3`)
	if err != nil || rec.ExitCode != 3 {
		t.Fatalf("run = %+v, err = %v", rec, err)
	}
	files := strings.Fields(p.read("files"))
	for _, name := range []string{"meta.json", "alive", "artifacts"} {
		if slices.Contains(files, name) {
			t.Errorf("the job folder has %s: %v", name, files)
		}
	}
	if !slices.Contains(files, "request") || !slices.Contains(files, "artifacts=") {
		t.Errorf("job folder = %v", files)
	}
	asked := p.read("asked")
	if !strings.Contains(asked, "worker start ") || strings.Contains(asked, "submit") || strings.Contains(asked, "job-") {
		t.Errorf("requests = %s", asked)
	}
	if exists("local/.jobs") {
		t.Error("kept a record of a job that is not detached")
	}
	if got := p.read("job-id"); got != "id=" {
		t.Errorf("the run got %q", got)
	}
	if got := p.read("work/app/keep"); got != "new\n" {
		t.Errorf("keep = %q", got)
	}
	if entries, err := os.ReadDir(filepath.Join(p.dir, "pc/.cache/rlock/jobs")); err != nil || len(entries) != 0 {
		t.Errorf("left on the worker: %v, %v", entries, err)
	}
}

func TestDetachedLifecycle(t *testing.T) {
	p := newPC(t)
	p.write("blocked", "")
	id := p.detach(remote.Job{Tags: []string{"exp 1"}}, `
		echo "in $PWD"; echo oops >&2
		echo theirs > keep; echo theirs > edited; echo theirs > gone; echo made > made
		mkdir -p "$RLOCK_ARTIFACTS/ckpt"; echo weights > "$RLOCK_ARTIFACTS/ckpt/last"
		ln -s /etc/passwd "$RLOCK_ARTIFACTS/link"
		until [ -e "$FIXTURE/finish" ]; do sleep 0.05; done`)
	s := p.await(id, func(s remote.JobStatus) bool { return s.BlockedReason != "" })
	if s.Status != "queued" || s.BlockedReason != "GPU 1 is in use" || !s.StartedAt.IsZero() || s.QueuedAt.IsZero() || !slices.Equal(s.Tags, []string{"exp 1"}) || !s.Detached {
		t.Errorf("queued job = %+v", s)
	}
	if got := p.read("job-id"); got != "id="+id {
		t.Errorf("the run got %q, want %s", got, id)
	}
	p.remove("blocked")
	s = p.awaitStatus(id, "running")
	if s.BlockedReason != "" || !slices.Equal(s.GPUIndices, []int{1}) || s.StartedAt.IsZero() || s.ExitCode != nil {
		t.Errorf("running job = %+v", s)
	}
	p.await(id, func(s remote.JobStatus) bool { return len(s.Artifacts) == 1 })
	if _, err := p.ask("collect", id); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Errorf("collected a running job: %v", err)
	}
	for list, want := range map[string]int{"running": 1, "queued,running": 1, "failed": 0} {
		out, err := p.ask("list", "-status", list, "-json")
		var jobs []remote.JobStatus
		if err != nil || json.Unmarshal([]byte(out), &jobs) != nil || len(jobs) != want {
			t.Errorf("list %s = %s, err %v, want %d", list, out, err, want)
		}
	}

	p.write("work/app/edited", "mine\n")
	p.remove("work/app/gone")
	p.write("finish", "")
	s = p.awaitStatus(id, "succeeded")
	if s.ExitCode == nil || *s.ExitCode != 0 || s.FinishedAt.IsZero() || s.DurationSec <= 0 || s.LogBytes == 0 || !slices.Equal(s.Artifacts, []remote.JobArtifact{{Path: "ckpt/last", SizeBytes: 8}}) {
		t.Errorf("finished job = %+v", s)
	}
	if out, err := p.ask("logs", id, "-stream", "stdout"); err != nil || out != "in "+strings.TrimPrefix(p.src, "/private")+"\n" {
		t.Errorf("stdout = %q, err %v", out, err)
	}
	if out, err := p.ask("logs", id, "-stream", "stderr"); err != nil || out != "oops\n" {
		t.Errorf("stderr = %q, err %v", out, err)
	}

	for range 2 {
		if out, err := p.ask("collect", id, "-json"); err != nil || !json.Valid([]byte(out)) {
			t.Fatalf("collect = %q, err %v", out, err)
		}
		kept := "work/app/.rlock-artifacts/" + id
		for name, want := range map[string]string{
			"work/app/keep":               "theirs\n",
			"work/app/made":               "made\n",
			"work/app/edited":             "mine\n",
			"work/app/gone":               "missing",
			kept + "/returned/src/edited": "theirs\n",
			kept + "/returned/src/gone":   "theirs\n",
			kept + "/returned/src/keep":   "missing",
			kept + "/artifacts/ckpt/last": "weights\n",
			kept + "/artifacts/link":      "missing",
		} {
			if got := p.read(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
	}
	if _, err := p.ask("collect", id, "-clean"); err != nil {
		t.Fatal(err)
	}
	if exists(p.jobDir(id)) || exists("local/.jobs/"+id+".json") {
		t.Error("the job was not removed")
	}
	if _, err := p.ask("status", id); err == nil || !strings.Contains(err.Error(), "no such job") {
		t.Errorf("status of a removed job: %v", err)
	}
}

func TestOutcomes(t *testing.T) {
	p := newPC(t)
	for name, tc := range map[string]struct {
		job    remote.Job
		script string
		want   string
		code   int
	}{
		"fails":         {script: "exit 7", want: "failed", code: 7},
		"times out":     {job: remote.Job{Timeout: 300 * time.Millisecond}, script: "exec sleep 30", want: "timed_out", code: 130},
		"out of memory": {script: "exit 137", want: "failed", code: 137},
	} {
		t.Run(name, func(t *testing.T) {
			id := p.detach(tc.job, tc.script)
			s := p.awaitStatus(id, tc.want)
			if s.ExitCode == nil || *s.ExitCode != tc.code || s.OOMKilled != (tc.code == 137) || s.ErrorSummary == "" || s.TimeoutSec != tc.job.Timeout.Seconds() {
				t.Errorf("status = %+v", s)
			}
			if _, err := p.ask("collect", id); err != nil {
				t.Error(err)
			}
			if got := p.read("work/app/.rlock-artifacts/" + id + "/result.json"); !strings.Contains(got, `"exit_code":`+strconv.Itoa(tc.code)) {
				t.Errorf("result.json = %s", got)
			}
		})
	}
}

func TestCancel(t *testing.T) {
	const stubborn = `trap 'echo caught' INT; touch "$FIXTURE/ready"; while :; do sleep 0.05; done`
	for name, tc := range map[string]struct {
		file, script string
		early        bool
		flags        []string
		previous     string
		quick        bool
	}{
		"before the worker has a pid":     {file: "hold", script: `touch "$FIXTURE/ran"`, early: true, previous: "queued"},
		"while the run is being set up":   {file: "deaf", script: `touch "$FIXTURE/ran"`, early: true, previous: "queued"},
		"while it waits for a GPU":        {file: "blocked", script: `touch "$FIXTURE/ran"`, previous: "queued", quick: true},
		"while it runs":                   {script: `touch "$FIXTURE/ready"; exec sleep 30`, previous: "running", quick: true},
		"ignores the signal, short grace": {script: stubborn, flags: []string{"-grace", "1s"}, previous: "running"},
		"ignores the signal, by force":    {script: stubborn, flags: []string{"-force"}, previous: "running", quick: true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPC(t)
			if tc.file != "" {
				p.write(tc.file, "")
			}
			id := p.detach(remote.Job{}, tc.script)
			switch tc.file {
			case "":
				p.awaitFile("ready")
			case "deaf":
				p.awaitFile("job-id")
			case "blocked":
				p.await(id, func(s remote.JobStatus) bool { return s.BlockedReason != "" })
			}
			if tc.early {
				if exists(p.jobDir(id)+"/pid") != (tc.file == "deaf") {
					t.Fatal("this does not test what it should")
				}
				go func() {
					p.awaitFile(p.jobDir(id) + "/cancel")
					time.Sleep(200 * time.Millisecond)
					os.Remove(filepath.Join(p.dir, tc.file))
				}()
			}
			start := time.Now()
			out, err := p.ask(append([]string{"cancel", id, "-json"}, tc.flags...)...)
			took := time.Since(start)
			var r struct {
				Previous string `json:"previous_status"`
				Status   string
				Finished bool
			}
			if err != nil || json.Unmarshal([]byte(out), &r) != nil || r.Previous != tc.previous || r.Status != "cancelled" || !r.Finished {
				t.Errorf("cancel = %s, err %v", out, err)
			}
			if tc.quick && took > 5*time.Second || took > 10*time.Second {
				t.Errorf("took %s", took)
			}
			if exists("ran") {
				t.Error("the command ran anyway")
			}
			if s := p.status(id); s.Status != "cancelled" || s.FinishedAt.IsZero() {
				t.Errorf("status = %+v", s)
			}
			out, err = p.ask("cancel", id, "-json")
			if err != nil || !strings.Contains(out, `"previous_status":"cancelled"`) {
				t.Errorf("second cancel = %s, err %v", out, err)
			}
		})
	}
}

func TestCancelLeavesAFinishedJobAlone(t *testing.T) {
	p := newPC(t)
	id := p.detach(remote.Job{}, "true")
	p.awaitStatus(id, "succeeded")
	if out, err := p.ask("cancel", id); err != nil || !strings.Contains(out, "succeeded") {
		t.Errorf("cancel = %q, err %v", out, err)
	}
	if exists(p.jobDir(id) + "/cancel") {
		t.Error("left a request behind")
	}
}

func TestJobWhoseWorkerDied(t *testing.T) {
	p := newPC(t)
	id := p.detach(remote.Job{}, `echo half > "$RLOCK_ARTIFACTS/half"; echo $$ > "$FIXTURE/shell"; exec sleep 30`)
	p.awaitFile("shell")
	pid, err := strconv.Atoi(p.read(p.jobDir(id) + "/pid"))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// The command lives on, and must not make the job look alive.
	s := p.awaitStatus(id, "failed")
	if s.ExitCode != nil || !strings.Contains(s.ErrorSummary, "worker stopped") {
		t.Errorf("status = %+v", s)
	}
	syscall.Kill(-pid, syscall.SIGKILL)
	if _, err := p.ask("collect", id); err != nil {
		t.Error(err)
	}
	if got := p.read("work/app/.rlock-artifacts/" + id + "/artifacts/half"); got != "half\n" {
		t.Errorf("half = %q", got)
	}
}

func (p pc) under(dir string) []string {
	p.Helper()
	var found []string
	err := filepath.WalkDir(filepath.Join(p.dir, dir), func(at string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found = append(found, strings.TrimPrefix(at, filepath.Join(p.dir, dir)+"/"))
		}
		return err
	})
	if err != nil {
		p.Fatal(err)
	}
	return found
}

func TestCollectKeepsAgentFilesApart(t *testing.T) {
	p := newPC(t)
	p.write("remote.json", fmt.Sprintf(`{"host":"fixture","projects":{%q:{"artifacts":["web/report"]}}}`, p.src))
	id := p.detach(remote.Job{}, `cd "$RLOCK_ARTIFACTS"; mkdir -p site/.claude; echo x > site/CLAUDE.md; echo x > site/.claude/settings.json; echo app > site/app.js; echo page > site/index.html; echo run > site/run.sh
ln -s app.js site/link.js; cd - >/dev/null; mkdir -p web/report; echo x > web/report/Agents.md; echo page > web/report/index.html; exit 3`)
	p.awaitStatus(id, "failed")
	if _, err := p.ask("collect", id, "-clean"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"artifacts/site/.claude.held/settings.json", "artifacts/site/CLAUDE.md.held", "artifacts/site/app.js", "artifacts/site/index.html", "artifacts/site/run.sh",
		"result.json", "run.log", "web/report/Agents.md.held", "web/report/index.html",
	}
	if got := p.under("work/app/.rlock-artifacts/" + id); !slices.Equal(got, want) {
		t.Errorf("collected %q, want %q", got, want)
	}
}

func TestCollectTakesOnlyTheReport(t *testing.T) {
	p := newPC(t)
	p.write("remote.json", fmt.Sprintf(`{"host":"fixture","projects":{%q:{"artifacts":["web/report"]}}}`, p.src))
	p.write("bin/rsync", `#!/bin/bash
for to; do :; done
"$RSYNC_DOUBLE" "$@" || exit
case "$*" in */src/web/report*) echo x > "$to/beside.txt"; echo x > "$to/report.txt"; echo x > "$to/../top.txt" ;; esac
`)
	if err := os.Chmod(filepath.Join(p.dir, "bin/rsync"), 0700); err != nil {
		t.Fatal(err)
	}
	stand, err := filepath.Abs("testdata/jobs/rsync")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RSYNC_DOUBLE", stand)
	id := p.detach(remote.Job{}, `mkdir -p web/report; echo page > web/report/index.html`)
	p.awaitStatus(id, "succeeded")
	if _, err := p.ask("collect", id, "-clean"); err != nil {
		t.Fatal(err)
	}
	if got := p.under("work/app/.rlock-artifacts/" + id); !slices.Equal(got, []string{"web/report/index.html"}) {
		t.Errorf("collected %q", got)
	}
}

func TestCollectGoesOnWithArtifacts(t *testing.T) {
	p := newPC(t)
	p.write("bin/rsync", `#!/bin/bash
for to; do :; done
case "$*" in
*/artifacts/*)
    if [ ! -e "$FIXTURE/tried" ]; then touch "$FIXTURE/tried"; echo half > "$to/CLAUDE.md"; exit 20; fi
    [ "$(cat "$to/CLAUDE.md")" = half ] || exit 9 ;;
esac
exec "$RSYNC_DOUBLE" "$@"
`)
	if err := os.Chmod(filepath.Join(p.dir, "bin/rsync"), 0700); err != nil {
		t.Fatal(err)
	}
	stand, err := filepath.Abs("testdata/jobs/rsync")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RSYNC_DOUBLE", stand)
	id := p.detach(remote.Job{}, `echo whole > "$RLOCK_ARTIFACTS/CLAUDE.md"`)
	p.awaitStatus(id, "succeeded")
	if _, err := p.ask("collect", id, "-clean"); err == nil {
		t.Error("nobody is told that the transfer broke off")
	}
	for _, name := range p.under("work/app") {
		if strings.HasSuffix(name, "CLAUDE.md") {
			t.Errorf("%s waits in the checkout", name)
		}
	}
	if _, err := p.ask("collect", id, "-clean"); err != nil {
		t.Error(err)
	}
	if got := p.read("work/app/.rlock-artifacts/" + id + "/artifacts/CLAUDE.md.held"); got != "whole\n" {
		t.Errorf("artifact = %q", got)
	}
}

func TestCollectTakesTheRestToo(t *testing.T) {
	p := newPC(t)
	id := p.detach(remote.Job{}, `echo theirs > edited; echo made > "$RLOCK_ARTIFACTS/made"; exit 3`)
	p.awaitStatus(id, "failed")
	p.write("work/app/edited", "mine\n")
	saved := "work/app/.rlock-artifacts/" + id
	if err := os.MkdirAll(filepath.Join(p.dir, saved), 0700); err != nil {
		t.Fatal(err)
	}
	p.write(saved+"/returned", "in the way")
	out, err := p.ask("collect", id, "-clean")
	if err == nil || !strings.Contains(err.Error(), "edited") || !strings.Contains(out, "collected "+id) {
		t.Errorf("collect = %q, err = %v", out, err)
	}
	if p.read(saved+"/artifacts/made") != "made\n" || p.read(saved+"/run.log") == "missing" {
		t.Errorf("collected only %q", p.under(saved))
	}
	if !exists(p.jobDir(id)) {
		t.Error("the job was removed, and the file with it")
	}
}

func TestCollectTakesNewFilesOfAnAccentedFolder(t *testing.T) {
	p := newPC(t)
	if err := os.Mkdir(filepath.Join(p.src, "men\u00fa"), 0700); err != nil {
		t.Fatal(err)
	}
	p.write("work/app/men\u00fa/old", "sent\n")
	id := p.detach(remote.Job{}, `echo new > menú/new; echo new > menú.txt`)
	p.awaitStatus(id, "succeeded")
	if _, err := p.ask("collect", id, "-clean"); err != nil {
		t.Fatal(err)
	}
	if got := p.read("work/app/men\u00fa/new"); got != "new\n" {
		t.Errorf("new = %q", got)
	}
	if got := p.read("work/app/.rlock-artifacts/" + id + "/returned/src/men\u00fa.txt"); got != "new\n" || p.read("work/app/men\u00fa.txt") != "missing" {
		t.Errorf("kept = %q", got)
	}
}

func TestSubmissionProblems(t *testing.T) {
	t.Run("an older worker", func(t *testing.T) {
		p := newPC(t)
		p.write("old", "")
		_, err := p.send(t.Context(), remote.Job{Image: "ml-base"}, `touch "$FIXTURE/ran"`)
		if !errors.Is(err, remote.ErrNotSent) {
			t.Errorf("err = %v", err)
		}
		if entries, _ := os.ReadDir(filepath.Join(p.dir, "pc/.cache/rlock/jobs")); len(entries) != 0 || exists("ran") {
			t.Errorf("left on the worker: %v", entries)
		}
		if entries, _ := os.ReadDir(filepath.Join(p.dir, "local/.jobs")); len(entries) != 0 {
			t.Errorf("left here: %v", entries)
		}
	})
	t.Run("a connection that breaks after the start", func(t *testing.T) {
		p := newPC(t)
		p.write("drop", "")
		p.awaitStatus(p.detach(remote.Job{}, "true"), "succeeded")
	})
	t.Run("an unreachable worker", func(t *testing.T) {
		p := newPC(t)
		p.write("down", "")
		if _, err := p.send(t.Context(), remote.Job{Detach: true}, "true"); !errors.Is(err, remote.ErrUnavailable) {
			t.Errorf("err = %v", err)
		}
		if _, err := p.ask("list"); err == nil || !strings.Contains(err.Error(), "not reachable") {
			t.Errorf("list: %v", err)
		}
	})
}

func TestAttachedJobWithAnImage(t *testing.T) {
	p := newPC(t)
	rec, err := p.send(t.Context(), remote.Job{Image: "ml-base"}, `echo weights > "$RLOCK_ARTIFACTS/last"`)
	if err != nil || rec.Outcome != history.OK {
		t.Fatalf("run = %+v, err = %v", rec, err)
	}
	if got := p.read("work/app/.rlock-artifacts/" + rec.JobID + "/artifacts/last"); got != "weights\n" {
		t.Errorf("artifact = %q", got)
	}
	if exists(p.jobDir(rec.JobID)) || exists("local/.jobs/"+rec.JobID+".json") {
		t.Error("the job was not removed")
	}
}

func TestAttachedJobWithAnImageIsCancelled(t *testing.T) {
	for name, late := range map[string]bool{
		"the worker sees the signal": false,
		"the command ends first":     true,
	} {
		t.Run(name, func(t *testing.T) {
			p := newPC(t)
			if late {
				p.write("late", "")
			}
			ctx, cancel := context.WithCancel(t.Context())
			go func() {
				p.awaitFile("ready")
				cancel()
			}()
			rec, err := p.send(ctx, remote.Job{Image: "ml-base"}, `touch "$FIXTURE/ready"; exec sleep 8`)

			if err == nil || rec.Outcome != history.Interrupted {
				t.Errorf("run = %+v, err = %v", rec, err)
			}
			if exists(p.jobDir(rec.JobID)) {
				t.Error("the job was not removed")
			}
		})
	}
}

func TestJobCommandUsage(t *testing.T) {
	t.Parallel()
	const id = "0123456789abcdef0123456789abcdef"
	for name, args := range map[string][]string{
		"nothing":            nil,
		"unknown command":    {"remove", id},
		"no ID":              {"status"},
		"two IDs":            {"status", id, id},
		"a shell command":    {"status", "$(reboot)"},
		"unknown flag":       {"status", id, "-x"},
		"unknown stream":     {"logs", id, "-stream", "../request"},
		"offset and tail":    {"logs", id, "-offset", "0", "-tail", "5"},
		"negative offset":    {"logs", id, "-offset", "-1"},
		"no lines":           {"logs", id, "-tail", "0"},
		"too much at once":   {"logs", id, "-max-bytes", "1000000"},
		"endless grace":      {"cancel", id, "-grace", "24h"},
		"forced with grace":  {"cancel", id, "-force", "-grace", "5s"},
		"unknown status":     {"list", "-status", "running;reboot"},
		"no jobs":            {"list", "-limit", "0"},
		"list with a job ID": {"list", id},
	} {
		if err := remote.JobCommand(t.Context(), filepath.Join(t.TempDir(), "none"), args); !errors.Is(err, remote.ErrUsage) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestMarksIgnoreLegacyJobs(t *testing.T) {
	t.Parallel()
	if err := errors.Join(remote.MarkRunning("", []int{0}), remote.MarkBlocked("", "busy")); err != nil {
		t.Error(err)
	}
	if got := remote.CancelGrace(""); got != 15*time.Second {
		t.Errorf("grace = %s", got)
	}
}
