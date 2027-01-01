package remote

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Everything in this file applies only when remote.json sets "ml_sync": true.

const maxRewrite = 10 << 20

var (
	anyPath    = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.$}/-])((?:/[A-Za-z0-9_.@+%,-]+)+/?)`)
	legacyPath = regexp.MustCompile(`^(?:/private)?/(?:tmp|var/folders|Users|opt/homebrew|Applications|Library|System|Volumes)(?:/|$)`)
	userPath   = regexp.MustCompile(`^/(?:home|root|workspaces?|var/tmp)(?:/|$)`)
	// Folders a Python tool recreates on the PC.
	pythonBuilt = map[string]bool{".venv": true, "__pycache__": true, ".pytest_cache": true, ".mypy_cache": true, ".ruff_cache": true, ".ipynb_checkpoints": true, ".tox": true, ".nox": true}
	moreSecrets = map[string]bool{".git-credentials": true, ".pypirc": true, ".gnupg": true, ".kube": true, ".huggingface": true, ".credentials.json": true, ".vault-token": true, ".dockercfg": true, ".dockerconfigjson": true, "application_default_credentials.json": true, "id_ecdsa": true, "id_dsa": true}
)

// mentions returns the index pairs of the local paths in text, like localPath does.
// Linux paths count only when use accepts them, because the same path can be meant for the PC or a container.
func (b *bundle) mentions(text string, use func(string) bool) [][]int {
	if !b.cfg.MLSync {
		return localPath.FindAllStringSubmatchIndex(text, -1)
	}
	return slices.DeleteFunc(anyPath.FindAllStringSubmatchIndex(text, -1), func(m []int) bool {
		p := text[m[2]:m[3]]
		return !legacyPath.MatchString(p) && !use(canonical(p))
	})
}

func (b *bundle) mayBeHere(p string) bool {
	if _, known := b.treeOf(p); known || userPath.MatchString(p) {
		return true
	}
	return slices.ContainsFunc(configuredRoots(b.cfg), func(root string) bool { return within(p, root) })
}

func (b *bundle) sent(p string) bool {
	if _, inside := b.treeOf(p); inside || b.extras[p] != nil {
		return true
	}
	return slices.ContainsFunc(b.shared, func(dir string) bool { return within(p, dir) })
}

// addLinux reports whether it dealt with p. A path it neither adds nor refuses is left as typed.
func (b *bundle) addLinux(p string) bool {
	if !b.cfg.MLSync || !userPath.MatchString(p) {
		return false
	}
	if root := gitRoot(p); root != "" {
		b.addTree(p, root)
		return true
	}
	if b.tooBroad(p) {
		return true
	}
	existing := p
	if _, err := os.Lstat(p); err != nil {
		existing = path.Dir(p)
		if info, err := os.Stat(existing); err != nil || !info.IsDir() || b.tooBroad(existing) {
			return true
		}
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		b.reason = "it uses " + p + ", a broken link"
		return true
	}
	for _, at := range []string{p, real} {
		if secret(at) {
			b.reason = "it uses " + p + ", which may hold credentials"
			return true
		}
		why := ""
		switch {
		case inEnvironment(at):
			why = "which belongs to a Python environment on this machine"
		case userPath.MatchString(at) && hidden(at):
			why = "which is in a hidden folder and is not copied to the PC"
		}
		if why != "" {
			if !searchPath(p) {
				b.reason = "it uses " + p + ", " + why
			}
			return true
		}
	}
	if existing != p {
		b.shared = append(b.shared, p)
		return true
	}
	if link, err := os.Lstat(p); err == nil && link.Mode()&fs.ModeSymlink != 0 {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			b.reason = "it uses " + p + ", a link to the folder " + real + ", which is not copied to the PC"
			return true
		}
	}
	return false
}

func (b *bundle) tooBroad(p string) bool {
	if slices.Contains(configuredRoots(b.cfg), p) {
		return false
	}
	return b.broad(p) || path.Dir(p) == "/" || path.Dir(p) == "/home" || p == "/var/tmp"
}

// refuses says why a path in a project cannot be used on the PC, or returns "".
func (b *bundle) refuses(p, rel string, project Project) string {
	if !b.cfg.MLSync || rel == "." || slices.Contains(project.Include, rel) && !secret(rel) {
		return ""
	}
	if _, err := os.Lstat(p); err != nil {
		return ""
	}
	if secret(rel) {
		return "it uses " + p + ", which may hold credentials"
	}
	if !searchPath(p) && (slices.Contains(strings.Split(rel, "/"), ".venv") || inEnvironment(p)) {
		return "it uses " + p + ", which belongs to a Python environment on this machine"
	}
	return ""
}

// skips reports whether a file of a project stays where it is, in both directions.
func (b *bundle) skips(project Project, rel string) bool {
	return b.cfg.MLSync && (secret(rel) || builtByPython(rel) && !slices.Contains(project.Include, rel))
}

func (b *bundle) private(p string) bool {
	if !b.strict {
		return false
	}
	return secret(p) || hiddenAtHome(p)
}

// omits does the same for a path outside the projects.
func (b *bundle) omits(p string) bool {
	if b.private(p) {
		return true
	}
	if !b.cfg.MLSync {
		return false
	}
	if secret(p) || builtByPython(p) || userPath.MatchString(p) && hidden(p) {
		return true
	}
	_, err := os.Lstat(filepath.Join(p, "pyvenv.cfg"))
	return err == nil
}

// createdEnvironments finds the virtual environments a job made, whatever their name.
func (b *bundle) createdEnvironments(names []string) []string {
	var dirs []string
	if b.cfg.MLSync {
		for _, name := range names {
			if _, rel, inside := b.owner(name); inside && path.Base(rel) == "pyvenv.cfg" && rel != "pyvenv.cfg" {
				dirs = append(dirs, path.Dir(name))
			}
		}
	}
	return dirs
}

func hidden(p string) bool {
	return strings.Contains(p, "/.")
}

func searchPath(p string) bool {
	return path.Base(p) == "bin" || path.Base(p) == "sbin"
}

func builtByPython(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if pythonBuilt[part] || strings.HasSuffix(part, ".egg-info") {
			return true
		}
	}
	return false
}

func secret(name string) bool {
	name = strings.ToLower(strings.TrimPrefix(name, "/"))
	if strings.HasSuffix("/"+name, "/.docker/config.json") {
		return true
	}
	for part := range strings.SplitSeq(name, "/") {
		if part != ".git" && part != "node_modules" && part != ".rlock-artifacts" && excluded(part, nil) || moreSecrets[part] {
			return true
		}
	}
	return false
}

func inEnvironment(p string) bool {
	for ; p != "/" && p != "."; p = path.Dir(p) {
		for _, mark := range []string{"pyvenv.cfg", "conda-meta"} {
			if _, err := os.Lstat(filepath.Join(p, mark)); err == nil {
				return true
			}
		}
	}
	return false
}

// returnDir makes the folder that returned files land in first. Checkpoints can be larger than /tmp,
// and from the project's own drive they can be moved into place without another copy.
func (p Plan) returnDir(id string) (string, error) {
	if !p.bundle.cfg.MLSync {
		return os.MkdirTemp("", "rlock-back-")
	}
	dir, err := artifactDir(p.Root, id)
	if err != nil {
		return "", err
	}
	defer os.Remove(dir)
	return os.MkdirTemp(filepath.Dir(dir), "incoming-")
}
