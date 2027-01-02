package paths

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pubhond/rlock/match"
)

// Check reads paths.projects and paths.project_roots and says what is wrong
// with them. Nothing uses the two yet.
func (m Machine) Check() []string {
	return append(m.checkProjects(m.Paths.Projects), m.checkRoots(m.Paths.ProjectRoots)...)
}

func (m Machine) checkProjects(projects map[string]string) []string {
	var wrong []string
	seen := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(projects)) {
		// The name becomes a folder on disks that do not tell App from app.
		lower := strings.ToLower(name)
		_, err := m.folder("paths.projects."+name, projects[name])
		switch {
		case !validProject.MatchString(name):
			wrong = append(wrong, fmt.Sprintf("paths.projects: %q is not a project name: use letters, digits, ., _ and -", name))
		case seen[lower] != "":
			wrong = append(wrong, fmt.Sprintf("paths.projects: %q and %q are the same name, apart from capitals", seen[lower], name))
		case err != nil:
			wrong = append(wrong, err.Error())
		}
		seen[lower] = name
	}
	return wrong
}

func (m Machine) checkRoots(roots []string) []string {
	var wrong []string
	for _, pattern := range roots {
		if _, err := m.folder("paths.project_roots", pattern); err != nil {
			wrong = append(wrong, err.Error())
			continue
		}
		parts := strings.Split(filepath.ToSlash(pattern), "/")
		switch {
		case slices.ContainsFunc(parts, func(p string) bool { return p != "*" && strings.Contains(p, "*") }):
			wrong = append(wrong, fmt.Sprintf("paths.project_roots: in %q a * has to stand for a whole folder name", pattern))
		case !slices.Contains(parts, "*"):
			wrong = append(wrong, fmt.Sprintf("paths.project_roots: %q needs a * for the folder of a project, such as ~/work/*", pattern))
		}
	}
	return wrong
}

// Of is the machine that a config and a worker.json describe.
func Of(home string, cfg match.Config, worker map[string]map[string]string) Machine {
	return Machine{Home: home, Paths: cfg.Paths, DatasetsDir: cfg.DatasetsDir, DownloadsDir: cfg.DownloadsDir, Worker: worker}
}
