package match_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestHidesFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := os.Mkdir(filepath.Join(dir, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	script("work/inner.sh", "go test ./a | tail\n")
	outer := script("outer.sh", "./inner.sh\n")
	strict := script("strict.sh", "#!/usr/bin/env bash\nset -euo pipefail\n# don't stop here\ngo test ./a | tail -5\nnpx vitest run\necho done\n")
	loose := script("loose.sh", "#!/usr/bin/env bash\ngo test ./a > /tmp/a.log 2>&1\necho \"exit=$?\"\n")
	tests := map[string]struct {
		command string
		want    bool
	}{
		"plain":                           {command: "go test ./...", want: false},
		"redirected":                      {command: "go test ./... > /tmp/a.log 2>&1", want: false},
		"redirected both ways":            {command: "go test ./... &> /tmp/a.log", want: false},
		"setup before":                    {command: "cd web && export A=1; npx vitest run", want: false},
		"chained checks":                  {command: "go vet ./... && go test ./...", want: false},
		"trailing newline":                {command: "go test ./...\n", want: false},
		"nothing checked":                 {command: "ls | head; echo done", want: false},
		"piped to tail":                   {command: "go test ./... 2>&1 | tail -20", want: true},
		"piped with stderr":               {command: "go test ./... |& tail -20", want: true},
		"piped with pipefail":             {command: "set -o pipefail; go test ./... | tail -20", want: false},
		"pipefail in a list of options":   {command: "set -euo pipefail\ngo test ./... | tail -20\necho ok", want: false},
		"exit code echoed":                {command: "go test ./... > /tmp/a.log 2>&1; echo \"exit=$?\"", want: true},
		"log shown afterwards":            {command: "go test ./... > /tmp/a.log; tail -5 /tmp/a.log", want: true},
		"two checks on two lines":         {command: "go vet ./...\ngo test ./...", want: true},
		"two checks with errexit":         {command: "set -e; go vet ./...; go test ./...", want: false},
		"errexit skips a chained failure": {command: "set -e; go vet ./... && go test ./...; echo done", want: true},
		"errexit turned off":              {command: "set -e; set +e; go test ./...; echo done", want: true},
		"failure ignored":                 {command: "go test ./... || true", want: true},
		"failure exits":                   {command: "go test ./... || exit 1; echo done", want: false},
		"failure exits from a group":      {command: "go test ./... || { echo failed; exit 1; }", want: false},
		"exit code kept and returned":     {command: "go test ./... > /tmp/a.log; code=$?; tail /tmp/a.log; exit $code", want: false},
		"exit 0 at the end":               {command: "go test ./...; exit 0", want: true},
		"pipe status returned":            {command: "go test ./... | tail; exit ${PIPESTATUS[0]}", want: false},
		"pipe status only printed":        {command: "go test ./... | tail; echo ${PIPESTATUS[0]}", want: true},
		"pipe then plain status":          {command: "go test ./... | tail; exit $?", want: true},
		"in the background":               {command: "go test ./... & wait", want: true},
		"last in a group":                 {command: "{ cd api; go test ./...; }", want: false},
		"group piped":                     {command: "{ cd api; go test ./...; } | tail", want: true},
		"subshell":                        {command: "(cd api && go test ./...)", want: false},
		"subshell then more":              {command: "(cd api && go test ./...); echo done", want: true},
		"loop":                            {command: "for i in 1 2; do go test ./...; done", want: true},
		"if then exit":                    {command: "if ! go test ./...; then exit 1; fi", want: false},
		"if then echo":                    {command: "if go test ./...; then echo ok; else echo bad; fi", want: true},
		"inside bash -c":                  {command: "bash -c 'go test ./... | tail'", want: true},
		"bash -ec":                        {command: "bash -ec 'go vet ./...; go test ./...'", want: false},
		"bash -c then more":               {command: "bash -c 'go test ./...'; echo done", want: true},
		"strict script":                   {command: "bash " + strict, want: false},
		"loose script":                    {command: loose, want: true},
		"strict script then a log":        {command: "bash " + strict + " > /tmp/a.log; tail /tmp/a.log", want: true},
		"script after cd":                 {command: "cd " + dir + " && ./loose.sh", want: true},
		"script run from another folder":  {command: "cd " + dir + "/work && bash " + outer, want: true},
		"quoted pipe is an argument":      {command: "go test -run 'TestA|TestB' ./internal/store", want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.HidesFailure(tc.command, "/"); got != tc.want {
				t.Errorf("HidesFailure(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}
