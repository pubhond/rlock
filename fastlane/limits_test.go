package fastlane_test

import (
	"testing"
	"time"

	"github.com/pubhond/rlock/fastlane"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/match"
)

func TestRulesFor(t *testing.T) {
	t.Parallel()
	with := func(change func(*fastlane.Rules)) fastlane.Rules {
		r := fastlane.Default
		change(&r)
		return r
	}
	tests := map[string]struct {
		limits match.FastLaneLimits
		want   fastlane.Rules
	}{
		"nothing set": {want: fastlane.Default},
		"time": {limits: match.FastLaneLimits{Seconds: 60}, want: with(func(r *fastlane.Rules) {
			r.MaxP95, r.MaxLast = time.Minute, 4*time.Minute
		})},
		"cores":  {limits: match.FastLaneLimits{Cores: 7.5}, want: with(func(r *fastlane.Rules) { r.MaxCores = 7.5 })},
		"memory": {limits: match.FastLaneLimits{MemoryGB: 1.5}, want: with(func(r *fastlane.Rules) { r.MaxMem = 3 << 29 })},
		"no use": {limits: match.FastLaneLimits{Seconds: -1, Cores: -1, MemoryGB: -1}, want: fastlane.Default},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := fastlane.RulesFor(match.Config{FastLaneLimits: tc.limits}); got != tc.want {
				t.Errorf("rules %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLimitsDecide(t *testing.T) {
	t.Parallel()
	const command = "make check"
	past := runs(6, history.OK, 50_000, 300_000, 5<<30)
	for name, tc := range map[string]struct {
		limits match.FastLaneLimits
		want   string
	}{
		"over the usual limits": {want: fastlane.Heavy},
		"within higher limits":  {limits: match.FastLaneLimits{Seconds: 60, Cores: 8, MemoryGB: 6}, want: fastlane.Light},
		"one limit is not set":  {limits: match.FastLaneLimits{Seconds: 60, Cores: 8}, want: fastlane.Heavy},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := match.Builtin()
			cfg.FastLaneLimits = tc.limits
			got := fastlane.Decide(cfg, index(command, past), "acme", command, fastlane.RulesFor(cfg))
			if got.Status != tc.want {
				t.Errorf("%s (%s), want %s", got.Status, got.Reason, tc.want)
			}
		})
	}
}
