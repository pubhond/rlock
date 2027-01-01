package joblog_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pubhond/rlock/joblog"
	"github.com/pubhond/rlock/lock"
)

const (
	alive = 1
	gone  = 1 << 30
)

func (s *scene) resource() *lock.Resource {
	s.t.Helper()
	res, err := lock.Open(s.tmp, "heavy")
	if err != nil {
		s.t.Fatal(err)
	}
	res.Poll = time.Millisecond
	return res
}

func (s *scene) hold(me lock.Info) *lock.Lease {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.t.Context(), 5*time.Second)
	defer cancel()
	lease, err := s.resource().Acquire(ctx, me, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return lease
}

func (s *scene) wait(me lock.Info) <-chan *lock.Lease {
	s.t.Helper()
	res := s.resource()
	waiting, got, stopped := make(chan struct{}, 1), make(chan *lock.Lease, 1), make(chan struct{})
	s.t.Cleanup(func() { <-stopped })
	go func() {
		defer close(stopped)
		lease, err := res.Acquire(s.t.Context(), me, func(lock.Wait) {
			select {
			case waiting <- struct{}{}:
			default:
			}
		})
		if err == nil {
			got <- lease
		}
	}()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		s.t.Fatal("never queued")
	}
	return got
}

func TestFollowUnrecordedJobs(t *testing.T) {
	t.Parallel()
	const (
		blind = "cannot be followed: not recorded, it probably started before rlock was updated  c"
	)
	one, old := "[p/w 1 "+joblog.Here()+"]  ", "[p/w 1073741824 "+joblog.Here()+"]  "
	job := func(pid int) lock.Info {
		return lock.Info{PID: pid, Project: "p", Worktree: "w", Command: "c"}
	}
	cases := map[string]struct {
		play func(*scene)
		want []string
	}{
		"holds the lock": {
			play: func(s *scene) {
				defer s.hold(job(alive)).Release()
				s.follow(0)
				s.await(blind)
				time.Sleep(30 * time.Millisecond)
			},
			want: []string{one + blind},
		},
		"runs without the lock": {
			play: func(s *scene) {
				seat, ok, err := s.resource().TryLight(job(alive), lock.Budget{Cores: 1, MemBytes: 1})
				if err != nil || !ok {
					s.t.Fatalf("TryLight = %v, %v", ok, err)
				}
				defer seat.Release()
				s.follow(0)
				s.await(blind)
			},
			want: []string{one + blind},
		},
		"gets its turn later": {
			play: func(s *scene) {
				logged := job(gone)
				logged.Logged = true
				first := s.hold(logged)
				turn := s.wait(job(alive))
				s.follow(0)
				s.await(idle)
				time.Sleep(30 * time.Millisecond)
				first.Release()
				defer (<-turn).Release()
				s.await(blind)
			},
			want: []string{idle, one + blind},
		},
		"ends": {
			play: func(s *scene) {
				lease := s.hold(job(gone))
				s.follow(0)
				s.await(blind)
				lease.Release()
				s.await("ended")
			},
			want: []string{old + blind, old + "ended"},
		},
		"stops and gets another turn": {
			play: func(s *scene) {
				lease := s.hold(job(alive))
				s.follow(0)
				s.await(blind)
				lease.Release()
				time.Sleep(30 * time.Millisecond)
				defer s.hold(job(alive)).Release()
				time.Sleep(30 * time.Millisecond)
			},
			want: []string{one + blind},
		},
		"recorded by a version that does not mark its lock": {
			play: func(s *scene) {
				f := s.file("log")
				s.running(alive, f)
				defer s.hold(job(alive)).Release()
				s.follow(0)
				s.write(f, "x\n")
				s.await("x")
				time.Sleep(30 * time.Millisecond)
			},
			want: []string{"[p 1]  started  c", "[p 1]  x"},
		},
		"nested in a recorded job": {
			play: func(s *scene) {
				s.running(alive, s.file("log"))
				nested := job(gone)
				nested.Logged = true
				defer s.hold(nested).Release()
				s.follow(0)
				s.await("started")
				time.Sleep(30 * time.Millisecond)
			},
			want: []string{"[p 1]  started  c"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScene(t)
			tc.play(s)
			if got := s.lines(); !slices.Equal(got, tc.want) {
				t.Errorf("lines =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

func TestFollowOneUnrecordedJob(t *testing.T) {
	t.Parallel()
	s := newScene(t)
	lease := s.hold(lock.Info{PID: gone, Project: "p", Command: "c"})
	s.follow(gone)
	s.await("cannot be followed")
	lease.Release()
	select {
	case err := <-s.done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("still following: %q", s.out.String())
	}
}

func TestLive(t *testing.T) {
	t.Parallel()
	s := newScene(t)
	s.end(s.running(1, s.file("ended")), 0)
	s.running(2, s.file("log"))
	defer s.hold(lock.Info{PID: 3, Project: "old"}).Release()
	s.wait(lock.Info{PID: 4, Project: "waiting"})
	jobs, err := joblog.Live(s.state, s.tmp)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, job := range jobs {
		pids = append(pids, job.PID)
	}
	slices.Sort(pids)
	if want := []int{2, 3, 4}; !slices.Equal(pids, want) {
		t.Errorf("Live = %v, want %v", pids, want)
	}
}
