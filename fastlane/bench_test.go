package fastlane_test

import (
	"testing"
	"time"

	"github.com/pubhond/rlock/fastlane"
	"github.com/pubhond/rlock/history/historytest"
	"github.com/pubhond/rlock/match"
)

var isolated = []string{`(\S*/)?scripts/with-db\.sh`}

func BenchmarkOneCommand(b *testing.B) {
	runs := historytest.Runs(10_000, time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	cfg := match.Builtin()
	cfg.Isolated = isolated
	last := runs[len(runs)-1]
	b.ReportAllocs()
	for b.Loop() {
		index := fastlane.NewIndex(runs, isolated)
		index.Memory(last.Project, last.Command, last.Steps)
		index.Cores(last.Project, last.Command, last.Steps)
		index.Longest(last.Project, last.Command)
		fastlane.Decide(cfg, index, last.Project, last.Command, fastlane.Default)
	}
}

func BenchmarkDecide(b *testing.B) {
	runs := historytest.Runs(10_000, time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	cfg := match.Builtin()
	cfg.Isolated = isolated
	index := fastlane.NewIndex(runs, isolated)
	last := runs[len(runs)-1]
	b.ReportAllocs()
	for b.Loop() {
		fastlane.Decide(cfg, index, last.Project, last.Command, fastlane.Default)
	}
}
