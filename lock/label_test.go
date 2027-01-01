package lock_test

import (
	"context"
	"strings"
	"testing"

	"github.com/pubhond/rlock/lock"
)

func TestLabelIsOneSafeLine(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("n", 200)
	for name, tc := range map[string]struct {
		info lock.Info
		want string
	}{
		"normal names": {
			lock.Info{Project: "shop-app", Worktree: "login form", Command: "make  ui-e2e", PID: 7},
			"shop-app [login form] (`make ui-e2e`, pid 7)",
		},
		"other letters and spaces": {
			lock.Info{Project: "café\u00a0ü", Command: "echo 👍", PID: 7},
			"café\u00a0ü (`echo 👍`, pid 7)",
		},
		"line breaks": {
			lock.Info{Project: "a\nrlock: stop\r\u2028b", Worktree: "c\u2029d\te", Command: "x\ny", PID: 7},
			"a rlock: stop  b [c d e] (`x y`, pid 7)",
		},
		"escape sequences": {
			lock.Info{Project: "a\x1b[2J", Worktree: "\u009bb\u202e", Command: "x\x1b]52;c;eA==\a\x00", PID: 7},
			"a[2J [b] (`x]52;c;eA==`, pid 7)",
		},
		"long names": {
			lock.Info{Project: long, Worktree: long, Command: long, PID: 7},
			long[:80] + "… [" + long[:80] + "…] (`" + long[:70] + "…`, pid 7)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := tc.info.Label(); got != tc.want {
				t.Errorf("Label() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWaitReasonIsOneSafeLine(t *testing.T) {
	t.Parallel()
	r, err := lock.Open(t.TempDir(), "heavy")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := r.Acquire(t.Context(), lock.Info{Project: "a\nb\x1b", Worktree: "w\rx", PID: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	ctx, cancel := context.WithCancel(t.Context())
	var why string
	r.Acquire(ctx, lock.Info{Project: "a\nb\x1b", Worktree: "w\rx", PID: 2}, func(w lock.Wait) {
		why = w.Why.Text
		cancel()
	})
	if want := "another run of the same project or worktree is still going"; !strings.HasPrefix(why, want) {
		t.Errorf("why = %q", why)
	}
	other, cancelOther := context.WithCancel(t.Context())
	r.Acquire(other, lock.Info{Project: "c", PID: 3, Alone: true}, func(w lock.Wait) {
		why = w.Why.Text
		cancelOther()
	})
	if want := "it wants the machine to itself, and a b [w x] is still running"; why != want {
		t.Errorf("why = %q, want %q", why, want)
	}
}
