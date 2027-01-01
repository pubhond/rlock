package match

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const maxScriptBytes = 256 << 10

var (
	goSteps    = map[string]bool{"test": true, "build": true, "vet": true, "generate": true}
	cargoSteps = map[string]bool{"test": true, "nextest": true, "build": true, "clippy": true}
	soloTools  = map[string]string{
		"golangci-lint": "golangci-lint",
		"svelte-check":  "svelte-check",
		"eslint":        "eslint",
		"prettier":      "prettier",
		"tsc":           "tsc",
		"pytest":        "pytest",
		"jest":          "jest",
		"cypress":       "cypress",
		"sqlc":          "sqlc",
		"staticcheck":   "staticcheck",
	}
	notCommands = map[string]bool{"echo": true, "printf": true, "grep": true, "egrep": true, "cut": true, "head": true, "tail": true, "tee": true, "cat": true, "sed": true, "awk": true, "gawk": true, "rm": true, "cp": true, "mv": true, "trap": true}
)

func StepKinds(text string) []string {
	var out []string
	for _, seg := range Segments(stripHeredocs(text)) {
		ws := words(seg)
		if len(ws) == 0 || strings.HasPrefix(ws[0], "#") || notCommands[path.Base(ws[0])] {
			continue
		}
		if isShellC(ws) {
			out = appendNew(out, StepKinds(unquote(ws[2]))...)
			continue
		}
		if k := stepAt(ws); k != "" {
			out = appendNew(out, k)
		}
	}
	return out
}

func Scripts(command, cwd string) []string {
	var paths []string
	for _, st := range Steps(command, cwd) {
		ws := strings.Fields(st.Text)
		if len(ws) == 0 {
			continue
		}
		candidate, viaShell, args := unquote(ws[0]), false, ws[1:]
		if shells[path.Base(ws[0])] && len(ws) > 1 && !strings.HasPrefix(ws[1], "-") {
			candidate, viaShell, args = unquote(ws[1]), true, ws[2:]
		}
		if stepAt(args) != "" {
			continue
		}
		if !viaShell && !strings.Contains(candidate, "/") && !strings.HasSuffix(candidate, ".sh") {
			continue
		}
		if !filepath.IsAbs(candidate) && st.Dir != "" {
			candidate = filepath.Join(st.Dir, candidate)
		}
		if isShellScript(candidate, viaShell) {
			paths = append(paths, candidate)
		}
	}
	return paths
}

func ScriptSteps(paths []string) []string {
	var out []string
	for _, p := range paths {
		if data, ok := readScript(p); ok {
			out = appendNew(out, StepKinds(data)...)
		}
	}
	return out
}

func isShellScript(p string, viaShell bool) bool {
	data, ok := readScript(p)
	if !ok {
		return false
	}
	if viaShell || strings.HasSuffix(p, ".sh") {
		return true
	}
	first, _, _ := strings.Cut(data, "\n")
	if !strings.HasPrefix(first, "#!") {
		return false
	}
	return slices.ContainsFunc(strings.Fields(strings.TrimPrefix(first, "#!")), func(w string) bool { return shells[path.Base(w)] })
}

func readScript(p string) (string, bool) {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxScriptBytes {
		return "", false
	}
	data, err := os.ReadFile(p)
	if err != nil || slices.Contains(data, 0) {
		return "", false
	}
	return string(data), true
}

func stepAt(ws []string) string {
	for i := range ws {
		name := path.Base(unquote(ws[i]))
		rest := ws[i+1:]
		switch {
		case name == "go" && len(rest) > 0 && goSteps[rest[0]]:
			return withTags("go "+rest[0], rest[1:])
		case name == "cargo" && len(rest) > 0 && cargoSteps[rest[0]]:
			return "cargo " + rest[0]
		case name == "vitest":
			return withProject("vitest", rest)
		case name == "playwright" && len(rest) > 0 && rest[0] == "test":
			return withProject("playwright test", rest[1:])
		case soloTools[name] != "":
			return soloTools[name]
		case name == "make" || name == "gmake":
			_, args := makeArgs("", ws[i:])
			return makeLabel(args)
		case packageManager[name] && len(rest) > 0 && rest[0] != "exec" && rest[0] != "dlx" && rest[0] != "install" && rest[0] != "ci":
			return kindOf(ws[i:])
		case name == "docker-compose" || (name == "docker" && len(rest) > 0 && (rest[0] == "compose" || rest[0] == "build")):
			return kindOf(ws[i:])
		}
	}
	return ""
}

func makeLabel(args []string) string {
	out := []string{"make"}
	for _, a := range args[1:] {
		if strings.ContainsAny(a, "<>") {
			break
		}
		if !strings.ContainsAny(a, "='\"$`") {
			out = append(out, a)
		}
	}
	return strings.Join(out, " ")
}

func Describe(command, cwd string) ([]string, []string) {
	scripts := Scripts(command, cwd)
	return scripts, appendNew(StepKinds(command), ScriptSteps(scripts)...)
}

func withTags(label string, args []string) string {
	return qualify(label, args, "-tags")
}

func withProject(label string, args []string) string {
	return qualify(label, args, "--project")
}

func qualify(label string, args []string, flag string) string {
	for i, a := range args {
		value := ""
		switch {
		case strings.HasPrefix(a, flag+"="):
			value = strings.TrimPrefix(a, flag+"=")
		case a == flag && i+1 < len(args):
			value = args[i+1]
		default:
			continue
		}
		if value = unquote(value); value != "" && !strings.ContainsAny(value, "$`") {
			return label + " [" + value + "]"
		}
		return label
	}
	return label
}

func appendNew(list []string, items ...string) []string {
	for _, it := range items {
		if it != "" && !slices.Contains(list, it) {
			list = append(list, it)
		}
	}
	return list
}
