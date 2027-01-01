package joblog_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pubhond/rlock/joblog"
)

func create(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func write(t *testing.T, f *os.File, text string) {
	t.Helper()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, dir string, job joblog.Job, stdout, stderr *os.File) *joblog.Entry {
	t.Helper()
	e, err := joblog.Open(dir, job, &stdout, &stderr, func() {})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func only(t *testing.T, dir string) joblog.Job {
	t.Helper()
	jobs, err := joblog.List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("List = %d jobs, want 1", len(jobs))
	}
	return jobs[0]
}

func real(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStreams(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		stdout, stderr string
		want           []string
		blind          string
	}{
		"one file":  {stdout: "a", stderr: "a", want: []string{"a"}},
		"two files": {stdout: "a", stderr: "b", want: []string{"a", "b"}},
		"null":      {stdout: os.DevNull, stderr: os.DevNull, blind: "nowhere"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			at := func(n string) string {
				if n == os.DevNull {
					return n
				}
				return filepath.Join(dir, n)
			}
			out := create(t, at(tc.stdout))
			errs := out
			if tc.stderr != tc.stdout {
				errs = create(t, at(tc.stderr))
			}
			state := filepath.Join(dir, "logs")
			e := open(t, state, joblog.Job{PID: 1, Project: "p", Command: "c"}, out, errs)
			defer e.Close(0)
			job := only(t, state)
			var got []string
			for _, s := range job.Streams {
				got = append(got, real(t, s.Path))
			}
			var want []string
			for _, n := range tc.want {
				want = append(want, real(t, at(n)))
			}
			if !slices.Equal(got, want) {
				t.Errorf("Streams = %q, want %q", got, want)
			}
			if job.Blind != tc.blind {
				t.Errorf("Blind = %q, want %q", job.Blind, tc.blind)
			}
		})
	}
}

func TestLifecycle(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out := create(t, filepath.Join(dir, "out"))
	write(t, out, "before\n")
	state := filepath.Join(dir, "logs")
	e := open(t, state, joblog.Job{PID: 7, Project: "p", Worktree: "w", Command: "c"}, out, out)
	job := only(t, state)
	if job.Running || job.Done || job.Lost || job.PID != 7 || job.Worktree != "w" {
		t.Errorf("after Open: %+v", job)
	}
	if job.Streams[0].From != 7 {
		t.Errorf("From = %d, want 7", job.Streams[0].From)
	}
	write(t, out, "queued\n")
	if err := e.SetRunning(true); err != nil {
		t.Fatal(err)
	}
	job = only(t, state)
	if !job.Running || job.Streams[0].From != 14 {
		t.Errorf("after SetRunning: Running = %v, From = %d, want true, 14", job.Running, job.Streams[0].From)
	}
	write(t, out, "out\n")
	if err := e.Close(3); err != nil {
		t.Fatal(err)
	}
	job = only(t, state)
	if !job.Done || job.Lost || job.Exit != 3 || job.Streams[0].To != 18 || job.Ended.IsZero() {
		t.Errorf("after Close: %+v", job)
	}
}

func TestSweep(t *testing.T) {
	t.Parallel()
	old := time.Now().Add(-2 * joblog.Keep)
	cases := map[string]struct {
		job      joblog.Job
		modified time.Time
		kept     bool
		lost     bool
	}{
		"ended long ago":  {job: joblog.Job{Done: true, Ended: old}, modified: old},
		"ended just now":  {job: joblog.Job{Done: true, Ended: time.Now()}, modified: time.Now(), kept: true},
		"killed just now": {job: joblog.Job{Running: true}, modified: time.Now(), kept: true, lost: true},
		"killed long ago": {job: joblog.Job{Running: true}, modified: old},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			record := filepath.Join(state, "00000000000000000001-1.json")
			copied := filepath.Join(state, "00000000000000000001-1.out")
			data, err := json.Marshal(tc.job)
			if err != nil {
				t.Fatal(err)
			}
			for path, content := range map[string][]byte{record: data, copied: []byte("x")} {
				if err := os.WriteFile(path, content, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, tc.modified, tc.modified); err != nil {
					t.Fatal(err)
				}
			}
			null := create(t, os.DevNull)
			e := open(t, state, joblog.Job{PID: 2}, null, null)
			defer e.Close(0)
			jobs, err := joblog.List(state)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(jobs, func(j joblog.Job) bool { return j.ID == "00000000000000000001-1" })
			if (i >= 0) != tc.kept {
				t.Fatalf("listed = %v, want %v", i >= 0, tc.kept)
			}
			if _, err := os.Stat(copied); (err == nil) != tc.kept {
				t.Errorf("copy kept = %v, want %v", err == nil, tc.kept)
			}
			if tc.kept && jobs[i].Lost != tc.lost {
				t.Errorf("Lost = %v, want %v", jobs[i].Lost, tc.lost)
			}
		})
	}
}
