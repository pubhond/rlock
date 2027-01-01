package match_test

import (
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestKind(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		command string
		want    string
	}{
		"go test with packages":        {command: "go test -race ./...", want: "go test"},
		"go test behind cd and env":    {command: "cd api && CGO_ENABLED=0 go test ./internal/...", want: "go test"},
		"make target":                  {command: "make ui-e2e", want: "make ui-e2e"},
		"make with -C and -j":          {command: "make -C web -j 4 check", want: "make check"},
		"make several targets":         {command: "make lint test", want: "make lint test"},
		"make with vars and redirect":  {command: "make ui-e2e-clean ARGS='e2e/a.spec.ts --workers=1' > /tmp/e2e.log 2>&1", want: "make ui-e2e-clean"},
		"pnpm run script":              {command: "pnpm run test:unit -- --reporter dot", want: "pnpm test:unit"},
		"npm test":                     {command: "npm test", want: "npm test"},
		"npx playwright with file":     {command: "npx playwright test e2e/login.spec.ts", want: "playwright test"},
		"pnpm exec vitest":             {command: "pnpm exec vitest run src/lib", want: "vitest"},
		"bash -c body":                 {command: "bash -c 'cd web && npx vitest run 2>&1 | tail -20'", want: "vitest"},
		"vitest browser project":       {command: "npx vitest run --project browser src/a.test.ts", want: "vitest [browser]"},
		"integration through wrapper":  {command: "../scripts/with-db.sh go test -tags=integration ./internal/store -run TestX", want: "go test [integration]"},
		"docker compose up with file":  {command: "docker compose -f dev.yml up -d", want: "docker compose up"},
		"legacy docker-compose":        {command: "docker-compose build api", want: "docker compose build"},
		"pytest path":                  {command: "pytest tests/unit -x", want: "pytest"},
		"shell script":                 {command: "bash /tmp/42-checks-green.sh", want: "42-checks-green.sh"},
		"script run directly":          {command: "/tmp/scratch/run2.sh", want: "run2.sh"},
		"custom script skips echo":     {command: "echo start; ./scripts/run-e2e.sh --fast", want: "run-e2e.sh"},
		"heavy step wins over earlier": {command: "git status && go test ./...", want: "go test"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.Kind(tc.command); got != tc.want {
				t.Errorf("Kind(%q) = %q, want %q", tc.command, got, tc.want)
			}
		})
	}
}
