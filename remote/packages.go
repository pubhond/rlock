package remote

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	packagesDir  = "rlock-packages"
	publicProxy  = "https://proxy.golang.org,direct"
	moduleFolder = "go-modules"
)

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type goModule struct{ path, version string }

type goSettings struct{ GOPRIVATE, GOMODCACHE string }

func (p Project) Packages(root, dst, at string, env map[string]string) ([]string, error) {
	return sendPackages([]tree{{root: root, project: p}}, true, dst, at, env)
}

func (c *Carry) Packages(dst, at string, env map[string]string) ([]string, error) {
	return sendPackages(c.plan.bundle.trees, loadsModules.MatchString(c.text), dst, at, env)
}

func (m goModule) String() string { return m.path + "@" + m.version }

func (m goModule) plain() bool {
	for _, name := range []string{m.path, m.version} {
		if name == "." || name != path.Clean(name) || !filepath.IsLocal(name) || strings.ContainsAny(name, `\!`) {
			return false
		}
	}
	return !strings.Contains(m.version, "/")
}

func (m goModule) cached(cache, ending string) string {
	return filepath.Join(cache, "cache", "download", EscapeModule(m.path), "@v", EscapeModule(m.version)+ending)
}

func EscapeModule(name string) string {
	var out strings.Builder
	for _, r := range name {
		if unicode.IsUpper(r) {
			out.WriteByte('!')
			r = unicode.ToLower(r)
		}
		out.WriteRune(r)
	}
	return out.String()
}

func readGoSettings() (goSettings, error) {
	var s goSettings
	out, err := exec.Command("go", "env", "-json", "GOPRIVATE", "GOMODCACHE").Output()
	if err != nil {
		return s, fmt.Errorf("go env: %w", err)
	}
	return s, json.Unmarshal(out, &s)
}

func sendPackages(trees []tree, loadsGo bool, dst, at string, env map[string]string) ([]string, error) {
	dst, at = filepath.Join(dst, packagesDir), path.Join(at, packagesDir)
	var patterns []string
	modules := map[goModule]bool{}
	for _, t := range trees {
		if err := t.project.sendFolders(dst, at, env); err != nil {
			return nil, err
		}
		if !loadsGo || len(t.project.SendGoModules) == 0 {
			continue
		}
		sent, err := t.project.sendModules(t.root, filepath.Join(dst, moduleFolder))
		if err != nil {
			return nil, err
		}
		patterns = append(patterns, t.project.SendGoModules...)
		for _, m := range sent {
			modules[m] = true
		}
	}
	if len(modules) == 0 {
		return nil, nil
	}
	env["GOPROXY"] = "file://" + path.Join(at, moduleFolder) + "," + cmp.Or(env["GOPROXY"], publicProxy)
	env["GONOPROXY"] = "none"
	env["GONOSUMDB"] = strings.Join(slices.Concat(patterns, splitPatterns(cmp.Or(env["GONOSUMDB"], env["GOPRIVATE"]))), ",")
	var names []string
	for m := range modules {
		names = append(names, m.String())
	}
	slices.Sort(names)
	return names, nil
}

func (p Project) sendFolders(dst, at string, env map[string]string) error {
	if err := p.checkFolders(); err != nil {
		return err
	}
	for name, dir := range p.SendFolders {
		if err := CopyInputs(dir, filepath.Join(dst, name)); err != nil {
			return fmt.Errorf("send_folders %s: %w", name, err)
		}
		env[name] = path.Join(at, name)
	}
	return nil
}

func (p Project) checkFolders() error {
	for _, name := range slices.Sorted(maps.Keys(p.SendFolders)) {
		dir := p.SendFolders[name]
		if !variableName.MatchString(name) || !filepath.IsAbs(dir) {
			return fmt.Errorf("send_folders %q: expected the name of a variable and the full path of a folder", name)
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return fmt.Errorf("send_folders %s: there is no folder %s", name, dir)
		}
	}
	return nil
}

func (p Project) sendModules(root, dst string) ([]goModule, error) {
	settings, err := readGoSettings()
	if err != nil {
		return nil, err
	}
	wanted := map[goModule]bool{}
	for _, file := range modFiles(root) {
		for _, m := range requiredModules(file, p.SendGoModules) {
			if _, err := os.Stat(m.cached(settings.GOMODCACHE, ".zip")); err != nil {
				return nil, errors.New(notCached(m))
			}
			wanted[m] = true
		}
		for _, sums := range []string{"go.sum", "go.work.sum"} {
			for _, m := range summedModules(filepath.Join(filepath.Dir(file), sums), p.SendGoModules) {
				wanted[m] = true
			}
		}
	}
	for _, m := range summedModules(filepath.Join(root, "go.work.sum"), p.SendGoModules) {
		wanted[m] = true
	}
	var sent []goModule
	for m := range wanted {
		found := false
		for _, ending := range []string{".info", ".mod", ".zip"} {
			data, err := os.ReadFile(m.cached(settings.GOMODCACHE, ending))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			to := filepath.Join(dst, EscapeModule(m.path), "@v", EscapeModule(m.version)+ending)
			if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), os.WriteFile(to, data, 0o600)); err != nil {
				return nil, err
			}
			found = true
		}
		if found {
			sent = append(sent, m)
		}
	}
	return sent, nil
}

func (p Project) missingPackages(root string, loadsGo bool) string {
	if err := p.checkFolders(); err != nil {
		return err.Error()
	}
	if !loadsGo {
		return ""
	}
	settings, err := readGoSettings()
	if err != nil {
		return ""
	}
	private := slices.Concat(splitPatterns(settings.GOPRIVATE), p.SendGoModules)
	if len(private) == 0 {
		return ""
	}
	for _, file := range modFiles(root) {
		for _, m := range requiredModules(file, private) {
			if !covered(p.SendGoModules, m.path) {
				return "it needs the private Go module " + m.path + ", which the EC2 worker cannot download. List it under send_go_modules in remote.json to send it along"
			}
			if _, err := os.Stat(m.cached(settings.GOMODCACHE, ".zip")); err != nil {
				return notCached(m)
			}
		}
	}
	return ""
}

func notCached(m goModule) string {
	return "it needs the private Go module " + m.String() + ", which is not in the module cache of this machine. go mod download puts it there"
}

func modFiles(root string) []string {
	cmd := exec.Command("git", "ls-files", "-co", "--exclude-standard", "-z", "--", "go.mod", "**/go.mod")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var files []string
	for name := range strings.SplitSeq(strings.TrimRight(string(out), "\x00"), "\x00") {
		file := filepath.Join(root, name)
		if _, err := os.Stat(filepath.Join(filepath.Dir(file), "vendor", "modules.txt")); name != "" && err != nil {
			files = append(files, file)
		}
	}
	return files
}

func requiredModules(file string, patterns []string) []goModule {
	type version struct{ Path, Version string }
	var mod struct {
		Require []version
		Replace []struct{ Old, New version }
	}
	out, err := exec.Command("go", "mod", "edit", "-json", file).Output()
	if err != nil || json.Unmarshal(out, &mod) != nil {
		return nil
	}
	var found []goModule
	for _, r := range mod.Require {
		for _, other := range mod.Replace {
			if other.Old.Path == r.Path && (other.Old.Version == "" || other.Old.Version == r.Version) {
				r = other.New
				break
			}
		}
		if m := (goModule{r.Path, r.Version}); m.plain() && covered(patterns, m.path) {
			found = append(found, m)
		}
	}
	return found
}

func summedModules(file string, patterns []string) []goModule {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	var found []goModule
	for lines := bufio.NewScanner(f); lines.Scan(); {
		words := strings.Fields(lines.Text())
		if len(words) != 3 {
			continue
		}
		if m := (goModule{words[0], strings.TrimSuffix(words[1], "/go.mod")}); m.plain() && covered(patterns, m.path) {
			found = append(found, m)
		}
	}
	return found
}

func splitPatterns(list string) []string {
	return strings.FieldsFunc(list, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

func covered(patterns []string, module string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { return coversModule(p, module) })
}
