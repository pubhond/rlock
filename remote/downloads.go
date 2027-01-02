package remote

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// CacheFolder finds the folder that a job of the project sees as /cache/<to>.
// The first part of to is the name of a cache in worker.json.
func CacheFolder(home, project, to string) (cache, folder string, err error) {
	to = filepath.Clean(to)
	name, rest, _ := strings.Cut(filepath.ToSlash(to), "/")
	if !filepath.IsLocal(to) || !validName.MatchString(name) {
		return "", "", fmt.Errorf("%q is not a folder in a cache, such as data/my-set", to)
	}
	settings, err := workerSettings(home, project)
	if err != nil {
		return "", "", err
	}
	if settings[cacheSetting+name] == "" {
		return "", "", fmt.Errorf("this machine has no cache %q for %s, only: %s", name, project, strings.Join(named(settings, cacheSetting), ", "))
	}
	from := cacheDir(home, settings[cacheSetting+name])
	if _, err := os.Stat(from); err != nil {
		return "", "", fmt.Errorf("cache %s: %w", name, err)
	}
	return from, filepath.Join(from, filepath.FromSlash(rest)), nil
}

func CacheOf(home, dir string) (string, error) {
	all, err := readSettings(home)
	if err != nil {
		return "", err
	}
	for _, settings := range all {
		for _, name := range named(settings, cacheSetting) {
			from := cacheDir(home, settings[cacheSetting+name])
			if rel, err := filepath.Rel(from, dir); err == nil && filepath.IsLocal(rel) {
				return from, nil
			}
			cache, err := os.Stat(from)
			if err != nil {
				continue
			}
			for at := dir; at != filepath.Dir(at); at = filepath.Dir(at) {
				if info, err := os.Stat(at); err == nil && os.SameFile(info, cache) {
					return at, nil
				}
			}
		}
	}
	return "", nil
}

func cacheDir(home, setting string) string {
	if in, ok := strings.CutPrefix(setting, "~/"); ok {
		return filepath.Join(home, in)
	}
	return filepath.Clean(setting)
}

// Downloader is the machine named in remote.json, used to download there.
type Downloader struct{ plan Plan }

func NewDownloader(path string) (Downloader, error) {
	cfg, err := readConfig(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && cfg.Host == "" {
		return Downloader{}, errors.New("-pc needs a remote.json with a \"host\"")
	}
	return Downloader{Plan{Host: cfg.Host, UserBinary: cfg.UserBinary}}, err
}

func (d Downloader) Host() string { return d.plan.Host }

// ServeCommand runs the receiving side of a command that streams its work over
// stdin and reports over stdout, on the machine named in remote.json.
func (d Downloader) ServeCommand(ctx context.Context, words ...string) *exec.Cmd {
	args := append(strings.Fields(sshOptions), d.plan.Host, d.plan.binary())
	args = append(args, words...)
	return exec.CommandContext(ctx, "ssh", args...)
}

// Command runs the download receiving side. All it needs to know goes through
// stdin, never through a shell.
func (d Downloader) Command(ctx context.Context) *exec.Cmd {
	return d.ServeCommand(ctx, "download", "-serve")
}

// Await waits until the machine answers again.
func (d Downloader) Await(ctx context.Context) bool {
	return Reconnect{Every: reconnectEvery, Patience: 12 * reconnectPatience}.Await(ctx, d.plan.Reachable)
}

// ConnectionLost tells a broken connection from an answer of the other side.
func ConnectionLost(err error) bool {
	failed, ok := errors.AsType[*exec.ExitError](err)
	return ok && failed.ExitCode() == sshFailed
}
