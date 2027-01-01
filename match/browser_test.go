package match_test

import (
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestUsesBrowser(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		command string
		steps   []string
		want    bool
	}{
		"playwright":           {command: "npx playwright test", want: true},
		"make target":          {command: "make test-all e2e", want: true},
		"named in a variable":  {command: "env 'E2E_FILES=stale.e2e.ts' bash -c 'set -uo pipefail'", want: true},
		"inside a script":      {command: "bash gates.sh", steps: []string{"go test", "make ui-e2e"}, want: true},
		"vitest in a browser":  {command: "bash web.sh", steps: []string{"vitest [browser]"}, want: true},
		"go tests":             {command: "go test -tags=integration ./...", steps: []string{"go test [integration]"}},
		"a script without one": {command: "bash gates.sh", steps: []string{"go test", "golangci-lint"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.UsesBrowser(tc.command, tc.steps); got != tc.want {
				t.Errorf("UsesBrowser(%q, %q) = %v, want %v", tc.command, tc.steps, got, tc.want)
			}
		})
	}
}
