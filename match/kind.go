package match

import (
	"path"
	"regexp"
	"strings"
)

var (
	builtinMatcher = mustBuiltin()
	subcommand     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9:_-]*$`)
	runners        = map[string]bool{"npx": true, "bunx": true}
	packageManager = map[string]bool{"npm": true, "pnpm": true, "yarn": true, "bun": true}
	shells         = map[string]bool{"bash": true, "sh": true, "zsh": true, "dash": true}
	trivial        = map[string]bool{"echo": true, "true": true, "export": true, "source": true, ".": true, "set": true, "sleep": true, "printf": true, "unset": true}
)

func Kind(command string) string {
	if steps := StepKinds(command); len(steps) > 0 {
		return steps[0]
	}
	all := Steps(command, "")
	var pick *Step
	for i, st := range all {
		if builtinMatcher.Matches(st.Text) {
			pick = &all[i]
			break
		}
	}
	if pick == nil {
		for i, st := range all {
			if ws := strings.Fields(st.Text); len(ws) > 0 && !trivial[path.Base(ws[0])] {
				pick = &all[i]
				break
			}
		}
	}
	if pick == nil {
		return strings.TrimSpace(command)
	}
	return kindOf(strings.Fields(pick.Text))
}

func kindOf(ws []string) string {
	if len(ws) == 0 {
		return ""
	}
	ws[0] = path.Base(ws[0])
	if runners[ws[0]] || (packageManager[ws[0]] && len(ws) > 1 && (ws[1] == "exec" || ws[1] == "dlx")) {
		skip := 1
		if !runners[ws[0]] {
			skip = 2
		}
		if len(ws) > skip {
			return kindOf(ws[skip:])
		}
	}
	switch {
	case shells[ws[0]] && len(ws) > 1 && !strings.HasPrefix(ws[1], "-"):
		return path.Base(ws[1])
	case ws[0] == "make" || ws[0] == "gmake":
		return makeLabel(ws)
	case packageManager[ws[0]]:
		rest := ws[1:]
		if len(rest) > 0 && rest[0] == "run" {
			rest = rest[1:]
		}
		if len(rest) > 0 {
			return ws[0] + " " + rest[0]
		}
		return ws[0]
	case ws[0] == "docker-compose":
		return kindOf(append([]string{"docker", "compose"}, ws[1:]...))
	case ws[0] == "docker" && len(ws) > 2 && ws[1] == "compose":
		for _, w := range ws[2:] {
			if subcommand.MatchString(w) {
				return "docker compose " + w
			}
		}
		return "docker compose"
	}
	if len(ws) > 1 && subcommand.MatchString(ws[1]) {
		return ws[0] + " " + ws[1]
	}
	return ws[0]
}

func mustBuiltin() *Matcher {
	m, err := New(Builtin())
	if err != nil {
		panic(err)
	}
	return m
}
