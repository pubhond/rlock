package history_test

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pubhond/rlock/history"
)

func at(day int, hour int) time.Time {
	return time.Date(2026, 12, day, hour, 0, 0, 0, time.Local)
}

func TestAppendThenSinceReturnsRunsInOrder(t *testing.T) {
	t.Parallel()
	s := history.Store{Dir: t.TempDir(), Now: func() time.Time { return at(17, 12) }}
	for _, r := range []history.Run{
		{Start: at(17, 9), Command: "make e2e"},
		{Start: at(15, 9), Command: "go test ./..."},
		{Start: at(16, 9), Command: "vitest"},
	} {
		if err := s.Append(r); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	got, err := s.Since(at(16, 0))
	if err != nil {
		t.Fatalf("Since: %v", err)
	}
	want := []string{"vitest", "make e2e"}
	if len(got) != len(want) {
		t.Fatalf("Since returned %d runs, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Command != w {
			t.Errorf("run %d = %q, want %q", i, got[i].Command, w)
		}
	}
}

func TestRetention(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		start time.Time
		kept  bool
	}{
		"today":           {start: at(17, 9), kept: true},
		"30 days ago":     {start: at(17, 9).AddDate(0, 0, -30), kept: true},
		"31 days ago":     {start: at(17, 9).AddDate(0, 0, -31), kept: false},
		"two months back": {start: at(17, 9).AddDate(0, -2, 0), kept: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			old := history.Store{Dir: dir, Now: func() time.Time { return tc.start }}
			if err := old.Append(history.Run{Start: tc.start, Command: "old"}); err != nil {
				t.Fatal(err)
			}
			s := history.Store{Dir: dir, Now: func() time.Time { return at(17, 12) }}
			if err := s.Append(history.Run{Start: at(17, 12), Command: "new"}); err != nil {
				t.Fatal(err)
			}
			got, err := s.Since(time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			kept := false
			for _, r := range got {
				if r.Command == "old" {
					kept = true
				}
			}
			if kept != tc.kept {
				t.Errorf("old run kept = %v, want %v", kept, tc.kept)
			}
			entries, _ := os.ReadDir(dir)
			if !tc.kept && len(entries) != 1 {
				t.Errorf("files on disk = %d, want 1 after pruning", len(entries))
			}
		})
	}
}

func TestSinceSkipsCorruptLinesAndMissingDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := history.Store{Dir: filepath.Join(dir, "missing"), Now: func() time.Time { return at(17, 12) }}
	if got, err := s.Since(time.Time{}); err != nil || len(got) != 0 {
		t.Fatalf("Since on missing dir = %v, %v; want empty, nil", got, err)
	}
	s.Dir = dir
	if err := s.Append(history.Run{Start: at(17, 9), Command: "a"}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "2026-12-17.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{not json\n")
	f.Close()
	if err := s.Append(history.Run{Start: at(17, 10), Command: "b"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Since(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Errorf("Since = %d runs, want 2", len(got))
	}
}

func TestConcurrentAppendsKeepEveryLine(t *testing.T) {
	t.Parallel()
	s := history.Store{Dir: t.TempDir(), Now: func() time.Time { return at(17, 12) }}
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if err := s.Append(history.Run{Start: at(17, 9), Command: string(make([]byte, 8000))}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got, err := s.Since(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 50 {
		t.Errorf("Since = %d runs, want 50", len(got))
	}
}
