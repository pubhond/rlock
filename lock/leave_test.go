package lock_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pubhond/rlock/lock"
)

func hold(t *testing.T, root string) *lock.Lease {
	t.Helper()
	lease, err := open(t, root, "heavy").Acquire(t.Context(), info("holder"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func queue(t *testing.T, root string) []string {
	t.Helper()
	var names []string
	for _, i := range open(t, root, "heavy").State().Queue {
		names = append(names, i.Command)
	}
	return names
}

func named(name string) lock.Info {
	i := info(name)
	i.Command = name
	return i
}

func TestLeavingRunHoldsNobodyUp(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder := hold(t, root)
	leaving, finish := make(chan struct{}), make(chan struct{})
	first := open(t, root, "heavy")
	first.Leave = func(_ context.Context, p lock.Place) bool {
		if err := p.Leaving(true); err != nil {
			t.Error(err)
		}
		close(leaving)
		<-finish
		return true
	}
	left := make(chan error, 1)
	go func() {
		_, err := first.Acquire(context.Background(), named("first"), nil)
		left <- err
	}()
	<-leaving
	started := make(chan string, 1)
	waits(t, root, named("second"), started)
	holder.Release()
	select {
	case got := <-started:
		if got != "second" {
			t.Errorf("started %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("the run behind one that leaves did not start")
	}
	if got := queue(t, root); !slices.Equal(got, []string{"first"}) {
		t.Errorf("queue while leaving = %q", got)
	}
	close(finish)
	if err := <-left; !errors.Is(err, lock.ErrLeft) {
		t.Errorf("Acquire = %v, want ErrLeft", err)
	}
	if got := queue(t, root); len(got) != 0 {
		t.Errorf("queue after leaving = %q", got)
	}
}

func TestRunThatCannotLeaveKeepsItsPlace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder := hold(t, root)
	tried := make(chan struct{}, 100)
	first := open(t, root, "heavy")
	first.Leave = func(_ context.Context, p lock.Place) bool {
		if err := errors.Join(p.Leaving(true), p.Leaving(false), p.Stays("the worker is full")); err != nil {
			t.Error(err)
		}
		tried <- struct{}{}
		return false
	}
	started := make(chan string, 2)
	go func() {
		lease, err := first.Acquire(context.Background(), named("first"), nil)
		if err != nil {
			started <- err.Error()
			return
		}
		started <- "first"
		lease.Release()
	}()
	<-tried
	waits(t, root, named("second"), started)
	if got := open(t, root, "heavy").State().Queue[0].Stays; got != "the worker is full" {
		t.Errorf("stays = %q", got)
	}
	holder.Release()
	if got := []string{<-started, <-started}; !slices.Equal(got, []string{"first", "second"}) {
		t.Errorf("order = %q", got)
	}
}

func TestReturningRunKeepsItsPlace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder := hold(t, root)
	arrived := time.Now()
	started := make(chan string, 2)
	waits(t, root, named("second"), started)
	back := named("back")
	back.Arrived = arrived
	waits(t, root, back, started)
	if got := queue(t, root); !slices.Equal(got, []string{"back", "second"}) {
		t.Errorf("queue = %q", got)
	}
	if since := open(t, root, "heavy").State().Queue[0].Since; !since.Equal(arrived) {
		t.Errorf("since = %v, want %v", since, arrived)
	}
	holder.Release()
	if got := []string{<-started, <-started}; !slices.Equal(got, []string{"back", "second"}) {
		t.Errorf("order = %q", got)
	}
}

func TestAheadListsOffers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder := hold(t, root)
	defer holder.Release()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	offered := make(chan []json.RawMessage, 1)
	for i, want := range []string{`{"cores":1}`, "", `{"cores":3}`} {
		r, ready := open(t, root, "heavy"), make(chan struct{}, 100)
		r.Leave = func(_ context.Context, p lock.Place) bool {
			if want != "" {
				if err := p.Offer(json.RawMessage(want), ""); err != nil {
					t.Error(err)
				}
			}
			if i == 2 {
				select {
				case offered <- p.Ahead():
				default:
				}
			}
			select {
			case ready <- struct{}{}:
			default:
			}
			return false
		}
		go r.Acquire(ctx, named("run"), nil)
		<-ready
	}
	got := <-offered
	if len(got) != 1 || string(got[0]) != `{"cores":1}` {
		t.Errorf("ahead = %s", got)
	}
}

func TestOfferKeepsItsReason(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder := hold(t, root)
	defer holder.Release()
	r, told := open(t, root, "heavy"), make(chan struct{}, 100)
	r.Leave = func(_ context.Context, p lock.Place) bool {
		if err := p.Offer(json.RawMessage(`{"cores":1}`), "no room"); err != nil {
			t.Error(err)
		}
		told <- struct{}{}
		return false
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go r.Acquire(ctx, named("run"), nil)
	<-told
	if got := open(t, root, "heavy").State().Queue[0].Stays; got != "no room" {
		t.Errorf("stays = %q", got)
	}
}

func TestShortRunKeepsItsPlace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var enough atomic.Bool
	big := open(t, root, "heavy")
	big.Enough = func() lock.Reason {
		if enough.Load() {
			return lock.Reason{}
		}
		return lock.Reason{Kind: lock.WaitMemory, Text: "too little memory"}
	}
	started, asked := make(chan string, 4), make(chan struct{}, 1000)
	big.Leave = func(context.Context, lock.Place) bool {
		select {
		case asked <- struct{}{}:
		default:
		}
		return false
	}
	go func() {
		lease, err := big.Acquire(context.Background(), named("big"), nil)
		if err != nil {
			started <- err.Error()
			return
		}
		started <- "big"
		lease.Release()
	}()
	<-asked
	first := open(t, root, "heavy").State()
	if len(first.Queue) != 1 || first.Holder != nil || first.Queue[0].Why != "too little memory" {
		t.Fatalf("state = %+v", first)
	}
	for range 40 {
		s := open(t, root, "heavy").State()
		if len(s.Queue) != 1 || s.Holder != nil || !s.Queue[0].Since.Equal(first.Queue[0].Since) {
			t.Fatalf("it left its place: %+v", s)
		}
		time.Sleep(5 * time.Millisecond)
	}
	small, err := open(t, root, "heavy").Acquire(t.Context(), named("small"), nil)
	if err != nil {
		t.Fatal(err)
	}
	waits(t, root, named("later"), started)
	enough.Store(true)
	time.Sleep(200 * time.Millisecond)
	small.Release()
	if got := []string{<-started, <-started}; !slices.Equal(got, []string{"big", "later"}) {
		t.Errorf("order = %q", got)
	}
}

func TestOnlySmallerRunsPassAShortOne(t *testing.T) {
	t.Parallel()
	run := func(name string, gb int64) lock.Info {
		i := named(name)
		i.MemBytes = gb << 30
		return i
	}
	mustFinish := run("first", 4)
	mustFinish.MustFinish = true
	for name, tc := range map[string]struct {
		queue []lock.Info
		me    lock.Info
		want  bool
	}{
		"smaller":                         {queue: []lock.Info{run("first", 4)}, me: run("me", 3), want: true},
		"same size":                       {queue: []lock.Info{run("first", 4)}, me: run("me", 4)},
		"larger":                          {queue: []lock.Info{run("first", 4)}, me: run("me", 5)},
		"smaller than both":               {queue: []lock.Info{run("first", 4), run("second", 4)}, me: run("me", 3), want: true},
		"smaller than the first only":     {queue: []lock.Info{run("first", 4), run("second", 3)}, me: run("me", 3)},
		"behind one of unknown size":      {queue: []lock.Info{named("first")}, me: run("me", 4), want: true},
		"behind one that must finish":     {queue: []lock.Info{mustFinish}, me: run("me", 4), want: true},
		"smaller than one that waits too": {queue: []lock.Info{run("first", 4), run("second", 6)}, me: run("me", 3), want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			ctx, stop := context.WithCancel(t.Context())
			var queue sync.WaitGroup
			defer func() {
				stop()
				queue.Wait()
			}()
			for _, i := range tc.queue {
				r, asked := open(t, root, "heavy"), make(chan struct{}, 1000)
				r.Enough = func() lock.Reason { return lock.Reason{Kind: lock.WaitMemory, Text: "too little memory"} }
				r.Leave = func(context.Context, lock.Place) bool {
					select {
					case asked <- struct{}{}:
					default:
					}
					return false
				}
				queue.Go(func() { r.Acquire(ctx, i, nil) })
				<-asked
			}
			lease, started := start(t, open(t, root, "heavy"), tc.me)
			if started {
				lease.Release()
			}
			if started != tc.want {
				t.Errorf("started = %v, want %v", started, tc.want)
			}
		})
	}
}

func TestShortRunThatWantsTheMachineLetsSmallOnesRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	r, asked := open(t, root, "heavy"), make(chan struct{}, 1000)
	r.Enough = func() lock.Reason { return lock.Reason{Kind: lock.WaitMemory, Text: "too little memory"} }
	r.Leave = func(context.Context, lock.Place) bool {
		select {
		case asked <- struct{}{}:
		default:
		}
		return false
	}
	alone := named("alone")
	alone.Alone = true
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go r.Acquire(ctx, alone, nil)
	<-asked
	lease, ok, err := open(t, root, "heavy").TryLight(named("light"), lock.Budget{Cores: 4, MemBytes: 1 << 30})
	if err != nil || !ok {
		t.Fatalf("a small run may not start: %v, %v", ok, err)
	}
	lease.Release()
}

func TestSameWorktree(t *testing.T) {
	t.Parallel()
	run := func(worktree string, reads bool) lock.Info {
		i := named("run")
		i.Project, i.Worktree, i.Reads = "p", worktree, reads
		return i
	}
	for name, tc := range map[string]struct {
		holder, ahead, me lock.Info
		want              bool
	}{
		"running":          {holder: run("a", false), ahead: run("b", false), me: run("a", false), want: true},
		"ahead":            {holder: run("b", false), ahead: run("a", false), me: run("a", false), want: true},
		"others":           {holder: run("b", false), ahead: run("c", false), me: run("a", false)},
		"both only read":   {holder: run("a", true), ahead: run("b", false), me: run("a", true)},
		"one of them does": {holder: run("a", false), ahead: run("b", false), me: run("a", true), want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			holder, err := open(t, root, "heavy").Acquire(t.Context(), tc.holder, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Release()
			waits(t, root, tc.ahead, make(chan string, 1))
			r, got := open(t, root, "heavy"), make(chan bool, 100)
			r.Leave = func(_ context.Context, p lock.Place) bool {
				got <- p.SameWorktree()
				return true
			}
			if _, err := r.Acquire(t.Context(), tc.me, nil); !errors.Is(err, lock.ErrLeft) {
				t.Fatal(err)
			}
			if same := <-got; same != tc.want {
				t.Errorf("SameWorktree = %v, want %v", same, tc.want)
			}
		})
	}
}
