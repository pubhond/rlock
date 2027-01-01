package match

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	sharedSetting = regexp.MustCompile(`(?i)PORT|HOST|URL|DSN|DOCKER|CONTAINER|DATABASE|STACK|^DB|^PG|^PATH$|^HOME$|^GOPATH$|^GOBIN$`)
	sharedPlace   = regexp.MustCompile("`|/dev/(tcp|udp)|\\$\\{?HOME\\b|(^|[\\s=:\"'])~|\\bsystem\\(|-(tool)?exec\\b|-execdir\\b|-ok(dir)?\\b|-vettool\\b|\\bgo env -[wu]\\b")
	liveHeredoc   = regexp.MustCompile(`<<-?\s*[A-Za-z_]`)
	setsVariable  = regexp.MustCompile(`^([A-Za-z_]\w*)\+?=`)
	tarLetters    = regexp.MustCompile(`^-?[Ccfjkptvxz]+$`)
	tarOption     = regexp.MustCompile(`^(-[Ccfjkptvxz]+|--exclude=.*)$`)
	editsLines    = regexp.MustCompile(`^-[0-7]*[ips]*[np][ips]*e?$`)
	shellWords    = map[string]bool{"{": true, "}": true, "do": true, "done": true, "then": true, "else": true, "elif": true, "if": true, "fi": true, "while": true, "until": true, "!": true, "time": true, "nohup": true}
	declares      = map[string]bool{"export": true, "local": true, "declare": true, "readonly": true, "typeset": true}
	ownFilesOnly  = setOf("[ awk base64 basename break cat cd chmod cmp continue cp cut date diff dirname echo egrep exit expr false fgrep find free gawk gofmt grep gunzip gzip head jq ln ls md5sum mkdir mktemp mv nproc patch printf pwd read return rm sed seq set sha256sum shift sleep sort stat tail tee test touch tr true ulimit uniq unset uptime wait wc which")
	goTools       = setOf("build env list version vet")
	gitTools      = setOf("apply diff log ls-files rev-parse show status")
)

const maxLabels = 2

type goWork struct {
	m         *Matcher
	functions map[string]bool
	found     bool
	told      bool
	calls     [][]string
}

func setOf(words string) map[string]bool {
	set := map[string]bool{}
	for w := range strings.FieldsSeq(words) {
		set[w] = true
	}
	return set
}

func (m *Matcher) OnlyGoWork(command, cwd string) bool {
	w := goWork{m: m, functions: map[string]bool{}}
	return w.reads(command, cwd, 0) && (!w.told || !slices.ContainsFunc(w.calls, w.tellsMore)) && w.found
}

func (w *goWork) tellsMore(args []string) bool {
	for i := range min(len(args), maxLabels+1) {
		told := goWork{m: w.m, functions: w.functions}
		if told.allows(args[i:], "", maxShellDepth) && !told.told {
			w.found = w.found || told.found
			return false
		}
	}
	return len(args) > 0
}

func (w *goWork) reads(text, dir string, depth int) bool {
	if depth > maxShellDepth || liveHeredoc.MatchString(text) {
		return false
	}
	commands, files, functions, ok := shellCommands(stripHeredocs(text))
	if !ok || slices.ContainsFunc(files, sharedPlace.MatchString) {
		return false
	}
	for _, name := range functions {
		w.functions[name] = true
	}
	for _, ws := range commands {
		if len(ws) > 0 && ws[0] == "cd" {
			dir = chdir(dir, ws[1:])
		}
		if !w.allows(ws, dir, depth) {
			return false
		}
	}
	return true
}

func (w *goWork) allows(ws []string, dir string, depth int) bool {
	for len(ws) > 0 && shellWords[ws[0]] {
		ws = ws[1:]
	}
	if len(ws) > 0 && ws[0] == "for" {
		return !sharedPlace.MatchString(strings.Join(ws, " "))
	}
	declaring := len(ws) > 0 && declares[ws[0]]
	if declaring {
		ws = ws[1:]
	}
	for len(ws) > 0 {
		if name := setsVariable.FindStringSubmatch(ws[0]); name != nil {
			if !searchPath.MatchString(ws[0]) && (sharedSetting.MatchString(name[1]) || sharedPlace.MatchString(ws[0])) {
				return false
			}
		} else if !declaring {
			break
		}
		ws = ws[1:]
	}
	ws = withoutLimits(ws)
	if len(ws) == 0 {
		return true
	}
	if ws[0] == `"$@"` {
		w.told = true
		return true
	}
	name, args := unquote(ws[0]), ws[1:]
	if strings.Contains(name, "$") || sharedPlace.MatchString(strings.Join(ws, " ")) {
		return false
	}
	switch {
	case w.functions[name]:
		w.calls = append(w.calls, args)
		return true
	case ownFilesOnly[name]:
		return true
	case w.m.isGoTest(ws) || isGoLint(ws):
		w.found = true
		return true
	case name == "go" || name == "git":
		tools := goTools
		if name == "git" {
			tools = gitTools
		}
		return len(args) > 0 && tools[args[0]] && !slices.ContainsFunc(args[1:], leavesTheJob)
	case name == "golangci-lint":
		return len(args) > 0 && (args[0] == "version" || args[0] == "--version")
	case name == "command":
		return len(args) == 0 || args[0] == "-v" || w.allows(args, dir, depth)
	case name == "tar":
		return onlyPacks(args)
	case name == "perl":
		return len(args) > 0 && editsLines.MatchString(args[0])
	case name == "trap":
		return len(args) > 0 && w.reads(unquote(args[0]), dir, depth+1)
	case isShellC(ws):
		return w.reads(unquote(ws[2]), dir, depth+1)
	case len(args) > 2 && w.m.isIsolated(name) && isShellC(args):
		return w.reads(unquote(args[2]), dir, depth+1)
	}
	return w.script(name, args, dir, depth)
}

func onlyPacks(args []string) bool {
	return len(args) > 0 && (tarLetters.MatchString(args[0]) || tarOption.MatchString(args[0])) &&
		!slices.ContainsFunc(args[1:], func(a string) bool {
			return strings.HasPrefix(unquote(a), "-") && a != "-" && !tarOption.MatchString(a)
		})
}

func (w *goWork) script(name string, args []string, dir string, depth int) bool {
	given := 0
	if shells[path.Base(name)] {
		given = 1
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return false
		}
		name = unquote(args[0])
	} else if !strings.Contains(name, "/") {
		return false
	}
	if !filepath.IsAbs(name) {
		if dir == "" {
			return false
		}
		name = filepath.Join(dir, name)
	}
	text, ok := readScript(name)
	w.calls = append(w.calls, args[min(len(args), given):])
	return ok && isShellScript(name, true) && w.reads(text, dir, depth+1)
}

func withoutLimits(ws []string) []string {
	if len(ws) == 0 || ws[0] != "timeout" && ws[0] != "nice" {
		return ws
	}
	rest := ws[1:]
	for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
		separate := rest[0] == "-n" || rest[0] == "-k" || rest[0] == "-s"
		rest = rest[1:]
		if separate && len(rest) > 0 {
			rest = rest[1:]
		}
	}
	if ws[0] == "timeout" && len(rest) > 0 {
		rest = rest[1:]
	}
	return rest
}
