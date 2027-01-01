package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/usage"
)

func TestNoMemory(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	m := usage.Memory{Total: 31 * gb, Available: 10 * gb}
	if why := noMemory(m, 4*gb, 7*gb); !strings.Contains(why.Text, "it needs 4.0 GB of memory. 10.0 GB is free, but rlock keeps 7.0 GB") {
		t.Errorf("reason %q", why)
	}
	if why := noMemory(m, 4*gb, 5*gb); why != (lock.Reason{}) {
		t.Errorf("no room although it fits exactly: %q", why)
	}
	m.Critical = true
	if noMemory(m, gb, 0) == (lock.Reason{}) {
		t.Error("room although memory is critical")
	}
}

func TestWaitMessageGivesTheReason(t *testing.T) {
	t.Parallel()
	if got := waitMessage("heavy", lock.Wait{Position: 2, Why: lock.Reason{Text: "it needs memory"}}); !strings.Contains(got, "You are #3 in the queue") || !strings.Contains(got, "It waits because it needs memory. ") {
		t.Error(got)
	}
	if got := waitMessage("heavy", lock.Wait{}); strings.Contains(got, "because") {
		t.Error(got)
	}
}

func TestHeldMemory(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	normal, firm := lock.Info{MemBytes: 5 * gb}, lock.Info{MemBytes: 4 * gb, MustFinish: true}
	for name, tc := range map[string]struct {
		running []lock.Info
		now     []int64
		share   float64
		want    int64
	}{
		"nothing runs":                 {share: 1},
		"all of the unused memory":     {running: []lock.Info{normal}, now: []int64{gb}, share: 1, want: 4 * gb},
		"half of it":                   {running: []lock.Info{normal}, now: []int64{gb}, share: 0.5, want: 2 * gb},
		"more than it asked for":       {running: []lock.Info{normal}, now: []int64{6 * gb}, share: 1},
		"must finish counts in full":   {running: []lock.Info{firm}, now: []int64{gb}, share: 0.5, want: 5 * gb},
		"must finish, using the extra": {running: []lock.Info{firm}, now: []int64{5 * gb}, share: 0.5, want: gb},
		"both":                         {running: []lock.Info{normal, firm}, now: []int64{gb, gb}, share: 0.5, want: 7 * gb},
		"no estimate counts as 3 GB":   {running: []lock.Info{{}}, now: []int64{gb}, share: 1, want: 2 * gb},
	} {
		if got := held(tc.running, tc.now, tc.share, 2*gb); got != tc.want {
			t.Errorf("%s: held %s, want %s", name, gib(got), gib(tc.want))
		}
	}
	l := localRun{need: 4 * gb, extra: 2 * gb}
	if l.wanted() != 4*gb {
		t.Error("a normal run asks for extra memory")
	}
	l.me.MustFinish = true
	if l.wanted() != 6*gb {
		t.Error("a run that must finish asks for no extra memory")
	}
}

func TestWhatStopsARun(t *testing.T) {
	t.Parallel()
	yes, no := func() bool { return true }, func() bool { return false }
	for name, tc := range map[string]struct {
		limit   limits
		protect bool
		guarded bool
		stops   bool
	}{
		"the first run carries on":              {limit: limits{yields: no}, protect: true, guarded: true},
		"unless another one must finish":        {limit: limits{yields: yes}, protect: true, guarded: true, stops: true},
		"a later run is stopped":                {limit: limits{beside: true, yields: no}, protect: true, guarded: true, stops: true},
		"the first one when it must finish":     {limit: limits{mustFinish: true, yields: yes}, protect: true},
		"a later one when it must finish":       {limit: limits{beside: true, mustFinish: true, yields: no}, protect: true},
		"one job at a time":                     {protect: true, guarded: true},
		"a run inside another one has no guard": {},
	} {
		read, _ := tc.limit.guard(tc.protect, func() (usage.Memory, error) {
			return usage.Memory{Total: 31 << 30, Available: 500 << 20}, nil
		})
		if (read != nil) != tc.guarded {
			t.Errorf("%s: guarded %v", name, read != nil)
			continue
		}
		if read == nil {
			continue
		}
		if m, err := read(); err != nil || m.Exhausted() != tc.stops {
			t.Errorf("%s: stops %v, want %v", name, m.Exhausted(), tc.stops)
		}
	}
}

func TestRoomToStart(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	guess := localRun{local: true, need: 3 * gb}
	for name, tc := range map[string]struct {
		run     localRun
		running int
		memory  usage.Memory
		starts  bool
	}{
		"a guess on an idle Mac":          {run: guess, memory: usage.Memory{Available: 39 * gb / 10}, starts: true},
		"a guess with too little left":    {run: guess, memory: usage.Memory{Available: 24 * gb / 10}},
		"a guess next to another run":     {run: guess, running: 1, memory: usage.Memory{Available: 39 * gb / 10}},
		"a guess at critical pressure":    {run: guess, memory: usage.Memory{Available: 39 * gb / 10, Critical: true}},
		"a guess with swap used up":       {run: guess, memory: usage.Memory{Available: 39 * gb / 10, SwapUsed: 25 * gb}},
		"measured in past runs":           {run: localRun{local: true, need: 3 * gb, basis: 2}, memory: usage.Memory{Available: 39 * gb / 10}},
		"said by the caller":              {run: localRun{local: true, need: 3 * gb, told: true}, memory: usage.Memory{Available: 39 * gb / 10}},
		"a guess on another machine":      {run: localRun{need: 3 * gb}, memory: usage.Memory{Available: 39 * gb / 10}},
		"a guess that must finish":        {run: localRun{local: true, need: 3 * gb, extra: 2 * gb, me: lock.Info{MustFinish: true}}, memory: usage.Memory{Available: 39 * gb / 10}},
		"room for all of it, next to one": {run: guess, running: 1, memory: usage.Memory{Available: 4 * gb}, starts: true},
		"less than the guess, said to be": {run: localRun{local: true, need: gb, told: true}, memory: usage.Memory{Available: 2 * gb}, starts: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.memory.Total = 24 * gb
			why := tc.run.lacking(tc.memory, tc.running)
			if (why == "") != tc.starts {
				t.Errorf("lacking = %q, want start %v", why, tc.starts)
			}
		})
	}
}

func TestFirstCommand(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config, free string
		want         int
	}{
		"nothing set up":              {config: `{}`, free: "2.6"},
		"nothing set up, less memory": {config: `{}`, free: "2.4", want: exitTimeout},
		"several jobs":                {config: `{"jobs":2}`, free: "2.6"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			config := filepath.Join(home, "config.json")
			if err := os.WriteFile(config, []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "run", "-wait", "1s", "--", "echo", "hello")
			cmd.Dir = home
			cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "RLOCK_CONFIG=" + config, "RLOCK_TEST_RUN=1", "RLOCK_TEST_FREE_GB=" + tc.free}
			out, _ := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != tc.want || (code == 0) != strings.Contains(string(out), "hello\n") {
				t.Errorf("exit code %d, want %d\n%s", code, tc.want, out)
			}
		})
	}
}

func TestLackingSaysHowMuchIsNeeded(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	run := localRun{local: true, need: 3 * gb, told: true}
	for name, tc := range map[string]struct {
		memory usage.Memory
		want   string
	}{
		"too little free": {usage.Memory{Total: 24 * gb, Available: 38 * gb / 10, SwapUsed: 9 * gb}, "it needs 4.0 GB of free memory, counting 1.0 GB for the machine, and 3.8 GB is free, so smaller runs go first"},
		"swap used up":    {usage.Memory{Total: 24 * gb, Available: 9 * gb, SwapUsed: 25 * gb}, "this machine is out of memory, with 25.0 GB of swap in use, so smaller runs go first"},
	} {
		if got := run.lacking(tc.memory, 0); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
