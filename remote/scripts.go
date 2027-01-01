package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	shellLine  = regexp.MustCompile(`^#![^\n]*\b(?:ba|z|da|k)?sh\b`)
	comment    = regexp.MustCompile(`(?m)^[ \t]*#.*$`)
	fileWord   = regexp.MustCompile(`[A-Za-z0-9_.@+%,/-]+`)
	entersDir  = regexp.MustCompile(`\bcd[ \t]+["']?([A-Za-z0-9_.@+%,/-]+)`)
	callsMake  = regexp.MustCompile("(?:^|[\\s;&|(@\"'`+-])(?:make|\\$[({]MAKE[)}])((?:[ \\t]+[^\\s;&|()<>\"'`]+)*)")
	makeTarget = regexp.MustCompile(`^([^\s#:=][^#:=]*)::?([^=:].*)?$`)
)

func (b *bundle) projectText(cwd string) string {
	var out strings.Builder
	seen := map[string]bool{}
	var read func(text string, dirs []string, shell bool)
	read = func(text string, dirs []string, shell bool) {
		text = comment.ReplaceAllString(text, "")
		if shell {
			b.shell.WriteString(text + "\n")
		}
		out.WriteString(text)
		out.WriteByte('\n')
		dirs = slices.Clone(dirs)
		for _, m := range entersDir.FindAllStringSubmatch(text, -1) {
			for _, dir := range under(dirs, m[1]) {
				if info, err := os.Stat(dir); err == nil && info.IsDir() && !slices.Contains(dirs, dir) {
					dirs = append(dirs, dir)
				}
			}
		}
		for _, word := range fileWord.FindAllString(text, -1) {
			if !strings.ContainsAny(word, "./") {
				continue
			}
			for _, p := range under(dirs, word) {
				if seen[p] || !isScript(p) {
					continue
				}
				seen[p] = true
				if data := b.projectFile(p); data != "" {
					read(data, append(slices.Clone(dirs), filepath.Dir(p)), isShell(p, []byte(data)))
				}
			}
		}
		for _, m := range callsMake.FindAllStringSubmatch(text, -1) {
			in, targets := makeArgs(dirs, strings.Fields(m[1]))
			for _, dir := range in {
				call := fmt.Sprint(dir, targets)
				if data := b.projectFile(filepath.Join(dir, "Makefile")); !seen[call] && data != "" {
					seen[call] = true
					read(recipes(data, targets), []string{dir}, true)
				}
			}
		}
	}
	read(b.text.String(), []string{cwd}, false)
	return out.String()
}

func (b *bundle) projectFile(p string) string {
	if _, inside := b.treeOf(p); !inside {
		return ""
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxScriptBytes {
		return ""
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(data)
}

func under(dirs []string, name string) []string {
	if filepath.IsAbs(name) {
		return []string{filepath.Clean(name)}
	}
	paths := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		paths = append(paths, filepath.Join(dir, name))
	}
	return paths
}

func makeArgs(dirs, args []string) (in, targets []string) {
	in = dirs
	for i, arg := range args {
		switch {
		case i > 0 && args[i-1] == "-C":
			in = under(dirs, arg)
		case !strings.HasPrefix(arg, "-") && !strings.Contains(arg, "="):
			targets = append(targets, arg)
		}
	}
	return in, targets
}

func recipes(makefile string, targets []string) string {
	steps, needs := map[string]string{}, map[string][]string{}
	var current []string
	for line := range strings.SplitSeq(strings.ReplaceAll(makefile, "\\\n", " "), "\n") {
		if step, ok := strings.CutPrefix(line, "\t"); ok {
			for _, target := range current {
				steps[target] += step + "\n"
			}
			continue
		}
		m := makeTarget.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		current = strings.Fields(m[1])
		if len(targets) == 0 && !strings.HasPrefix(current[0], ".") {
			targets = current[:1]
		}
		prerequisites, _, _ := strings.Cut(m[2], "#")
		for _, target := range current {
			needs[target] = append(needs[target], strings.Fields(prerequisites)...)
		}
	}
	var out strings.Builder
	seen := map[string]bool{}
	for queue := slices.Clone(targets); len(queue) > 0; queue = queue[1:] {
		if target := queue[0]; !seen[target] {
			seen[target] = true
			out.WriteString(steps[target])
			queue = append(queue, needs[target]...)
		}
	}
	return out.String()
}
