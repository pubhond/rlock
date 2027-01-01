package lock_test

import (
	"context"
	"testing"

	"github.com/pubhond/rlock/lock"
)

func worktree(name string) lock.Info {
	i := info("acme")
	i.Worktree, i.Shares = name, true
	return i
}

func TestWorktreesShare(t *testing.T) {
	t.Parallel()
	browser := func(name string) lock.Info {
		i := worktree(name)
		i.Browser = true
		return i
	}
	on := func(name string, ports ...int) lock.Info {
		i := browser(name)
		i.Ports = ports
		return i
	}
	reads := func(name string) lock.Info {
		i := worktree(name)
		i.Reads = true
		return i
	}
	old := info("acme")
	old.Worktree = "a"
	alone := worktree("b")
	alone.Alone = true
	for name, tc := range map[string]struct {
		holder lock.Info
		beside []lock.Info
		me     lock.Info
		jobs   int
		want   bool
	}{
		"two worktrees":                 {holder: worktree("a"), me: worktree("b"), jobs: 3, want: true},
		"three worktrees":               {holder: worktree("a"), beside: []lock.Info{worktree("b")}, me: worktree("c"), jobs: 3, want: true},
		"a fourth has to wait":          {holder: worktree("a"), beside: []lock.Info{worktree("b"), worktree("c")}, me: worktree("d"), jobs: 3},
		"the same worktree":             {holder: worktree("a"), me: worktree("a"), jobs: 3},
		"the same worktree as a second": {holder: worktree("a"), beside: []lock.Info{worktree("b")}, me: worktree("b"), jobs: 3},
		"the main checkout":             {holder: worktree(""), me: worktree("b"), jobs: 3, want: true},
		"both use ports":                {holder: browser("a"), me: browser("b"), jobs: 3},
		"one uses ports":                {holder: browser("a"), me: worktree("b"), jobs: 3, want: true},
		"a run of an older rlock":       {holder: old, me: worktree("b"), jobs: 3},
		"a run that wants to be alone":  {holder: worktree("a"), me: alone, jobs: 3},
		"beside a run that is alone":    {holder: alone, me: worktree("a"), jobs: 3},
		"another project beside alone":  {holder: alone, me: info("tools"), jobs: 3},
		"different ports":               {holder: on("a", 5020), me: on("b", 5021), jobs: 3, want: true},
		"a port in common":              {holder: on("a", 5020, 5432), me: on("b", 5021, 5432), jobs: 3},
		"only one says its ports":       {holder: browser("a"), me: on("b", 5021), jobs: 3},
		"different ports, one worktree": {holder: on("a", 5020), me: on("a", 5021), jobs: 3},
		"both only read the worktree":   {holder: reads("a"), me: reads("a"), jobs: 3, want: true},
		"one changes the worktree":      {holder: worktree("a"), me: reads("a"), jobs: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for _, other := range append([]lock.Info{tc.holder}, tc.beside...) {
				lease, started := start(t, roomy(t, root, tc.jobs), other)
				if !started {
					t.Fatalf("%s [%s] did not start", other.Project, other.Worktree)
				}
				defer lease.Release()
			}
			lease, started := start(t, roomy(t, root, tc.jobs), tc.me)
			if started {
				lease.Release()
			}
			if started != tc.want {
				t.Fatalf("started = %v, want %v", started, tc.want)
			}
		})
	}
}

func TestAloneGetsItsTurn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder, _ := start(t, roomy(t, root, 3), worktree("a"))
	timing := worktree("b")
	timing.Alone = true
	queued, got := make(chan struct{}, 1), make(chan *lock.Lease, 1)
	go func() {
		lease, _ := roomy(t, root, 3).Acquire(context.Background(), timing, func(lock.Wait) {
			select {
			case queued <- struct{}{}:
			default:
			}
		})
		got <- lease
	}()
	<-queued
	other, started := start(t, roomy(t, root, 3), worktree("c"))
	if !started {
		t.Fatal("a later run must be able to pass while the first one still goes")
	}
	other.Release()
	budget := lock.Budget{Cores: 4, MemBytes: 1 << 30}
	light, ok, err := roomy(t, root, 3).TryLight(info("tools"), budget)
	if err != nil || !ok {
		t.Fatalf("a small run must still skip the queue while the timing run waits: %v %v", ok, err)
	}
	holder.Release()
	if _, ok, _ := roomy(t, root, 3).TryLight(info("tools"), budget); ok {
		t.Fatal("a small run started although the timing run is next")
	}
	select {
	case <-got:
		t.Fatal("the timing run started beside a small run")
	default:
	}
	light.Release()
	lease := <-got
	if _, ok, _ := roomy(t, root, 3).TryLight(info("tools"), budget); ok {
		t.Fatal("a small run started beside the timing run")
	}
	lease.Release()
}

func TestShortRunsPassOneThatWaitsForRoom(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder, _ := start(t, roomy(t, root, 3), worktree("a"))
	defer holder.Release()
	big := roomy(t, root, 3)
	big.Room = fullIf(true)
	ctx, cancel := context.WithCancel(t.Context())
	queued, done := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(done)
		big.Acquire(ctx, worktree("b"), func(lock.Wait) {
			select {
			case queued <- struct{}{}:
			default:
			}
		})
	}()
	<-queued
	if _, started := start(t, roomy(t, root, 3), worktree("c")); started {
		t.Error("a run of unknown length passed the one that waits for room")
	}
	short := worktree("c")
	short.Short = true
	lease, started := start(t, roomy(t, root, 3), short)
	if !started {
		t.Fatal("a short run must be able to pass")
	}
	lease.Release()
	cancel()
	<-done
}

func TestRunsMayPassOneThatMustFinish(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder, _ := start(t, roomy(t, root, 3), worktree("a"))
	defer holder.Release()
	firm := worktree("b")
	firm.MustFinish = true
	waiting := roomy(t, root, 3)
	waiting.Room = fullIf(true)
	ctx, cancel := context.WithCancel(t.Context())
	queued, done := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(done)
		waiting.Acquire(ctx, firm, func(lock.Wait) {
			select {
			case queued <- struct{}{}:
			default:
			}
		})
	}()
	<-queued
	lease, started := start(t, roomy(t, root, 3), worktree("c"))
	if !started {
		t.Fatal("a run could not pass the one that waits for extra room")
	}
	lease.Release()
	cancel()
	<-done
}
