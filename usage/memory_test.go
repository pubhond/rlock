package usage_test

import (
	"os/exec"
	"testing"
	"time"

	"github.com/pubhond/rlock/usage"
)

func TestMemoryFits(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	for name, tc := range map[string]struct {
		mem  usage.Memory
		need int64
		want bool
	}{
		"plenty free":                {usage.Memory{Total: 16 * gb, Available: 8 * gb}, 3 * gb, true},
		"would eat the reserve":      {usage.Memory{Total: 16 * gb, Available: 3 * gb}, 3 * gb, false},
		"critical pressure":          {usage.Memory{Total: 16 * gb, Available: 8 * gb, Critical: true}, gb, false},
		"more swap than memory":      {usage.Memory{Total: 16 * gb, Available: 8 * gb, SwapUsed: 17 * gb}, gb, false},
		"huge job on an idle laptop": {usage.Memory{Total: 16 * gb, Available: 7 * gb}, 12 * gb, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := tc.mem.Fits(tc.need); got != tc.want {
				t.Errorf("Fits(%d) = %v, want %v", tc.need, got, tc.want)
			}
		})
	}
}

func TestReadMemory(t *testing.T) {
	t.Parallel()
	m, err := usage.ReadMemory()
	if err != nil {
		t.Fatal(err)
	}
	if m.Total != usage.TotalMemory() || m.Available <= 0 || m.Available > m.Total || m.SwapUsed < 0 {
		t.Errorf("ReadMemory = %+v", m)
	}
}

func TestGuard(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		critical func(call int) bool
		want     bool
	}{
		"stays critical":   {func(int) bool { return true }, true},
		"recovers quickly": {func(call int) bool { return call%3 != 0 }, false},
		"healthy":          {func(int) bool { return false }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			call := 0
			read := func() (usage.Memory, error) {
				call++
				return usage.Memory{Critical: tc.critical(call)}, nil
			}
			done := make(chan struct{})
			defer close(done)
			got := false
			select {
			case <-usage.Guard(read, time.Millisecond, 3, done):
				got = true
			case <-time.After(200 * time.Millisecond):
			}
			if got != tc.want {
				t.Errorf("tripped = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTerminateStopsTheWholeTree(t *testing.T) {
	t.Parallel()
	for name, script := range map[string]string{
		"polite":   "sleep 60 & sleep 60",
		"stubborn": "trap '' TERM; sleep 60 & while :; do sleep 60; done",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), "bash", "-c", script)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			w := usage.Watch(usage.Processes, cmd.Process.Pid, 10*time.Millisecond, 10*time.Millisecond)
			time.Sleep(300 * time.Millisecond)
			exited := make(chan struct{})
			go func() {
				cmd.Wait()
				close(exited)
			}()
			w.Terminate(time.Second)
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				t.Fatal("command survived")
			}
			time.Sleep(100 * time.Millisecond)
			procs, err := usage.Processes()
			if err != nil {
				t.Fatal(err)
			}
			w.Stop()
			for _, p := range procs {
				if p.PPID == cmd.Process.Pid {
					t.Errorf("child %d survived", p.PID)
				}
			}
		})
	}
}

func TestMemoryHoldsBoth(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	for name, tc := range map[string]struct {
		mem           usage.Memory
		need, running int64
		want          bool
	}{
		"both fit":                         {usage.Memory{Total: 19 * gb, Available: 14 * gb}, 6 * gb, 7 * gb, true},
		"not enough free now":              {usage.Memory{Total: 19 * gb, Available: 6 * gb}, 6 * gb, 7 * gb, false},
		"the first run has yet to grow":    {usage.Memory{Total: 19 * gb, Available: 17 * gb}, 6 * gb, 13 * gb, false},
		"a huge run never goes beside":     {usage.Memory{Total: 19 * gb, Available: 17 * gb}, 18 * gb, gb, false},
		"swap in use beyond all of memory": {usage.Memory{Total: 19 * gb, Available: 17 * gb, SwapUsed: 20 * gb}, gb, gb, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := tc.mem.HoldsBoth(tc.need, tc.running); got != tc.want {
				t.Errorf("HoldsBoth(%d, %d) = %v, want %v", tc.need, tc.running, got, tc.want)
			}
		})
	}
}

func TestCriticalBelow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mem  usage.Memory
		err  error
		want bool
	}{
		"enough left":        {mem: usage.Memory{Available: 2 << 30}},
		"nearly nothing":     {mem: usage.Memory{Available: 100 << 20}, want: true},
		"critical already":   {mem: usage.Memory{Available: 2 << 30, Critical: true}, want: true},
		"no reading, no say": {err: errNoReading},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := usage.CriticalBelow(1<<30, func() (usage.Memory, error) { return tc.mem, tc.err })()
			if got.Critical != tc.want || err != tc.err {
				t.Errorf("Critical = %v, %v; want %v, %v", got.Critical, err, tc.want, tc.err)
			}
		})
	}
}
