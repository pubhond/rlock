package history_test

import (
	"testing"
	"time"

	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/history/historytest"
)

const usualRuns = 10_000

func BenchmarkSince(b *testing.B) {
	now := at(17, 12)
	store := history.Store{Dir: b.TempDir(), Now: func() time.Time { return now }}
	if err := historytest.Fill(store, historytest.Runs(usualRuns, now)); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		runs, err := store.Since(now.Add(-history.Retention))
		if err != nil || len(runs) != usualRuns {
			b.Fatalf("Since = %d runs, %v", len(runs), err)
		}
	}
}

func BenchmarkAppend(b *testing.B) {
	now := at(17, 12)
	store := history.Store{Dir: b.TempDir(), Now: func() time.Time { return now }}
	run := historytest.Runs(1, now)[0]
	b.ReportAllocs()
	for b.Loop() {
		if err := store.Append(run); err != nil {
			b.Fatal(err)
		}
	}
}
