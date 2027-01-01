package main

import (
	"testing"

	"github.com/pubhond/rlock/history"
)

func TestHistoryText(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		got, want string
	}{
		"normal project": {projectLabel(history.Run{Project: "shop-app", Worktree: "login", Host: "box"}), "shop-app@box [login]"},
		"project":        {projectLabel(history.Run{Project: "a\nb\x1b", Worktree: "c\rd"}), "a b [c d]"},
		"command":        {short("make\n  x\x1b[2J", 70), "make x[2J"},
		"long command":   {short("abcdef", 3), "abc…"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if tc.got != tc.want {
				t.Errorf("got %q, want %q", tc.got, tc.want)
			}
		})
	}
}
