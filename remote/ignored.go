package remote

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pubhond/rlock/download"
)

const (
	ignoredTime  = 3 * time.Second
	ignoredWorth = 1 << 20
	ignoredShown = 5
)

// builtHere are folders that a job makes for itself, so nobody misses them.
var builtHere = setOfNames("node_modules .venv venv __pycache__ .pytest_cache .mypy_cache .ruff_cache .ipynb_checkpoints .tox .nox .astro .svelte-kit .next dist dist-mock build target .rlock-artifacts .git .cache")

func setOfNames(names string) map[string]bool {
	set := map[string]bool{}
	for n := range strings.FieldsSeq(names) {
		set[n] = true
	}
	return set
}

// notSent names the largest things in the checkout that stay behind because Git
// ignores them. It gives up quietly after a few seconds.
func notSent(ctx context.Context, root string) string {
	ctx, cancel := context.WithTimeout(ctx, ignoredTime)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	type left struct {
		name string
		size int64
	}
	var found []left
	for raw := range bytes.SplitSeq(out, []byte{0}) {
		name := strings.TrimSuffix(string(raw), "/")
		if name == "" || slices.ContainsFunc(strings.Split(name, "/"), func(part string) bool { return builtHere[part] || strings.HasSuffix(part, ".egg-info") }) {
			continue
		}
		var size int64
		filepath.WalkDir(filepath.Join(root, name), func(p string, e fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if err == nil && e.IsDir() && builtHere[e.Name()] {
				return filepath.SkipDir
			}
			if err == nil && e.Type().IsRegular() {
				if info, err := e.Info(); err == nil {
					size += info.Size()
				}
			}
			return nil
		})
		if size >= ignoredWorth {
			found = append(found, left{path.Clean(name), size})
		}
	}
	if len(found) == 0 {
		return ""
	}
	slices.SortFunc(found, func(a, b left) int { return cmp.Compare(b.size, a.size) })
	var parts []string
	for _, f := range found[:min(len(found), ignoredShown)] {
		parts = append(parts, fmt.Sprintf("%s (%s)", f.name, download.Bytes(f.size)))
	}
	if more := len(found) - ignoredShown; more > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(parts, ", ")
}

func (p Plan) reportNotSent(ctx context.Context) {
	if left := notSent(ctx, p.Root); left != "" {
		where := "Put them in a cache (-cache-mounts)."
		if p.Library {
			where = "Public data belongs in the dataset library (rlock datasets), other files in a cache (-cache-mounts)."
		}
		fmt.Fprintf(os.Stderr, "[rlock] not sent, because Git ignores them: %s. The job will not find them. %s\n", left, where)
	}
}
