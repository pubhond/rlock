package match

import (
	"path"
	"slices"
	"strings"
)

var launchers = map[string]bool{"timeout": true, "gtimeout": true, "sudo": true, "doas": true, "setsid": true, "stdbuf": true, "caffeinate": true, "ionice": true, "chronic": true, "xargs": true, "builtin": true, "coproc": true}

var (
	mentions  = map[string]bool{"echo": true, "printf": true, "grep": true, "egrep": true, "fgrep": true, "rg": true, "ugrep": true, "git": true, "gh": true, "sed": true, "awk": true, "gawk": true, "jq": true, "man": true}
	runsTexts = map[string]bool{"trap": true, "tmux": true, "screen": true, "watch": true, "script": true, "env": true, "ssh": true}
)

type paidSearch struct{ runpod bool }

func PaidStart(command string) string {
	return paidSearch{runpod: strings.Contains(command, "runpod")}.text(command, 0)
}

func (s paidSearch) text(text string, depth int) string {
	if depth > maxShellDepth || text == "" {
		return ""
	}
	r, complete := readShell(text)
	if !complete {
		for line := range strings.SplitSeq(text, "\n") {
			r.include(line)
		}
	}
	for _, words := range r.commands {
		if target := s.command(unquoteAll(words), depth); target != "" {
			return target
		}
	}
	return ""
}

func (s paidSearch) command(ws []string, depth int) string {
	if depth > maxShellDepth {
		return ""
	}
	texts := false
	for i, w := range ws {
		name, args := path.Base(w), ws[i+1:]
		found := ""
		switch {
		case mentions[name]:
			return ""
		case name == "rlock":
			return s.rlock(args, true, depth)
		case shells[name]:
			script, _ := shellInput(args)
			found = s.text(script, depth+1)
		case name == "eval":
			return s.text(strings.Join(args, " "), depth+1)
		case name == "go" && len(args) > 0 && args[0] == "run":
			at := slices.IndexFunc(args, func(a string) bool { return a == "." || a == "./" || strings.Contains(a, "rlock") })
			if at >= 0 {
				return s.rlock(args[at+1:], true, depth)
			}
		case strings.Contains(w, "$") && len(args) > 0 && args[0] == "run":
			return s.run(args[1:], depth)
		case strings.Contains(w, "$"):
			found = s.rlock(args, false, depth)
		case texts && strings.Contains(w, " ") && strings.Contains(w, "rlock"):
			found = s.text(w, depth+1)
		}
		if found != "" {
			return found
		}
		texts = texts || runsTexts[name]
	}
	return ""
}

func (s paidSearch) rlock(args []string, known bool, depth int) string {
	if len(args) < 2 {
		return ""
	}
	action, unknown := args[1], known && strings.Contains(args[1], "$")
	switch {
	case args[0] == "ec2" && (action == "up" || action == "start" || unknown):
		return "ec2"
	case args[0] == "runpod" && (action == "start" || unknown):
		return "runpod"
	case args[0] == "run":
		return s.run(args[1:], depth)
	}
	return ""
}

func (s paidSearch) run(args []string, depth int) string {
	flags, command := args, args
	if i := slices.Index(args, "--"); i >= 0 {
		flags, command = args[:i], args[i+1:]
	}
	for i, flag := range flags {
		name, value, joined := strings.Cut(strings.TrimLeft(flag, "-"), "=")
		if !strings.HasPrefix(flag, "-") || name != "target" {
			continue
		}
		if !joined && i+1 < len(flags) {
			value = flags[i+1]
		}
		if value == "runpod" || s.runpod && strings.Contains(value, "$") {
			return "runpod"
		}
	}
	return s.command(command, depth+1)
}

func program(ws []string) []string {
	for len(ws) > 0 {
		switch name := path.Base(ws[0]); {
		case wrappers[name] || launchers[name]:
			at := slices.IndexFunc(ws[1:], runsCommands)
			if at < 0 {
				return nil
			}
			ws = ws[1+at:]
		case shellWords[ws[0]] || assignRe.MatchString(ws[0]):
			ws = ws[1:]
		default:
			return ws
		}
	}
	return ws
}

func runsCommands(word string) bool {
	name := path.Base(word)
	return name == "rlock" || name == "eval" || shells[name]
}

func readsCommands(words []string) bool {
	ws := program(unquoteAll(words))
	if len(ws) == 0 || !shells[path.Base(ws[0])] {
		return false
	}
	_, stdin := shellInput(ws[1:])
	return stdin
}

func shellInput(args []string) (script string, stdin bool) {
	inline := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-" || strings.HasPrefix(a, "--"):
		case len(a) > 1 && (a[0] == '-' || a[0] == '+'):
			inline = inline || shellCFlag.MatchString(a)
			stdin = stdin || strings.Contains(a, "s")
			if strings.HasSuffix(a, "o") || strings.HasSuffix(a, "O") {
				i++
			}
		case inline:
			return a, false
		default:
			return "", stdin
		}
	}
	return "", !inline
}

func unquoteAll(words []string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = unquote(w)
	}
	return out
}
