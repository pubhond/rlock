package match

import "strings"

type shellReader struct {
	text      string
	at        int
	commands  [][]string
	files     []string
	functions []string
}

func shellCommands(text string) (commands [][]string, files, functions []string, ok bool) {
	r := shellReader{text: text}
	ok = r.list(false)
	return r.commands, r.files, r.functions, ok
}

func (r *shellReader) list(nested bool) bool {
	var command []string
	var word strings.Builder
	open, dropped := 0, false
	endWord := func() {
		switch {
		case word.Len() == 0:
		case dropped:
			r.files = append(r.files, word.String())
		default:
			command = append(command, word.String())
		}
		dropped = dropped && word.Len() == 0
		word.Reset()
	}
	endCommand := func() {
		endWord()
		if len(command) > 0 {
			r.commands = append(r.commands, command)
		}
		command, dropped = nil, false
	}
	for r.at < len(r.text) {
		rest := r.text[r.at:]
		switch c := rest[0]; {
		case c == ' ' || c == '\t':
			endWord()
			r.at++
		case strings.HasPrefix(rest, "\\\n"):
			r.at += 2
		case c == '#' && word.Len() == 0:
			if end := strings.IndexByte(rest, '\n'); end >= 0 {
				r.at += end
			} else {
				r.at = len(r.text)
			}
		case strings.HasPrefix(rest, "<(") || strings.HasPrefix(rest, ">("):
			return false
		case c == '<' || c == '>' || strings.HasPrefix(rest, "&>"):
			if isDigits(word.String()) {
				word.Reset()
			}
			endWord()
			r.at += len(rest) - len(strings.TrimLeft(rest, "<>&|"))
			dropped = true
		case strings.HasPrefix(rest, "()") && word.Len() > 0:
			r.functions = append(r.functions, word.String())
			word.Reset()
			r.at += 2
		case c == ')' && nested && open == 0:
			endCommand()
			r.at++
			return true
		case strings.ContainsRune(";\n|&()", rune(c)):
			endCommand()
			switch c {
			case '(':
				open++
			case ')':
				open--
			}
			r.at++
		default:
			if !r.piece(&word, false) {
				return false
			}
		}
	}
	endCommand()
	return !nested
}

func (r *shellReader) piece(word *strings.Builder, quoted bool) bool {
	rest := r.text[r.at:]
	switch {
	case rest[0] == '`':
		return false
	case rest[0] == '\\':
		n := min(2, len(rest))
		word.WriteString(rest[:n])
		r.at += n
	case strings.HasPrefix(rest, "$(("):
		end := strings.Index(rest, "))")
		if end < 0 || strings.Contains(rest[3:end], "$(") {
			return false
		}
		word.WriteString("0")
		r.at += end + 2
	case strings.HasPrefix(rest, "$("):
		word.WriteString("$_")
		r.at += 2
		return r.list(true)
	case rest[0] == '\'' && !quoted:
		end := strings.IndexByte(rest[1:], '\'')
		if end < 0 {
			return false
		}
		word.WriteString(rest[:end+2])
		r.at += end + 2
	case rest[0] == '"' && !quoted:
		word.WriteByte('"')
		r.at++
		for r.at < len(r.text) && r.text[r.at] != '"' {
			if !r.piece(word, true) {
				return false
			}
		}
		if r.at == len(r.text) {
			return false
		}
		word.WriteByte('"')
		r.at++
	default:
		word.WriteByte(rest[0])
		r.at++
	}
	return true
}
