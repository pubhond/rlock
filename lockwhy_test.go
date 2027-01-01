package main

import (
	"testing"

	"github.com/pubhond/rlock/fastlane"
)

func TestLockWhy(t *testing.T) {
	t.Parallel()
	slow := fastlane.Verdict{Status: fastlane.Heavy, Reason: "slowest 5% take 40s (limit 30s)"}
	light := fastlane.Verdict{Status: fastlane.Light, Reason: "last 9 successful runs"}
	tests := map[string]struct {
		verdict           fastlane.Verdict
		script            bool
		alone, mustFinish bool
		want              string
	}{
		"judged as heavy":            {verdict: slow, want: slow.Reason},
		"may skip the lock":          {verdict: light},
		"a script":                   {script: true, want: "scripts always take it, because their steps can change from run to run"},
		"a script with an estimate":  {verdict: light, script: true},
		"asked to run alone":         {verdict: slow, alone: true, want: "it was started with -alone"},
		"must finish, also a script": {script: true, mustFinish: true, want: "it was started with -must-finish"},
		"nothing known":              {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := lockWhy(tc.verdict, tc.script, tc.alone, tc.mustFinish); got != tc.want {
				t.Errorf("lockWhy = %q, want %q", got, tc.want)
			}
		})
	}
}
