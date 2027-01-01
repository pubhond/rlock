package remote

import (
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	usesContainer = regexp.MustCompile(`\b(?:docker|podman|docker-compose)\b(?:[ \t]+[^\s;&|]+)*?[ \t]+(?:run|exec|create|cp)[ \t]`)
	hostOption    = regexp.MustCompile(`(?:^|\s)--(?:env-file|cidfile|label-file)(?:=|\s+)(?:"[^"]*"|'[^']*'|\S+)`)
	mountOption   = regexp.MustCompile(`(?:^|\s)(?:-v|--volume|--mount|--tmpfs|-w|--workdir)(?:=|\s*)("[^"]*"|'[^']*'|\S+)`)
	mountTarget   = regexp.MustCompile(`(?:^|,)(?:target|destination|dst)=([^,]+)`)
	mountSource   = regexp.MustCompile(`(?:^|,)(?:source|src)=([^,]+),`)
	heredocEnd    = regexp.MustCompile(`<<-?[ \t]*["']?(\w+)`)
	plainArg      = regexp.MustCompile(`^[A-Za-z0-9_.@+%,/:=-]+$`)
)

func (b *bundle) containerPath(args []string) string {
	if !usesContainer.MatchString(strings.ReplaceAll(b.text.String(), "\\\n", " ")) {
		return ""
	}
	scripts := map[string]string{}
	for p := range b.extras {
		if !isScript(p) {
			continue
		}
		if data, err := os.ReadFile(p); err == nil {
			scripts[p] = string(data)
		}
	}
	for _, text := range commandTexts(args) {
		if p := b.pathInside(text, "", scripts); p != "" {
			return p
		}
	}
	for _, name := range slices.Sorted(maps.Keys(scripts)) {
		if p := b.pathInside(scripts[name], name, scripts); p != "" {
			return p
		}
	}
	return ""
}

func (b *bundle) pathInside(text, caller string, scripts map[string]string) string {
	text = comment.ReplaceAllString(strings.ReplaceAll(text, "\\\n", " "), "")
	for _, at := range usesContainer.FindAllStringIndex(text, -1) {
		if slices.Contains(strings.Fields(text[at[0]:at[1]]), "build") {
			continue
		}
		whole, inside := containerCall(text[at[1]-1:])
		var targets []string
		for _, m := range mountOption.FindAllStringSubmatch(inside, -1) {
			mount := strings.Trim(m[1], `"'`)
			if from := mountSource.FindStringSubmatch(mount); from != nil && len(b.mentions(from[1], b.sent)) > 0 {
				return canonical(from[1])
			}
			targets = append(targets, targetOf(mount))
		}
		inside = mountOption.ReplaceAllString(hostOption.ReplaceAllString(inside, " "), " ")
		if strings.HasSuffix(strings.TrimSpace(text[at[0]:at[1]]), "cp") {
			inside = copyTargets(inside)
		}
		if p := b.changed(inside, targets); p != "" {
			return p
		}
		seen := map[string]bool{caller: true}
		for queue := []string{whole}; len(queue) > 0; queue = queue[1:] {
			for _, word := range fileWord.FindAllString(queue[0], -1) {
				for name, script := range scripts {
					if seen[name] || path.Base(name) != path.Base(word) {
						continue
					}
					seen[name] = true
					script = comment.ReplaceAllString(script, "")
					if p := b.changed(script, targets); p != "" {
						return p
					}
					queue = append(queue, script)
				}
			}
		}
	}
	return ""
}

func (b *bundle) changed(text string, targets []string) string {
	for _, m := range b.mentions(text, b.sent) {
		p := canonical(text[m[2]:m[3]])
		if !machineOnly.MatchString(p) && !slices.ContainsFunc(targets, func(dir string) bool { return within(p, dir) }) {
			return p
		}
	}
	return ""
}

func commandTexts(args []string) []string {
	var texts []string
	for i, arg := range args {
		if slices.Contains([]string{"docker", "podman", "docker-compose"}, path.Base(arg)) {
			quoted := make([]string, 0, len(args)-i)
			for _, arg := range args[i:] {
				if !plainArg.MatchString(arg) {
					arg = "'" + strings.ReplaceAll(arg, "'", " ") + "'"
				}
				quoted = append(quoted, arg)
			}
			return append(texts, strings.Join(quoted, " "))
		}
		texts = append(texts, arg)
	}
	return texts
}

func containerCall(text string) (whole, inside string) {
	var out strings.Builder
	var quote byte
	end := len(text)
scan:
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == ';' || c == '|' || c == '\n' || c == '&' && text[i-1] != '>':
			end = i
			break scan
		case c == '>' || c == '<' && !strings.HasPrefix(text[i:], "<<"):
			rest := strings.TrimLeft(text[i:], "<>&| \t")
			stop := strings.IndexAny(rest, " \t\n;|&")
			if stop < 0 {
				stop = len(rest)
			}
			i = len(text) - len(rest) + stop - 1
			continue
		}
		out.WriteByte(c)
	}
	whole, inside = text[:end], out.String()
	if m := heredocEnd.FindStringSubmatch(whole); m != nil {
		_, body, _ := strings.Cut(text[end:], "\n")
		if stop := regexp.MustCompile(`(?m)^\t*` + m[1] + `$`).FindStringIndex(body); stop != nil {
			whole, inside = whole+"\n"+body[:stop[0]], inside+"\n"+body[:stop[0]]
		}
	}
	return whole, inside
}

func targetOf(mount string) string {
	if m := mountTarget.FindStringSubmatch(mount); m != nil {
		return canonical(m[1])
	}
	parts := strings.Split(mount, ":")
	if len(parts) > 1 && strings.HasPrefix(parts[1], "/") {
		return canonical(parts[1])
	}
	return canonical(parts[0])
}

func copyTargets(words string) string {
	var out []string
	for word := range strings.FieldsSeq(words) {
		if _, p, ok := strings.Cut(word, ":"); ok {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}
