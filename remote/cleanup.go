package remote

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	cleanupEvery   = 24 * time.Hour
	cleanupOverdue = 36 * time.Hour
	keepJobs       = 3 * 24 * time.Hour
	keepContainers = 24 * time.Hour
	uploadTime     = time.Hour
	diskLimit      = 60 << 30
	keepVolumes    = 24 * time.Hour
	trimEvery      = time.Hour
	dockerEvery    = time.Hour
	keepBuilds     = 6 * time.Hour
	buildLimit     = 20 << 30
	buildsDir      = ".cache/go-build"
	trashDir       = ".cache/rlock/trash"
	lastCleanup    = ".cache/rlock/cleanup"
	lastTrim       = ".cache/rlock/trimmed"
	lastDocker     = ".cache/rlock/docker"
	unnamedVolume  = "com.docker.volume.anonymous"
)

var (
	ErrBusy     = errors.New("jobs are running or waiting, nothing was removed")
	downloads   = []string{"go/pkg/mod", ".npm", ".cache/rlock/npm-v1"}
	idleStates  = []string{"created", "exited", "dead"}
	keepsItself = []string{"always", "unless-stopped"}
)

type Cleanup struct {
	Home   string
	Docker string
	Keep   []string
	Used   int64
	Limit  int64
	Builds int64
	Now    time.Time

	Engine  string
	UV      string
	UVLimit int64
	// KeepLabels mark what the cleanup with a chosen engine leaves alone.
	KeepLabels []string
}

type Leftover struct {
	Name    string
	Why     string
	Bytes   int64
	path    string
	command []string
	entries []string
	shared  bool
	clear   func() error
}

type container struct {
	ID      string `json:"Id"`
	Name    string
	Image   string
	Created time.Time
	State   struct {
		Status     string
		FinishedAt time.Time
	}
	HostConfig struct {
		RestartPolicy struct{ Name string }
	}
	Mounts          []struct{ Source string }
	NetworkSettings struct {
		Networks map[string]struct{}
	}
	Config  struct{ Labels map[string]string }
	IsInfra bool
	spared  bool
}

type network struct {
	ID      string `json:"Id"`
	Name    string
	Created time.Time
	Labels  map[string]string
}

type image struct {
	ID      string `json:"Id"`
	Size    int64
	Created string
	Config  struct{ Labels map[string]string }
}

type volume struct {
	Name      string
	CreatedAt time.Time
	Labels    map[string]string
	Anonymous bool
}

func NewCleanup(home string) (Cleanup, bool, error) {
	settings, err := workerSettings(home, "")
	if err != nil {
		return Cleanup{}, false, err
	}
	if settings == nil {
		return Cleanup{}, false, errors.New("this machine has no worker.json, so it runs no jobs for others and there is nothing to clean")
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(home, &disk); err != nil {
		return Cleanup{}, false, err
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		docker = ""
	}
	c := Cleanup{
		Home:   home,
		Docker: docker,
		Keep:   strings.Split(settings["RLOCK_CLEANUP_KEEP"], ","),
		Used:   int64(disk.Blocks-disk.Bfree) * int64(disk.Bsize),
		Limit:  diskLimit,
		Builds: buildLimit,
		Now:    time.Now(),
	}
	return c, settings["RLOCK_CLEANUP"] == "daily", c.configure(settings)
}

func (l Leftover) String() string {
	text := l.Name + ": " + l.Why
	if l.Bytes > 0 {
		text += ", " + size(l.Bytes)
	}
	return text
}

func (c Cleanup) Find(ctx context.Context) ([]Leftover, error) {
	containers, err := inspect[container](ctx, c, []string{"ps", "-aq", "--no-trunc"}, "container")
	if err != nil {
		return nil, err
	}
	found, err := c.jobs(containers)
	if err != nil {
		return nil, err
	}
	idle, err := c.idle(ctx, containers)
	if err != nil {
		return nil, err
	}
	volumes, err := c.volumes(ctx)
	if err != nil {
		return nil, err
	}
	return slices.Concat(found, idle, volumes, c.caches(), c.builds(), c.uv(containers)), nil
}

func (c Cleanup) Apply(ctx context.Context, say func(string)) error {
	return c.apply(ctx, say, false)
}

func (c Cleanup) apply(ctx context.Context, say func(string), overdue bool) error {
	busy := c.busy()
	if busy && !overdue {
		return ErrBusy
	}
	trash := filepath.Join(c.Home, trashDir)
	if err := discard(trash); err != nil {
		say("could not empty the trash of an earlier cleanup: " + err.Error())
	}
	found, err := c.Find(ctx)
	if err != nil {
		return err
	}
	if busy {
		found = slices.DeleteFunc(found, func(l Leftover) bool { return l.shared })
	}
	say("cleanup done, " + size(c.removeAll(ctx, trash, found, say)) + " freed")
	return nil
}

func (c Cleanup) removeAll(ctx context.Context, trash string, found []Leftover, say func(string)) int64 {
	var freed int64
	for _, l := range found {
		if err := c.remove(ctx, trash, l); err != nil {
			say(fmt.Sprintf("could not remove %s: %v", l.Name, err))
			continue
		}
		freed += l.Bytes
		say("removed " + l.String())
	}
	return freed
}

func (c Cleanup) Daily(ctx context.Context, say func(string)) error {
	return errors.Join(
		c.once(lastTrim, trimEvery, func(time.Duration) error { return c.trim(ctx, say) }),
		c.once(lastDocker, dockerEvery, func(time.Duration) error { return c.tidyDocker(ctx, say) }),
		c.once(lastCleanup, cleanupEvery, func(since time.Duration) error { return c.apply(ctx, say, since > cleanupOverdue) }),
	)
}

func (c Cleanup) trim(ctx context.Context, say func(string)) error {
	volumes, err := c.volumes(ctx)
	c.removeAll(ctx, "", slices.Concat(c.builds(), volumes), say)
	return err
}

func (c Cleanup) tidyDocker(ctx context.Context, say func(string)) error {
	if c.busy() {
		return ErrBusy
	}
	containers, err := inspect[container](ctx, c, []string{"ps", "-aq", "--no-trunc"}, "container")
	if err != nil {
		return err
	}
	idle, err := c.idle(ctx, containers)
	c.removeAll(ctx, "", idle, say)
	return err
}

func (c Cleanup) once(marker string, every time.Duration, do func(since time.Duration) error) error {
	f, err := os.OpenFile(filepath.Join(c.Home, marker), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	last, _ := time.Parse(time.RFC3339, string(data))
	since := c.Now.Sub(last)
	if since < every {
		return nil
	}
	err = do(since)
	if errors.Is(err, ErrBusy) {
		return nil
	}
	if e := f.Truncate(0); e != nil {
		return errors.Join(err, e)
	}
	_, e := f.WriteAt([]byte(c.Now.Format(time.RFC3339)), 0)
	return errors.Join(err, e)
}

func (c Cleanup) jobDirs() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(c.Home, filepath.Dir(workspace("x"))))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && validID.MatchString(e.Name()) {
			dirs = append(dirs, filepath.Join(c.Home, workspace(e.Name())))
		}
	}
	return dirs, nil
}

func (c Cleanup) busy() bool {
	dirs, err := c.jobDirs()
	if err != nil {
		return true
	}
	return slices.ContainsFunc(dirs, func(dir string) bool {
		if running(filepath.Join(dir, "pid")) {
			return true
		}
		_, pid := os.Stat(filepath.Join(dir, "pid"))
		_, result := os.Stat(filepath.Join(dir, "result"))
		return pid != nil && result != nil && c.Now.Sub(touched(dir)) < uploadTime
	})
}

func (c Cleanup) jobs(containers []container) ([]Leftover, error) {
	dirs, err := c.jobDirs()
	if err != nil {
		return nil, err
	}
	var found []Leftover
	for _, dir := range dirs {
		age := c.Now.Sub(touched(dir))
		if age < keepJobs || running(filepath.Join(dir, "pid")) || occupied(dir) || mounted(dir, containers) {
			continue
		}
		found = append(found, Leftover{Name: "job folder " + filepath.Base(dir), Why: "unused for " + days(age), Bytes: diskUse(dir), path: dir})
	}
	return found, nil
}

func (c Cleanup) stopped(containers []container) (stale []Leftover, kept []container) {
	for _, ct := range containers {
		name := strings.TrimPrefix(ct.Name, "/")
		since := ct.State.FinishedAt
		if since.Before(ct.Created) {
			since = ct.Created
		}
		age := c.Now.Sub(since)
		if !slices.Contains(idleStates, ct.State.Status) || slices.Contains(keepsItself, ct.HostConfig.RestartPolicy.Name) || slices.Contains(c.Keep, name) || ct.spared || age < keepContainers {
			kept = append(kept, ct)
			continue
		}
		stale = append(stale, Leftover{Name: "container " + name, Why: "stopped for " + days(age), command: []string{"rm", ct.ID}})
	}
	return stale, kept
}

func (c Cleanup) idle(ctx context.Context, containers []container) ([]Leftover, error) {
	stale, kept := c.stopped(containers)
	unused, err := c.unused(ctx, kept)
	return slices.Concat(stale, unused), err
}

func (c Cleanup) volumes(ctx context.Context) ([]Leftover, error) {
	all, err := inspect[volume](ctx, c, []string{"volume", "ls", "-q", "--filter", "dangling=true"}, "volume")
	if err != nil {
		return nil, err
	}
	var found []Leftover
	for _, v := range all {
		_, unnamed := v.Labels[unnamedVolume]
		age := c.Now.Sub(v.CreatedAt)
		if !unnamed || age < keepVolumes {
			continue
		}
		found = append(found, Leftover{Name: "volume " + v.Name, Why: "has no name and no container, created " + days(age) + " ago", command: []string{"volume", "rm", v.Name}})
	}
	return found, nil
}

func (c Cleanup) unused(ctx context.Context, containers []container) ([]Leftover, error) {
	networks, err := inspect[network](ctx, c, c.customNetworks(), "network")
	if err != nil {
		return nil, err
	}
	var found []Leftover
	for _, n := range networks {
		age := c.Now.Sub(n.Created)
		used := slices.ContainsFunc(containers, func(ct container) bool {
			_, ok := ct.NetworkSettings.Networks[n.Name]
			return ok
		})
		if used || age < keepContainers {
			continue
		}
		found = append(found, Leftover{Name: "network " + n.Name, Why: "no container uses it", command: []string{"network", "rm", n.ID}})
	}
	images, err := inspect[image](ctx, c, []string{"images", "-q", "--no-trunc", "--filter", "dangling=true"}, "image")
	if err != nil {
		return nil, err
	}
	for _, i := range images {
		if slices.ContainsFunc(containers, func(ct container) bool { return ct.Image == i.ID }) {
			continue
		}
		found = append(found, Leftover{Name: "image " + i.ID, Why: "has no name", Bytes: i.Size, command: []string{"rmi", i.ID}, shared: true})
	}
	return found, nil
}

func (c Cleanup) caches() []Leftover {
	if c.Used <= c.Limit {
		return nil
	}
	var found []Leftover
	for _, name := range downloads {
		dir := filepath.Join(c.Home, name)
		if bytes := diskUse(dir); bytes > 0 {
			found = append(found, Leftover{Name: "downloads in ~/" + name, Why: fmt.Sprintf("the disk holds %s, over the limit of %s", size(c.Used), size(c.Limit)), Bytes: bytes, path: dir, shared: true})
		}
	}
	return found
}

func (c Cleanup) builds() []Leftover {
	type entry struct {
		path  string
		used  time.Time
		bytes int64
	}
	paths, _ := filepath.Glob(filepath.Join(c.Home, buildsDir, "[0-9a-f][0-9a-f]", "*-[ad]"))
	var all []entry
	var total int64
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			continue
		}
		e := entry{path: path, used: info.ModTime(), bytes: diskUse(path)}
		total += e.bytes
		all = append(all, e)
	}
	slices.SortFunc(all, func(a, b entry) int { return a.used.Compare(b.used) })
	old := Leftover{Name: "Go build results in ~/" + buildsDir, Why: fmt.Sprintf("they hold %s, over the limit of %s", size(total), size(c.Builds))}
	for _, e := range all {
		if total <= c.Builds || c.Now.Sub(e.used) < keepBuilds {
			break
		}
		total -= e.bytes
		old.Bytes += e.bytes
		old.entries = append(old.entries, e.path)
	}
	if old.entries == nil {
		return nil
	}
	return []Leftover{old}
}

func (c Cleanup) remove(ctx context.Context, trash string, l Leftover) error {
	if l.clear != nil {
		return l.clear()
	}
	if l.entries != nil {
		var failed error
		for _, path := range l.entries {
			failed = errors.Join(failed, os.RemoveAll(path))
		}
		return failed
	}
	if l.path == "" {
		_, err := c.docker(ctx, l.command...)
		return err
	}
	if l.shared && c.busy() {
		return ErrBusy
	}
	if err := os.MkdirAll(trash, 0700); err != nil {
		return err
	}
	doomed := filepath.Join(trash, filepath.Base(l.path))
	if err := os.Rename(l.path, doomed); err != nil {
		return err
	}
	return discard(doomed)
}

func (c Cleanup) docker(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, c.Docker, args...).Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return nil, fmt.Errorf("%s %s: %s", cmp.Or(c.Engine, "docker"), args[0], strings.TrimSpace(string(exit.Stderr)))
	}
	return out, err
}

func inspect[T any](ctx context.Context, c Cleanup, list []string, kind string) ([]T, error) {
	if c.Docker == "" {
		return nil, nil
	}
	out, err := c.docker(ctx, list...)
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(out))
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return nil, nil
	}
	if out, err = c.docker(ctx, append([]string{"inspect", "--type", kind}, ids...)...); err != nil {
		return nil, err
	}
	var all []T
	if err := json.Unmarshal(out, &all); err != nil || c.Engine == "" {
		return all, err
	}
	var usable []T
	for _, item := range all {
		if c.adapt(&item) {
			usable = append(usable, item)
		}
	}
	return usable, nil
}

func startCleanup(home string) error {
	settings, err := workerSettings(home, "")
	if err != nil || settings["RLOCK_CLEANUP"] != "daily" {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "cleanup", "-daily")
	cmd.Dir = home
	cmd.Env = withoutEngine(cmd.Environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func touched(dir string) time.Time {
	var last time.Time
	entries, _ := os.ReadDir(dir)
	names := []string{dir}
	for _, e := range entries {
		names = append(names, filepath.Join(dir, e.Name()))
	}
	for _, name := range names {
		if info, err := os.Lstat(name); err == nil && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return last
}

func occupied(dir string) bool {
	links, _ := filepath.Glob("/proc/[0-9]*/cwd")
	return slices.ContainsFunc(links, func(link string) bool {
		cwd, err := os.Readlink(link)
		return err == nil && within(cwd, dir)
	})
}

func mounted(dir string, containers []container) bool {
	return slices.ContainsFunc(containers, func(ct container) bool {
		for _, m := range ct.Mounts {
			if within(m.Source, dir) {
				return true
			}
		}
		return false
	})
}

func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

func discard(dir string) error {
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return os.Chmod(path, 0700)
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.RemoveAll(dir)
}

func diskUse(dir string) int64 {
	var total int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				total += st.Blocks * 512
			}
		}
		return nil
	})
	return total
}

func size(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

func days(d time.Duration) string {
	if n := int(d.Hours() / 24); n != 1 {
		return fmt.Sprintf("%d days", n)
	}
	return "1 day"
}
