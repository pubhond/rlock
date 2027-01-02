package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

var secretNames = map[string]bool{".ssh": true, ".aws": true, ".npmrc": true, ".netrc": true, "credentials.yaml": true, "credentials.json": true, "id_rsa": true, "id_ed25519": true, ".env": true, ".git-credentials": true, ".pypirc": true, ".gnupg": true, ".kube": true, ".huggingface": true, ".credentials.json": true, ".vault-token": true, ".dockercfg": true, ".dockerconfigjson": true, "application_default_credentials.json": true, "id_ecdsa": true, "id_dsa": true, "id_ed25519_sk": true, "id_ecdsa_sk": true, ".pgpass": true}

func (p Project) Snapshot(ctx context.Context, root, dst string) error {
	return p.snapshot(ctx, root, dst, func(string) bool { return false })
}

func (p Project) snapshot(ctx context.Context, root, dst string, skip func(string) bool) error {
	cmd := exec.CommandContext(ctx, "git", "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	names, err := cmd.Output()
	if err != nil {
		return err
	}
	src, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer src.Close()
	for raw := range bytes.SplitSeq(names, []byte{0}) {
		name := string(raw)
		excludes := p.Exclude
		if slices.Contains(p.Include, name) {
			excludes = nil
		}
		if name == "" || excluded(name, excludes) || skip(name) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := copyEntry(src, name, dst); err != nil {
			return fmt.Errorf("snapshot %s: %w", name, err)
		}
	}
	return nil
}

func excluded(name string, excludes []string) bool {
	for _, path := range excludes {
		if name == path || strings.HasPrefix(name, path+"/") {
			return true
		}
	}
	for part := range strings.SplitSeq(strings.ToLower(name), "/") {
		switch part {
		case ".git", ".rlock-artifacts", "node_modules":
			return true
		}
	}
	return secret(name)
}

func secret(name string) bool {
	name = strings.ToLower(strings.TrimPrefix(name, "/"))
	if strings.HasSuffix("/"+name, "/.docker/config.json") {
		return true
	}
	for part := range strings.SplitSeq(name, "/") {
		if secretNames[part] || strings.HasPrefix(part, ".env.") && part != ".env.example" || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") || strings.HasSuffix(part, ".p12") {
			return true
		}
	}
	return false
}

func copyEntry(src *os.Root, name, dst string) error {
	if !filepath.IsLocal(name) {
		return errors.New("invalid path")
	}
	info, err := src.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	out := filepath.Join(dst, name)
	if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := src.Readlink(name)
		if err != nil {
			return err
		}
		if filepath.IsAbs(target) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), target)) {
			return errors.New("symlink leaves workspace")
		}
		return os.Symlink(target, out)
	}
	if !info.Mode().IsRegular() {
		return errors.New("unsupported file or submodule")
	}
	in, err := src.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(f, in)
	return errors.Join(err, f.Close(), os.Chtimes(out, info.ModTime(), info.ModTime()))
}

func CopyInputs(dir, dst string) error {
	full, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if full, err = filepath.EvalSymlinks(full); err != nil {
		return err
	}
	src, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer src.Close()
	return filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if excluded(name, nil) || secret(filepath.Join(full, name)) || entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing EC2 input %q", name)
		}
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(dst, name), 0700)
		}
		return copyEntry(src, name, dst)
	})
}
