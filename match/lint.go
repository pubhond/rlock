package match

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

var anyFile = regexp.MustCompile(`[^/.]\.\w+$`)

type linter struct {
	command  string
	values   map[string]bool
	switches map[string]bool
	packages bool
}

var linters = map[string]linter{
	"eslint":        {values: setOf("-c --config -f --format --max-warnings"), switches: setOf("--quiet --color --no-color --no-warn-ignored")},
	"prettier":      {values: setOf("--config --log-level"), switches: setOf("-c --check -l --list-different -u --ignore-unknown --no-color")},
	"golangci-lint": {command: "run", values: setOf("-c --config --build-tags --timeout --new-from-rev -j --concurrency"), switches: setOf("-v --verbose --allow-parallel-runners"), packages: true},
	"go":            {command: "vet", values: setOf("-tags"), switches: setOf("-v -race"), packages: true},
}

func isNarrowLint(ws []string) bool {
	ws = withoutRunner(ws)
	l, ok := linters[path.Base(ws[0])]
	if !ok {
		return false
	}
	args := ws[1:]
	if l.command != "" {
		if len(args) == 0 || args[0] != l.command {
			return false
		}
		args = args[1:]
	}
	named := false
	for i := 0; i < len(args); i++ {
		a := unquote(args[i])
		flag, _, joined := strings.Cut(a, "=")
		switch {
		case l.values[flag]:
			if !joined {
				i++
			}
		case l.switches[a]:
		case strings.HasPrefix(a, "-") || !l.names(a):
			return false
		default:
			named = true
		}
	}
	return named
}

func (l linter) names(p string) bool {
	if strings.ContainsAny(p, "*$`") {
		return false
	}
	if l.packages {
		dir, _ := strings.CutSuffix(p, "/...")
		return strings.HasPrefix(p, "./") && path.Clean(dir) != "." && !strings.Contains(dir, "...")
	}
	return anyFile.MatchString(p) || isNarrowPath(p)
}

func UsesGolangciLint(command string) bool {
	return slices.Contains(StepKinds(command), "golangci-lint")
}
