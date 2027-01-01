package match

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const maxSources = 5

func IdentifyRun(cwd string, cfg Config, session func() string, temp ...string) Identity {
	if cfg.Project != "" || !scratch(cwd, temp) {
		return Identify(cwd, cfg)
	}
	dir, own := session(), FindUp(cwd, ".git")
	if dir == "" || !InProject(dir) || own != "" && FindUp(dir, ".git") == own {
		return Identify(cwd, cfg)
	}
	sessionCfg, _ := Load(GlobalPath(), dir)
	id := Identify(dir, sessionCfg)
	if own != "" {
		id.Worktree = filepath.Base(filepath.Dir(own))
	}
	return id
}

func TempDirs() []string {
	dirs := []string{os.TempDir(), "/tmp", "/var/folders"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".claude", "jobs"))
	}
	return dirs
}

func scratch(cwd string, temp []string) bool {
	own := FindUp(cwd, ".git")
	if own == "" {
		return FindUp(cwd, ProjectFile) == ""
	}
	main := mainFolder(filepath.Dir(own))
	if !within(main, temp) {
		return false
	}
	dir, name := source(main)
	return name == "" && within(dir, temp)
}

func within(dir string, parents []string) bool {
	return slices.ContainsFunc(parents, func(parent string) bool {
		if inside(dir, parent) {
			return true
		}
		resolved, err := filepath.EvalSymlinks(parent)
		return err == nil && inside(dir, resolved)
	})
}

func inside(dir, parent string) bool {
	rel, err := filepath.Rel(parent, dir)
	return err == nil && filepath.IsLocal(rel)
}

func source(dir string) (folder, name string) {
	for range maxSources {
		out, err := exec.Command("git", "config", "--file", filepath.Join(dir, ".git", "config"), "--get", "remote.origin.url").Output()
		origin := strings.TrimRight(strings.TrimSpace(string(out)), "/")
		if err != nil || origin == "" {
			return dir, ""
		}
		from, local := localSource(dir, origin)
		if !local {
			return dir, repoName(origin)
		}
		if _, err := os.Stat(from); err != nil {
			return dir, ""
		}
		if _, err := os.Stat(filepath.Join(from, ".git")); err != nil {
			return dir, repoName(from)
		}
		next := mainFolder(from)
		if next == dir {
			return dir, ""
		}
		dir = next
	}
	return dir, ""
}

func localSource(dir, origin string) (string, bool) {
	path, file := strings.CutPrefix(origin, "file://")
	if before, _, found := strings.Cut(path, ":"); !file && found && !strings.Contains(before, "/") {
		return "", false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return strings.TrimSuffix(filepath.Clean(path), "/.git"), true
}

func repoName(origin string) string {
	name := origin[strings.LastIndexAny(origin, "/:")+1:]
	return strings.TrimSuffix(name, ".git")
}
