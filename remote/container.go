package remote

import (
	"context"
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
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	containerPrefix = "rlock-job-"
	jobLabel        = "rlock.job_id"
	imageSetting    = "RLOCK_IMAGE_"
	cacheSetting    = "RLOCK_CACHE_"
	gpuShmSize      = "8g"
	pidsLimit       = "4096"
	stopWait        = 15 * time.Second
	engineTime      = 30 * time.Second
	clientWait      = 3 * time.Second
	lateStart       = time.Second
	removeTries     = 5
	reclaimEvery    = 5 * time.Second
	exitEngine      = 125
	exitCancelled   = 130
)

// ErrContainerLeft means the container could not be removed, so it may still
// be running and holding its GPU after RunContainer returned.
var ErrContainerLeft = errors.New("the container could not be removed and may still be running")

var (
	validName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
	validEnv   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	validSize  = regexp.MustCompile(`^[1-9][0-9]*[bkmgBKMG]?$`)
	validPids  = regexp.MustCompile(`^(-1|[1-9][0-9]*)$`)
	validUser  = regexp.MustCompile(`^[0-9]+(:[0-9]+)?$`)
	validCap   = regexp.MustCompile(`^[A-Z][A-Z_]*$`)
	validImage = regexp.MustCompile(`^(?:[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?(?::[0-9]+)?/)?` +
		`[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)*` +
		`(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@[a-z0-9]+:[a-f0-9]{32,128})?$`)
	// Podman reads these as a place on the host to load an image from.
	imageTransport = regexp.MustCompile(`^(atomic|containers-storage|dir|docker-archive|docker-daemon|oci|oci-archive|ostree|sif|tarball):`)
	secretName     = regexp.MustCompile(`(?i)TOKEN|SECRET|PASSW|CREDENTIAL|KEY`)
	engineName     = regexp.MustCompile(`(?i)^(DOCKER|CONTAINER|PODMAN|BUILDAH|STORAGE|LD_)`)
	cacheEnv       = map[string]string{"uv": "UV_CACHE_DIR", "huggingface": "HF_HOME", "torch": "TORCH_HOME", "triton": "TRITON_CACHE_DIR"}
)

// ContainerRun is one command to run in a container. Workspace and Artifacts
// are host paths chosen by rlock itself, never by the caller of a job.
type ContainerRun struct {
	ID        string
	Project   string
	Image     string // alias from worker.json, or an image reference
	Engine    string // podman, docker or empty for the configured one
	ShmSize   string
	Workspace string
	Artifacts string
	// Same and History are mounted under their own path, because paths in the
	// arguments and in Git data are those of the host. History is read-only.
	Same        []string
	History     string
	Cwd         string
	CacheMounts []string
	Args        []string
	Env         map[string]string
	Slots       []int // GPU indexes, none for no GPU
	Memory      int64
	// Grace is asked once, on cancellation, how long the container gets to
	// stop. Zero kills it at once.
	Grace func() time.Duration
}

type engine struct{ kind, path string }

type containerState struct {
	Status    string
	OOMKilled bool
	ExitCode  int
	StartedAt time.Time
}

// RunContainer runs c and returns once its container is gone. The exit code is
// that of the command, 125 when the container did not run, and 130 when ctx
// ended first, in which case err wraps the cause.
func RunContainer(ctx context.Context, c ContainerRun) (exit int, oom bool, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return exitEngine, false, err
	}
	settings, err := workerSettings(home, c.Project)
	if err != nil {
		return exitEngine, false, err
	}
	args, env, err := c.command(home, settings)
	if err != nil {
		return exitEngine, false, err
	}
	e, err := findEngine(c.Engine, settings)
	if err != nil {
		return exitEngine, false, err
	}
	if args, err = c.forEngine(e, settings, args, env); err != nil {
		return exitEngine, false, err
	}
	if ctx.Err() != nil {
		return exitCancelled, false, context.Cause(ctx)
	}
	if taken, err := e.has(ctx, c.ID); err != nil {
		return exitEngine, false, err
	} else if taken {
		return exitEngine, false, fmt.Errorf("a container of job %s already exists", c.ID)
	}

	live, kill := context.WithCancel(context.WithoutCancel(ctx))
	defer kill()
	cmd := e.command(live, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), secrets(env)...)
	if err := cmd.Start(); err != nil {
		return exitEngine, false, err
	}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		cmd.Wait()
	}()

	name, settle := containerPrefix+c.ID, time.Duration(0)
	defer func() {
		if left := e.remove(name, c.ID, settle); left != nil {
			err = errors.Join(err, left)
		}
	}()
	select {
	case <-exited:
	case <-ctx.Done():
		select {
		case <-exited:
		default:
			if !e.stop(name, c, exited) {
				settle = lateStart
				kill()
				<-exited
			}
			state, _, _ := e.ended(name, c.ID)
			return exitCancelled, state.OOMKilled, context.Cause(ctx)
		}
	}

	exit = cmd.ProcessState.ExitCode()
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		exit = 128 + int(ws.Signal())
	}
	state, found, err := e.ended(name, c.ID)
	switch {
	case err != nil:
		if exit == exitEngine {
			return exit, false, err
		}
		fmt.Fprintln(os.Stderr, "[rlock] could not read how the container ended, so running out of memory would go unnoticed:", err)
		return exit, false, nil
	case found && state.over() && !state.StartedAt.IsZero():
		return state.ExitCode, state.OOMKilled, nil
	case found && !state.over() && !state.StartedAt.IsZero():
		return exitEngine, false, fmt.Errorf("%s lost contact with the container while it was %s", e.kind, state.Status)
	case exit == exitEngine:
		return exit, false, fmt.Errorf("%s could not start the container", e.kind)
	}
	return exit, false, nil
}

func (s containerState) over() bool {
	return s.Status == "exited" || s.Status == "stopped" || s.Status == "dead"
}

// command checks c and builds what podman and docker have in common. Every
// option is one --name=value argument, so no value can become an option.
func (c ContainerRun) command(home string, settings map[string]string) ([]string, map[string]string, error) {
	switch {
	case !validName.MatchString(c.ID):
		return nil, nil, fmt.Errorf("invalid job id %q", c.ID)
	case len(c.Args) == 0 || c.Args[0] == "":
		return nil, nil, errors.New("no command to run in the container")
	case c.Cwd != "" && !filepath.IsLocal(c.Cwd):
		return nil, nil, fmt.Errorf("%q is outside the workspace", c.Cwd)
	case c.Memory < 0:
		return nil, nil, fmt.Errorf("invalid memory limit %d", c.Memory)
	}
	pids := settings["RLOCK_CONTAINER_PIDS"]
	if pids == "" {
		pids = pidsLimit
	}
	if !validPids.MatchString(pids) {
		return nil, nil, fmt.Errorf("RLOCK_CONTAINER_PIDS must be a whole number above 0 or -1, not %q", pids)
	}
	args := []string{
		"run", "--name=" + containerPrefix + c.ID, "--label=managed-by=rlock", "--label=" + jobLabel + "=" + c.ID,
		"--sig-proxy=false", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=" + pids,
	}
	for name := range strings.SplitSeq(settings["RLOCK_CONTAINER_CAPS"], ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if !validCap.MatchString(name) {
			return nil, nil, fmt.Errorf("invalid capability %q in RLOCK_CONTAINER_CAPS", name)
		}
		args = append(args, "--cap-add="+name)
	}
	switch v := settings["RLOCK_CONTAINER_SELINUX"]; v {
	case "", "enable":
	case "disable":
		args = append(args, "--security-opt=label=disable")
	default:
		return nil, nil, fmt.Errorf("RLOCK_CONTAINER_SELINUX must be enable or disable, not %q", v)
	}
	// Without an init, a command that does not handle SIGTERM ignores it as
	// process 1 and every cancellation takes the whole grace period.
	switch v := settings["RLOCK_CONTAINER_INIT"]; v {
	case "", "on":
		args = append(args, "--init")
	case "off":
	default:
		return nil, nil, fmt.Errorf("RLOCK_CONTAINER_INIT must be on or off, not %q", v)
	}
	shm := c.ShmSize
	if shm == "" {
		shm = settings["RLOCK_SHM_SIZE"]
	}
	if shm == "" && len(c.Slots) > 0 {
		shm = gpuShmSize
	}
	if shm != "" {
		if !validSize.MatchString(shm) {
			return nil, nil, fmt.Errorf("invalid shared memory size %q", shm)
		}
		args = append(args, "--shm-size="+shm)
	}
	if c.Memory > 0 {
		limit := strconv.FormatInt(c.Memory, 10)
		args = append(args, "--memory="+limit, "--memory-swap="+limit)
	}

	env := map[string]string{}
	mount := func(from, to, mode string) error {
		from, err := mountable(home, from)
		if err == nil {
			args = append(args, "--volume="+from+":"+to+":"+mode)
		}
		return err
	}
	if err := mount(c.Workspace, "/workspace", "rw"); err != nil {
		return nil, nil, fmt.Errorf("workspace: %w", err)
	}
	if c.Artifacts != "" {
		if err := os.Mkdir(c.Artifacts, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, nil, err
		}
		if err := mount(c.Artifacts, "/artifacts", "rw"); err != nil {
			return nil, nil, fmt.Errorf("artifacts: %w", err)
		}
	}
	for _, dir := range c.Same {
		if err := mount(dir, dir, "rw"); err != nil {
			return nil, nil, err
		}
	}
	if c.History != "" {
		if err := mount(c.History, c.History, "ro"); err != nil {
			return nil, nil, fmt.Errorf("git history: %w", err)
		}
	}
	switch lib, err := OpenLibrary(home); {
	case errors.Is(err, ErrNoLibrary):
	case err != nil:
		// A drive that is gone must not stop the jobs that need no dataset.
		fmt.Fprintf(os.Stderr, "[rlock] this job has no /datasets: %v\n", err)
	default:
		if err := mount(lib.Dir, inDatasets, "ro"); err != nil {
			return nil, nil, fmt.Errorf("datasets: %w", err)
		}
		env[datasetsSetting] = inDatasets
	}
	caches := slices.Compact(slices.Sorted(slices.Values(c.CacheMounts)))
	for _, name := range caches {
		from := settings[cacheSetting+name]
		if !validName.MatchString(name) || from == "" {
			return nil, nil, fmt.Errorf("this machine has no cache %q, only: %s", name, strings.Join(named(settings, cacheSetting), ", "))
		}
		if rest, ok := strings.CutPrefix(from, "~/"); ok {
			from = filepath.Join(home, rest)
		}
		if err := mount(from, "/cache/"+name, "rw"); err != nil {
			return nil, nil, fmt.Errorf("cache %s: %w", name, err)
		}
		if key := cacheEnv[name]; key != "" {
			env[key] = "/cache/" + name
		}
	}
	args = append(args, "--workdir="+path.Join("/workspace", filepath.ToSlash(c.Cwd)))

	for key, value := range c.Env {
		if !validEnv.MatchString(key) {
			return nil, nil, fmt.Errorf("invalid environment name %q", key)
		}
		if key == "NVIDIA_VISIBLE_DEVICES" {
			return nil, nil, errors.New("NVIDIA_VISIBLE_DEVICES is decided by the GPUs rlock assigned")
		}
		env[key] = value
	}
	if len(c.Slots) == 0 {
		// Images often ask for every GPU, which the NVIDIA runtime grants.
		env["NVIDIA_VISIBLE_DEVICES"] = "void"
	}
	if slices.Contains(caches, "uv") && env["UV_LINK_MODE"] == "" {
		// Two bind mounts never share hard links, even on one filesystem.
		env["UV_LINK_MODE"] = "copy"
		if venv := env["UV_PROJECT_ENVIRONMENT"]; path.IsAbs(venv) && within(path.Clean(venv), "/cache/uv") {
			env["UV_LINK_MODE"] = "hardlink"
		}
	}
	return args, env, nil
}

func (c ContainerRun) forEngine(e engine, settings map[string]string, args []string, env map[string]string) ([]string, error) {
	ref, err := imageRef(c.Image, settings)
	if err != nil {
		return nil, err
	}
	// Rootless Podman maps root to the worker's own user. Docker does not, and
	// root would leave files behind that the worker cannot remove.
	user := settings["RLOCK_CONTAINER_USER"]
	switch {
	case user == "image":
	case user != "" && !validUser.MatchString(user):
		return nil, fmt.Errorf("RLOCK_CONTAINER_USER must be uid, uid:gid or image, not %q", user)
	case user != "":
		args = append(args, "--user="+user)
	case e.kind == "podman":
		args = append(args, "--user=0:0")
	default:
		args = append(args, fmt.Sprintf("--user=%d:%d", os.Getuid(), os.Getgid()))
		if _, set := env["HOME"]; !set && os.Getuid() != 0 {
			env["HOME"] = "/tmp"
		}
	}
	slots := slices.Compact(slices.Sorted(slices.Values(c.Slots)))
	var list []string
	for _, slot := range slots {
		if slot < 0 {
			return nil, fmt.Errorf("invalid GPU %d", slot)
		}
		list = append(list, strconv.Itoa(slot))
		if e.kind == "podman" {
			args = append(args, "--device=nvidia.com/gpu="+strconv.Itoa(slot))
		}
	}
	if e.kind == "docker" && len(list) > 0 {
		// Docker reads this as CSV, so the quotes keep the list in one field.
		args = append(args, `--gpus="device=`+strings.Join(list, ",")+`"`)
	}
	for _, key := range slices.Sorted(maps.Keys(env)) {
		if confidential(key) {
			args = append(args, "--env="+key)
		} else {
			args = append(args, "--env="+key+"="+env[key])
		}
	}
	return append(append(args, ref), c.Args...), nil
}

// confidential tells whether a value goes through the engine's own environment,
// because everyone on the machine can read its arguments.
func confidential(key string) bool {
	return secretName.MatchString(key) && !engineName.MatchString(key)
}

func secrets(env map[string]string) []string {
	var out []string
	for key, value := range env {
		if confidential(key) {
			out = append(out, key+"="+value)
		}
	}
	return out
}

func mountable(home, dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%q is not an absolute path", dir)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(real); err != nil {
		return "", err
	} else if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
	}
	if real == "/" || real == home || within(home, real) {
		return "", fmt.Errorf("%s holds the whole home directory", dir)
	}
	if strings.ContainsAny(real, ":\n") {
		return "", fmt.Errorf("%q has a character that cannot be mounted", real)
	}
	return real, nil
}

func imageRef(name string, settings map[string]string) (string, error) {
	ref := settings[imageSetting+name]
	if name == "" {
		return "", errors.New("no container image given")
	}
	if ref == "" {
		if ref = name; !strings.ContainsAny(name, "/:@") {
			return "", fmt.Errorf("this machine has no image %q, only: %s. Add a tag to use an image from a registry", name, strings.Join(named(settings, imageSetting), ", "))
		}
	}
	if !validImage.MatchString(ref) || imageTransport.MatchString(ref) {
		return "", fmt.Errorf("invalid container image %q", ref)
	}
	return ref, nil
}

func named(settings map[string]string, prefix string) []string {
	var names []string
	for key, value := range settings {
		if name, ok := strings.CutPrefix(key, prefix); ok && name != "" && value != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func findEngine(kind string, settings map[string]string) (engine, error) {
	if kind == "" {
		kind = settings["RLOCK_CONTAINER_ENGINE"]
	}
	kinds := []string{kind}
	switch kind {
	case "podman", "docker":
	case "", "auto":
		kinds = []string{"podman", "docker"}
	default:
		return engine{}, fmt.Errorf("the container engine must be podman or docker, not %q", kind)
	}
	for _, kind := range kinds {
		if p, err := exec.LookPath(kind); err == nil {
			return engine{kind, p}, nil
		}
	}
	return engine{}, fmt.Errorf("this machine has no %s", strings.Join(kinds, " or "))
}

// command gives the engine a process group of its own, because cancelling a
// job signals the worker's whole group and must not interrupt the cleanup.
func (e engine) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, e.path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = clientWait
	return cmd
}

func (e engine) output(ctx context.Context, limit time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, err := e.command(ctx, args...).Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s %s: %w", e.kind, args[0], ctx.Err())
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return nil, fmt.Errorf("%s %s: %w: %s", e.kind, args[0], err, strings.TrimSpace(string(exit.Stderr)))
	}
	return out, err
}

// has goes by label, so a container of someone else that happens to have the
// same name is never stopped or removed.
func (e engine) has(ctx context.Context, id string) (bool, error) {
	out, err := e.output(ctx, engineTime, "ps", "--all", "--quiet", "--filter=label="+jobLabel+"="+id)
	return strings.TrimSpace(string(out)) != "", err
}

// stop reports whether the engine client ended by itself afterwards.
func (e engine) stop(name string, c ContainerRun, exited <-chan struct{}) bool {
	grace := stopWait
	if c.Grace != nil {
		grace = max(c.Grace(), 0)
	}
	ctx := context.Background()
	if there, err := e.has(ctx, c.ID); err == nil && !there {
		return false
	}
	seconds := int64((grace + time.Second - 1) / time.Second)
	if _, err := e.output(ctx, grace+engineTime, "stop", "-t", strconv.FormatInt(seconds, 10), name); err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] could not stop the container, removing it instead:", err)
		return false
	}
	select {
	case <-exited:
		return true
	case <-time.After(clientWait):
		return false
	}
}

func (e engine) ended(name, id string) (containerState, bool, error) {
	ctx := context.Background()
	for tries := 0; ; tries++ {
		if there, err := e.has(ctx, id); err != nil || !there {
			return containerState{}, false, err
		}
		out, err := e.output(ctx, engineTime, "inspect", "--type=container", name)
		if err != nil {
			return containerState{}, false, err
		}
		var all []struct{ State containerState }
		if err := json.Unmarshal(out, &all); err != nil {
			return containerState{}, false, err
		}
		if len(all) != 1 {
			return containerState{}, false, fmt.Errorf("%s described %d containers instead of one", e.kind, len(all))
		}
		if s := all[0].State; s.over() || s.StartedAt.IsZero() || tries == removeTries {
			return s, true, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// remove returns once the engine no longer knows the container. During settle
// it keeps looking, because a daemon may still act on a request of a client
// that was killed.
func (e engine) remove(name, id string, settle time.Duration) error {
	ctx, until := context.Background(), time.Now().Add(settle)
	last := errors.New("it is still there")
	for attempts := 0; ; time.Sleep(200 * time.Millisecond) {
		there, err := e.has(ctx, id)
		if err == nil && !there {
			if time.Now().Before(until) {
				continue
			}
			return nil
		}
		if err != nil {
			last = err
		}
		if attempts == removeTries {
			return fmt.Errorf("%w: %s: %w", ErrContainerLeft, name, last)
		}
		attempts++
		if there {
			// -v because only --rm removes unnamed volumes by itself.
			if _, err := e.output(ctx, engineTime, "rm", "-f", "-v", name); err != nil {
				last = err
			}
		}
	}
}

// Reclaim keeps trying to remove a container that RunContainer left behind.
func (c ContainerRun) Reclaim(patience time.Duration) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	settings, err := workerSettings(home, c.Project)
	if err != nil {
		return err
	}
	e, err := findEngine(c.Engine, settings)
	if err != nil {
		return err
	}
	for deadline := time.Now().Add(patience); ; time.Sleep(reclaimEvery) {
		if err = e.remove(containerPrefix+c.ID, c.ID, 0); err == nil || time.Now().After(deadline) {
			return err
		}
	}
}
