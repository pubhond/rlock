package usage_test

import (
	"os/exec"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pubhond/rlock/usage"
)

const mb = 1024 * 1024

func TestParsePS(t *testing.T) {
	t.Parallel()
	out := []byte("    1     0  12000\n  501     1   2048\nbad line\n  502   501    x\n")
	got := usage.ParsePS(out)
	want := []usage.Proc{{PID: 1, PPID: 0, RSSBytes: 12000 * 1024}, {PID: 501, PPID: 1, RSSBytes: 2048 * 1024}}
	if !slices.Equal(got, want) {
		t.Errorf("ParsePS = %+v, want %+v", got, want)
	}
}

func TestTree(t *testing.T) {
	t.Parallel()
	procs := []usage.Proc{
		{PID: 1, PPID: 0, RSSBytes: 900 * mb},
		{PID: 10, PPID: 1, RSSBytes: 5 * mb},
		{PID: 11, PPID: 10, RSSBytes: 300 * mb},
		{PID: 12, PPID: 10, RSSBytes: 300 * mb},
		{PID: 13, PPID: 12, RSSBytes: 100 * mb},
		{PID: 20, PPID: 1, RSSBytes: 400 * mb},
		{PID: 21, PPID: 1, RSSBytes: 50 * mb},
		{PID: 30, PPID: 99, RSSBytes: 70 * mb},
	}
	tests := map[string]struct {
		root    int
		known   map[int]bool
		wantMem int64
		wantN   int
	}{
		"sums whole subtree":                            {root: 10, known: map[int]bool{}, wantMem: 705 * mb, wantN: 4},
		"keeps detached child seen before":              {root: 10, known: map[int]bool{21: true}, wantMem: 755 * mb, wantN: 5},
		"ignores known pid now owned by another parent": {root: 10, known: map[int]bool{30: true}, wantMem: 705 * mb, wantN: 4},
		"root already gone":                             {root: 77, known: map[int]bool{}, wantMem: 0, wantN: 0},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, members := usage.Tree(procs, tc.root, tc.known)
			if got.MemBytes != tc.wantMem || got.Procs != tc.wantN || len(members) != tc.wantN {
				t.Errorf("Tree = %d MB, %d procs, %d members; want %d MB, %d procs", got.MemBytes/mb, got.Procs, len(members), tc.wantMem/mb, tc.wantN)
			}
		})
	}
}

func TestWatcherKeepsPeak(t *testing.T) {
	t.Parallel()
	samples := [][]usage.Proc{
		{{PID: 10, PPID: 1, RSSBytes: 100 * mb, User: time.Second}},
		{{PID: 10, PPID: 1, RSSBytes: 100 * mb, User: time.Second}, {PID: 11, PPID: 10, RSSBytes: 400 * mb, User: 3 * time.Second, Sys: time.Second}, {PID: 12, PPID: 10, RSSBytes: 400 * mb}},
		{{PID: 10, PPID: 1, RSSBytes: 50 * mb, User: 6 * time.Second, Sys: 2 * time.Second}},
		{{PID: 10, PPID: 1, RSSBytes: 50 * mb}},
	}
	var calls atomic.Int32
	list := func() ([]usage.Proc, error) {
		i := int(calls.Add(1)) - 1
		return samples[min(i, len(samples)-1)], nil
	}
	w := usage.Watch(list, 10, time.Hour, time.Hour)
	for range samples {
		w.Sample()
	}
	got := w.Stop()
	want := usage.Peak{MemBytes: 900 * mb, Procs: 3, User: 6 * time.Second, Sys: 2 * time.Second}
	if got != want {
		t.Errorf("peak = %+v, want %+v", got, want)
	}
}

func TestWatcherLimit(t *testing.T) {
	t.Parallel()
	small := []usage.Proc{{PID: 10, PPID: 1, RSSBytes: 100 * mb}, {PID: 20, PPID: 1, RSSBytes: 900 * mb}}
	family := []usage.Proc{{PID: 10, PPID: 1, RSSBytes: 100 * mb}, {PID: 11, PPID: 10, RSSBytes: 300 * mb}, {PID: 12, PPID: 11, RSSBytes: 300 * mb}}
	for name, tc := range map[string]struct {
		samples [][]usage.Proc
		limit   int64
		want    int64
	}{
		"stays under, other work ignored": {[][]usage.Proc{small, small}, 500 * mb, 0},
		"children count together":         {[][]usage.Proc{small, family}, 500 * mb, 700 * mb},
		"exactly at the limit":            {[][]usage.Proc{family}, 700 * mb, 0},
		"reports the first time only":     {[][]usage.Proc{family, small, family}, 500 * mb, 700 * mb},
		"no limit":                        {[][]usage.Proc{family}, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			list := func() ([]usage.Proc, error) {
				return tc.samples[int(calls.Add(1))-1], nil
			}
			w := usage.Watch(list, 10, time.Hour, time.Hour)
			over := w.Limit(tc.limit)
			for range tc.samples {
				w.Sample()
			}
			w.Stop()
			var got int64
			select {
			case got = <-over:
			default:
			}
			if got != tc.want {
				t.Errorf("over = %d MB, want %d MB", got/mb, tc.want/mb)
			}
		})
	}
}

func TestWatcherSamplesOnItsOwn(t *testing.T) {
	t.Parallel()
	list := func() ([]usage.Proc, error) {
		return []usage.Proc{{PID: 10, PPID: 1, RSSBytes: 7 * mb}}, nil
	}
	w := usage.Watch(list, 10, time.Millisecond, time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	if got := w.Stop(); got.MemBytes != 7*mb {
		t.Errorf("peak = %d MB, want 7", got.MemBytes/mb)
	}
}

func TestFromStateReportsCPUAndMemory(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("python3", "-c", "import time\nb=bytearray(64*1024*1024)\nwhile time.process_time()<0.3: pass")
	if err := cmd.Run(); err != nil {
		t.Skipf("python3 unavailable: %v", err)
	}
	got := usage.FromState(cmd.ProcessState)
	if got.User < 100*time.Millisecond {
		t.Errorf("User = %s, want >= 100ms", got.User)
	}
	if got.MaxProcBytes < 64*mb || got.MaxProcBytes > 1024*mb {
		t.Errorf("MaxProcBytes = %d MB, want between 64 MB and 1 GB", got.MaxProcBytes/mb)
	}
}

func TestTotalMemory(t *testing.T) {
	t.Parallel()
	if got := usage.TotalMemory(); got < 1<<30 {
		t.Errorf("TotalMemory = %d, want at least 1 GB", got)
	}
}
