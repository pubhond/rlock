package remote

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	gitStores = ".cache/rlock/git/objects/repos"
	gitConfig = "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\ttrustctime = false\n\tcheckStat = minimal\n"
)

var (
	commitName   = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	storeObjects = regexp.MustCompile(`^[0-9a-f]{16}/objects$`)
)

func (b *bundle) shipGit(ctx context.Context, host, dst, job string) error {
	if !b.git || len(b.trees) == 0 {
		return nil
	}
	var repos []string
	for _, t := range b.trees {
		repo, err := t.run(ctx, nil, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return fmt.Errorf("git history of %s: %w", t.root, err)
		}
		repos = append(repos, repo)
	}
	slices.Sort(repos)
	sum := sha256.Sum256([]byte(strings.Join(slices.Compact(repos), "\n")))
	store := fmt.Sprintf("%s/%x", gitStores, sum[:8])
	args := append(strings.Fields(sshOptions), host, "git", "init", "--quiet", "--bare", store)
	if out, err := exec.CommandContext(ctx, "ssh", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("git cache on %s: %w: %s", host, err, bytes.TrimSpace(out))
	}
	objects := path.Join(job, "..", "..", strings.TrimPrefix(store, ".cache/rlock/"), "objects")
	for _, t := range b.trees {
		if err := t.shipGit(ctx, host, filepath.Join(dst, t.at), objects, b.text.String()); err != nil {
			return fmt.Errorf("git history of %s: %w", t.root, err)
		}
	}
	return nil
}

func (t tree) shipGit(ctx context.Context, host, at, objects, text string) error {
	dir := filepath.Join(at, ".git")
	scratch, err := os.MkdirTemp("", "rlock-git-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	if err := errors.Join(os.MkdirAll(filepath.Join(dir, "objects", "info"), 0700), os.MkdirAll(filepath.Join(dir, "refs"), 0700)); err != nil {
		return err
	}
	paths, err := t.run(ctx, nil, nil, "rev-parse", "--path-format=absolute", "--git-path", "index", "--git-path", "objects")
	if err != nil {
		return err
	}
	index, store, _ := strings.Cut(paths, "\n")
	if err := copyFile(index, filepath.Join(dir, "index")); err != nil {
		return err
	}
	env := []string{
		"GIT_INDEX_FILE=" + filepath.Join(dir, "index"),
		"GIT_OBJECT_DIRECTORY=" + scratch,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + store,
		"GIT_AUTHOR_NAME=rlock", "GIT_AUTHOR_EMAIL=rlock@localhost",
		"GIT_COMMITTER_NAME=rlock", "GIT_COMMITTER_EMAIL=rlock@localhost",
		"GIT_SSH_COMMAND=ssh " + sshOptions,
	}
	tracked, err := t.run(ctx, env, nil, "ls-files", "-z")
	if err != nil {
		return err
	}
	var secrets bytes.Buffer
	for name := range strings.SplitSeq(tracked, "\x00") {
		if secret(name) {
			secrets.WriteString(name + "\x00")
		}
	}
	if secrets.Len() > 0 {
		if _, err := t.run(ctx, env, &secrets, "--literal-pathspecs", "reset", "--quiet", "--pathspec-from-file=-", "--pathspec-file-nul", "HEAD"); err != nil {
			return err
		}
		if tracked, err = t.run(ctx, env, nil, "ls-files", "-z"); err != nil {
			return err
		}
	}
	var withheld bytes.Buffer
	for name := range strings.SplitSeq(tracked, "\x00") {
		if name == "" {
			continue
		}
		_, here := os.Lstat(filepath.Join(t.root, name))
		if _, sent := os.Lstat(filepath.Join(at, name)); sent != nil && here == nil {
			withheld.WriteString(name + "\x00")
		}
	}
	if _, err := t.run(ctx, env, &withheld, "update-index", "--skip-worktree", "-z", "--stdin"); err != nil {
		return err
	}
	head, err := t.run(ctx, env, nil, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	staged, err := t.run(ctx, env, nil, "write-tree")
	if err != nil {
		return err
	}
	if staged, err = t.run(ctx, env, nil, "commit-tree", staged, "-m", "staged"); err != nil {
		return err
	}
	branch, _ := t.run(ctx, env, nil, "symbolic-ref", "--quiet", "HEAD")
	listed, err := t.run(ctx, env, nil, "for-each-ref", "--format=%(objectname) %(refname) %(refname:short)")
	if err != nil {
		return err
	}
	needed := map[string]struct{}{}
	var refs strings.Builder
	for line := range strings.SplitSeq(listed, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && (fields[1] == branch || strings.Contains(text, fields[2])) {
			needed[fields[0]] = struct{}{}
			refs.WriteString(fields[0] + " " + fields[1] + "\n")
		}
	}
	for _, name := range commitName.FindAllString(text, -1) {
		if commit, err := t.run(ctx, env, nil, "rev-parse", "--verify", "--quiet", name+"^{commit}"); err == nil {
			needed[commit] = struct{}{}
		}
	}
	space := fmt.Sprintf("refs/rlock/%x/", sha256.Sum256([]byte(t.root)))
	push := []string{"-c", "push.followTags=false", "-c", "push.gpgSign=false", "-c", "push.recurseSubmodules=no", "push", "--quiet", "--no-verify", host + ":" + path.Dir(objects), "+" + head + ":" + space + "head", "+" + staged + ":" + space + "staged"}
	for commit := range needed {
		push = append(push, "+"+commit+":"+space+commit)
	}
	if _, err := t.run(ctx, env, nil, push...); err != nil {
		return err
	}
	current := head
	if branch != "" {
		current = "ref: " + branch
	}
	for name, data := range map[string]string{
		"HEAD":                    current + "\n",
		"config":                  gitConfig,
		"packed-refs":             refs.String(),
		"objects/info/alternates": objects + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			return err
		}
	}
	return nil
}

func ownObjects(home, listed string) string {
	rel, err := filepath.Rel(filepath.Join(home, gitStores), listed)
	if err != nil || !storeObjects.MatchString(filepath.ToSlash(rel)) || !isDir(listed) {
		return ""
	}
	return listed
}

func (t tree) run(ctx context.Context, env []string, in *bytes.Buffer, args ...string) (string, error) {
	base := []string{"-C", t.root, "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "core.splitIndex=false"}
	cmd := exec.CommandContext(ctx, "git", append(base, args...)...)
	cmd.Env = append(cmd.Environ(), env...)
	if in != nil {
		cmd.Stdin = in
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New(cmp.Or(strings.TrimSpace(stderr.String()), err.Error()))
	}
	return strings.TrimSpace(string(out)), nil
}
