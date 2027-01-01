package match

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var threadID = regexp.MustCompile(`^[0-9A-Za-z-]+$`)

func InProject(dir string) bool {
	return FindUp(dir, ".git") != "" || FindUp(dir, ProjectFile) != ""
}

func SessionDir() string {
	if dir := CodexSessionDir(codexHome(), os.Getenv("CODEX_THREAD_ID")); dir != "" {
		return dir
	}
	return ProcessDir(os.Getenv("CLAUDE_PID"))
}

func CodexSessionDir(home, thread string) string {
	if !threadID.MatchString(thread) {
		return ""
	}
	files, err := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if err != nil || len(files) == 0 {
		return ""
	}
	f, err := os.Open(files[0])
	if err != nil {
		return ""
	}
	defer f.Close()
	var first struct {
		Payload struct {
			Cwd string `json:"cwd"`
		} `json:"payload"`
	}
	if json.NewDecoder(f).Decode(&first) != nil {
		return ""
	}
	return first.Payload.Cwd
}

func ProcessDir(pid string) string {
	if n, err := strconv.Atoi(pid); err != nil || n <= 0 {
		return ""
	}
	if d, err := os.Readlink("/proc/" + pid + "/cwd"); err == nil {
		return d
	}
	out, err := exec.Command("lsof", "-a", "-p", pid, "-d", "cwd", "-Fn").Output()
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(out)) {
		if d, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "n"); ok {
			return d
		}
	}
	return ""
}

func codexHome() string {
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}
