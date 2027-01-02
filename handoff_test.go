package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/usage"
)

func TestMain(m *testing.M) {
	if os.Getenv("RLOCK_TEST_RUN") != "" {
		moveEvery, moveAgain, moveSettle = 50*time.Millisecond, 50*time.Millisecond, 300*time.Millisecond
		leaveEvery = 200 * time.Millisecond
		free, err := strconv.ParseFloat(os.Getenv("RLOCK_TEST_FREE_GB"), 64)
		if err != nil {
			free = 24
		}
		readMemory = func() (usage.Memory, error) {
			return usage.Memory{Total: 32 << 30, Available: int64(free * (1 << 30))}, nil
		}
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type site struct {
	t                *testing.T
	home, repo, stub string
	env              []string
}

const roomy = `{"carries":true,"draining":false,"slots":4,"running":0,"queued":0,"cores":32,"reserved_cores":0,"memory_mb":65536,"reserved_mb":0,"used_mb":2000,"resources":[]}`

var portsTaken = strings.Replace(roomy, `"resources":[]`, `"resources":["host-ports"]`, 1)

func newSite(t *testing.T) *site {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &site{t: t, home: filepath.Join(dir, "home"), repo: filepath.Join(dir, "app"), stub: filepath.Join(dir, "stub")}
	until := time.Now().Add(5 * time.Hour).Format(time.RFC3339)
	launched := time.Now().Add(-time.Hour).Format(time.RFC3339)
	s.write(s.home+"/.config/rlock", map[string]string{
		"remote.json":    fmt.Sprintf(`{"host":"pc","projects":{%q:{}}}`, s.repo),
		"config.json":    `{"targets":{"pc":{"allow":false}}}`,
		"ec2.json":       fmt.Sprintf(`{"account":"012345678901","region":"us-east-1","profile":"test","hourly_usd":1,"instance":"i-aaaaaaaa","projects":[%q],"adhoc":{"launched":%q,"until":%q}}`, s.repo, launched, until),
		"ec2/adhoc.json": fmt.Sprintf(`{"phase":"ready","id":"x","instance":"i-aaaaaaaa","ip":"192.0.2.1","launched":%q,"until":%q}`, launched, until),
		"ec2/adhoc":      "", "ec2/i-aaaaaaaa.hosts": "",
	})
	s.write(s.repo, map[string]string{"a.txt": "one"})
	s.write(s.stub, map[string]string{
		"status": roomy, "tools": "sh\nbash\nsleep\ntouch\ncat\n", "code": "0", "follow": "echo ran there",
		"results/main/changes.json": `{"Changed":[],"Deleted":[],"omitted":""}`,
		"bin/aws": `#!/bin/sh
echo aws >> "$STUB/calls"
state=running; test -e "$STUB/gone" && state=terminated
echo '{"InstanceId":"i-aaaaaaaa","State":{"Name":"'$state'"},"PublicIpAddress":"192.0.2.1"}'
`,
		"bin/rsync": `#!/bin/sh
echo rsync >> "$STUB/calls"
for arg; do from=$to; to=$arg; done
case "$to" in
 pc:*) mkdir -p "$STUB/pc-home/${to#pc:}" && cp -R "$from." "$STUB/pc-home/${to#pc:}";;
 rlock@*) test ! -e "$STUB/no-upload" && rm -rf "$STUB/incoming" && cp -R "$from" "$STUB/incoming";;
 *) cp -R "$STUB/results/." "$to";;
esac
`,
		"bin/ssh": `#!/bin/sh
for last; do :; done
case "$*" in
 *\ pc\ *status\ -json) test ! -e "$STUB/real" && exec cat "$STUB/pc"; HOME="$STUB/pc-home" RLOCK_DIR="$STUB/pc-home/state" exec "$RLOCK_BIN" status -json;;
 *\ pc\ *)
  echo pc >> "$STUB/calls"; test -e "$STUB/real" || exit 9
  while [ "$1" != pc ]; do shift; done; shift
  export HOME="$STUB/pc-home" RLOCK_DIR="$STUB/pc-home/state"; cd "$HOME"
  case "$1" in *rlock) shift; exec "$RLOCK_BIN" "$@";; *) exec sh -c "$*";; esac;;
 *rlock-worker\ status) echo status >> "$STUB/calls"; cat "$STUB/status";;
 *rlock-worker\ begin*) echo begin >> "$STUB/calls";;
 *rlock-worker\ submit*) echo submit >> "$STUB/calls"; cat > "$STUB/job.json"; test -e "$STUB/after" && cp "$STUB/after" "$STUB/status"; :;;
 *rlock-worker\ follow*) echo follow >> "$STUB/calls"; . "$STUB/follow";;
 *done.json) printf '{"code":%s}' "$(cat "$STUB/code")";;
 *\ tools) echo tools >> "$STUB/calls"; cat > /dev/null; cat "$STUB/tools";;
 *\ withdraw\ *) echo withdraw >> "$STUB/calls"; cat > /dev/null; echo '{"held":true}';;
 *) exit 9;;
esac
`,
	})
	if out, err := exec.Command("git", "init", "-q", s.repo).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	s.env = []string{"HOME=" + s.home, "STUB=" + s.stub, "PATH=" + s.stub + "/bin:" + os.Getenv("PATH"), "RLOCK_TEST_RUN=1", "RLOCK_BIN=" + os.Args[0], "TMPDIR=" + os.TempDir()}
	return s
}

func (s *site) write(dir string, files map[string]string) {
	s.t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			s.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			s.t.Fatal(err)
		}
	}
}

func (s *site) root() string { return filepath.Join(s.home, ".local", "state", "rlock") }

func (s *site) calls() []string {
	data, _ := os.ReadFile(filepath.Join(s.stub, "calls"))
	return strings.Fields(string(data))
}

func (s *site) exists(name string) bool {
	_, err := os.Stat(filepath.Join(s.stub, name))
	return err == nil
}

type child struct {
	cmd      *exec.Cmd
	out, err output
	done     chan struct{}
}

type output struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

func (s *site) run(args ...string) *child { return s.runWith(nil, args...) }

func (s *site) runWith(stdin io.Reader, args ...string) *child {
	return s.start(stdin, append([]string{"run"}, args...)...)
}

func (s *site) start(stdin io.Reader, args ...string) *child {
	s.t.Helper()
	c := &child{done: make(chan struct{})}
	c.cmd = exec.Command(os.Args[0], args...)
	c.cmd.Dir, c.cmd.Env = s.repo, s.env
	c.cmd.Stdin, c.cmd.Stdout, c.cmd.Stderr = stdin, &c.out, &c.err
	if err := c.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	go func() {
		c.cmd.Wait()
		close(c.done)
	}()
	s.t.Cleanup(func() {
		c.cmd.Process.Signal(os.Interrupt)
		<-c.done
	})
	return c
}

func (s *site) ends(c *child) int {
	s.t.Helper()
	select {
	case <-c.done:
	case <-time.After(20 * time.Second):
		c.cmd.Process.Kill()
		<-c.done
		s.t.Fatalf("still running\n%s\n%s", c.out.String(), c.err.String())
	}
	return c.cmd.ProcessState.ExitCode()
}

func (s *site) until(what string, ok func() bool) {
	s.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("never happened: %s; calls %q, queue %+v", what, s.calls(), s.queue())
		}
	}
}

func (s *site) queue() []lock.Info {
	r, err := lock.Open(s.root(), "heavy")
	if err != nil {
		s.t.Fatal(err)
	}
	return r.State().Queue
}

func (s *site) holdPC() (release func()) {
	s.t.Helper()
	s.write(s.home+"/.config/rlock", map[string]string{"config.json": `{"targets":{"pc":{"allow":true}}}`})
	s.write(s.stub, map[string]string{"real": "", "pc-home/.config/rlock/config.json": "{}"})
	r, err := lock.Open(filepath.Join(s.stub, "pc-home", "state"), "heavy")
	if err != nil {
		s.t.Fatal(err)
	}
	lease, err := r.Acquire(s.t.Context(), lock.Info{Project: "other", Command: "holder", PID: os.Getpid()}, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return sync.OnceFunc(func() { lease.Release() })
}

func (s *site) pc() lock.State {
	s.t.Helper()
	r, err := lock.Open(filepath.Join(s.stub, "pc-home", "state"), "heavy")
	if err != nil {
		s.t.Fatal(err)
	}
	return r.State()
}

func (s *site) hold() (release func()) { return s.holdAs("other") }

func (s *site) holdAs(project string) (release func()) {
	s.t.Helper()
	r, err := lock.Open(s.root(), "heavy")
	if err != nil {
		s.t.Fatal(err)
	}
	lease, err := r.Acquire(s.t.Context(), lock.Info{Project: project, Command: "holder", PID: os.Getpid()}, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return sync.OnceFunc(func() { lease.Release() })
}

func (s *site) history() []history.Run {
	runs, err := history.Store{Dir: history.DefaultDir(s.root())}.Since(time.Now().Add(-time.Hour))
	if err != nil {
		s.t.Fatal(err)
	}
	return runs
}

func TestWaitingRunMoves(t *testing.T) {
	t.Parallel()
	for name, target := range map[string]string{"auto": "auto", "not the PC": "local"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSite(t)
			defer s.hold()()
			s.write(s.stub, map[string]string{
				"code":                            "3",
				"results/main/changes.json":       `{"Changed":["src/a.txt"],"Deleted":[],"omitted":""}`,
				"results/main/returned/src/a.txt": "two",
			})
			c := s.run("-target", target, "-needs", "cores=6,mem=3g", "--", "sh", "-c", "touch here; echo ran here")
			if code := s.ends(c); code != 3 {
				t.Errorf("exit code %d, want 3\n%s", code, c.err.String())
			}
			if c.out.String() != "ran there\n" {
				t.Errorf("output = %q", c.out.String())
			}
			for _, want := range []string{"moved to EC2 after waiting", "-target here", "Linux"} {
				if !strings.Contains(c.err.String(), want) {
					t.Errorf("does not say %q:\n%s", want, c.err.String())
				}
			}
			if _, err := os.Stat(filepath.Join(s.repo, "here")); err == nil {
				t.Error("it also ran here")
			}
			if data, _ := os.ReadFile(filepath.Join(s.repo, "a.txt")); string(data) != "two" {
				t.Errorf("a.txt = %q", data)
			}
			var job struct {
				Cores  int
				Memory int `json:"memory_mb"`
			}
			data, err := os.ReadFile(filepath.Join(s.stub, "job.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &job); err != nil || job.Cores != 6 || job.Memory != 3072 {
				t.Errorf("job = %s", data)
			}
			if runs := s.history(); len(runs) != 1 || runs[0].Host != "EC2" || runs[0].ExitCode != 3 || runs[0].Outcome != history.Failed || !strings.HasSuffix(runs[0].JobID, "-main") || !strings.Contains(c.err.String(), "rlock job status "+strings.TrimSuffix(runs[0].JobID, "-main")) {
				t.Errorf("history = %+v", runs)
			}
			if q := s.queue(); len(q) != 0 {
				t.Errorf("queue = %+v", q)
			}
		})
	}
}

func TestBusyPC(t *testing.T) {
	t.Parallel()
	const allowed = `{"targets":{"pc":{"allow":true}}}`
	busy := `[{"resource":"heavy","holder":{"pid":1,"project":"other"},"queue":[{"pid":2,"project":"other"}]}]`
	for name, tc := range map[string]struct {
		args   []string
		pc     string
		files  map[string]string
		config map[string]string
		want   string
	}{
		"jobs wait there":        {pc: busy, want: "submit"},
		"a job runs there":       {pc: `[{"resource":"heavy","holder":{"pid":1,"project":"other"}}]`, want: "submit"},
		"free":                   {pc: `[]`, want: "pc"},
		"asked for":              {args: []string{"-target", "pc"}, pc: busy, want: "pc"},
		"no room on EC2":         {pc: busy, files: map[string]string{"status": strings.Replace(roomy, `"running":0`, `"running":4`, 1)}, want: "pc"},
		"a program is not there": {pc: busy, files: map[string]string{"tools": "bash\n"}, want: "pc"},
		"EC2 is off":             {pc: busy, config: map[string]string{"config.json": `{"targets":{"pc":{"allow":true},"ec2":{"allow":false}}}`}, want: "pc"},
		"no worker":              {pc: busy, config: map[string]string{"ec2/adhoc.json": `{}`, "ec2.json": `{}`}, want: "pc"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSite(t)
			s.env = append(s.env, "RLOCK_TEST_FREE_GB=1")
			defer s.hold()()
			s.write(s.home+"/.config/rlock", map[string]string{"config.json": allowed})
			s.write(s.home+"/.config/rlock", tc.config)
			s.write(s.stub, map[string]string{"pc": tc.pc})
			s.write(s.stub, tc.files)
			c := s.run(append(tc.args, "--", "sh", "-c", "echo ran here")...)
			s.until("is sent away", func() bool {
				return slices.Contains(s.calls(), "pc") || slices.Contains(s.calls(), "submit")
			})
			calls := s.calls()
			first := slices.IndexFunc(calls, func(c string) bool { return c == "pc" || c == "submit" })
			if calls[first] != tc.want {
				t.Errorf("calls = %q, want %q first\n%s", calls, tc.want, c.err.String())
			}
			if tc.want != "submit" {
				return
			}
			if code := s.ends(c); code != 0 || c.out.String() != "ran there\n" {
				t.Errorf("exit code %d, output %q\n%s", code, c.out.String(), c.err.String())
			}
			if said := c.err.String(); !strings.Contains(said, "pc is busy") || strings.Contains(said, "running on this machine because") {
				t.Errorf("says %q", said)
			}
		})
	}
}

func TestRunLeavesTheQueueOfThePC(t *testing.T) {
	t.Parallel()
	full := strings.Replace(roomy, `"running":0`, `"running":4`, 1)
	for name, tc := range map[string]struct {
		args    []string
		started bool
		want    string
	}{
		"waits there":     {want: "ran there\n"},
		"runs there":      {started: true, want: "ran on the PC\n"},
		"only for the PC": {args: []string{"-target", "pc"}, want: "ran on the PC\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSite(t)
			s.env = append(s.env, "RLOCK_TEST_FREE_GB=1")
			defer s.hold()()
			release := s.holdPC()
			defer release()
			s.write(s.stub, map[string]string{"status": full})
			c := s.run(append(tc.args, "--", "sh", "-c", `until test -e "$STUB/go"; do sleep 0.05; done; echo ran on the PC`)...)
			s.until("waits at the PC", func() bool { return len(s.pc().Queue) == 1 })
			if tc.started {
				release()
				s.until("starts at the PC", func() bool { return len(s.pc().Queue) == 0 && len(s.pc().Running()) == 1 })
			}
			s.write(s.stub, map[string]string{"status": roomy})
			if tc.want != "ran there\n" {
				time.Sleep(time.Second)
				release()
				s.write(s.stub, map[string]string{"go": ""})
			}
			if code := s.ends(c); code != 0 || c.out.String() != tc.want {
				t.Errorf("exit code %d, output %q, want %q\n%s", code, c.out.String(), tc.want, c.err.String())
			}
			if moved := slices.Contains(s.calls(), "submit"); moved != (tc.want == "ran there\n") {
				t.Errorf("sent to EC2 = %v", moved)
			}
			s.until("the PC is clean", func() bool {
				left, _ := os.ReadDir(filepath.Join(s.stub, "pc-home", ".cache", "rlock", "jobs"))
				return len(left) == 0 && len(s.pc().Queue) == 0
			})
			if runs := s.history(); len(runs) != 1 || runs[0].Outcome != history.OK {
				t.Errorf("history = %+v", runs)
			}
		})
	}
}

func TestWhatStays(t *testing.T) {
	t.Parallel()
	command := []string{"--", "sh", "-c", "echo ran here"}
	for name, tc := range map[string]struct {
		args    []string
		command []string
		files   map[string]string
		config  map[string]string
		want    string
	}{
		"-target here":          {args: []string{"-target", "here"}, want: "-target here"},
		"-target mac":           {args: []string{"-target", "mac"}, want: "-target mac"},
		"-alone":                {args: []string{"-alone"}, want: "-alone"},
		"-must-finish":          {args: []string{"-must-finish"}, want: "-must-finish"},
		"-resource":             {args: []string{"-resource", "db"}, want: "-resource"},
		"a missing program":     {command: []string{"--", "sh", "-c", "echo 1; git status --short | head -1"}, want: "git"},
		"no room":               {files: map[string]string{"status": strings.Replace(roomy, `"running":0`, `"running":4`, 1)}, want: "job slots"},
		"Docker beside another": {command: []string{"--", "sh", "-c", ": docker; echo ran here"}, files: map[string]string{"status": portsTaken}, want: "ports=none"},
		"an older worker":       {files: map[string]string{"status": `{"slots":4,"cores":32,"memory_mb":65536}`}, want: "older rlock"},
		"reads history":         {command: []string{"--", "sh", "-c", "git log -1"}, want: "Git history"},
		"switched off":          {config: map[string]string{"config.json": `{"targets":{"pc":{"allow":false},"ec2":{"allow":false}}}`}, want: "is off"},
		"uploads that fail":     {files: map[string]string{"no-upload": ""}, want: "failed"},
		"without a checkout":    {config: map[string]string{"remote.json": `{"host":"pc","projects":{}}`}, want: "remote.json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSite(t)
			release := s.hold()
			defer release()
			s.write(s.stub, tc.files)
			s.write(s.home+"/.config/rlock", tc.config)
			if tc.command == nil {
				tc.command = command
			}
			c := s.run(append(tc.args, tc.command...)...)
			s.until("says why it stays", func() bool {
				q := s.queue()
				return len(q) == 1 && strings.Contains(q[0].Stays, tc.want)
			})
			release()
			if code := s.ends(c); code != 0 && name != "reads history" {
				t.Errorf("exit code %d\n%s", code, c.err.String())
			}
			if tc.command[len(tc.command)-1] == "echo ran here" && c.out.String() != "ran here\n" {
				t.Errorf("output = %q", c.out.String())
			}
			if slices.Contains(s.calls(), "submit") {
				t.Errorf("calls = %q", s.calls())
			}
			if n := len(slices.DeleteFunc(s.calls(), func(c string) bool { return c != "begin" })); n > 3 {
				t.Errorf("%d uploads were tried", n)
			}
		})
	}
}

func TestLostWorkerQueuesAgain(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	release := s.hold()
	defer release()
	s.write(s.stub, map[string]string{"follow": `echo ran there; touch "$STUB/gone"; echo '{"phase":"leaving","id":"x","instance":"i-aaaaaaaa","ip":"192.0.2.1","launched":"2026-12-31T08:00:00Z","until":"2099-12-31T08:00:00Z"}' > "$HOME/.config/rlock/ec2/adhoc.json"; exit 255`})
	c := s.run("--", "sh", "-c", "echo ran here")
	s.until("the job was sent and lost", func() bool { return s.exists("gone") })
	s.until("the run waits again", func() bool { return len(s.queue()) == 1 })
	waits := s.queue()[0]
	release()
	if code := s.ends(c); code != 0 {
		t.Errorf("exit code %d\n%s", code, c.err.String())
	}
	if !strings.HasSuffix(c.out.String(), "ran here\n") || !strings.Contains(c.err.String(), "waits on this machine again") {
		t.Errorf("output = %q\n%s", c.out.String(), c.err.String())
	}
	runs := s.history()
	if len(runs) != 1 || runs[0].Host != "" || runs[0].Outcome != history.OK {
		t.Fatalf("history = %+v", runs)
	}
	if off := waits.Since.Sub(runs[0].Start).Abs(); off > 2*time.Second {
		t.Errorf("it lost its place: since %v, started %v", waits.Since, runs[0].Start)
	}
}

func TestDockerWithoutPortsMoves(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	release := s.hold()
	defer release()
	s.write(s.stub, map[string]string{"status": portsTaken, "follow": "echo ran there"})
	c := s.run("-needs", "ports=none", "--", "sh", "-c", ": docker; echo ran here")
	if code := s.ends(c); code != 0 || c.out.String() != "ran there\n" {
		t.Errorf("exit code %d, output = %q\n%s", code, c.out.String(), c.err.String())
	}
}

func TestOnlyOneMoves(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	release := s.hold()
	defer release()
	one := strings.Replace(roomy, `"slots":4`, `"slots":1`, 1)
	s.write(s.stub, map[string]string{
		"status": one, "after": strings.Replace(one, `"running":0`, `"running":1`, 1),
		"follow": `while [ ! -e "$STUB/finish" ]; do sleep 0.05; done; echo ran there`,
	})
	first := s.run("--", "sh", "-c", "echo ran here")
	linked := *s
	linked.repo = filepath.Join(filepath.Dir(s.repo), "linked")
	for _, args := range [][]string{{"commit", "-q", "--allow-empty", "-m", "first"}, {"worktree", "add", "-q", linked.repo}} {
		args = append([]string{"-C", s.repo, "-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	second := linked.run("--", "sh", "-c", "echo ran here; exit 0")
	s.until("one moved, and one found no room", func() bool {
		q := s.queue()
		return slices.Contains(s.calls(), "follow") && len(q) == 1 && strings.Contains(q[0].Stays, "job slots")
	})
	release()
	s.until("the other one ran here", func() bool { return len(s.history()) == 1 })
	s.write(s.stub, map[string]string{"finish": ""})
	s.ends(first)
	s.ends(second)
	got := []string{first.out.String(), second.out.String()}
	slices.Sort(got)
	if !slices.Equal(got, []string{"ran here\n", "ran there\n"}) {
		t.Errorf("output = %q", got)
	}
}

func TestInterruptedOnEC2(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	defer s.hold()()
	s.write(s.stub, map[string]string{"follow": `sleep 20`})
	c := s.run("--", "sh", "-c", "echo ran here")
	s.until("it runs there", func() bool { return slices.Contains(s.calls(), "follow") })
	c.cmd.Process.Signal(os.Interrupt)
	if code := s.ends(c); code != exitSignal {
		t.Errorf("exit code %d\n%s", code, c.err.String())
	}
	if !slices.Contains(s.calls(), "withdraw") {
		t.Errorf("not cancelled there: %q", s.calls())
	}
	if runs := s.history(); len(runs) != 1 || runs[0].Outcome != history.Interrupted {
		t.Errorf("history = %+v", runs)
	}
}

func TestNoWorkerNoCalls(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	release := s.hold()
	defer release()
	for _, name := range []string{"ec2.json", "ec2/adhoc.json"} {
		if err := os.Remove(filepath.Join(s.home, ".config", "rlock", name)); err != nil {
			t.Fatal(err)
		}
	}
	c := s.run("--", "sh", "-c", "echo ran here")
	s.until("it waits", func() bool { return len(s.queue()) == 1 })
	time.Sleep(300 * time.Millisecond)
	if q := s.queue(); len(q) != 1 || q[0].Stays != "" {
		t.Errorf("queue = %+v", q)
	}
	release()
	if code := s.ends(c); code != 0 || c.out.String() != "ran here\n" {
		t.Errorf("exit code %d, output %q\n%s", code, c.out.String(), c.err.String())
	}
	if len(s.calls()) != 0 {
		t.Errorf("calls = %q", s.calls())
	}
}

func TestPrograms(t *testing.T) {
	t.Parallel()
	text := "set -e\nFOO=1 BAR=\"x y\" go test ./... | tee out.txt\nif test -f a; then buf lint; fi\n\t@npm run build && (cd web; npx vitest)\necho atlas\nout=$(jq . a.json)\nexec timeout 5 gh pr list\n./bin/tool\n"
	got := programs(text)
	for _, want := range []string{"go", "tee", "buf", "npm", "npx", "jq", "gh"} {
		if !slices.Contains(got, want) {
			t.Errorf("%q is not found in %q", want, got)
		}
	}
	for _, not := range []string{"atlas", "cd", "echo", "set", "test", "./bin/tool", "then"} {
		if slices.Contains(got, not) {
			t.Errorf("%q is not a program to look for: %q", not, got)
		}
	}
}

func TestProgramsInQuotes(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		text string
		want []string
	}{
		"text with a variable":        {"go vet ./... > $D/log 2>&1; echo \"lint exit=$?\"", []string{"go"}},
		"text with braces":            {"echo \"lint ${PIPESTATUS[0]} done\" | tee out", []string{"tee"}},
		"command in text":             {"echo \"lint [$(gofmt -l .)] of $x\"", []string{"gofmt"}},
		"words after such text":       {"echo \"$(jq . a.json)\" lint", []string{"jq"}},
		"quotes inside a command":     {"echo \"lint $(jq \"$q (x)\" a.json) $y\"; tee out", []string{"tee", "jq"}},
		"command in backticks":        {"echo \"lint `jq . a.json` $x\"", []string{"jq"}},
		"escaped quote":               {"echo \"a \\\" lint $x\"; tee out", []string{"tee"}},
		"command between two texts":   {"echo \"lint $a\"; tee out; echo \"lint $b\"", []string{"tee"}},
		"apostrophe in a comment":     {"# don't stop\ntee out # isn't last", []string{"tee"}},
		"text for another shell":      {`env sh -c "psql \"\$URL\" -c \"select lint\"; tee $x"`, []string{"sh", "psql", "tee"}},
		"text in single quotes":       {"bash -euo pipefail -c 'go vet ./... && tee out'", []string{"bash", "go", "tee"}},
		"text for another program":    {"docker exec db psql -c \"lint $x\"", []string{"docker"}},
		"many quotes that never end":  {"tee out\n" + strings.Repeat("\"$(", 200), []string{"tee"}},
		"quote that ends a line down": {"bash -c \"\ntee $x\n\"", []string{"bash", "tee"}},
		"call of make itself":         {"check:\n\t$(MAKE) lint\n\ttee out", []string{"tee"}},
		"word after a make variable":  {"\tgo run example.com/lint@v$(LINT_VERSION) lint -config a.yaml", []string{"go"}},
		"word after a variable":       {"${RUNNER} lint; tee ${OUT:-a} lint", []string{"tee"}},
		"word after a command":        {"tee $(date +%s) lint", []string{"tee", "date"}},
		"word after nested commands":  {"tee $(basename $(git rev-parse HEAD)) lint", []string{"tee", "git", "basename"}},
		"short command in a text":     {"n=$(nproc) make lint", []string{"make", "nproc"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := programs(tc.text); !slices.Equal(got, tc.want) {
				t.Errorf("programs(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}

func TestProgramsInScripts(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		texts []string
		want  []string
	}{
		"function of the script":          {[]string{"lint() {\n  tee out\n}\nlint a"}, []string{"tee"}},
		"function with the word function": {[]string{"function lint {\n  tee out\n}\nlint a"}, []string{"tee"}},
		"function on one line":            {[]string{"lint () { tee out; }; lint a"}, []string{"tee"}},
		"function around the program":     {[]string{"jq() { command jq -r \"$@\"; }\njq . a.json"}, []string{"jq"}},
		"function of another script":      {[]string{"jq() { tee out; }", "jq . a.json"}, []string{"tee", "jq"}},
		"call without arguments":          {[]string{"(jq)\ntee out"}, []string{"jq", "tee"}},
		"choices of a case":               {[]string{"case $1 in\n  lint | sort) tee out ;;\n  (jq) buf lint ;;\n  *) gh pr list ;;\nesac"}, []string{"tee", "buf", "gh"}},
		"choices on one line":             {[]string{"case \"$1\" in lint|sort) tee out;; jq) buf lint;; esac"}, []string{"tee", "buf"}},
		"choice that goes on":             {[]string{"case $1 in\n  lint) tee out ;;&\n  sort) buf lint ;&\n  jq) gh pr list ;;\nesac"}, []string{"tee", "buf", "gh"}},
		"command after a case":            {[]string{"(case $1 in a) tee out;; esac | jq .)\n(case $1 in a) tee out;; esac; buf lint)"}, []string{"tee", "jq", "buf"}},
		"loop over the output":            {[]string{"for f in $(jq . a.json); do tee $f; done"}, []string{"tee", "jq"}},
		"end of a text":                   {[]string{"cat >tool <<'SORT'\ntee out\nSORT\njq . a.json"}, []string{"cat", "tee", "jq"}},
		"end of an indented text":         {[]string{"cat <<-SORT\n\ttee out\n\tSORT\njq . a.json"}, []string{"cat", "tee", "jq"}},
		"text in a word":                  {[]string{"jq . <<<sort\nsort"}, []string{"jq", "sort"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := programs(tc.texts...); !slices.Equal(got, tc.want) {
				t.Errorf("programs(%q) = %q, want %q", tc.texts, got, tc.want)
			}
		})
	}
}

func TestUpCountsWaitingJobs(t *testing.T) {
	t.Parallel()
	run := func(pid int, stays string) lock.Info { return lock.Info{PID: pid, Stays: stays} }
	before := []lock.Info{run(1, ""), run(2, ""), run(3, ""), run(4, ""), run(5, "")}
	now := []lock.Info{run(2, "it was started with -alone"), run(3, "it reads history"), run(4, "it reads history"), run(5, ""), run(6, "new")}
	want := []string{
		"1 of 5 waiting jobs went to the worker",
		"2 wait here because it reads history",
		"1 waits here because it does not say, so an older rlock may have started it",
		"1 waits here because it was started with -alone",
	}
	if got := whoMoved(before, now); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := whoMoved(nil, now); len(got) != 0 {
		t.Errorf("without waiting jobs it says %q", got)
	}
}

func TestInputKeepsARunHere(t *testing.T) {
	t.Parallel()
	socket := func(t *testing.T, text string) *os.File {
		pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		if err != nil {
			t.Fatal(err)
		}
		ours, theirs := os.NewFile(uintptr(pair[0]), "ours"), os.NewFile(uintptr(pair[1]), "theirs")
		t.Cleanup(func() { ours.Close(); theirs.Close() })
		if _, err := ours.WriteString(text); err != nil {
			t.Fatal(err)
		}
		return theirs
	}
	file := func(t *testing.T, text string) *os.File {
		path := filepath.Join(t.TempDir(), "input")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	for name, tc := range map[string]struct {
		stdin func(t *testing.T) io.Reader
		stays bool
	}{
		"a pipe":            {stdin: func(*testing.T) io.Reader { return strings.NewReader("echo ran here") }, stays: true},
		"a file":            {stdin: func(t *testing.T) io.Reader { return file(t, "echo ran here") }, stays: true},
		"an empty file":     {stdin: func(t *testing.T) io.Reader { return file(t, "") }},
		"a socket":          {stdin: func(t *testing.T) io.Reader { return socket(t, "echo ran here\nexit\n") }, stays: true},
		"a socket, no text": {stdin: func(t *testing.T) io.Reader { return socket(t, "") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSite(t)
			release := s.hold()
			defer release()
			c := s.runWith(tc.stdin(t), "--", "sh")
			want := "ran there\n"
			if tc.stays {
				want = "ran here\n"
				s.until("says why it stays", func() bool {
					q := s.queue()
					return len(q) == 1 && strings.Contains(q[0].Stays, "standard input")
				})
				release()
			}
			if code := s.ends(c); code != 0 || c.out.String() != want {
				t.Errorf("exit code %d, output %q, want %q\n%s", code, c.out.String(), want, c.err.String())
			}
		})
	}
}

func TestSameWorktreeStays(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		holder, record string
	}{
		"only reads on EC2, but this one may write": {holder: "other", record: `{"id":"aaaaaaaaaaaaaaaaaaaaaaaa","target":"ec2","root":%q,"moved":true,"reads":true}`},
		"runs here":   {holder: "app"},
		"runs on EC2": {holder: "other", record: `{"id":"aaaaaaaaaaaaaaaaaaaaaaaa","target":"ec2","root":%q,"moved":true}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSite(t)
			release := s.holdAs(tc.holder)
			defer release()
			if tc.record != "" {
				s.write(s.home+"/.config/rlock/batches", map[string]string{strings.Repeat("a", 24) + ".json": fmt.Sprintf(tc.record, strings.TrimPrefix(s.repo, "/private"))})
			}
			c := s.run("--", "sh", "-c", "echo ran here")
			s.until("says why it stays", func() bool {
				q := s.queue()
				return len(q) == 1 && strings.Contains(q[0].Stays, "same worktree")
			})
			release()
			if code := s.ends(c); code != 0 || c.out.String() != "ran here\n" {
				t.Errorf("exit code %d, output %q", code, c.out.String())
			}
		})
	}
}

func TestLogsSayWhereAndWhy(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	defer s.hold()()
	s.write(s.stub, map[string]string{"tools": "", "follow": "echo ran there; sleep 1"})
	logs := s.start(nil, "logs")
	s.until("logs run", func() bool { return strings.Contains(logs.out.String(), "cannot be followed") })
	c := s.run("--", "sh", "-c", "echo ran here")
	s.until("it says why it waits", func() bool { return strings.Contains(logs.out.String(), "waits at #1 because") })
	s.write(s.stub, map[string]string{"tools": "sh\n"})
	if code := s.ends(c); code != 0 {
		t.Fatalf("exit code %d\n%s", code, c.err.String())
	}
	s.until("it says that it moved", func() bool {
		return strings.Contains(logs.out.String(), "moved to EC2 after") && strings.Contains(logs.out.String(), " ec2]  ran there")
	})
}

func TestLogsShowJobsSentToEC2(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.write(s.stub, map[string]string{"follow": "echo ran there; sleep 1"})
	logs := s.start(nil, "logs")
	s.until("logs run", func() bool { return strings.Contains(logs.out.String(), "no jobs are running") })
	c := s.run("-target", "ec2", "--", "sh", "-c", "echo ran here")
	s.until("it is in the logs", func() bool { return strings.Contains(logs.out.String(), " ec2]  started") })
	s.ends(c)
	s.until("its end is in the logs", func() bool { return strings.Contains(logs.out.String(), " ec2]  ended") })
}

func TestCodeIsNotAShellScript(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	defer s.hold()()
	s.write(s.stub, map[string]string{"bin/expect": "#!/bin/sh\n"})
	s.write(s.repo, map[string]string{"a.test.ts": "it('x', () => {\n  expect(1)\n})\n"})
	c := s.run("--", "sh", "-c", "cat a.test.ts")
	if s.ends(c); c.out.String() != "ran there\n" {
		t.Errorf("output = %q, queue %+v\n%s", c.out.String(), s.queue(), c.err.String())
	}
}
