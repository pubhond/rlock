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
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	changesFile = "changes"
	maxReturned = 5000
)

type stamp struct {
	size int64
	mod  time.Time
	mode fs.FileMode
}

type Changes struct {
	Changed []string
	Deleted []string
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
		return err
	}
	defer os.RemoveAll(scratch)
	if out, err := exec.Command("git", "init", "-q", scratch).CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
	}
	drop := map[string]bool{}
	for _, t := range b.trees {
		for rel := range t.ignored(context.Background(), created[t.at], "GIT_DIR="+filepath.Join(scratch, ".git"), "GIT_WORK_TREE="+t.root) {
			drop[t.at+"/"+rel] = true
		}
	}
	c.Changed = slices.DeleteFunc(c.Changed, func(name string) bool { return drop[name] })
	return nil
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
	names, wanted, err := p.returning(ctx, c)
	if err != nil || len(names) == 0 {
		return err
	}
	staging, err := p.returnDir(id)
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	list := filepath.Join(staging, "list")
	if err := os.WriteFile(list, []byte(strings.Join(names, "\n")+"\n"), 0600); err != nil {
		return err
	}
	files := filepath.Join(staging, "files")
	if err := os.Mkdir(files, 0700); err != nil {
		return err
	}
	pull := exec.CommandContext(ctx, "rsync", "-rltz", "--files-from="+list, "-e", "ssh "+sshOptions, p.Host+":"+workspace(id)+"/", files+"/")
	pull.Stderr = os.Stderr
	if err := pull.Run(); err != nil {
		return fmt.Errorf("copy changed files: %w", err)
	}
	return p.putBack(names, wanted, files, shipped, job, func() (string, error) {
		dir, err := artifactDir(p.Root, id)
		return filepath.Join(dir, "returned"), err
	})
}

func (p Plan) returning(ctx context.Context, c Changes) ([]string, map[string]string, error) {
	for name := range p.wanted(ctx, c.Deleted) {
		fmt.Fprintln(os.Stderr, "[rlock] the job deleted a file, kept here:", p.local(name))
	}
	wanted := p.wanted(ctx, c.Changed)
	if len(wanted) > maxReturned {
		return nil, nil, fmt.Errorf("the job changed %d files, too many to copy back", len(wanted))
	}
	return slices.Sorted(maps.Keys(wanted)), wanted, nil
}

func (p Plan) putBack(names []string, wanted map[string]string, files, shipped, job string, keep func() (string, error)) error {
	updated := 0
	for _, name := range names {
		changed, err := p.replace(filepath.Join(files, name), filepath.Join(shipped, name), wanted[name], job)
		if err != nil {
			dir, e := keep()
			if e != nil {
				return errors.Join(err, e)
			}
			kept := filepath.Join(dir, name)
			if e := errors.Join(os.MkdirAll(filepath.Dir(kept), 0700), p.keep(filepath.Join(files, name), kept)); e != nil {
				return errors.Join(err, e)
			}
			fmt.Fprintf(os.Stderr, "[rlock] left %s alone: %v. The version from %s is in %s\n", wanted[name], err, p.Host, kept)
			continue
		}
		if changed {
			updated++
		}
	}
	if updated > 0 {
		fmt.Fprintf(os.Stderr, "[rlock] copied %d changed file(s) back from %s\n", updated, p.Host)
	}
	return nil
}

func (p Plan) wanted(ctx context.Context, names []string) map[string]string {
	wanted := map[string]string{}
	perTree := map[string][]string{}
	environments := p.bundle.createdEnvironments(names)
	for _, name := range names {
		if strings.ContainsAny(name, "\n\r") || !filepath.IsLocal(name) {
			continue
		}
		if slices.ContainsFunc(environments, func(dir string) bool { return within(name, dir) }) {
			continue
		}
		t, rel, inside := p.bundle.owner(name)
		if !inside {
			if dst := p.local(name); p.bundle.returns(dst) && !(p.bundle.extras[dst] != nil && isScript(dst)) {
				wanted[name] = dst
			}
			continue
		}
		if excluded(rel, t.project.Exclude) || p.bundle.skips(t.project, rel) || t.at == sourceDir && slices.ContainsFunc(p.Project.Artifacts, func(a string) bool { return rel == a || strings.HasPrefix(rel, a+"/") }) {
			continue
		}
		perTree[t.root] = append(perTree[t.root], name)
	}
	for _, t := range p.bundle.trees {
		list := perTree[t.root]
		ignored := t.ignored(ctx, list)
		for _, name := range list {
			if rel := strings.TrimPrefix(name, t.at+"/"); !ignored[rel] {
				wanted[name] = filepath.Join(t.root, rel)
			}
		}
	}
	return wanted
}

func (p Plan) local(name string) string {
	if t, rel, ok := p.bundle.owner(name); ok {
		return filepath.Join(t.root, rel)
	}
	return "/" + strings.TrimPrefix(name, outsideDir+"/")
}

func (p Plan) replace(from, shipped, dst, job string) (bool, error) {
	if p.bundle.cfg.MLSync {
		return p.replaceStreamed(from, shipped, dst, job)
	}
	data, err := os.ReadFile(from)
	if err != nil {
		return false, err
	}
	if !slices.Contains(data, 0) {
		data = []byte(p.bundle.restore(string(data), job))
	}
	info, err := os.Stat(from)
	if err != nil {
		return false, err
	}
	mode := info.Mode().Perm() | 0600
	if now, err := os.Lstat(dst); err == nil {
		if !now.Mode().IsRegular() {
			return false, errors.New("not a regular file here")
		}
		current, err := os.ReadFile(dst)
		if err != nil {
			return false, err
		}
		if bytes.Equal(current, data) {
			return false, nil
		}
		sent, err := os.ReadFile(shipped)
		if err != nil || !bytes.Equal(current, sent) {
			return false, errors.New("changed here while the job ran")
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".rlock-")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Chmod(mode), tmp.Close()); err != nil {
		return false, err
	}
	return true, os.Rename(tmp.Name(), dst)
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

func (b *bundle) returns(dst string) bool {
	if excluded(strings.TrimPrefix(dst, "/"), nil) || b.omits(dst) {
		return false
	}
	if _, ok := b.extras[dst]; ok {
		return true
	}
	return slices.ContainsFunc(b.shared, func(p string) bool {
		if strings.HasPrefix(p, "/Users") && b.broad(p) {
			return false
		}
		return dst == p || strings.HasPrefix(dst, p+"/")
	})
}

func (t tree) ignored(ctx context.Context, names []string, env ...string) map[string]bool {
	ignored := map[string]bool{}
	if len(names) == 0 {
		return ignored
	}
	var in bytes.Buffer
	for _, name := range names {
		in.WriteString(strings.TrimPrefix(name, t.at+"/") + "\x00")
	}
	cmd := exec.CommandContext(ctx, "git", "-C", t.root, "check-ignore", "-z", "--stdin")
	cmd.Env = append(cmd.Environ(), env...)
	cmd.Stdin = &in
	out, _ := cmd.Output()
	for raw := range bytes.SplitSeq(out, []byte{0}) {
		if len(raw) > 0 {
			ignored[string(raw)] = true
		}
	}
	return ignored
}
