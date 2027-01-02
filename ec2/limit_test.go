package ec2_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	pastLimit = 6*time.Hour + time.Minute
	lastCalls = 5*time.Hour + 46*time.Minute
)

var uncooperative = map[string]struct{ world map[string]any }{
	"does not answer": {world: map[string]any{"unreachable": true}},
	"refuses":         {world: map[string]any{"fail": map[string]string{"ssh drain": "refused: busy"}}},
	"talks nonsense":  {world: map[string]any{"say": map[string]string{"drain": "nonsense"}}},
	"hangs":           {world: map[string]any{"hang": []string{"drain"}}},
}

func newStubborn(t *testing.T, world map[string]any) *fakeWorld {
	t.Helper()
	w := newRunning(t, nil)
	w.manager.Patience = 2 * time.Second
	w.job(jobA, 0)
	w.job(jobB, nil)
	w.busy()
	w.set(world)
	return w
}

func (w *fakeWorld) bounded(run func(context.Context) error) error {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), 30*time.Second)
	defer cancel()
	err := run(ctx)
	if ctx.Err() != nil {
		w.t.Fatal("waited for the worker without an end")
	}
	return err
}

func (w *fakeWorld) removed() {
	w.t.Helper()
	w.clean()
	if r, _, _ := w.record(jobB); !r.Lost {
		w.t.Error("the unfinished job is not reported as lost")
	}
	if len(w.notices) != 1 || !strings.Contains(w.notices[0], "lost") {
		w.t.Errorf("notices %q", w.notices)
	}
}

func (w *fakeWorld) kept() {
	w.t.Helper()
	if w.cloud().calls("terminate-instances") != 0 || !w.agent.installed {
		w.t.Fatal("deleted a worker with work on it")
	}
	if r, _, _ := w.record(jobB); r.Lost {
		w.t.Error("a job is reported as lost, and its worker is still there")
	}
}

func TestTheEndOfAWorkerThatDoesNotCooperate(t *testing.T) {
	for name, tc := range uncooperative {
		t.Run(name, func(t *testing.T) {
			for name, how := range map[string]struct {
				after time.Duration
				force bool
				down  bool
				goes  bool
			}{
				"tidy past the limit":      {after: pastLimit, goes: true},
				"tidy in the last minutes": {after: lastCalls},
				"down past the limit":      {after: pastLimit, down: true, goes: true},
				"down -force":              {after: time.Hour, down: true, force: true, goes: true},
				"down before the limit":    {after: time.Hour, down: true},
				"down in the last minutes": {after: lastCalls, down: true},
			} {
				t.Run(name, func(t *testing.T) {
					w := newStubborn(t, tc.world)
					w.now = w.now.Add(how.after)
					err := w.bounded(func(ctx context.Context) error {
						if how.down {
							return w.manager.Down(ctx, how.force)
						}
						return w.manager.Tidy(ctx)
					})
					if !how.goes {
						if how.down && err == nil {
							t.Error("expected an error")
						}
						w.kept()
						return
					}
					if err != nil {
						t.Fatalf("error = %v\n%s", err, w.out)
					}
					w.removed()
				})
			}
		})
	}
}

const slowRsync = `#!/bin/sh
[ "$1" = --version ] && exit
sleep 60 >/dev/null 2>&1 &
trap 'kill $!; : >"$FAKE_AWS/asked-to-stop"; exit 20' TERM
wait
`

func TestResultsThatNeverArrive(t *testing.T) {
	for name, tc := range map[string]struct {
		after time.Duration
		force bool
		down  bool
		goes  bool
	}{
		"tidy past the limit":      {after: pastLimit, goes: true},
		"down -force":              {after: time.Hour, down: true, force: true, goes: true},
		"tidy in the last minutes": {after: lastCalls},
		"down before the limit":    {after: time.Hour, down: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, nil)
			w.manager.Patience = 2 * time.Second
			w.job(jobA, 0)
			writeFiles(t, w.dir, map[string]string{"bin/rsync": slowRsync})
			w.now = w.now.Add(tc.after)
			err := w.bounded(func(ctx context.Context) error {
				if tc.down {
					return w.manager.Down(ctx, tc.force)
				}
				return w.manager.Tidy(ctx)
			})
			if _, err := os.Stat(filepath.Join(w.dir, "asked-to-stop")); err != nil {
				t.Errorf("the copy was not left a chance to keep what had arrived: %v", err)
			}
			if !tc.goes {
				if err == nil || w.cloud().calls("terminate-instances") != 0 {
					t.Fatalf("deleted results that were not collected, error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v\n%s", err, w.out)
			}
			w.clean()
			if r, _, _ := w.record(jobA); !r.Lost {
				t.Error("the job is not reported as lost")
			}
		})
	}
}

func TestAWorkerThatClaimsAnExpiredLogin(t *testing.T) {
	w := newStubborn(t, map[string]any{"fail": map[string]string{"ssh scrub": "your session has expired"}})
	w.now = w.now.Add(pastLimit)
	w.tidy()
	w.removed()
}

func TestAStatusThatNeverArrives(t *testing.T) {
	w := newStubborn(t, map[string]any{"hang": []string{"python3"}})
	w.now = w.now.Add(time.Hour)
	if err := w.bounded(w.manager.Tidy); err == nil {
		t.Error("expected an error")
	}
	w.kept()
}

func TestTidySignedOutAndNotObeyed(t *testing.T) {
	for name, tc := range map[string]struct {
		world map[string]any
		after time.Duration
		told  bool
	}{
		"refused past the limit":     {world: map[string]any{"fail": map[string]string{"ssh drain": "refused: busy"}}, after: pastLimit, told: true},
		"no poweroff past the limit": {world: map[string]any{"hang": []string{"poweroff"}}, after: pastLimit, told: true},
		"refused before the limit":   {world: map[string]any{"fail": map[string]string{"ssh drain": "refused: busy"}}, after: lastCalls},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, map[string]any{"signed_out": true})
			w.manager.Patience = 2 * time.Second
			w.set(tc.world)
			w.now = w.now.Add(tc.after)
			for range 2 {
				if err := w.bounded(w.manager.Tidy); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.told {
				if len(w.notices) != 0 {
					t.Errorf("notices %q", w.notices)
				}
				return
			}
			if len(w.notices) != 1 || !strings.Contains(w.notices[0], "aws login --profile test") {
				t.Errorf("notices %q", w.notices)
			}
		})
	}
}

func TestResultsThatCannotBeCopied(t *testing.T) {
	for name, tc := range map[string]struct {
		world map[string]any
		rsync string
		after time.Duration
		goes  bool
	}{
		"copy fails in the last minutes":      {rsync: "#!/bin/sh\nexit 12\n", after: lastCalls},
		"exit code fails in the last minutes": {world: map[string]any{"fail": map[string]string{"ssh cat": "Connection reset"}}, after: lastCalls},
		"copy fails past the limit":           {rsync: "#!/bin/sh\nexit 12\n", after: pastLimit, goes: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, nil)
			w.job(jobA, 0)
			w.set(tc.world)
			if tc.rsync != "" {
				writeFiles(t, w.dir, map[string]string{"bin/rsync": tc.rsync})
			}
			w.now = w.now.Add(tc.after)
			err := w.bounded(w.manager.Tidy)
			if gone := w.cloud().calls("terminate-instances") != 0; gone != tc.goes || (err == nil) != tc.goes {
				t.Errorf("deleted = %v, error = %v", gone, err)
			}
		})
	}
}

func TestAnAnswerWithoutBatches(t *testing.T) {
	for _, answer := range []string{"{}", "null", `{"cancelled":[]}`} {
		t.Run(answer, func(t *testing.T) {
			w := newStubborn(t, map[string]any{"say": map[string]string{"drain": answer}})
			w.now = w.now.Add(time.Hour)
			if err := w.bounded(func(ctx context.Context) error { return w.manager.Down(ctx, false) }); err == nil {
				t.Error("expected an error")
			}
			w.kept()
		})
	}
}

func TestTheEndWithoutRoomForTheState(t *testing.T) {
	for name, down := range map[string]bool{"tidy": false, "down -force": true} {
		t.Run(name, func(t *testing.T) {
			w := newStubborn(t, nil)
			w.now = w.now.Add(pastLimit)
			dir := filepath.Join(w.dir, "config", "ec2")
			if err := os.Chmod(dir, 0500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(dir, 0700) })
			if f, err := os.CreateTemp(dir, ""); err == nil {
				f.Close()
				t.Skip("this user can write everywhere")
			}
			err := w.bounded(func(ctx context.Context) error {
				if down {
					return w.manager.Down(ctx, true)
				}
				return w.manager.Tidy(ctx)
			})
			if err == nil || w.cloud().calls("terminate-instances") == 0 {
				t.Errorf("error = %v, and the worker was asked to end %d times", err, w.cloud().calls("terminate-instances"))
			}
		})
	}
}

func TestAnAnswerThatIsTooLong(t *testing.T) {
	w := newStubborn(t, nil)
	writeFiles(t, w.dir, map[string]string{"bin/ssh": "#!/bin/sh\nhead -c 20000000 /dev/zero\n"})
	w.now = w.now.Add(time.Hour)
	if err := w.bounded(func(ctx context.Context) error { return w.manager.Down(ctx, false) }); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("error = %v", err)
	}
	w.kept()
}

func TestABusyWorkerPastTheLimit(t *testing.T) {
	w := newStubborn(t, nil)
	w.now = w.now.Add(pastLimit)
	if err := w.bounded(func(ctx context.Context) error { return w.manager.Down(ctx, false) }); err != nil {
		t.Fatal(err)
	}
	w.clean()
	if _, _, ok := w.record(jobA); !ok {
		t.Error("the results of the finished job were not collected")
	}
}
