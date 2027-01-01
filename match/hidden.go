package match

import (
	"path"
	"strings"
)

type statement struct {
	ws   []string
	text string
	next string
}

func HidesFailure(command, cwd string) bool {
	return hidesFailure(command, cwd, false, 0)
}

func hidesFailure(text, dir string, errexit bool, depth int) bool {
	if depth > maxShellDepth {
		return false
	}
	pipefail := false
	list := statements(text)
	for i, st := range list {
		switch name := path.Base(st.ws[0]); {
		case name == "cd":
			dir = chdir(dir, st.ws[1:])
			continue
		case name == "set":
			errexit, pipefail = shellOptions(st.ws[1:], errexit, pipefail)
			continue
		case strings.HasPrefix(st.ws[0], "#") || notCommands[name]:
			continue
		case isShellC(st.ws):
			inner := unquote(st.ws[2])
			if hidesFailure(inner, dir, strings.Contains(st.ws[1], "e"), depth+1) {
				return true
			}
			if len(StepKinds(inner)) == 0 {
				continue
			}
		default:
			scripts := Scripts(st.text, dir)
			for _, p := range scripts {
				if body, ok := readScript(p); ok && hidesFailure(body, dir, false, depth+1) {
					return true
				}
			}
			if len(scripts) == 0 && stepAt(st.ws) == "" {
				continue
			}
		}
		if statusLost(list[i:], errexit, pipefail) {
			return true
		}
	}
	return false
}

func statusLost(list []statement, errexit, pipefail bool) bool {
	first := list[0].ws[0]
	if first == "if" || first == "while" || first == "until" || first == "!" {
		return !exits(list[1:], false)
	}
	chained := false
	for i, st := range list {
		rest := list[i+1:]
		switch st.next {
		case "":
			return false
		case "&&":
			chained = true
		case "|":
			if !chained && !pipefail {
				return !exits(rest, true)
			}
		case "||":
			return !exits(rest, false)
		case "&":
			return true
		default:
			return (!errexit || chained) && !returnsStatus(rest)
		}
	}
	return false
}

func exits(rest []statement, fromPipe bool) bool {
	if fromPipe {
		for _, st := range rest {
			if strings.Contains(st.text, "PIPESTATUS") {
				return returnsStatus(rest)
			}
		}
		return false
	}
	for _, st := range rest {
		if code, ok := exitCode(st); ok && code != "0" {
			return true
		}
	}
	return false
}

func returnsStatus(rest []statement) bool {
	for _, st := range rest {
		if code, ok := exitCode(st); ok && strings.HasPrefix(code, "$") {
			return true
		}
	}
	return false
}

func exitCode(st statement) (string, bool) {
	for i, w := range st.ws {
		if w == "exit" || w == "return" {
			if i+1 < len(st.ws) {
				return unquote(st.ws[i+1]), true
			}
			return "$?", true
		}
	}
	return "", false
}

func shellOptions(args []string, errexit, pipefail bool) (bool, bool) {
	for i, a := range args {
		on := strings.HasPrefix(a, "-")
		if !on && !strings.HasPrefix(a, "+") {
			continue
		}
		if strings.Contains(a, "e") {
			errexit = on
		}
		if strings.HasSuffix(a, "o") && i+1 < len(args) {
			switch args[i+1] {
			case "pipefail":
				pipefail = on
			case "errexit":
				errexit = on
			}
		}
	}
	return errexit, pipefail
}

func statements(text string) []statement {
	var seps []string
	parts := splitUnquoted(withoutComments(stripHeredocs(text)), func(rest string) int {
		n := commandSep(rest)
		if n > 0 {
			seps = append(seps, rest[:n])
		}
		return n
	})
	parts, seps = joinRedirects(parts, seps)
	var out []statement
	for i, part := range parts {
		sep := ""
		if i < len(seps) && seps[i] != "(" && seps[i] != ")" {
			sep = seps[i]
		}
		part = strings.TrimSpace(part)
		last := len(out) - 1
		switch ws := words(part); {
		case last >= 0 && (part == "}" || part == "fi"):
			out[last].next = sep
		case len(ws) > 0:
			out = append(out, statement{ws: ws, text: part, next: sep})
		case last >= 0 && out[last].next == "":
			out[last].next = sep
		}
	}
	if len(out) > 0 && strings.Trim(out[len(out)-1].next, ";\n") == "" {
		out[len(out)-1].next = ""
	}
	return out
}

func joinRedirects(parts, seps []string) ([]string, []string) {
	outParts, outSeps := parts[:1:1], []string(nil)
	for i, sep := range seps {
		last := &outParts[len(outParts)-1]
		if sep == "&" && (strings.HasSuffix(*last, ">") || strings.HasSuffix(*last, "<") || strings.HasPrefix(parts[i+1], ">")) {
			*last += sep + parts[i+1]
			continue
		}
		outParts, outSeps = append(outParts, parts[i+1]), append(outSeps, sep)
	}
	return outParts, outSeps
}

func withoutComments(text string) string {
	var kept []string
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}
