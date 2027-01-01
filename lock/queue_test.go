package lock_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/lock"
)

// waits puts a run in the queue and returns once it is there. The run ends as soon as it started.
func waits(t *testing.T, root string, me lock.Info, started chan<- string) {
	t.Helper()
	queued := make(chan struct{}, 1)
	r := open(t, root, "heavy")
	go func() {
		lease, err := r.Acquire(context.Background(), me, func(lock.Wait) {
			select {
			case queued <- struct{}{}:
			default:
			}
		})
		if err != nil {
			started <- err.Error()
			return
		}
		if me.Fair {
			if err := r.TookTurn(me); err != nil {
				t.Error(err)
			}
		}
		started <- me.Command
		lease.Release()
	}()
	<-queued
}

func TestTurnsBetweenOwners(t *testing.T) {
	t.Parallel()
	run := func(owner, name string, fair bool) lock.Info {
		return lock.Info{Project: "p", Owner: owner, Command: name, PID: os.Getpid(), Fair: fair}
	}
	for name, tc := range map[string]struct {
		queue []lock.Info
		want  string
	}{
		"off": {
			queue: []lock.Info{run("a", "a1", false), run("a", "a2", false), run("b", "b1", false)},
			want:  "a1 a2 b1",
		},
		"the one with many jobs lets others in between": {
			queue: []lock.Info{run("a", "a1", true), run("a", "a2", true), run("a", "a3", true), run("b", "b1", true), run("b", "b2", true), run("c", "c1", true)},
			want:  "b1 c1 a1 b2 a2 a3",
		},
		"a run that goes by arrival makes all do so": {
			queue: []lock.Info{run("a", "a1", true), run("a", "a2", true), run("b", "b1", true), run("", "old", false)},
			want:  "a1 a2 b1 old",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			r := open(t, root, "heavy")
			holder, err := r.Acquire(t.Context(), run("a", "a0", true), nil)
			if err != nil {
				t.Fatal(err)
			}
			started := make(chan string, len(tc.queue))
			for _, me := range tc.queue {
				waits(t, root, me, started)
			}
			// The first turn of "a" is still going, and came before all of these. Renew it, as if it began now.
			if err := r.TookTurn(run("a", "a0", true)); err != nil {
				t.Fatal(err)
			}
			var shown []string
			for _, q := range r.State().Queue {
				shown = append(shown, q.Command)
			}
			holder.Release()
			var got []string
			for range tc.queue {
				got = append(got, <-started)
			}
			if strings.Join(got, " ") != tc.want {
				t.Errorf("started %v, want %s", got, tc.want)
			}
			if shown[0] != got[0] {
				t.Errorf("the queue showed %v, but %s started first", shown, got[0])
			}
		})
	}
}

func TestNewOwnersCannotHoldBackARunForever(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	r := open(t, root, "heavy")
	me := func(owner string) lock.Info {
		return lock.Info{Project: "p", Owner: owner, Command: owner, PID: os.Getpid(), Fair: true}
	}
	holder, err := r.Acquire(t.Context(), me("a"), nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 4)
	waits(t, root, me("a"), started)
	if err := r.TookTurn(me("a")); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"n1", "n2", "n3"} {
		waits(t, root, me(owner), started)
	}
	holder.Release()
	if first := <-started; first != "a" {
		t.Errorf("%s started first, though it came after the last turn of a", first)
	}
	for range 3 {
		<-started
	}
}

func TestQueueSaysWhyARunWaits(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder, _ := start(t, roomy(t, root, 3), worktree("a"))
	defer holder.Release()
	join := func(me lock.Info, change func(*lock.Resource)) {
		r := roomy(t, root, 3)
		change(r)
		ctx, cancel := context.WithCancel(t.Context())
		queued, done := make(chan struct{}, 1), make(chan struct{})
		go func() {
			defer close(done)
			r.Acquire(ctx, me, func(w lock.Wait) {
				if w.Why.Kind == "" || w.Why.Text == "" {
					t.Error("a waiting run got no reason")
				}
				select {
				case queued <- struct{}{}:
				default:
				}
			})
		}()
		t.Cleanup(func() { cancel(); <-done })
		<-queued
	}
	join(worktree("a"), func(*lock.Resource) {})
	join(worktree("b"), func(r *lock.Resource) {
		r.Room = func([]lock.Info) lock.Reason { return lock.Reason{Kind: lock.WaitMemory, Text: "no memory"} }
	})
	join(worktree("c"), func(*lock.Resource) {})
	var got []string
	for _, q := range open(t, root, "heavy").State().Queue {
		got = append(got, q.Why)
	}
	want := []string{
		"another run of the same project or worktree is still going (two runs of one worktree may go together if both say -needs writes=none, for commands that change no files in it)",
		"no memory",
		"it comes after acme [b], which waits too: no memory",
	}
	if !slices.Equal(got, want) {
		t.Errorf("reasons %q, want %q", got, want)
	}
}

func TestReasonsAreRemoved(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holder, _ := start(t, roomy(t, root, 3), worktree("a"))
	defer holder.Release()
	if _, started := start(t, roomy(t, root, 3), worktree("a")); started {
		t.Fatal("two runs of one worktree went together")
	}
	left, err := os.ReadDir(filepath.Join(root, "heavy", "why"))
	if err != nil || len(left) > 0 {
		t.Errorf("left %v %v", left, err)
	}
}

func TestReadingWorksWhereNothingCanBeWritten(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
	root := t.TempDir()
	holder, _ := start(t, open(t, root, "heavy"), info("acme"))
	defer holder.Release()
	dir := filepath.Join(root, "heavy")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	states, err := lock.List(root)
	if err != nil || len(states) != 1 || states[0].Holder == nil {
		t.Errorf("read %+v %v", states, err)
	}
}

func TestCrowded(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	full := func(root string) *lock.Resource {
		r := roomy(t, root, 3)
		r.Crowded = func() lock.Reason { return lock.Reason{Kind: lock.WaitThreads, Text: "too many threads"} }
		return r
	}
	first, started := start(t, full(root), worktree("a"))
	if !started {
		t.Fatal("with nothing running, a run must start, or the queue could stand still for good")
	}
	beside, started := start(t, roomy(t, root, 3), worktree("b"))
	if !started {
		t.Fatal("the second run did not start")
	}
	if _, started := start(t, full(root), worktree("c")); started {
		t.Error("a run started in a full container")
	}
	first.Release()
	if _, started := start(t, full(root), worktree("c")); started {
		t.Error("a run took the free lock in a full container while another one is going")
	}
	beside.Release()
	last, started := start(t, full(root), worktree("c"))
	if !started {
		t.Fatal("still waiting after the others ended")
	}
	last.Release()
}

func TestOldTurnsAreForgotten(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	r := open(t, root, "heavy")
	path := filepath.Join(root, "heavy", "turns.json")
	old := `{"gone":"` + time.Now().Add(-25*time.Hour).Format(time.RFC3339) + `","recent":"` + time.Now().Add(-time.Hour).Format(time.RFC3339) + `"}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.TookTurn(lock.Info{Owner: "me"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if text := string(data); strings.Contains(text, "gone") || !strings.Contains(text, "recent") || !strings.Contains(text, "me") {
		t.Errorf("turns %s", text)
	}
}
