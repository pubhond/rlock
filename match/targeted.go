package match

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	longRunFlag = regexp.MustCompile(`^--?(bench|fuzz)(=|$)`)
	redirect    = regexp.MustCompile(`^\d*(?:>>?|<)(.*)$`)
	testFile    = regexp.MustCompile(`\.(test|spec)\.[a-z]+(:\d+)?$`)
	devFile     = regexp.MustCompile(`/dev/(null|stdout|stderr|tty)\b`)
	valueFlag   = map[string]bool{"-t": true, "--testNamePattern": true, "--project": true, "--reporter": true, "-c": true, "--config": true, "-r": true, "--root": true, "--dir": true, "--outputFile": true, "--pool": true, "--environment": true, "--exclude": true, "--shard": true, "--maxWorkers": true, "--testTimeout": true, "--retry": true, "--mode": true}
	harmless    = map[string]bool{"ls": true, "wc": true, "sort": true, "uniq": true, "tr": true, "date": true, "test": true, "[": true, "mkdir": true, "touch": true, "pwd": true, "exit": true, "rg": true, "jq": true, "git": true}
)

func (m *Matcher) Targeted(command string) (string, bool) {
	return m.targeted(command, Steps(command, ""))
}

func (m *Matcher) TestPaths(command string) []string {
	_, paths, _ := m.TargetedPaths(command)
	return paths
}

func (m *Matcher) TargetedPaths(command string) (string, []string, bool) {
	all := Steps(command, "")
	name, ok := m.targeted(command, all)
	if !ok {
		return "", nil, false
	}
	return name, testPaths(all), true
}

func (m *Matcher) targeted(command string, all []Step) (string, bool) {
	found := false
	var quick []string
	for _, st := range all {
		ws := dropRedirects(words(st.Text))
		switch {
		case len(ws) == 0 || isDigits(ws[0]) || isHarmless(path.Base(ws[0])):
		case m.isQuick(strings.Join(ws, " ")):
			found, quick = true, append(quick, quickName(ws))
		case isTargetedTest(ws) || isNarrowLint(ws) || m.isIsolatedTest(ws):
			found = true
		default:
			return "", false
		}
	}
	if !found {
		return "", false
	}
	return strings.Join(appendNew(StepKinds(command), quick...), " + "), true
}

func GoPackages(command string) []string {
	var packages []string
	for _, p := range testPaths(Steps(command, "")) {
		if name, ok := strings.CutPrefix(p, "go "); ok {
			packages = append(packages, name)
		}
	}
	return packages
}

func testPaths(all []Step) []string {
	var paths []string
	for _, st := range all {
		ws := dropRedirects(words(st.Text))
		for i, w := range ws {
			tool, args := path.Base(w), ws[i+1:]
			if tool != "go" && tool != "vitest" {
				continue
			}
			for _, p := range pathArgs(tool, args) {
				paths = appendNew(paths, tool+" "+path.Clean(p))
			}
			break
		}
	}
	return paths
}

func (m *Matcher) sharesNothing(command string) bool {
	found := false
	for _, st := range Steps(command, "") {
		ws := dropRedirects(words(st.Text))
		switch {
		case len(ws) == 0 || isDigits(ws[0]) || isHarmless(path.Base(ws[0])):
		case isNarrowLint(ws) || m.isIsolatedTest(ws):
			found = true
		default:
			return false
		}
	}
	return found
}

func (m *Matcher) isIsolatedTest(ws []string) bool {
	text := strings.Join(ws, " ")
	for _, re := range m.isolated {
		wrapper := re.FindString(text)
		if wrapper == "" {
			continue
		}
		inner := words(text[len(wrapper):])
		if len(inner) > 0 && isTargetedTest(inner) && (path.Base(inner[0]) != "go" || slices.ContainsFunc(inner, namesGoTests)) {
			return true
		}
	}
	return false
}

func namesGoTests(arg string) bool {
	return arg == "-run" || strings.HasPrefix(arg, "-run=")
}

func isHarmless(name string) bool {
	return harmless[name] || notCommands[name] || trivial[name]
}

func withoutRunner(ws []string) []string {
	switch name := path.Base(ws[0]); {
	case runners[name] && len(ws) > 1:
		return ws[1:]
	case packageManager[name] && len(ws) > 2 && (ws[1] == "exec" || ws[1] == "dlx"):
		return ws[2:]
	}
	return ws
}

func isTargetedTest(ws []string) bool {
	ws = withoutRunner(ws)
	switch path.Base(ws[0]) {
	case "go":
		return len(ws) > 1 && ws[1] == "test" && !slices.ContainsFunc(ws[2:], widensGoTest)
	case "vitest":
		return namesTestPaths(ws[1:])
	}
	return false
}

func widensGoTest(arg string) bool {
	arg = unquote(arg)
	return strings.Contains(arg, "...") || arg == "all" || arg == "std" || longRunFlag.MatchString(arg)
}

func namesTestPaths(args []string) bool {
	named := false
	for i := 0; i < len(args); i++ {
		a := unquote(args[i])
		switch {
		case valueFlag[a]:
			i++
		case strings.HasPrefix(a, "-"):
		case i == 0 && a == "run":
		case isNarrowPath(a):
			named = true
		default:
			return false
		}
	}
	return named
}

func pathArgs(tool string, args []string) []string {
	var paths []string
	for i := 0; i < len(args); i++ {
		a := unquote(args[i])
		switch {
		case tool == "go" && strings.HasPrefix(a, "."):
			paths = append(paths, a)
		case tool == "go":
		case valueFlag[a]:
			i++
		case isNarrowPath(a) && !strings.HasPrefix(a, "-"):
			paths = append(paths, a)
		}
	}
	return paths
}

func isNarrowPath(p string) bool {
	if strings.Contains(p, "*") {
		return false
	}
	return testFile.MatchString(p) || strings.Count(strings.Trim(strings.TrimPrefix(p, "./"), "/"), "/") >= 2
}

func dropRedirects(ws []string) []string {
	var out []string
	for i := 0; i < len(ws); i++ {
		if !strings.ContainsAny(ws[i], "<>") {
			out = append(out, ws[i])
			continue
		}
		m := redirect.FindStringSubmatch(ws[i])
		if m == nil {
			out = append(out, ws[i])
			continue
		}
		if m[1] == "" {
			i++
		}
	}
	return out
}
