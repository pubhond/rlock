package joblog_test

import (
	"testing"

	"github.com/pubhond/rlock/joblog"
)

func TestWhoIsOneSafeLine(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ project, worktree, want string }{
		"normal":   {"shop app", "login", "shop app/login"},
		"project":  {"a\n\x1b[2J", "", "a [2J"},
		"worktree": {"a", "b\r\nc\u202e", "a/b  c"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := joblog.Who(tc.project, tc.worktree); got != tc.want {
				t.Errorf("Who(%q, %q) = %q, want %q", tc.project, tc.worktree, got, tc.want)
			}
		})
	}
}
