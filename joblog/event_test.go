package joblog_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/joblog"
)

func (s *scene) say(pid int, who, text string) {
	s.t.Helper()
	if err := joblog.Say(s.state, joblog.Event{PID: pid, Who: who, Text: text}); err != nil {
		s.t.Fatal(err)
	}
}

func TestPlaceInLabel(t *testing.T) {
	t.Parallel()
	s := newScene(t)
	s.follow(0)
	f := s.file("out")
	e := s.queued(7, f)
	if err := e.StartAt("mac"); err != nil {
		t.Fatal(err)
	}
	f.WriteString("one\n")
	s.await("[p 7 mac]  one\n")
	if err := e.StartAt("ec2"); err != nil {
		t.Fatal(err)
	}
	f.WriteString("two\n")
	s.await("[p 7 ec2]  two\n")
	if n := strings.Count(s.out.String(), "started  c"); n != 1 {
		t.Errorf("started %d times:\n%s", n, s.out.String())
	}
}

func TestEvents(t *testing.T) {
	t.Parallel()
	s := newScene(t)
	s.say(7, "p", "from before")
	s.follow(0)
	s.await(idle)
	s.say(7, "p/w", "waits at #2 because\nit is busy")
	s.say(0, "EC2 worker", "ready after 4m")
	s.await("[rlock]  EC2 worker  ready after 4m\n")
	if got := s.out.String(); !strings.Contains(got, "[rlock]  p/w 7  waits at #2 because it is busy\n") || strings.Contains(got, "from before") {
		t.Errorf("output:\n%s", got)
	}
}

func TestEventsOfOneJob(t *testing.T) {
	t.Parallel()
	s := newScene(t)
	e := s.queued(7, s.file("out"))
	s.follow(7)
	time.Sleep(50 * time.Millisecond)
	s.say(8, "other", "waits")
	s.say(7, "p", "moved to EC2")
	s.await("[rlock]  p 7  moved to EC2\n")
	if strings.Contains(s.out.String(), "other") {
		t.Errorf("output:\n%s", s.out.String())
	}
	if err := e.Close(0); err != nil {
		t.Fatal(err)
	}
}

func TestEventsStaySmall(t *testing.T) {
	t.Parallel()
	s := newScene(t)
	s.follow(0)
	s.await(idle)
	for range 1200 {
		s.say(1, "p", strings.Repeat("x", 1000))
	}
	s.say(1, "p", "the last one")
	s.await("the last one")
	info, err := os.Stat(filepath.Join(s.state, "events.log"))
	if err != nil || info.Size() > 1<<20 {
		t.Errorf("size = %v, %v", info.Size(), err)
	}
}
