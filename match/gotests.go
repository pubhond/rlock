package match

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	quietRedirect = regexp.MustCompile(`\d*>(&\d|\s*/dev/null\b)`)
	riskyTestFlag = regexp.MustCompile(`^--?(test\.)?(bench|fuzz|exec|toolexec|args)`)
	expansion     = regexp.MustCompile("`|\\$[\\w({@*#!$-]")
	printsOnly    = map[string]bool{"cd": true, "echo": true, "exit": true, "grep": true, "head": true, "tail": true, "true": true, "wc": true}
	otherProgram  = regexp.MustCompile(`^--?vettool`)
	searchPath    = regexp.MustCompile(`^PATH="?((\$HOME)?/[\w./-]+:)+\$PATH"?$`)
)

func (m *Matcher) OnlyGoTests(command string) bool {
	command, ok := inTheOpen(strings.ReplaceAll(insideShellC(command), "$?", ""))
	if !ok || expansion.MatchString(command) {
		return false
	}
	found := false
	for _, segment := range Segments(command) {
		ws := nonEmpty(splitUnquoted(segment, wordSep))
		switch {
		case len(ws) == 0 || printsOnly[ws[0]]:
		case m.isGoTest(ws):
			found = true
		default:
			return false
		}
	}
	return found
}

func (m *Matcher) isGoTest(ws []string) bool {
	text := strings.Join(ws, " ")
	for _, re := range m.isolated {
		if wrapper := re.FindString(text); wrapper != "" {
			ws = strings.Fields(text[len(wrapper):])
			break
		}
	}
	return len(ws) > 1 && ws[0] == "go" && ws[1] == "test" && !slices.ContainsFunc(ws[2:], leavesTheJob)
}

func (m *Matcher) isIsolated(name string) bool {
	return slices.ContainsFunc(m.isolated, func(re *regexp.Regexp) bool { return strings.TrimSpace(re.FindString(name+" ")) == name })
}

func isGoLint(ws []string) bool {
	if len(ws) < 2 || slices.ContainsFunc(ws[2:], leavesTheJob) {
		return false
	}
	return ws[0] == "go" && ws[1] == "vet" || ws[0] == "golangci-lint" && ws[1] == "run"
}

func insideShellC(command string) string {
	if whole := nonEmpty(splitUnquoted(command, wordSep)); len(whole) == 3 && isShellC(whole) {
		return unquote(whole[2])
	}
	return command
}

func inTheOpen(command string) (string, bool) {
	command = quietRedirect.ReplaceAllString(command, "")
	return command, !strings.ContainsAny(strings.ReplaceAll(command, "&&", ""), "<>&")
}

func leavesTheJob(arg string) bool {
	arg = unquote(arg)
	if riskyTestFlag.MatchString(arg) || otherProgram.MatchString(arg) {
		return true
	}
	if _, value, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(arg, "-") {
		arg = value
	}
	return arg != "/dev/null" && path.IsAbs(arg) || strings.HasPrefix(path.Clean(arg), "../..")
}
