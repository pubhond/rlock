package joblog_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pubhond/rlock/joblog"
)

var errStub = errors.New("stub")

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errStub }

func pipe(t *testing.T) (*os.File, *os.File, <-chan string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	read := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(r)
		read <- string(data)
	}()
	return r, w, read
}

func copyOf(t *testing.T, state string, i int) string {
	t.Helper()
	data, err := os.ReadFile(only(t, state).Streams[i].Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == joblog.RelayCommand {
		os.Exit(joblog.Relay())
	}
	os.Setenv("GORACE", "atexit_sleep_ms=0")
	os.Exit(m.Run())
}

func running(t *testing.T, e *joblog.Entry) {
	t.Helper()
	if err := e.SetRunning(true); err != nil {
		t.Fatal(err)
	}
}

func TestTee(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		shared            bool
		wantOut, wantErrs string
		streams           int
	}{
		"one pipe for both": {shared: true, wantOut: "abc", streams: 1},
		"two pipes":         {wantOut: "ac", wantErrs: "b", streams: 2},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, outW, outRead := pipe(t)
			errW, errRead := outW, (<-chan string)(nil)
			if !tc.shared {
				_, errW, errRead = pipe(t)
			}
			state := t.TempDir()
			stdout, stderr := outW, errW
			e, err := joblog.Open(state, joblog.Job{PID: 1}, &stdout, &stderr, func() {})
			if err != nil {
				t.Fatal(err)
			}
			if stdout != outW || stderr != errW {
				t.Fatal("streams were replaced before the job ran")
			}
			running(t, e)
			if stdout == outW {
				t.Fatal("stdout was not replaced")
			}
			if (stdout == stderr) != tc.shared {
				t.Fatalf("shared = %v, want %v", stdout == stderr, tc.shared)
			}
			write(t, stdout, "a")
			write(t, stderr, "b")
			write(t, stdout, "c")
			if err := e.Close(0); err != nil {
				t.Fatal(err)
			}
			if stdout != outW || stderr != errW {
				t.Error("streams were not restored")
			}
			if n := len(only(t, state).Streams); n != tc.streams {
				t.Fatalf("Streams = %d, want %d", n, tc.streams)
			}
			outW.Close()
			if got := <-outRead; got != tc.wantOut {
				t.Errorf("reader got %q, want %q", got, tc.wantOut)
			}
			if got := copyOf(t, state, 0); got != tc.wantOut {
				t.Errorf("copy = %q, want %q", got, tc.wantOut)
			}
			if tc.shared {
				return
			}
			errW.Close()
			if got := <-errRead; got != tc.wantErrs {
				t.Errorf("stderr reader got %q, want %q", got, tc.wantErrs)
			}
			if got := copyOf(t, state, 1); got != tc.wantErrs {
				t.Errorf("stderr copy = %q, want %q", got, tc.wantErrs)
			}
		})
	}
}

type memory struct {
	bytes.Buffer
	fail bool
}

func (m *memory) Write(p []byte) (int, error) {
	if m.fail {
		return 0, errStub
	}
	return m.Buffer.Write(p)
}

func (m *memory) Truncate(int64) error {
	m.Reset()
	return nil
}

type chunks []string

func (c *chunks) Read(p []byte) (int, error) {
	if len(*c) == 0 {
		return 0, io.EOF
	}
	n := copy(p, (*c)[0])
	*c = (*c)[1:]
	return n, nil
}

func TestForward(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		fail       bool
		copied     string
		copyFailed bool
	}{
		"copy starts again at the limit": {copied: "ccccdd"},
		"copy cannot be written":         {fail: true, copyFailed: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := &chunks{"aaaa", "bbbb", "cccc", "dd"}
			var out bytes.Buffer
			file := &memory{fail: tc.fail}
			copyErr, err := joblog.Forward(in, &out, file, 10)
			if err != nil {
				t.Fatal(err)
			}
			if errors.Is(copyErr, errStub) != tc.copyFailed {
				t.Errorf("copy error = %v, want failure %v", copyErr, tc.copyFailed)
			}
			if got := out.String(); got != "aaaabbbbccccdd" {
				t.Errorf("output = %q", got)
			}
			if got := file.String(); got != tc.copied {
				t.Errorf("copy = %q, want %q", got, tc.copied)
			}
		})
	}
}

func TestReaderGoneBreaksTheWriter(t *testing.T) {
	t.Parallel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	r.Close()
	stdout, stderr := w, w
	var broken atomic.Int32
	e, err := joblog.Open(t.TempDir(), joblog.Job{PID: 1}, &stdout, &stderr, func() { broken.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(0)
	running(t, e)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := stdout.WriteString("x\n"); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("writes still succeed after the reader is gone")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for broken.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := broken.Load(); n != 1 {
		t.Errorf("broken called %d times, want 1", n)
	}
}

func TestCloseLeavesSurvivorsWriting(t *testing.T) {
	t.Parallel()
	_, w, read := pipe(t)
	stdout, stderr := w, w
	state := filepath.Join(t.TempDir(), "logs")
	e, err := joblog.Open(state, joblog.Job{PID: 1}, &stdout, &stderr, func() { t.Error("broken was called") })
	if err != nil {
		t.Fatal(err)
	}
	running(t, e)
	cmd := exec.CommandContext(t.Context(), "sh", "-c", "echo early; (sleep 3; echo late) &")
	cmd.Stdout = stdout
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := e.Close(0); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Errorf("Close took %s, it waited for the survivor", took)
	}
	if got := copyOf(t, state, 0); got != "early\n" {
		t.Errorf("copy after Close = %q, want %q", got, "early\n")
	}
	w.Close()
	select {
	case got := <-read:
		if got != "early\nlate\n" {
			t.Errorf("reader got %q, want %q", got, "early\nlate\n")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the reader never reached the end")
	}
}
