package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	inWorkspace = "/workspace"
	inArtifacts = "/artifacts"
	queryTime   = 45 * time.Second
)

// Container describes the container of a job. args are the arguments as the
// worker got them, with the paths of this machine. A job without an ID runs on
// the machine it was typed on, in the checkout itself.
func (j Job) Container(id string, args []string) (ContainerRun, error) {
	c := ContainerRun{
		ID: id, Project: j.Project, Image: j.Image, Engine: j.Engine, ShmSize: j.ShmSize,
		CacheMounts: j.Caches, Args: args, Env: map[string]string{},
	}
	if j.ID == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return c, err
		}
		if c.Workspace = gitRoot(cwd); c.Workspace == "" {
			c.Workspace = cwd
		}
		c.Same = []string{c.Workspace}
		if c.Cwd, err = filepath.Rel(c.Workspace, cwd); err != nil {
			return c, err
		}
		maps.Copy(c.Env, j.Vars)
		return c, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return c, err
	}
	dir := filepath.Join(home, workspace(j.ID))
	if c.Cwd, err = filepath.Rel(sourceDir, j.Cwd); err != nil || !filepath.IsLocal(c.Cwd) {
		return c, errors.New("a container job must be sent from a folder inside its project")
	}
	c.Workspace, c.Artifacts = filepath.Join(dir, sourceDir), filepath.Join(dir, artifactsName)
	for _, top := range []string{sourceDir, outsideDir} {
		if at := filepath.Join(dir, top); isDir(at) {
			c.Same = append(c.Same, at)
		}
	}
	if listed, err := os.ReadFile(filepath.Join(c.Workspace, ".git", "objects", "info", "alternates")); err == nil {
		if c.History = ownObjects(home, strings.TrimSpace(string(listed))); c.History == "" {
			fmt.Fprintln(os.Stderr, "[rlock] the Git history of this job cannot be used, so Git commands in the container fail. Update rlock on both machines to the same version.")
		}
	}
	maps.Copy(c.Env, map[string]string{
		"RLOCK_SOURCE": inWorkspace, "RLOCK_ARTIFACTS": inArtifacts, "RLOCK_BRANCH": j.Branch, "RLOCK_COMMIT": j.Commit,
	})
	maps.Copy(c.Env, j.Env)
	maps.Copy(c.Env, j.Vars)
	return c, nil
}

// JobDiskFree is the space left where jobs are kept, in bytes.
func JobDiskFree() (uint64, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return 0, err
	}
	return jobDiskFree(home)
}

// Ask runs an rlock command that prints JSON on the configured host.
func Ask(ctx context.Context, configPath string, answer any, words ...string) (string, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return "", err
	}
	var cfg struct {
		Host       string `json:"host"`
		UserBinary bool   `json:"user_binary"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return "", err
	}
	if err := checkHost(cfg.Host); err != nil {
		return "", err
	}
	if err := safeWords(words); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, queryTime)
	defer cancel()
	args := append(strings.Fields(sshOptions), cfg.Host, Plan{UserBinary: cfg.UserBinary}.binary())
	out, err := exec.CommandContext(ctx, "ssh", append(args, words...)...).Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if exit.ExitCode() == sshFailed {
			return cfg.Host, fmt.Errorf("%s: %w", cfg.Host, ErrUnavailable)
		}
		said := strings.TrimPrefix(strings.TrimSpace(string(exit.Stderr)), "[rlock] ")
		return cfg.Host, fmt.Errorf("%s: %w: %s", cfg.Host, err, said)
	}
	if err != nil {
		return cfg.Host, fmt.Errorf("%s: %w", cfg.Host, err)
	}
	return cfg.Host, json.Unmarshal(out, answer)
}
