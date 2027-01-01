package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	changesFile = "changes"
	maxReturned = 5000
	oddName     = "their names have characters that nobody sees, or are not plain paths"
	forAll      = "everything shares that folder, so name a folder of your own in the command"
)

type stamp struct {
	size int64
	mod  time.Time
	mode fs.FileMode
}

type Changes struct {
	Changed   []string
	Deleted   []string
	Unchecked []string `json:",omitempty"`
}

func manifest(job string) map[string]stamp {
	files := map[string]stamp{}
	for _, top := range []string{sourceDir, outsideDir} {
		filepath.WalkDir(filepath.Join(job, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == "node_modules" || d.Name() == ".git" {
					return fs.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(job, p)
			if err == nil {
				files[rel] = stamp{info.Size(), info.ModTime(), info.Mode()}
			}
			return nil
		})
	}
	return files
}

func compare(before, after map[string]stamp) Changes {
	var c Changes
	for name, now := range after {
		if was, ok := before[name]; !ok || was.size != now.size || !was.mod.Equal(now.mod) {
			c.Changed = append(c.Changed, name)
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			c.Deleted = append(c.Deleted, name)
		}
	}
	slices.Sort(c.Changed)
	slices.Sort(c.Deleted)
	return c
}

func (c *Changes) dropIgnored(job string, trees []string, before map[string]stamp) error {
	b := &bundle{}
	for _, at := range trees {
		b.trees = append(b.trees, tree{root: filepath.Join(job, at), at: at})
	}
	created := map[string][]string{}
	for _, name := range c.Changed {
		if _, known := before[name]; known {
			continue
		}
		if t, _, ok := b.owner(name); ok {
			created[t.at] = append(created[t.at], name)
		}
	}
	if len(created) == 0 {
		return nil
	}
	scratch, err := os.MkdirTemp("", "rlock-ignore-")
	if err != nil {
		c.Unchecked = slices.Sorted(maps.Keys(created))
		return err
	}
	defer os.RemoveAll(scratch)
	if out, err := exec.Command("git", "init", "-q", scratch).CombinedOutput(); err != nil {
		c.Unchecked = slices.Sorted(maps.Keys(created))
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
	}
	drop := map[string]bool{}
	var failed error
	for _, t := range b.trees {
		ignored, err := t.ignored(context.Background(), created[t.at], "GIT_DIR="+filepath.Join(scratch, ".git"), "GIT_WORK_TREE="+t.root)
		if err != nil {
			c.Unchecked = append(c.Unchecked, t.at)
			failed = errors.Join(failed, err)
		}
		for rel := range ignored {
			drop[t.at+"/"+rel] = true
		}
	}
	c.Changed = slices.DeleteFunc(c.Changed, func(name string) bool { return drop[name] })
	return failed
}

func (p Plan) bringBack(ctx context.Context, id, job, shipped string) error {
	data, err := p.command(ctx, "changes", id).Output()
	if err != nil {
		return fmt.Errorf("list changed files: %w", err)
	}
	var c Changes
	if err := json.Unmarshal(data, &c); err != nil {
		return err
	}
	names, wanted, incomplete := p.returning(ctx, c)
	if len(names) == 0 {
		return incomplete
	}
	files, done, err := p.pull(ctx, id, names)
	if err != nil {
		return errors.Join(incomplete, err)
	}
	defer done()
	return errors.Join(incomplete, p.putBack(names, wanted, files, shipped, job, func() (string, error) { return p.keptDir(id) }))
}

func (p Plan) keptDir(id string) (string, error) {
	dir, err := artifactDir(p.Root, id)
	return filepath.Join(dir, "returned"), err
}

func (p Plan) pull(ctx context.Context, id string, names []string) (files string, done func(), err error) {
	staging, err := p.returnDir(id)
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(staging)
		}
	}()
	list := filepath.Join(staging, "list")
	if err := os.WriteFile(list, []byte(strings.Join(names, "\n")+"\n"), 0600); err != nil {
		return "", nil, err
	}
	files = filepath.Join(staging, "files")
	if err := os.Mkdir(files, 0700); err != nil {
		return "", nil, err
	}
	err = Receive(id+"-returned", files, func(dir string) error {
		pull := exec.CommandContext(ctx, "rsync", "-rtz", "--files-from="+list, "-e", "ssh "+sshOptions, p.Host+":"+workspace(id)+"/", dir+"/")
		pull.Stderr = os.Stderr
		if err := pull.Run(); err != nil && !partial(err) {
			return err
		}
		return nil
	}, func(name string) string { return name })
	if err != nil {
		return "", nil, fmt.Errorf("copy changed files: %w", err)
	}
	return files, func() { os.RemoveAll(staging) }, nil
}

func (p Plan) returning(ctx context.Context, c Changes) ([]string, map[string]target, error) {
	deleted, _ := p.wanted(ctx, c.Deleted)
	for _, name := range slices.Sorted(maps.Keys(deleted)) {
		fmt.Fprintln(os.Stderr, "[rlock] the job deleted a file, kept here:", printable(deleted[name].path()))
	}
	var failed error
	changed := c.Changed
	for _, t := range p.bundle.trees {
		if slices.Contains(c.Unchecked, t.at) {
			failed = errors.Join(failed, notChecked(t, errors.New("the check on "+p.Host+" failed")))
			changed = slices.DeleteFunc(slices.Clone(changed), func(name string) bool {
				o, _, ok := p.bundle.owner(name)
				return ok && o.at == t.at
			})
		}
	}
	wanted, err := p.wanted(ctx, changed)
	failed = errors.Join(failed, err)
	var odd, shared []string
	for _, name := range changed {
		if !wellFormed(name) {
			odd = append(odd, name)
		} else if _, ok := wanted[name]; !ok && p.bundle.sharedByAll(name) {
			shared = append(shared, strings.TrimPrefix(name, outsideDir))
		}
	}
	leftOut(odd, oddName)
	leftOut(shared, forAll)
	if len(wanted) > maxReturned {
		return nil, nil, errors.Join(failed, fmt.Errorf("the job changed %d files, too many to copy back", len(wanted)))
	}
	return slices.Sorted(maps.Keys(wanted)), wanted, failed
}

func notChecked(t tree, err error) error {
	return fmt.Errorf("no files of %s were copied back, because Git could not tell which ones it ignores: %w", t.root, err)
}

func wellFormed(name string) bool {
	return name == path.Clean(name) && filepath.IsLocal(name) && !strings.ContainsFunc(name, func(r rune) bool {
		return r == 0 || r == '\n' || r == '\r' || unicode.Is(unicode.Cf, r)
	})
}

func (p Plan) wanted(ctx context.Context, names []string) (map[string]target, error) {
	wanted := map[string]target{}
	perTree := map[string][]string{}
	environments := p.bundle.createdEnvironments(names)
	for _, name := range names {
		if !wellFormed(name) {
			continue
		}
		if slices.ContainsFunc(environments, func(dir string) bool { return within(name, dir) }) {
			continue
		}
		t, rel, inside := p.bundle.owner(name)
		if !inside {
			if to, ok := p.bundle.outside(name); ok {
				wanted[name] = to
			}
			continue
		}
		to := target{root: t.root, rel: rel}
		if p.bundle.stays(t.project, rel) || p.bundle.elsewhere(to.path(), t) || slices.Contains(t.project.Exclude, rel) || t.at == sourceDir && covers(p.Project.Artifacts, rel) {
			continue
		}
		if instructs(rel) {
			to.held = "rlock does not change files that tell an agent or an editor what to do"
		} else if covers(t.project.Exclude, rel) {
			continue
		}
		wanted[name] = to
		if at, err := openFolder(t.root, path.Dir(rel), false); err == nil {
			at.Close()
		} else if !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		perTree[t.root] = append(perTree[t.root], name)
	}
	var failed error
	for _, t := range p.bundle.trees {
		ignored, err := t.ignored(ctx, perTree[t.root])
		if err != nil {
			failed = errors.Join(failed, notChecked(t, err))
			maps.DeleteFunc(wanted, func(_ string, to target) bool { return !to.outside && to.root == t.root })
		}
		for rel := range ignored {
			delete(wanted, t.at+"/"+rel)
		}
	}
	return wanted, failed
}

func (p Plan) local(name string) string {
	if t, rel, ok := p.bundle.owner(name); ok {
		return filepath.Join(t.root, rel)
	}
	return "/" + strings.TrimPrefix(name, outsideDir+"/")
}

func (b *bundle) owner(name string) (tree, string, bool) {
	var best tree
	for _, t := range b.trees {
		if strings.HasPrefix(name, t.at+"/") && len(t.at) > len(best.at) {
			best = t
		}
	}
	return best, strings.TrimPrefix(name, best.at+"/"), best.root != ""
}

func covers(folders []string, name string) bool {
	return slices.ContainsFunc(folders, func(dir string) bool { return within(folded(name), folded(dir)) })
}

func (b *bundle) stays(project Project, rel string) bool {
	return excluded(folded(rel), nil) || b.skips(project, rel) || b.cfg.MLSync && (secret(folded(rel)) || builtByPython(folded(rel)) && !slices.Contains(project.Include, rel))
}

func (b *bundle) elsewhere(dst string, t tree) bool {
	var best tree
	for _, other := range b.trees {
		if covers([]string{canonical(other.root)}, canonical(dst)) && len(other.root) > len(best.root) {
			best = other
		}
	}
	return best.root != t.root
}

func (b *bundle) outside(name string) (target, bool) {
	rest, ok := strings.CutPrefix(name, outsideDir+"/")
	dst := "/" + rest
	if !ok || excluded(folded(rest), nil) || b.elsewhere(dst, tree{}) {
		return target{}, false
	}
	root := ""
	for _, p := range b.shared {
		at := p
		if dst == p {
			at = path.Dir(p)
		}
		if within(dst, p) && !b.broad(p) && !sharedByAll.MatchString(p) && len(at) > len(root) {
			root = at
		}
	}
	if _, named := b.extras[dst]; named && root == "" {
		root = path.Dir(dst)
	}
	if root == "" {
		return target{}, false
	}
	to := target{root: root, rel: strings.TrimPrefix(strings.TrimPrefix(dst, root), "/"), outside: true}
	switch {
	case instructs(dst):
		to.held = "rlock does not change files that tell an agent or an editor what to do"
	case b.omits(dst) || b.omits(folded(dst)):
		return target{}, false
	case throughLink(root):
		to.held = "rlock does not write through a link"
	case hiddenAtHome(dst):
		to.held = "rlock does not change hidden files in your home folder"
	}
	return to, true
}

func (b *bundle) sharedByAll(name string) bool {
	rest, ok := strings.CutPrefix(name, outsideDir+"/")
	return ok && slices.ContainsFunc(b.shared, func(dir string) bool {
		return within("/"+rest, dir) && (b.broad(dir) || sharedByAll.MatchString(dir))
	})
}

func (t tree) ignored(ctx context.Context, names []string, env ...string) (map[string]bool, error) {
	ignored := map[string]bool{}
	if len(names) == 0 {
		return ignored, nil
	}
	var in bytes.Buffer
	for _, name := range names {
		in.WriteString("./" + strings.TrimPrefix(name, t.at+"/") + "\x00")
	}
	cmd := exec.CommandContext(ctx, "git", "-C", t.root, "check-ignore", "-z", "--stdin")
	cmd.Env = append(cmd.Environ(), env...)
	cmd.Stdin = &in
	out, err := cmd.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 {
		err = nil
	}
	if err != nil {
		return nil, errors.New(printable(explained(err).Error()))
	}
	for raw := range bytes.SplitSeq(out, []byte{0}) {
		if len(raw) > 0 {
			ignored[strings.TrimPrefix(string(raw), "./")] = true
		}
	}
	return ignored, nil
}
