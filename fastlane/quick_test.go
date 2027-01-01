package fastlane_test

import (
	"testing"

	"github.com/pubhond/rlock/fastlane"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/match"
)

func TestQuickRuns(t *testing.T) {
	t.Parallel()
	const mb = 1 << 20
	command := "python tools/time.py"
	for name, tc := range map[string]struct {
		runs  []history.Run
		quick int
		want  string
	}{
		"off by default":         {runs(4, history.OK, 3000, 2000, 300*mb), 0, fastlane.Learning},
		"two short runs":         {runs(2, history.OK, 3000, 2000, 300*mb), 2, fastlane.Light},
		"one short run":          {runs(1, history.OK, 3000, 2000, 300*mb), 2, fastlane.Learning},
		"not short enough":       {runs(2, history.OK, 11000, 2000, 300*mb), 2, fastlane.Learning},
		"too much memory":        {runs(2, history.OK, 3000, 2000, 1100*mb), 2, fastlane.Learning},
		"too many cores":         {runs(2, history.OK, 3000, 15000, 300*mb), 2, fastlane.Learning},
		"a failed run took long": {append(runs(2, history.OK, 3000, 2000, 300*mb), runs(1, history.Failed, 60000, 2000, 300*mb)...), 2, fastlane.Learning},
		"five runs follow Judge": {runs(5, history.OK, 20000, 2000, 300*mb), 2, fastlane.Light},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for i := range tc.runs {
				tc.runs[i].Project, tc.runs[i].Command = "p", command
			}
			cfg := match.Builtin()
			cfg.QuickRuns = tc.quick
			got := fastlane.Decide(cfg, fastlane.NewIndex(tc.runs, nil), "p", command, fastlane.Default)
			if got.Status != tc.want {
				t.Errorf("Decide = %s (%s), want %s", got.Status, got.Reason, tc.want)
			}
		})
	}
}

func TestQuickCommandThatIsOnlyAPath(t *testing.T) {
	t.Parallel()
	cfg := match.Builtin()
	cfg.Quick = []string{`\./scripts/fmt\.sh`}
	got := fastlane.Decide(cfg, fastlane.NewIndex(nil, nil), "p", "./scripts/fmt.sh", fastlane.Default)
	if got.Status != fastlane.Light {
		t.Errorf("Decide = %s (%s), want light", got.Status, got.Reason)
	}
}
