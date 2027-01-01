package match

import (
	"path"
	"slices"
	"strings"
)

var launchers = map[string]bool{"timeout": true, "gtimeout": true, "sudo": true, "doas": true, "setsid": true, "stdbuf": true, "caffeinate": true, "ionice": true, "chronic": true, "xargs": true, "builtin": true, "coproc": true}

func PaidStart(command string) string { return paidStart(command, 0) }

func paidStart(text string, depth int) string {
	if depth > maxShellDepth {
		return ""
	}
	r, complete := readShell(text)
	if !complete {
		for line := range strings.SplitSeq(text, "\n") {
			r.include(line)
		}
	}
	for _, words := range r.commands {
		if target := paidCommand(program(unquoteAll(words)), depth); target != "" {
			return target
		}
	}
	return ""
}

func paidCommand(ws []string, depth int) string {
	if len(ws) == 0 {
		return ""
	}
	name, args := path.Base(ws[0]), ws[1:]
	switch {
	case name == "rlock" || strings.Contains(ws[0], "$"):
		return paidRlock(args, depth)
	case shells[name]:
		if script, _ := shellInput(args); script != "" {
			return paidStart(script, depth+1)
		}
	case name == "eval":
		return paidStart(strings.Join(args, " "), depth+1)
	}
	return ""
}

func paidRlock(args []string, depth int) string {
	if len(args) < 2 {
		return ""
	}
	action, unknown := args[1], strings.Contains(args[1], "$")
	switch {
	case args[0] == "ec2" && (action == "up" || action == "start" || unknown):
		return "ec2"
	case args[0] == "runpod" && (action == "start" || unknown):
		return "runpod"
	case args[0] == "run":
		return paidRun(args[1:], depth)
	}
	return ""
}

func paidRun(args []string, depth int) string {
	flags, command := args, []string(nil)
	if i := slices.Index(args, "--"); i >= 0 {
		flags, command = args[:i], args[i+1:]
	} else if i := slices.IndexFunc(args, runsCommands); i >= 0 {
		flags, command = args[:i], args[i:]
	}
	for i, flag := range flags {
		name, value, joined := strings.Cut(strings.TrimLeft(flag, "-"), "=")
		if !strings.HasPrefix(flag, "-") || name != "target" {
			continue
		}
		if !joined && i+1 < len(flags) {
			value = flags[i+1]
		}
		if value == "runpod" || strings.Contains(value, "$") {
			return "runpod"
		}
	}
	return paidCommand(program(command), depth+1)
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
