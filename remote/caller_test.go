package remote_test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/pubhond/rlock/remote"
)

func TestCallerAttend(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		call func(w *io.PipeWriter, done <-chan struct{})
		gone bool
	}{
		"hangs up": {call: func(w *io.PipeWriter, _ <-chan struct{}) { w.Close() }, gone: true},
		"falls silent": {call: func(w *io.PipeWriter, _ <-chan struct{}) {
			w.Write([]byte("\n"))
		}, gone: true},
		"keeps in touch": {call: func(w *io.PipeWriter, done <-chan struct{}) {
			for {
				select {
				case <-done:
					return
				case <-time.After(20 * time.Millisecond):
					w.Write([]byte("\n"))
				}
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, w := io.Pipe()
			defer r.Close()
			done := make(chan struct{})
			defer close(done)
			caller := remote.Caller{File: filepath.Join(t.TempDir(), "caller"), Silence: 300 * time.Millisecond}
			gone, err := caller.Attend(r)
			if err != nil {
				t.Fatal(err)
			}
			go tc.call(w, done)
			got := false
			select {
			case <-gone:
				got = true
			case <-time.After(time.Second):
			}
			if got != tc.gone {
				t.Errorf("gone = %v, want %v", got, tc.gone)
			}
		})
	}
}

func TestCallerLeft(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		attended, hangsUp bool
		want              bool
	}{
		"never came":  {want: true},
		"still there": {attended: true},
		"hung up":     {attended: true, hangsUp: true, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, w := io.Pipe()
			defer w.Close()
			caller := remote.Caller{File: filepath.Join(t.TempDir(), "caller"), Silence: time.Minute, Grace: 100 * time.Millisecond}
			if tc.attended {
				if _, err := caller.Attend(r); err != nil {
					t.Fatal(err)
				}
			}
			if tc.hangsUp {
				w.Close()
			}
			done := make(chan struct{})
			timer := time.AfterFunc(time.Second, func() { close(done) })
			defer timer.Stop()
			if got := caller.Left(done); got != tc.want {
				t.Errorf("Left = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCallerLeftAfterStandstill(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		returns bool
		left    bool
	}{
		"caller returns":    {returns: true},
		"caller stays away": {left: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			caller := remote.Caller{File: filepath.Join(t.TempDir(), "caller"), Silence: time.Minute}
			first, hangUp := io.Pipe()
			gone, err := caller.Attend(first)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperLeft$")
			cmd.Env = append(os.Environ(), "RLOCK_TEST_LEFT="+caller.File)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Process.Kill()
			if _, err := io.ReadFull(stdout, make([]byte, len("watching"))); err != nil {
				t.Fatalf("helper did not start: %v", err)
			}
			left := make(chan struct{})
			go func() {
				defer close(left)
				io.ReadFull(stdout, make([]byte, len("left")))
			}()
			time.Sleep(300 * time.Millisecond)
			if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			hangUp.Close()
			<-gone
			time.Sleep(helperGrace + helperGrace/2)
			if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
				t.Fatal(err)
			}
			time.Sleep(helperGrace / 4)
			if tc.returns {
				second, w := io.Pipe()
				defer w.Close()
				if _, err := caller.Attend(second); err != nil {
					t.Fatal(err)
				}
			}
			got := false
			select {
			case <-left:
				got = true
			case <-time.After(2 * helperGrace):
			}
			if got != tc.left {
				t.Errorf("left = %v, want %v", got, tc.left)
			}
		})
	}
}

const helperGrace = 2 * time.Second

func TestHelperLeft(t *testing.T) {
	file := os.Getenv("RLOCK_TEST_LEFT")
	if file == "" {
		t.Skip("helper process only")
	}
	os.Stdout.WriteString("watching")
	remote.Caller{File: file, Grace: helperGrace}.Left(t.Context().Done())
	os.Stdout.WriteString("left")
}
