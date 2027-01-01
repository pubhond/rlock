package joblog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pubhond/rlock/joblog"
)

const idle = "[rlock] no jobs are running; new ones will appear here"

type buffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

type scene struct {
	t      *testing.T
	state  string
	tmp    string
	out    *buffer
	cancel context.CancelFunc
	done   chan error
	poll   time.Duration
	color  bool
}

func newScene(t *testing.T) *scene {
	t.Helper()
	tmp := t.TempDir()
	return &scene{t: t, tmp: tmp, state: filepath.Join(tmp, "logs"), out: &buffer{}, done: make(chan error, 1), poll: 5 * time.Millisecond}
}

func (s *scene) follow(pid int) {
	s.t.Helper()
	ctx, cancel := context.WithCancel(s.t.Context())
	s.cancel = cancel
	f := joblog.Follower{Dir: s.state, Locks: s.tmp, Out: s.out, PID: pid, Poll: s.poll, Color: s.color}
	go func() { s.done <- f.Run(ctx) }()
}

func (s *scene) file(name string) *os.File {
	s.t.Helper()
	return create(s.t, filepath.Join(s.tmp, name))
}

func (s *scene) queued(pid int, f *os.File) *joblog.Entry {
	s.t.Helper()
	e := open(s.t, s.state, joblog.Job{PID: pid, Project: "p", Command: "c"}, f, f)
	s.t.Cleanup(func() { runtime.KeepAlive(e) })
	return e
}

func (s *scene) running(pid int, f *os.File) *joblog.Entry {
	s.t.Helper()
	e := s.queued(pid, f)
	s.start(e)
	return e
}

func (s *scene) start(e *joblog.Entry) {
	s.t.Helper()
	if err := e.SetRunning(true); err != nil {
		s.t.Fatal(err)
	}
}

func (s *scene) end(e *joblog.Entry, exit int) {
	s.t.Helper()
	if err := e.Close(exit); err != nil {
		s.t.Fatal(err)
	}
}

func (s *scene) write(f *os.File, text string) {
	s.t.Helper()
	write(s.t, f, text)
}

func (s *scene) await(text string) {
	s.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(s.out.String(), text) {
		if time.Now().After(deadline) {
			s.t.Fatalf("never printed %q, got:\n%.2000s", text, s.out.String())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (s *scene) lines() []string {
	s.t.Helper()
	time.Sleep(50 * time.Millisecond)
	s.cancel()
	if err := <-s.done; err != nil {
		s.t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(s.out.String(), "\n"), "\n")
}

func numbered(prefix string, from, to int) []string {
	var lines []string
	for i := from; i <= to; i++ {
		lines = append(lines, fmt.Sprintf("%sl%d", prefix, i))
	}
	return lines
}

func TestFollow(t *testing.T) {
	t.Parallel()
	const (
		one     = "[p 1]  "
		two     = "[p 2]  "
		started = "started  c"
		ended   = "ended  exit 0"
		killed  = "ended  rlock was killed"
	)
	long := strings.Repeat("x", joblog.MaxLine)
	cases := map[string]struct {
		play func(*scene)
		want []string
	}{
		"colored jobs": {
			play: func(s *scene) {
				s.color = true
				s.follow(0)
				s.await(idle)
				f := s.file("first")
				a := s.running(1, f)
				s.write(f, "hello\n")
				s.await("hello")
				b := s.running(2, s.file("second"))
				s.await("[p 2]")
				s.end(b, 4)
				s.await("exit 4")
				s.end(a, 0)
				s.await("exit 0")
			},
			want: []string{idle,
				"\x1b[36m[p 1]\x1b[0m  \x1b[1;36mstarted  c\x1b[0m",
				"\x1b[36m[p 1]\x1b[0m  hello",
				"\x1b[35m[p 2]\x1b[0m  \x1b[1;36mstarted  c\x1b[0m",
				"\x1b[35m[p 2]\x1b[0m  \x1b[1;31mended  exit 4\x1b[0m",
				"\x1b[36m[p 1]\x1b[0m  \x1b[1;32mended  exit 0\x1b[0m",
			},
		},
		"running at attach": {
			play: func(s *scene) {
				f := s.file("log")
				s.running(1, f)
				s.write(f, strings.Join(numbered("", 1, 25), "\n")+"\n")
				s.follow(0)
				s.await("l25")
			},
			want: append([]string{one + started}, numbered(one, 16, 25)...),
		},
		"starts after attach": {
			play: func(s *scene) {
				s.follow(0)
				s.await(idle)
				f := s.file("log")
				e := s.running(1, f)
				s.write(f, "x\n")
				s.await("x")
				s.end(e, 0)
				s.await(ended)
			},
			want: []string{idle, one + started, one + "x", one + ended},
		},
		"starts and ends between polls": {
			play: func(s *scene) {
				s.follow(0)
				s.await(idle)
				f := s.file("log")
				e := s.running(1, f)
				s.write(f, "quick\nunfinished")
				s.end(e, 4)
				s.await("ended")
			},
			want: []string{idle, one + started, one + "quick", one + "unfinished", one + "ended  exit 4"},
		},
		"ended before attach": {
			play: func(s *scene) {
				f := s.file("log")
				e := s.running(1, f)
				s.write(f, "old\n")
				s.end(e, 0)
				s.follow(0)
				s.await(idle)
			},
			want: []string{idle},
		},
		"queued then running": {
			play: func(s *scene) {
				f := s.file("log")
				e := s.queued(1, f)
				s.write(f, "waiting\n")
				s.follow(0)
				s.await(idle)
				s.start(e)
				s.write(f, "go\n")
				s.await("go")
				s.end(e, 0)
				s.await(ended)
			},
			want: []string{idle, one + started, one + "go", one + ended},
		},
		"writes to a terminal": {
			play: func(s *scene) {
				s.follow(0)
				s.await(idle)
				zero := create(s.t, "/dev/zero")
				e := s.running(1, zero)
				s.await("cannot")
				s.end(e, 0)
				s.await(ended)
			},
			want: []string{idle, one + "cannot be followed: its output goes to a terminal  c", one + ended},
		},
		"writes to nowhere": {
			play: func(s *scene) {
				s.follow(0)
				s.await(idle)
				e := s.running(1, create(s.t, os.DevNull))
				s.await("cannot")
				s.end(e, 0)
				s.await(ended)
			},
			want: []string{idle, one + "cannot be followed: its output is discarded  c", one + ended},
		},
		"sequential jobs in one file": {
			play: func(s *scene) {
				s.follow(0)
				s.await(idle)
				f := s.file("log")
				first := s.running(1, f)
				s.write(f, "a\n")
				s.end(first, 0)
				second := s.running(2, f)
				s.write(f, "b\n")
				s.end(second, 0)
				s.await(two + ended)
			},
			want: []string{idle, one + started, one + "a", one + ended, two + started, two + "b", two + ended},
		},
		"concurrent jobs in one file": {
			play: func(s *scene) {
				s.follow(0)
				s.await(idle)
				f := s.file("log")
				older := s.running(1, f)
				s.await(one + started)
				newer := s.running(2, f)
				s.await(two + started)
				s.write(f, "a\n")
				s.await("a")
				s.write(f, "b\n")
				s.end(newer, 0)
				s.await(two + ended)
				s.write(f, "c\n")
				s.end(older, 0)
				s.await(one + ended)
			},
			want: []string{idle, one + started, two + started, one + "a", one + "b", two + ended, one + "c", one + ended},
		},
		"older concurrent job ends first": {
			play: func(s *scene) {
				s.follow(0)
				s.await(idle)
				f := s.file("log")
				older := s.running(1, f)
				s.await(one + started)
				newer := s.running(2, f)
				s.await(two + started)
				s.write(f, "a\n")
				s.await("a")
				s.write(f, "b\n")
				s.end(older, 0)
				s.await(one + ended)
				s.write(f, "c\n")
				s.end(newer, 0)
				s.await(two + ended)
			},
			want: []string{idle, one + started, two + started, one + "a", one + "b", one + ended, two + "c", two + ended},
		},
		"older job ends before the newer one is seen": {
			play: func(s *scene) {
				s.poll = 300 * time.Millisecond
				s.follow(0)
				s.await(idle)
				f := s.file("log")
				older := s.running(1, f)
				newer := s.running(2, f)
				s.write(f, "a\n")
				s.end(older, 0)
				s.await(one + ended)
				s.end(newer, 0)
				s.await(two + ended)
			},
			want: []string{idle, one + started, one + "a", one + ended, two + started, two + ended},
		},
		"job created first but started later": {
			play: func(s *scene) {
				s.follow(0)
				s.await(idle)
				f := s.file("log")
				waiting := s.queued(1, f)
				first := s.running(2, f)
				s.await(two + started)
				s.write(f, "a\n")
				s.await("a")
				s.start(waiting)
				s.await(one + started)
				s.write(f, "b\n")
				s.await("b")
				s.end(first, 0)
				s.await(two + ended)
				s.end(waiting, 0)
				s.await(one + ended)
			},
			want: []string{idle, two + started, two + "a", one + started, two + "b", two + ended, one + ended},
		},
		"file truncated": {
			play: func(s *scene) {
				f := s.file("log")
				e := s.running(1, f)
				s.write(f, "a long first line\n")
				s.follow(0)
				s.await("first line")
				if err := os.Truncate(f.Name(), 0); err != nil {
					s.t.Fatal(err)
				}
				s.write(f, "new\n")
				s.await("new")
				s.end(e, 0)
				s.await(ended)
			},
			want: []string{one + started, one + "a long first line", one + "new", one + ended},
		},
		"file deleted": {
			play: func(s *scene) {
				f := s.file("log")
				e := s.running(1, f)
				s.write(f, "x\n")
				s.follow(0)
				s.await("x")
				if err := os.Remove(f.Name()); err != nil {
					s.t.Fatal(err)
				}
				s.write(f, "y\n")
				s.end(e, 0)
				s.await(ended)
			},
			want: []string{one + started, one + "x", one + "y", one + ended},
		},
		"killed": {
			play: func(s *scene) {
				s.follow(0)
				s.await(idle)
				f := s.file("log")
				s.write(f, "last words\n")
				data, err := json.Marshal(joblog.Job{PID: 1, Project: "p", Command: "c", Running: true, Streams: []joblog.Stream{{Path: f.Name()}}})
				if err != nil {
					s.t.Fatal(err)
				}
				if err := os.MkdirAll(s.state, 0o700); err != nil {
					s.t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(s.state, "00000000000000000001-1.json"), data, 0o600); err != nil {
					s.t.Fatal(err)
				}
				s.await(killed)
			},
			want: []string{idle, one + started, one + "last words", one + killed},
		},
		"record removed": {
			play: func(s *scene) {
				s.running(1, s.file("log"))
				s.follow(0)
				s.await(started)
				records, err := filepath.Glob(filepath.Join(s.state, "*.json"))
				if err != nil || len(records) != 1 {
					s.t.Fatalf("records = %v, %v", records, err)
				}
				if err := os.Remove(records[0]); err != nil {
					s.t.Fatal(err)
				}
				s.await(killed)
			},
			want: []string{one + started, one + killed},
		},
		"carriage returns": {
			play: func(s *scene) {
				f := s.file("log")
				s.running(1, f)
				s.write(f, "50%\r60%\r\ndone\n")
				s.follow(0)
				s.await("done")
			},
			want: []string{one + started, one + "50%", one + "60%", one + "done"},
		},
		"very long line": {
			play: func(s *scene) {
				s.follow(0)
				s.await(idle)
				f := s.file("log")
				s.running(1, f)
				s.write(f, long+long)
				s.await(long + "\n" + one + long)
			},
			want: []string{idle, one + started, one + long, one + long},
		},
		"control codes": {
			play: func(s *scene) {
				f := s.file("log")
				s.running(1, f)
				s.write(f, "\x1b[31mred\x1b[2J\a\n\tindented\n")
				s.follow(0)
				s.await("indented")
			},
			want: []string{one + started, one + "\x1b[31mred\x1b[0m", one + "\tindented"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScene(t)
			tc.play(s)
			if got := s.lines(); !slices.Equal(got, tc.want) {
				t.Errorf("lines =\n%.2000q\nwant\n%.2000q", got, tc.want)
			}
		})
	}
}

func TestFollowOne(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		queued bool
		exit   int
	}{
		"running": {exit: 0},
		"queued":  {queued: true, exit: 2},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScene(t)
			other, mine := s.file("other"), s.file("mine")
			s.running(1, other)
			s.write(other, "not this\n")
			e := open(t, s.state, joblog.Job{PID: 2, Project: "p", Worktree: "w", Command: "c"}, mine, mine)
			if !tc.queued {
				s.start(e)
			}
			s.follow(2)
			time.Sleep(30 * time.Millisecond)
			if tc.queued {
				s.start(e)
			}
			s.write(mine, "this\n")
			s.end(e, tc.exit)
			select {
			case err := <-s.done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("still following: %q", s.out.String())
			}
			want := fmt.Sprintf("[p/w 2]  started  c\n[p/w 2]  this\n[p/w 2]  ended  exit %d\n", tc.exit)
			if got := s.out.String(); got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
		})
	}
}

func TestFollowUnknownJob(t *testing.T) {
	t.Parallel()
	s := newScene(t)
	e := s.running(1, s.file("log"))
	s.end(e, 0)
	for name, pid := range map[string]int{"never existed": 99, "already ended": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := joblog.Follower{Dir: s.state, Locks: s.tmp, Out: &buffer{}, PID: pid, Poll: time.Millisecond}
			if err := f.Run(t.Context()); !errors.Is(err, joblog.ErrNoJob) {
				t.Errorf("Run = %v, want ErrNoJob", err)
			}
		})
	}
}
