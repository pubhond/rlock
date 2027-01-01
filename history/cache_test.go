package history_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pubhond/rlock/history"
)

func commands(t *testing.T, s history.Store) []string {
	t.Helper()
	runs, err := s.Since(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range runs {
		out = append(out, r.Command)
	}
	return out
}

func TestCacheSeesEveryChange(t *testing.T) {
	t.Parallel()
	yesterday := func(dir string) string { return filepath.Join(dir, "2026-12-16.jsonl") }
	tests := map[string]struct {
		change func(t *testing.T, writer history.Store)
		want   []string
	}{
		"nothing": {change: func(*testing.T, history.Store) {}, want: []string{"old", "new"}},
		"a run more": {change: func(t *testing.T, w history.Store) {
			if err := w.Append(history.Run{Start: at(17, 11), Command: "last"}); err != nil {
				t.Fatal(err)
			}
		}, want: []string{"old", "new", "last"}},
		"a day less": {change: func(t *testing.T, w history.Store) {
			if err := os.Remove(yesterday(w.Dir)); err != nil {
				t.Fatal(err)
			}
		}, want: []string{"new"}},
		"other text of the same length": {change: func(t *testing.T, w history.Store) {
			path := yesterday(w.Dir)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, bytes.Replace(data, []byte("old"), []byte("odd"), 1), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, at(17, 11), at(17, 11)); err != nil {
				t.Fatal(err)
			}
		}, want: []string{"odd", "new"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			writer := history.Store{Dir: t.TempDir(), Now: func() time.Time { return at(17, 12) }}
			for _, r := range []history.Run{{Start: at(16, 9), Command: "old"}, {Start: at(17, 9), Command: "new"}} {
				if err := writer.Append(r); err != nil {
					t.Fatal(err)
				}
			}
			reader := writer
			reader.Cache = &history.Cache{}
			if got := commands(t, reader); !slices.Equal(got, []string{"old", "new"}) {
				t.Fatalf("first Since = %q", got)
			}
			tc.change(t, writer)
			if got := commands(t, reader); !slices.Equal(got, tc.want) {
				t.Errorf("Since = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCacheKeepsItsRunsFromCallers(t *testing.T) {
	t.Parallel()
	s := history.Store{Dir: t.TempDir(), Now: func() time.Time { return at(17, 12) }, Cache: &history.Cache{}}
	if err := s.Append(history.Run{Start: at(17, 9), Command: "kept"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			runs, err := s.Since(time.Time{})
			if err != nil || len(runs) != 1 {
				t.Errorf("Since = %d runs, %v", len(runs), err)
				return
			}
			runs[0].Command = "changed"
		})
	}
	wg.Wait()
	if got := commands(t, s); !slices.Equal(got, []string{"kept"}) {
		t.Errorf("Since = %q, want the stored run", got)
	}
}
