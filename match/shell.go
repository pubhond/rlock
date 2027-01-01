package match

import (
	"slices"
	"strings"
)

type shellReader struct {
	text      string
	at        int
	commands  [][]string
	files     []string
	functions []string
	heredocs  []heredoc
	endless   []heredoc
	bodies    [][2]int
	line      int
	unsure    bool
}

type heredoc struct {
	delim         string
	dash, literal bool
}

const longestArithmetic = 1000

var backtickEscapes = strings.NewReplacer("\\`", "`", `\\`, `\`, `\$`, "$")

func readShell(text string) (shellReader, bool) {
	r := shellReader{text: text}
	complete := r.list(false)
	return r, complete
}

func shellCommands(text string) (commands [][]string, files, functions []string, ok bool) {
	r, complete := readShell(text)
	return r.commands, r.files, r.functions, complete && !r.unsure
}

func (r *shellReader) list(nested bool) bool {
	var command, given []string
	var word strings.Builder
	open, dropped, here := 0, false, false
	endWord := func() {
		switch {
		case word.Len() == 0:
		case dropped:
			r.files = append(r.files, word.String())
			if here {
				given = append(given, word.String())
			}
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
		if len(given) > 0 && readsCommands(command) {
			for _, script := range given {
				r.include(unquote(script))
			}
		}
		command, given, dropped = nil, nil, false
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
			r.unsure = true
			r.at += 2
			if !r.list(true) {
				return false
			}
			word.WriteString("$_")
		case strings.HasPrefix(rest, "<<") && !strings.HasPrefix(rest, "<<<"):
			if isDigits(word.String()) {
				word.Reset()
			}
			endWord()
			if !r.heredoc() {
				return false
			}
		case c == '<' || c == '>' || strings.HasPrefix(rest, "&>"):
			if isDigits(word.String()) {
				word.Reset()
			}
			endWord()
			r.at += len(rest) - len(strings.TrimLeft(rest, "<>&|"))
			dropped, here = true, strings.HasPrefix(rest, "<<<")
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
			if c == '\n' {
				r.readBodies()
			}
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
		return r.backticks(word)
	case rest[0] == '\\':
		n := min(2, len(rest))
		word.WriteString(rest[:n])
		r.at += n
	case strings.HasPrefix(rest, "$((") && plainArithmetic(rest) > 0:
		word.WriteString("0")
		r.at += plainArithmetic(rest)
	case strings.HasPrefix(rest, "$("):
		r.unsure = r.unsure || strings.HasPrefix(rest, "$((")
		word.WriteString("$_")
		r.at += 2
		return r.list(true)
	case strings.HasPrefix(rest, "$'") && !quoted:
		text, n := ansiText(rest)
		if n == 0 {
			return false
		}
		r.unsure = true
		word.WriteString("'" + strings.ReplaceAll(text, "'", `'\''`) + "'")
		r.at += n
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

func (r *shellReader) include(text string) {
	sub, _ := readShell(text)
	r.commands = append(r.commands, sub.commands...)
}

func (r *shellReader) backticks(word *strings.Builder) bool {
	r.unsure = true
	rest := r.text[r.at:]
	for end := 1; end < len(rest); end++ {
		switch rest[end] {
		case '\\':
			end++
		case '`':
			r.include(backtickEscapes.Replace(rest[1:end]))
			word.WriteString("$_")
			r.at += end + 1
			return true
		}
	}
	return false
}

func (r *shellReader) heredoc() bool {
	r.at += 2
	dash := strings.HasPrefix(r.text[r.at:], "-")
	if dash {
		r.at++
	}
	for r.at < len(r.text) && (r.text[r.at] == ' ' || r.text[r.at] == '\t') {
		r.at++
	}
	var word strings.Builder
	for r.at < len(r.text) && !strings.ContainsRune(" \t\n;&|()<>", rune(r.text[r.at])) {
		if !r.piece(&word, false) {
			return false
		}
	}
	if word.Len() > 0 {
		r.heredocs = append(r.heredocs, heredoc{delim: unquote(word.String()), dash: dash, literal: strings.ContainsAny(word.String(), `'"\`)})
	}
	return true
}

func (r *shellReader) readBodies() {
	if waiting := r.heredocs; len(waiting) > 0 {
		r.heredocs = nil
		run := slices.ContainsFunc(r.commands[r.line:], readsCommands)
		for _, h := range waiting {
			r.readBody(h, run)
		}
	}
	r.line = len(r.commands)
}

func (r *shellReader) readBody(h heredoc, run bool) {
	start := r.at
	if slices.Contains(r.endless, h) {
		return
	}
	end, next, found := r.terminator(h)
	if !found {
		r.endless = append(r.endless, h)
		return
	}
	if run {
		sub, _ := readShell(r.text[start:end])
		r.commands = append(r.commands, sub.commands...)
		for _, body := range sub.bodies {
			r.bodies = append(r.bodies, [2]int{start + body[0], start + body[1]})
		}
		r.bodies = append(r.bodies, [2]int{end, next})
	} else {
		if !h.literal {
			body := shellReader{text: r.text[start:end]}
			var word strings.Builder
			for body.at < len(body.text) && body.piece(&word, true) {
			}
			r.commands = append(r.commands, body.commands...)
			r.unsure = r.unsure || body.unsure
		}
		r.bodies = append(r.bodies, [2]int{start, next})
	}
	r.at = next
}

func (r *shellReader) terminator(h heredoc) (end, next int, found bool) {
	for at := r.at; at < len(r.text); at = next {
		line, _, more := strings.Cut(r.text[at:], "\n")
		next = at + len(line)
		if more {
			next++
		}
		if h.dash {
			line = strings.TrimLeft(line, "\t")
		}
		if line == h.delim {
			return at, next, true
		}
	}
	return 0, 0, false
}

func plainArithmetic(text string) int {
	text = text[:min(len(text), longestArithmetic)]
	end := strings.Index(text, "))")
	if end < 0 || strings.Contains(text[3:end], "$(") || strings.Contains(text[3:end], "`") {
		return 0
	}
	return end + 2
}

func ansiText(text string) (string, int) {
	var out strings.Builder
	for i := 2; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\'':
			return out.String(), i + 1
		case c == '\\' && i+1 < len(text):
			i++
			switch text[i] {
			case 'n', 'r':
				out.WriteByte('\n')
			case 't':
				out.WriteByte('\t')
			default:
				out.WriteByte(text[i])
			}
		default:
			out.WriteByte(c)
		}
	}
	return "", 0
}
