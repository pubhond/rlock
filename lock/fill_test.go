package lock_test

import (
	"testing"
	"time"

	"github.com/pubhond/rlock/lock"
)

func TestFills(t *testing.T) {
	t.Parallel()
	run := func(ran, expect time.Duration) lock.Info {
		return lock.Info{Since: time.Now().Add(-ran), ExpectMS: expect.Milliseconds()}
	}
	alone, firm := lock.Info{Alone: true}, lock.Info{MustFinish: true}
	for name, tc := range map[string]struct {
		first   lock.Info
		expect  time.Duration
		running []lock.Info
		want    bool
	}{
		"ends before the last one":             {alone, 10 * time.Minute, []lock.Info{run(5*time.Minute, 6*time.Minute), run(5*time.Minute, 25*time.Minute)}, true},
		"needs the margin too":                 {alone, 15 * time.Minute, []lock.Info{run(5*time.Minute, 25*time.Minute)}, false},
		"unknown time":                         {alone, 0, []lock.Info{run(0, time.Hour)}, false},
		"the running one has no known time":    {alone, time.Minute, []lock.Info{run(0, 0)}, false},
		"the running one is over its time":     {alone, time.Minute, []lock.Info{run(30*time.Minute, 25*time.Minute)}, false},
		"must finish: before the next one":     {firm, time.Minute, []lock.Info{run(0, 5*time.Minute), run(0, time.Hour)}, true},
		"must finish: not after the next one":  {firm, 10 * time.Minute, []lock.Info{run(0, 5*time.Minute), run(0, time.Hour)}, false},
		"must finish: one may end at any time": {firm, time.Minute, []lock.Info{run(0, 0), run(0, time.Hour)}, false},
		"an ordinary run that waits for room":  {lock.Info{}, time.Minute, []lock.Info{run(0, time.Hour)}, false},
	} {
		if got := lock.Fills(lock.Info{ExpectMS: tc.expect.Milliseconds()}, tc.first, tc.running); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if lock.Fills(lock.Info{Alone: true, ExpectMS: 1000}, alone, []lock.Info{run(0, time.Hour)}) {
		t.Error("a run that wants the machine to itself filled a gap")
	}
}

func TestFillingTheGapBeforeARunThatWaitsToBeAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fill   bool
		expect time.Duration
		want   bool
	}{
		"it ends in time": {fill: true, expect: time.Minute, want: true},
		"it does not":     {fill: true, expect: 50 * time.Minute},
		"turned off":      {expect: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			impatient := func() *lock.Resource {
				r := roomy(t, root, 3)
				r.FillGaps = tc.fill
				r.SetPatience(0)
				return r
			}
			going := worktree("a")
			going.ExpectMS = time.Hour.Milliseconds()
			holder, _ := start(t, impatient(), going)
			timing := worktree("b")
			timing.Alone, timing.Command = true, "timing"
			started := make(chan string, 1)
			waits(t, root, timing, started)
			me := worktree("c")
			me.ExpectMS = tc.expect.Milliseconds()
			lease, ok := start(t, impatient(), me)
			if ok != tc.want {
				t.Errorf("started %v, want %v", ok, tc.want)
			}
			if ok {
				lease.Release()
			}
			holder.Release()
			if got := <-started; got != "timing" {
				t.Error(got)
			}
		})
	}
}
