package main

import (
	"slices"
	"testing"
	"time"

	"github.com/pubhond/rlock/fastlane"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/match"
)

func TestNeedsSet(t *testing.T) {
	t.Parallel()
	var n needs
	if err := n.Set("cores=2.5, mem=1.5g,time=90s,ports=5020+5432,writes=none"); err != nil {
		t.Fatal(err)
	}
	if n.cores != 2.5 || n.mem != 3<<29 || n.time != 90*time.Second || !slices.Equal(n.ports, []int{5020, 5432}) || !n.readOnly || n.noPorts {
		t.Errorf("needs %+v", n)
	}
	for _, bad := range []string{"", "cores", "cores=0", "cores=-1", "cores=NaN", "mem=3", "mem=lots", "mem=-1g", "time=10", "ports=", "ports=web", "ports=70000", "writes=some", "speed=9", "ports=none,ports=80"} {
		if new(needs).Set(bad) == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestNeedsApply(t *testing.T) {
	t.Parallel()
	past := func(ms int64) []history.Run {
		return []history.Run{{Project: "p", Command: "x", Outcome: history.OK, RunMS: ms, UserCPUMS: ms, PeakMemBytes: 1 << 30, Start: time.Now()}}
	}
	for name, tc := range map[string]struct {
		text                  string
		script, measured      bool
		browser               bool
		past                  []history.Run
		limits                match.FastLaneLimits
		light, short, usePort bool
		mem                   int64
	}{
		"nothing said":                {script: true, browser: true, mem: 7, usePort: true},
		"a small script":              {text: "cores=1,mem=500m,time=20s,ports=none", script: true, light: true, short: true, mem: 500 << 20},
		"small but it needs a port":   {text: "cores=1,mem=500m,time=20s,ports=5020", script: true, short: true, usePort: true, mem: 500 << 20},
		"small, a browser was seen":   {text: "cores=1,mem=500m,time=20s", script: true, browser: true, short: true, usePort: true, mem: 500 << 20},
		"too little said to skip":     {text: "time=20s,ports=none", script: true, short: true, mem: 7},
		"a long script":               {text: "cores=8,mem=3g,time=1h,ports=none", script: true, browser: true, mem: 3 << 30},
		"it took long the last time":  {text: "cores=1,mem=500m,time=20s,ports=none", script: true, past: past(300_000), mem: 500 << 20},
		"within limits of the config": {text: "cores=6,mem=5g,time=50s,ports=none", script: true, limits: match.FastLaneLimits{Seconds: 60, Cores: 8, MemoryGB: 6}, light: true, short: true, mem: 5 << 30},
		"over limits of the config":   {text: "cores=2,mem=500m,time=20s,ports=none", script: true, limits: match.FastLaneLimits{Cores: 1}, short: true, mem: 500 << 20},
		"measured beats an estimate":  {text: "cores=1,mem=500m,time=20s,ports=none", measured: true, past: past(20_000), short: true, mem: 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := localRun{rec: &history.Run{Project: "p", Command: "x"}, need: 7}
			l.me.Browser = tc.browser
			if tc.script {
				l.rec.Script = "/tmp/x.sh"
			}
			var n needs
			if tc.text != "" {
				if err := n.Set(tc.text); err != nil {
					t.Fatal(err)
				}
			}
			n.apply(&l, fastlane.NewIndex(tc.past, nil), fastlane.RulesFor(match.Config{FastLaneLimits: tc.limits}), tc.measured)
			if l.verdict.Light() != tc.light || l.me.Short != tc.short || l.me.Browser != tc.usePort || l.need != tc.mem {
				t.Errorf("light %v short %v ports %v need %d, want %v %v %v %d", l.verdict.Light(), l.me.Short, l.me.Browser, l.need, tc.light, tc.short, tc.usePort, tc.mem)
			}
		})
	}
}

func TestSuggest(t *testing.T) {
	t.Parallel()
	for want, got := range map[string]string{
		"-needs cores=1,mem=0.5g,time=30s": suggest(0.4, 100<<20, 9*time.Second),
		"-needs cores=8,mem=3.5g,time=62m": suggest(7.4, 3<<30, 51*time.Minute),
	} {
		if got != want {
			t.Errorf("suggest = %q, want %q", got, want)
		}
		if err := new(needs).Set(got[len("-needs "):]); err != nil {
			t.Errorf("the suggestion %q does not work: %v", got, err)
		}
	}
}
