package match_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestStepKinds(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		text string
		want []string
	}{
		"plain go test":           {text: "go test ./...", want: []string{"go test"}},
		"integration via wrapper": {text: "SLOW=1 ../scripts/with-db.sh go test -tags=integration ./internal/store -run TestX -count=1 > /tmp/x.log 2>&1", want: []string{"go test [integration]"}},
		"helper function":         {text: "step lint golangci-lint run ./...\nstep unit go test -count=1 ./internal/service/", want: []string{"golangci-lint", "go test"}},
		"loop variable tag":       {text: "for tag in integration e2e; do\n  go vet -tags=\"$tag\" ./... 2>&1 | tail -5\ndone", want: []string{"go vet"}},
		"comments and echo":       {text: "# go test is skipped here\necho \"=== go test\"\nprintf 'vitest'\n", want: nil},
		"vitest browser":          {text: "npx vitest run --project browser src/a.test.ts; b=$?", want: []string{"vitest [browser]"}},
		"vitest project equals":   {text: "npx vitest run --project=unit", want: []string{"vitest [unit]"}},
		"make with vars":          {text: "make ui-e2e-clean ARGS='e2e/a.spec.ts --workers=1' > /tmp/e2e.log 2>&1", want: []string{"make ui-e2e-clean"}},
		"bash -c body":            {text: "bash -c 'cd web && npm run check'", want: []string{"npm check"}},
		"docker noise ignored":    {text: "docker ps\ndocker exec db psql -c 'select 1'\ndocker compose up -d", want: []string{"docker compose up"}},
		"duplicates once":         {text: "go test ./a\ngo test ./b", want: []string{"go test"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.StepKinds(tc.text); !slices.Equal(got, tc.want) {
				t.Errorf("StepKinds = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestScripts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sh := write("run.sh", "cd web\nnpx vitest run\n", 0o755)
	shebang := write("gate", "#!/usr/bin/env bash\ngo test ./...\n", 0o755)
	node := write("vitest", "#!/usr/bin/env node\nrequire('vitest')\n", 0o755)
	tests := map[string]struct {
		command string
		want    []string
	}{
		"bash script":                 {command: "bash " + sh, want: []string{sh}},
		"run directly":                {command: sh, want: []string{sh}},
		"relative after cd":           {command: "cd " + dir + " && ./run.sh", want: []string{sh}},
		"shell shebang":               {command: shebang, want: []string{shebang}},
		"node binary is not a script": {command: node + " run", want: nil},
		"missing file":                {command: "bash /nonexistent/x.sh", want: nil},
		"plain command":               {command: "go test ./...", want: nil},
		"wrapper script":              {command: sh + " go test -tags=integration ./...", want: nil},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.Scripts(tc.command, "/"); !slices.Equal(got, tc.want) {
				t.Errorf("Scripts(%q) = %q, want %q", tc.command, got, tc.want)
			}
		})
	}
	_, steps := match.Describe("bash "+sh, "/")
	if !slices.Equal(steps, []string{"vitest"}) {
		t.Errorf("Describe steps = %q, want [vitest]", steps)
	}
}
