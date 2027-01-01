package remote

import (
	"errors"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var ErrNoEntry = errors.New("no entry")

var scpAddress = regexp.MustCompile(`^(?:[^@/]+@)?([^:/]+):(.+)$`)

func SameProject(main, root string) bool {
	if canonical(main) == canonical(root) {
		return true
	}
	return sameRepository(main, root) || sameOrigin(main, root)
}

func (c Config) entry(root string) (Project, bool) {
	for _, same := range []func(main, root string) bool{
		func(main, root string) bool { return canonical(main) == canonical(root) },
		sameRepository,
		sameOrigin,
	} {
		for _, main := range slices.Sorted(maps.Keys(c.Projects)) {
			if same(main, root) {
				return c.Projects[main], true
			}
		}
	}
	return Project{}, false
}

func sameRepository(main, root string) bool {
	a, b := commonDir(main), commonDir(root)
	return a != "" && a == b
}

func isRoot(dir string) bool {
	top := gitSays(dir, "rev-parse", "--show-toplevel")
	return top != "" && canonical(top) == canonical(dir)
}

func sameOrigin(main, root string) bool {
	a, b := origin(main), origin(root)
	return a != "" && a == b
}

func commonDir(root string) string {
	if !isRoot(root) {
		return ""
	}
	dir := gitSays(root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return dir
}

func origin(root string) string {
	if !isRoot(root) {
		return ""
	}
	address := gitSays(root, "config", "--get", "remote.origin.url")
	host, path := "", ""
	if u, err := url.Parse(address); err == nil && u.Host != "" {
		host, path = u.Hostname(), u.Path
	} else if m := scpAddress.FindStringSubmatch(address); m != nil {
		host, path = m[1], m[2]
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return ""
	}
	return strings.ToLower(host) + "/" + path
}

func gitSays(dir string, args ...string) string {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GIT_") })
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
