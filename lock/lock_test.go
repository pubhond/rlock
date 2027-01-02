package lock_test

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pubhond/rlock/lock"
)

func open(t *testing.T, root, name string) *lock.Resource {
	t.Helper()
	r, err := lock.Open(root, name)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r.Poll = 10 * time.Millisecond
	return r
}

func info(project string) lock.Info {
	return lock.Info{Project: project, Command: "make test", PID: os.Getpid()}
}

func TestOpenRejectsBadNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "../x", "a/b", ".hidden", "history", "incoming", "extensions"} {
		if _, err := lock.Open(t.TempDir(), name); err == nil {
			t.Errorf("Open(%q) = nil error, want error", name)
		}
	}
}

func TestAcquireFreeIsImmediate(t *testing.T) {
	t.Parallel()
	r := open(t, t.TempDir(), "heavy")
	lease, err := r.Acquire(t.Context(), info("acme"), nil)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	s := r.State()
	if s.Holder == nil || s.Holder.Project != "acme" {
		t.Fatalf("Holder = %+v, want acme", s.Holder)
	}
	lease.Release()
	if s := r.State(); s.Holder != nil {
		t.Errorf("Holder after release = %+v, want nil", s.Holder)
	}
}

func TestSecondWaiterBlocksUntilRelease(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first, err := open(t, root, "heavy").Acquire(t.Context(), info("acme"), nil)
	if err != nil {
		t.Fatal(err)
	}

	waits := make(chan lock.Wait, 100)
	got := make(chan error, 1)
	go func() {
		l, err := open(t, root, "heavy").Acquire(t.Context(), info("shop"), func(w lock.Wait) {
			select {
			case waits <- w:
			default:
			}
		})
		if err == nil {
			l.Release()
		}
		got <- err
	}()

	w := <-waits
	if w.Holder == nil || w.Holder.Project != "acme" || w.Position != 0 {
		t.Errorf("Wait = %+v, want holder acme at position 0", w)
	}
	select {
	case err := <-got:
		t.Fatalf("second Acquire returned while first held the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	first.Release()
	select {
	case err := <-got:
		if err != nil {
			t.Errorf("second Acquire: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second Acquire did not proceed after release")
	}
}

func TestQueueIsFIFO(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder, err := open(t, root, "heavy").Acquire(t.Context(), info("holder"), nil)
	if err != nil {
		t.Fatal(err)
	}

	order := make(chan string, 3)
	queued := make(chan struct{}, 3)
	for _, name := range []string{"a", "b", "c"} {
		go func() {
			var once bool
			l, err := open(t, root, "heavy").Acquire(t.Context(), info(name), func(lock.Wait) {
				if !once {
					once = true
					queued <- struct{}{}
				}
			})
			if err != nil {
				order <- "err:" + err.Error()
				return
			}
			order <- name
			l.Release()
		}()
		<-queued
		time.Sleep(5 * time.Millisecond)
	}

	if q := open(t, root, "heavy").State().Queue; len(q) != 3 {
		t.Fatalf("len(Queue) = %d, want 3", len(q))
	}
	holder.Release()

	var got []string
	for range 3 {
		select {
		case n := <-order:
			got = append(got, n)
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out; got %v", got)
		}
	}
	if strings.Join(got, "") != "abc" {
		t.Errorf("order = %v, want [a b c]", got)
	}
}

func TestAcquireHonoursContext(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder, err := open(t, root, "heavy").Acquire(t.Context(), info("holder"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	r := open(t, root, "heavy")
	if _, err := r.Acquire(ctx, info("late"), nil); err == nil {
		t.Fatal("Acquire = nil error, want context error")
	}
	if q := r.State().Queue; len(q) != 0 {
		t.Errorf("Queue after giving up = %+v, want empty", q)
	}
}

func TestLockReleasedWhenHolderIsKilled(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHold$")
	cmd.Env = append(os.Environ(), "RLOCK_TEST_HOLD="+root)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("holding"))
	if _, err := io.ReadFull(stdout, buf); err != nil {
		t.Fatalf("helper did not report holding: %v", err)
	}
	r := open(t, root, "heavy")
	if r.State().Holder == nil {
		t.Fatal("expected helper process to hold the lock")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lease, err := r.Acquire(ctx, info("next"), nil)
	if err != nil {
		t.Fatalf("Acquire after holder was SIGKILLed: %v", err)
	}
	lease.Release()
}

func TestHelperHold(t *testing.T) {
	root := os.Getenv("RLOCK_TEST_HOLD")
	if root == "" {
		t.Skip("helper process only")
	}
	r, err := lock.Open(root, "heavy")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := r.Acquire(t.Context(), info("helper"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	os.Stdout.WriteString("holding")
	time.Sleep(time.Minute)
}

func TestListShowsResources(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	a := open(t, root, "alpha")
	open(t, root, "beta")
	for _, dir := range []string{"history", "stray"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	lease, err := a.Acquire(t.Context(), info("acme"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	states, err := lock.List(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 2 {
		t.Fatalf("len(states) = %d, want 2", len(states))
	}
	if states[0].Resource != "alpha" || states[0].Holder == nil {
		t.Errorf("states[0] = %+v, want held alpha", states[0])
	}
	if states[1].Resource != "beta" || states[1].Holder != nil {
		t.Errorf("states[1] = %+v, want free beta", states[1])
	}
}

func TestTryLightRespectsCapacity(t *testing.T) {
	t.Parallel()
	r := open(t, t.TempDir(), "heavy")
	light := func(weight float64) lock.Info {
		i := info("acme")
		i.Weight = weight
		return i
	}
	first, ok, err := r.TryLight(light(1.5), lock.Budget{Cores: 2})
	if err != nil || !ok {
		t.Fatalf("first TryLight = %v, %v; want admitted", ok, err)
	}
	if _, ok, _ := r.TryLight(light(1), lock.Budget{Cores: 2}); ok {
		t.Fatal("second TryLight admitted past capacity")
	}
	small, ok, err := r.TryLight(light(0.5), lock.Budget{Cores: 2})
	if err != nil || !ok {
		t.Fatalf("TryLight that fits = %v, %v; want admitted", ok, err)
	}
	if got := len(r.State().Light); got != 2 {
		t.Errorf("State().Light = %d entries, want 2", got)
	}
	first.Release()
	small.Release()
	if got := len(r.State().Light); got != 0 {
		t.Errorf("State().Light after release = %d entries, want 0", got)
	}
	if _, ok, _ := r.TryLight(light(1), lock.Budget{Cores: 2}); !ok {
		t.Error("TryLight after release was not admitted")
	}
}

func TestTryLightIgnoresHeavyHolder(t *testing.T) {
	t.Parallel()
	r := open(t, t.TempDir(), "heavy")
	lease, err := r.Acquire(t.Context(), info("shop"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	i := info("acme")
	i.Weight = 0.5
	l, ok, err := r.TryLight(i, lock.Budget{Cores: 4})
	if err != nil || !ok {
		t.Fatalf("TryLight while held = %v, %v; want admitted", ok, err)
	}
	l.Release()
}

func TestTryLightBudget(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	budget := lock.Budget{Cores: 5, MemBytes: 5 * gb}
	tests := map[string]struct {
		cores float64
		mem   int64
		want  bool
	}{
		"fits both":       {cores: 2, mem: 2 * gb, want: true},
		"too much memory": {cores: 1, mem: 3 * gb, want: false},
		"too many cores":  {cores: 4, mem: gb, want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := open(t, t.TempDir(), "heavy")
			running, next := info("acme"), info("shop")
			running.Weight, running.MemBytes = 2, 3*gb
			next.Weight, next.MemBytes = tc.cores, tc.mem
			first, ok, err := r.TryLight(running, budget)
			if err != nil || !ok {
				t.Fatalf("first TryLight = %v, %v; want admitted", ok, err)
			}
			defer first.Release()
			second, ok, err := r.TryLight(next, budget)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				defer second.Release()
			}
			if ok != tc.want {
				t.Errorf("TryLight(%v cores, %d bytes) = %v, want %v", tc.cores, tc.mem, ok, tc.want)
			}
		})
	}
}

func TestTryLightAdmitsOversizedRunAlone(t *testing.T) {
	t.Parallel()
	r := open(t, t.TempDir(), "heavy")
	budget := lock.Budget{Cores: 5, MemBytes: 5 << 30}
	big := info("acme")
	big.Weight, big.MemBytes = 8, 9<<30
	l, ok, err := r.TryLight(big, budget)
	if err != nil || !ok {
		t.Fatalf("oversized TryLight = %v, %v; want admitted", ok, err)
	}
	defer l.Release()
	small := info("shop")
	small.Weight = 0.25
	if _, ok, _ := r.TryLight(small, budget); ok {
		t.Error("second TryLight admitted beside a run that fills the budget")
	}
}

func TestTryOverflow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		holding, waiting, seated bool
		want                     bool
	}{
		"nothing here":         {want: true},
		"one running":          {holding: true, want: true},
		"one admitted earlier": {seated: true, want: true},
		"one of each":          {holding: true, seated: true},
		"running and waiting":  {holding: true, waiting: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := open(t, t.TempDir(), "heavy")
			as := func(pid int) lock.Info {
				i := info("acme")
				i.PID = pid
				return i
			}
			if tc.holding {
				lease, err := r.Acquire(t.Context(), as(1), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer lease.Release()
			}
			if tc.waiting {
				queued := make(chan struct{})
				var once sync.Once
				ctx, leave := context.WithCancel(t.Context())
				var wg sync.WaitGroup
				wg.Go(func() { r.Acquire(ctx, as(2), func(lock.Wait) { once.Do(func() { close(queued) }) }) })
				defer wg.Wait()
				defer leave()
				<-queued
			}
			if tc.seated {
				seat, ok, err := r.TryOverflow(as(3), 2)
				if err != nil || !ok {
					t.Fatalf("earlier TryOverflow = %v, %v; want admitted", ok, err)
				}
				defer seat.Release()
			}
			seat, ok, err := r.TryOverflow(as(4), 2)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				defer seat.Release()
			}
			if ok != tc.want {
				t.Errorf("TryOverflow = %v, want %v", ok, tc.want)
			}
		})
	}
}

func TestTryOverflowCountsAnAdmittedRunOnce(t *testing.T) {
	t.Parallel()
	r := open(t, t.TempDir(), "heavy")
	first, second := info("acme"), info("tools")
	first.PID, second.PID = 1, 2
	seat, ok, err := r.TryOverflow(first, 2)
	if err != nil || !ok {
		t.Fatalf("first TryOverflow = %v, %v; want admitted", ok, err)
	}
	defer seat.Release()
	lease, err := r.Acquire(t.Context(), first, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	next, ok, err := r.TryOverflow(second, 2)
	if err != nil || !ok {
		t.Fatalf("second TryOverflow = %v, %v; want admitted", ok, err)
	}
	next.Release()
}

func TestTryOverflowAdmitsNoMoreThanTheLimitAtOnce(t *testing.T) {
	t.Parallel()
	r := open(t, t.TempDir(), "heavy")
	seats := make([]*lock.LightLease, 20)
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for pid := range seats {
		wg.Go(func() {
			i := info("acme")
			i.PID = pid + 1
			seat, ok, err := r.TryOverflow(i, 2)
			if err != nil {
				t.Error(err)
			}
			if ok {
				seats[pid] = seat
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	if got := admitted.Load(); got != 2 {
		t.Errorf("admitted %d runs at once, want 2", got)
	}
	for _, seat := range seats {
		if seat != nil {
			seat.Release()
		}
	}
}

func TestAcquireBeside(t *testing.T) {
	t.Parallel()
	browser := func(project string) lock.Info {
		i := info(project)
		i.Browser = true
		return i
	}
	for name, tc := range map[string]struct {
		holder lock.Info
		beside []lock.Info
		me     lock.Info
		jobs   int
		full   bool
		want   bool
	}{
		"another project":            {holder: info("acme"), me: info("tools"), jobs: 2, want: true},
		"the same project":           {holder: info("acme"), me: info("acme"), jobs: 2},
		"two browser runs":           {holder: browser("acme"), me: browser("tools"), jobs: 2},
		"only one uses a browser":    {holder: browser("acme"), me: info("tools"), jobs: 2, want: true},
		"no room":                    {holder: info("acme"), me: info("tools"), jobs: 2, full: true},
		"one job at a time":          {holder: info("acme"), me: info("tools"), jobs: 1},
		"no setting":                 {holder: info("acme"), me: info("tools")},
		"both places taken":          {holder: info("acme"), beside: []lock.Info{info("tools")}, me: info("shop"), jobs: 2},
		"a third place":              {holder: info("acme"), beside: []lock.Info{info("tools")}, me: info("shop"), jobs: 3, want: true},
		"same project as the second": {holder: info("acme"), beside: []lock.Info{info("tools")}, me: info("tools"), jobs: 3},
		"a holder that is not known": {holder: info("unknown"), me: info("tools"), jobs: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			holder, err := open(t, root, "heavy").Acquire(t.Context(), tc.holder, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Release()
			for _, other := range tc.beside {
				lease, err := roomy(t, root, tc.jobs).Acquire(t.Context(), other, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer lease.Release()
			}
			r := roomy(t, root, tc.jobs)
			r.Room = fullIf(tc.full)
			lease, started := start(t, r, tc.me)
			if started != tc.want {
				t.Fatalf("started = %v, want %v", started, tc.want)
			}
			if !started {
				return
			}
			if !lease.Beside() || holder.Beside() {
				t.Errorf("Beside = %v for the second run and %v for the holder, want true and false", lease.Beside(), holder.Beside())
			}
			if got := len(r.State().Beside); got != len(tc.beside)+1 {
				t.Errorf("State().Beside = %d runs, want %d", got, len(tc.beside)+1)
			}
			lease.Release()
			if got := len(r.State().Beside); got != len(tc.beside) {
				t.Errorf("State().Beside after release = %d runs, want %d", got, len(tc.beside))
			}
		})
	}
}

func TestRoomSeesWhatIsRunning(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first := info("acme")
	first.MemBytes = 5 << 30
	holder, err := open(t, root, "heavy").Acquire(t.Context(), first, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	r := roomy(t, root, 2)
	var seen []lock.Info
	r.Room = func(running []lock.Info) lock.Reason {
		seen = running
		return lock.Reason{}
	}
	lease, started := start(t, r, info("tools"))
	if !started {
		t.Fatal("the second run did not start")
	}
	defer lease.Release()
	if len(seen) != 1 || seen[0].Project != "acme" || seen[0].MemBytes != 5<<30 {
		t.Errorf("Room saw %+v, want the acme run with 5 GB", seen)
	}
}

func TestAcquireAfterTheHolderLeft(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		project string
		want    bool
	}{
		"another project needs no idle processor": {project: "shop", want: true},
		"the same project keeps waiting":          {project: "tools"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			holder, err := open(t, root, "heavy").Acquire(t.Context(), info("acme"), nil)
			if err != nil {
				t.Fatal(err)
			}
			beside, err := roomy(t, root, 2).Acquire(t.Context(), info("tools"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer beside.Release()
			holder.Release()
			r := open(t, root, "heavy")
			lease, started := start(t, r, info(tc.project))
			if started != tc.want {
				t.Fatalf("started = %v, want %v", started, tc.want)
			}
			if started {
				lease.Release()
				return
			}
			beside.Release()
			lease, started = start(t, r, info(tc.project))
			if !started {
				t.Fatal("still waiting after the run beside it ended")
			}
			lease.Release()
		})
	}
}

func TestPassingInTheQueue(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ahead string
		want  bool
	}{
		"passes a run that must wait for its own project": {ahead: "acme", want: true},
		"does not pass a run that waits for room":         {ahead: "shop"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			holder, err := open(t, root, "heavy").Acquire(t.Context(), info("acme"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Release()
			ahead := roomy(t, root, 2)
			ahead.Room = fullIf(true)
			queued := make(chan struct{})
			ctx, leave := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			wg.Go(func() {
				joined := sync.OnceFunc(func() { close(queued) })
				ahead.Acquire(ctx, info(tc.ahead), func(lock.Wait) { joined() })
			})
			defer wg.Wait()
			defer leave()
			<-queued
			lease, started := start(t, roomy(t, root, 2), info("tools"))
			if started != tc.want {
				t.Fatalf("started = %v, want %v", started, tc.want)
			}
			if started {
				lease.Release()
			}
		})
	}
}

func TestRunsSideBySideNeverClash(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first, err := open(t, root, "heavy").Acquire(t.Context(), info("unknown"), nil)
	if err != nil {
		t.Fatal(err)
	}
	projects := []string{"acme", "tools", "shop"}
	var mu sync.Mutex
	running := map[string]int{}
	total, most := 0, 0
	var wg sync.WaitGroup
	for n := range 45 {
		queued := make(chan struct{})
		joined := sync.OnceFunc(func() { close(queued) })
		wg.Go(func() {
			project := projects[n%len(projects)]
			r := roomy(t, root, 2)
			lease, err := r.Acquire(t.Context(), info(project), func(lock.Wait) { joined() })
			joined()
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			running[project]++
			total++
			most = max(most, total)
			if running[project] > 1 || total > 2 {
				t.Errorf("running together: %v", running)
			}
			mu.Unlock()
			time.Sleep(15 * time.Millisecond)
			mu.Lock()
			running[project]--
			total--
			mu.Unlock()
			lease.Release()
		})
		<-queued
	}
	first.Release()
	wg.Wait()
	if most != 2 {
		t.Errorf("at most %d ran together, want 2", most)
	}
}

func TestAcquireBesideTheSameProject(t *testing.T) {
	t.Parallel()
	run := func(worktree string, apart bool) lock.Info {
		i := info("acme")
		i.Worktree, i.Spare = worktree, spare(apart)
		return i
	}
	three := run("c", true)
	three.Spare = []string{"second", "third"}
	free := func(worktree string) lock.Info {
		i := run(worktree, false)
		i.Free = true
		return i
	}
	browser := run("b", true)
	browser.Browser = true
	otherBrowser := run("a", false)
	otherBrowser.Browser = true
	for name, tc := range map[string]struct {
		holder lock.Info
		beside []lock.Info
		me     lock.Info
		jobs   int
		full   bool
		want   bool
	}{
		"keeps to itself":                         {holder: run("a", false), me: run("b", true), jobs: 2, want: true},
		"both keep to themselves":                 {holder: run("a", true), me: run("b", true), jobs: 2, want: true},
		"beside the main checkout":                {holder: run("", false), me: run("b", true), jobs: 2, want: true},
		"only the first keeps to itself":          {holder: run("a", true), me: run("b", false), jobs: 2, want: true},
		"neither keeps to itself":                 {holder: run("a", false), me: run("b", false), jobs: 2},
		"the same worktree":                       {holder: run("a", false), me: run("a", true), jobs: 2, want: true},
		"both from the main checkout":             {holder: run("", false), me: run("", true), jobs: 2, want: true},
		"a third run with settings of its own":    {holder: run("a", false), beside: []lock.Info{run("b", true)}, me: three, jobs: 3, want: true},
		"another project's settings do not count": {holder: info("tools"), beside: []lock.Info{run("b", false)}, me: run("c", false), jobs: 3},
		"no room":                                  {holder: run("a", false), me: run("b", true), jobs: 2, full: true},
		"one job at a time":                        {holder: run("a", false), me: run("b", true), jobs: 1},
		"two browsers":                             {holder: otherBrowser, me: browser, jobs: 2},
		"shares nothing":                           {holder: run("a", false), me: free("b"), jobs: 2, want: true},
		"only the first shares nothing":            {holder: free("a"), me: run("b", false), jobs: 2, want: true},
		"shares nothing, the same worktree":        {holder: run("a", false), me: free("a"), jobs: 2, want: true},
		"a third that shares nothing":              {holder: run("a", false), beside: []lock.Info{free("b")}, me: free("c"), jobs: 3, want: true},
		"a third, next to one beside a holder":     {holder: info("tools"), beside: []lock.Info{run("b", false)}, me: free("c"), jobs: 3, want: true},
		"a third, from the second's worktree":      {holder: info("tools"), beside: []lock.Info{run("b", false)}, me: free("b"), jobs: 3, want: true},
		"a third that needs settings":              {holder: run("a", false), beside: []lock.Info{free("b")}, me: run("c", true), jobs: 3, want: true},
		"shares, next to one that shares nothing":  {holder: info("tools"), beside: []lock.Info{free("b")}, me: run("c", false), jobs: 3, want: true},
		"shares, from that one's worktree":         {holder: info("tools"), beside: []lock.Info{free("b")}, me: run("b", false), jobs: 3, want: true},
		"shares, next to its own project's holder": {holder: run("a", false), beside: []lock.Info{free("b")}, me: run("c", false), jobs: 3},
		"a fourth with three places":               {holder: run("a", false), beside: []lock.Info{free("b"), free("c")}, me: free("d"), jobs: 3},
		"a third run, second of the project":       {holder: run("a", false), beside: []lock.Info{info("tools")}, me: run("b", true), jobs: 3, want: true},
		"a third run, no settings left for it":     {holder: run("a", false), beside: []lock.Info{run("b", true)}, me: run("c", true), jobs: 3},
		"a third run, both beside the holder":      {holder: info("tools"), beside: []lock.Info{run("b", true)}, me: run("c", true), jobs: 3, want: true},
		"a third run, beside one that does not":    {holder: info("tools"), beside: []lock.Info{run("b", false)}, me: run("c", true), jobs: 3, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			holder, err := open(t, root, "heavy").Acquire(t.Context(), tc.holder, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Release()
			for _, other := range tc.beside {
				lease, err := roomy(t, root, tc.jobs).Acquire(t.Context(), other, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer lease.Release()
			}
			r := roomy(t, root, tc.jobs)
			r.Room = fullIf(tc.full)
			lease, started := start(t, r, tc.me)
			if started != tc.want {
				t.Fatalf("started = %v, want %v", started, tc.want)
			}
			if started {
				if !lease.Beside() {
					t.Error("the second run holds the lock, want it beside the holder")
				}
				lease.Release()
			}
		})
	}
}

func TestTakingTheLockNextToTheSameProject(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		apart    bool
		free     bool
		worktree string
		want     bool
	}{
		"next to a run that shares nothing":       {free: true, worktree: "c", want: true},
		"next to a run that keeps to itself":      {apart: true, worktree: "c", want: true},
		"next to one from the same worktree":      {apart: true, worktree: "b", want: true},
		"next to a run that does not":             {worktree: "c"},
		"next to neither, from the same worktree": {worktree: "b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			holder, err := open(t, root, "heavy").Acquire(t.Context(), info("tools"), nil)
			if err != nil {
				t.Fatal(err)
			}
			second := info("acme")
			second.Worktree, second.Spare, second.Free = "b", spare(tc.apart), tc.free
			beside, err := roomy(t, root, 2).Acquire(t.Context(), second, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer beside.Release()
			holder.Release()
			next := info("acme")
			next.Worktree = tc.worktree
			lease, started := start(t, roomy(t, root, 2), next)
			if started != tc.want {
				t.Fatalf("started = %v, want %v", started, tc.want)
			}
			if started {
				if lease.Beside() {
					t.Error("the next run is beside the holder, want it to hold the lock")
				}
				lease.Release()
			}
		})
	}
}

func TestQueueNextToTheSameProject(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		aheadApart, meApart, room bool
		want                      bool
	}{
		"passes a run that cannot join":           {meApart: true, room: true, want: true},
		"does not pass a run that waits for room": {aheadApart: true, meApart: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			first := info("acme")
			first.Worktree = "a"
			holder, err := open(t, root, "heavy").Acquire(t.Context(), first, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Release()
			waiting := info("acme")
			waiting.Worktree, waiting.Spare = "b", spare(tc.aheadApart)
			ahead := roomy(t, root, 2)
			ahead.Room = fullIf(!tc.room)
			queued := make(chan struct{})
			ctx, leave := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			wg.Go(func() {
				joined := sync.OnceFunc(func() { close(queued) })
				ahead.Acquire(ctx, waiting, func(lock.Wait) { joined() })
			})
			defer wg.Wait()
			defer leave()
			<-queued
			me := info("acme")
			me.Worktree, me.Spare = "c", spare(tc.meApart)
			lease, started := start(t, roomy(t, root, 2), me)
			if started != tc.want {
				t.Fatalf("started = %v, want %v", started, tc.want)
			}
			if started {
				lease.Release()
			}
		})
	}
}

func TestEveryRunOfAProjectGetsItsOwnSettings(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	me := func(project string, spare ...string) lock.Info {
		i := info(project)
		i.Spare = spare
		return i
	}
	free := info("acme")
	free.Free = true
	take := func(i lock.Info, want string) *lock.Lease {
		lease, started := start(t, roomy(t, root, 9), i)
		if !started {
			t.Fatalf("a run that should get %q did not start", want)
		}
		if lease.Slot() != want {
			t.Errorf("slot = %q, want %q", lease.Slot(), want)
		}
		return lease
	}
	first := take(me("acme", "second", "third"), "second")
	defer take(me("tools", "second"), "second").Release()
	defer take(free, "").Release()
	defer take(me("acme", "second", "third"), "third").Release()
	defer take(me("acme", "second", "third"), "").Release()
	if _, started := start(t, roomy(t, root, 9), me("acme", "second", "third")); started {
		t.Fatal("a fourth run started without settings of its own")
	}
	first.Release()
	if _, started := start(t, roomy(t, root, 9), me("acme")); started {
		t.Fatal("a run without spare settings took those of another run")
	}
	take(me("acme", "second", "third"), "second").Release()
}

func spare(apart bool) []string {
	if apart {
		return []string{"second"}
	}
	return nil
}

func fullIf(full bool) func([]lock.Info) lock.Reason {
	return func([]lock.Info) lock.Reason {
		if full {
			return lock.Reason{Kind: lock.WaitMemory, Text: "full"}
		}
		return lock.Reason{}
	}
}

func roomy(t *testing.T, root string, jobs int) *lock.Resource {
	t.Helper()
	r := open(t, root, "heavy")
	r.Jobs = jobs
	r.Room = fullIf(false)
	return r
}

func start(t *testing.T, r *lock.Resource, me lock.Info) (*lock.Lease, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	lease, err := r.Acquire(ctx, me, nil)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	return lease, err == nil
}
