package remote_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pubhond/rlock/remote"
)

const containerJob = "0123456789abcdef0123456789abcdef"

type runStand struct {
	t     *testing.T
	state string
	run   remote.ContainerRun
}

func newRunStand(t *testing.T, settings map[string]string, kinds ...string) runStand {
	t.Helper()
	root := t.TempDir()
	home, bin, state, job := filepath.Join(root, "home"), filepath.Join(root, "bin"), filepath.Join(root, "state"), filepath.Join(root, "job")
	for _, dir := range []string{filepath.Join(home, ".config", "rlock"), bin, filepath.Join(state, "images"), filepath.Join(job, "src", "api")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	fake, err := filepath.Abs("testdata/fake-engine.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range kinds {
		if err := os.Symlink(fake, filepath.Join(bin, kind)); err != nil {
			t.Fatal(err)
		}
	}
	if settings != nil {
		data, err := json.Marshal(map[string]map[string]string{"*": settings, "tuned": {"RLOCK_IMAGE_base": "localhost/tuned:1"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".config", "rlock", "worker.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("FAKE_ENGINE", state)
	// Only the stand-ins, never an engine installed on this machine.
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	for _, dir := range []string{"/usr/bin", "/bin"} {
		for _, kind := range []string{"podman", "docker"} {
			if _, err := os.Stat(filepath.Join(dir, kind)); err == nil && !slices.Contains(kinds, kind) {
				t.Skipf("%s has a real %s", dir, kind)
			}
		}
	}
	real, err := filepath.EvalSymlinks(job)
	if err != nil {
		t.Fatal(err)
	}
	return runStand{t, state, remote.ContainerRun{
		ID: containerJob, Image: "python:3.12", Workspace: filepath.Join(real, "src"), Artifacts: filepath.Join(real, "artifacts"),
		Args: []string{"true"},
	}}
}

func (s runStand) set(name string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.state, name), nil, 0600); err != nil {
		s.t.Fatal(err)
	}
}

func (s runStand) read(name string) string {
	data, _ := os.ReadFile(filepath.Join(s.state, name))
	return string(data)
}

func (s runStand) args() []string {
	return strings.Split(strings.TrimSuffix(s.read("args"), "\x00"), "\x00")
}

func (s runStand) await(name string) {
	s.t.Helper()
	for range 500 {
		if _, err := os.Stat(filepath.Join(s.state, name)); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatalf("%s never appeared, calls:\n%s", name, s.read("calls"))
}

func (s runStand) gone() {
	s.t.Helper()
	if left, _ := os.ReadDir(filepath.Join(s.state, "c")); len(left) > 0 {
		s.t.Errorf("containers left: %v, calls:\n%s", left, s.read("calls"))
	}
}

func (s runStand) want(args []string, wanted ...string) {
	s.t.Helper()
	for _, w := range wanted {
		if !slices.Contains(args, w) {
			s.t.Errorf("no %q in %q", w, args)
		}
	}
}

func without(t *testing.T, args []string, prefixes ...string) {
	t.Helper()
	for _, a := range args {
		for _, p := range prefixes {
			if strings.HasPrefix(a, p) {
				t.Errorf("unexpected %q", a)
			}
		}
	}
}

func TestContainerArguments(t *testing.T) {
	cache := t.TempDir()
	settings := map[string]string{"RLOCK_IMAGE_base": "localhost/acme/ml-base:torch-2", "RLOCK_CACHE_uv": cache, "RLOCK_CACHE_huggingface": cache}
	odd := "$(touch /tmp/x); `id` 'a b'\n--privileged"
	for _, kind := range []string{"podman", "docker"} {
		t.Run(kind, func(t *testing.T) {
			s := newRunStand(t, settings, kind)
			c := s.run
			c.Image, c.Cwd, c.Slots, c.Memory = "base", "api", []int{2, 0}, 3<<30
			c.CacheMounts = []string{"uv", "huggingface", "uv"}
			c.Args = []string{"true", "%s", odd, "--privileged"}
			c.Env = map[string]string{"MODE": odd, "HF_TOKEN": "hunter2", "DOCKER_KEY": "plain", "HF_HOME": "/elsewhere"}
			if exit, oom, err := remote.RunContainer(t.Context(), c); exit != 0 || oom || err != nil {
				t.Fatalf("exit = %d, oom = %v, err = %v", exit, oom, err)
			}
			args := s.args()
			real, _ := filepath.EvalSymlinks(cache)
			s.want(args, "--name=rlock-job-"+containerJob, "--label=managed-by=rlock", "--label=rlock.job_id="+containerJob,
				"--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=4096", "--init", "--shm-size=8g",
				"--memory=3221225472", "--memory-swap=3221225472", "--workdir=/workspace/api",
				"--volume="+c.Workspace+":/workspace:rw", "--volume="+c.Artifacts+":/artifacts:rw",
				"--volume="+real+":/cache/uv:rw", "--volume="+real+":/cache/huggingface:rw",
				"--env=UV_CACHE_DIR=/cache/uv", "--env=UV_LINK_MODE=copy", "--env=HF_HOME=/elsewhere",
				"--env=MODE="+odd, "--env=HF_TOKEN", "--env=DOCKER_KEY=plain")
			without(t, args[:len(args)-1], "--privileged", "--rm", "--env=NVIDIA_VISIBLE_DEVICES", "--security-opt=label")
			if strings.Contains(s.read("args"), "hunter2") || !strings.Contains(s.read("env"), "HF_TOKEN=hunter2\n") {
				t.Error("the token must reach the engine through its environment only")
			}
			if strings.Contains(s.read("env"), "DOCKER_KEY") {
				t.Error("a setting of the engine itself came from the job")
			}
			if tail := args[len(args)-5:]; !slices.Equal(tail, append([]string{settings["RLOCK_IMAGE_base"]}, c.Args...)) {
				t.Errorf("image and command = %q", tail)
			}
			if kind == "podman" {
				s.want(args, "--device=nvidia.com/gpu=0", "--device=nvidia.com/gpu=2", "--user=0:0")
				without(t, args, "--gpus")
			} else {
				s.want(args, `--gpus="device=0,2"`, fmt.Sprintf("--user=%d:%d", os.Getuid(), os.Getgid()))
				without(t, args, "--device")
			}
			s.gone()
		})
	}
}

func TestContainerSettings(t *testing.T) {
	settings := map[string]string{
		"RLOCK_CONTAINER_ENGINE": "docker", "RLOCK_CONTAINER_PIDS": "9", "RLOCK_CONTAINER_CAPS": "CHOWN, SYS_PTRACE", "RLOCK_CONTAINER_SELINUX": "disable",
		"RLOCK_CONTAINER_INIT": "off", "RLOCK_CONTAINER_USER": "image", "RLOCK_SHM_SIZE": "2g", "RLOCK_IMAGE_base": "localhost/shared:1", "RLOCK_CACHE_uv": t.TempDir(),
	}
	s := newRunStand(t, settings, "podman", "docker")
	c := s.run
	c.Project, c.Image, c.CacheMounts, c.Env = "tuned", "base", []string{"uv"}, map[string]string{"UV_PROJECT_ENVIRONMENT": "/cache/uv/venvs/app"}
	if _, _, err := remote.RunContainer(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	args := s.args()
	s.want(args, "--pids-limit=9", "--cap-add=CHOWN", "--cap-add=SYS_PTRACE", "--security-opt=label=disable", "--shm-size=2g", "localhost/tuned:1", "--env=UV_LINK_MODE=hardlink", "--env=NVIDIA_VISIBLE_DEVICES=void")
	without(t, args, "--init", "--user", "--gpus", "--device", "--memory")
	c.Engine, c.Project, c.ShmSize = "podman", "", "64m"
	if _, _, err := remote.RunContainer(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	s.want(s.args(), "localhost/shared:1", "--shm-size=64m")
}

func TestContainerWithoutSettings(t *testing.T) {
	s := newRunStand(t, nil, "docker")
	if exit, _, err := remote.RunContainer(t.Context(), s.run); exit != 0 || err != nil {
		t.Fatalf("exit = %d, err = %v", exit, err)
	}
	without(t, s.args(), "--shm-size", "--memory", "--gpus")
	s.want(s.args(), "--workdir=/workspace", "python:3.12")
}

func TestContainerRefusals(t *testing.T) {
	outside := t.TempDir()
	s := newRunStand(t, map[string]string{"RLOCK_IMAGE_base": "localhost/base:1", "RLOCK_IMAGE_bad": "--privileged", "RLOCK_CACHE_root": "/", "RLOCK_CACHE_gone": outside + "/gone"}, "podman")
	home := os.Getenv("HOME")
	link := filepath.Join(outside, "link")
	if err := os.Symlink("/", link); err != nil {
		t.Fatal(err)
	}
	colon := filepath.Join(outside, "a:b")
	if err := os.Mkdir(colon, 0700); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*remote.ContainerRun){
		"id with an option":      func(c *remote.ContainerRun) { c.ID = "-x" },
		"id with a path":         func(c *remote.ContainerRun) { c.ID = "../x" },
		"no command":             func(c *remote.ContainerRun) { c.Args = nil },
		"no image":               func(c *remote.ContainerRun) { c.Image = "" },
		"option as image":        func(c *remote.ContainerRun) { c.Image = "--privileged" },
		"option behind an alias": func(c *remote.ContainerRun) { c.Image = "bad" },
		"mistyped alias":         func(c *remote.ContainerRun) { c.Image = "bsae" },
		"image from a file":      func(c *remote.ContainerRun) { c.Image = "docker-archive:/etc/x.tar" },
		"image from a folder":    func(c *remote.ContainerRun) { c.Image = "dir:x" },
		"image with a space":     func(c *remote.ContainerRun) { c.Image = "a:b c" },
		"image with a newline":   func(c *remote.ContainerRun) { c.Image = "a:b\n" },
		"engine by path":         func(c *remote.ContainerRun) { c.Engine = "/bin/sh" },
		"unknown engine":         func(c *remote.ContainerRun) { c.Engine = "sh" },
		"engine not installed":   func(c *remote.ContainerRun) { c.Engine = "docker" },
		"folder above":           func(c *remote.ContainerRun) { c.Cwd = "../x" },
		"absolute folder":        func(c *remote.ContainerRun) { c.Cwd = "/etc" },
		"relative workspace":     func(c *remote.ContainerRun) { c.Workspace = "src" },
		"home as workspace":      func(c *remote.ContainerRun) { c.Workspace = home },
		"parent of home":         func(c *remote.ContainerRun) { c.Workspace = filepath.Dir(home) },
		"link to the root":       func(c *remote.ContainerRun) { c.Workspace = link },
		"mount option in a path": func(c *remote.ContainerRun) { c.Workspace = colon },
		"cache by path":          func(c *remote.ContainerRun) { c.CacheMounts = []string{"/etc"} },
		"unknown cache":          func(c *remote.ContainerRun) { c.CacheMounts = []string{"uv"} },
		"cache of everything":    func(c *remote.ContainerRun) { c.CacheMounts = []string{"root"} },
		"missing cache":          func(c *remote.ContainerRun) { c.CacheMounts = []string{"gone"} },
		"shared memory":          func(c *remote.ContainerRun) { c.ShmSize = "8g --privileged" },
		"negative GPU":           func(c *remote.ContainerRun) { c.Slots = []int{-1} },
		"negative memory":        func(c *remote.ContainerRun) { c.Memory = -1 },
		"environment pattern":    func(c *remote.ContainerRun) { c.Env = map[string]string{"AWS*": ""} },
		"GPUs by environment":    func(c *remote.ContainerRun) { c.Env = map[string]string{"NVIDIA_VISIBLE_DEVICES": "all"} },
	} {
		t.Run(name, func(t *testing.T) {
			c := s.run
			change(&c)
			if exit, _, err := remote.RunContainer(t.Context(), c); err == nil || exit != 125 {
				t.Errorf("exit = %d, err = %v", exit, err)
			}
			if calls := s.read("calls"); calls != "" {
				t.Fatalf("the engine was called:\n%s", calls)
			}
		})
	}
}

func TestContainerResults(t *testing.T) {
	for name, tc := range map[string]struct {
		fault, script string
		exit          int
		oom, fail     bool
	}{
		"success":                {"", "exit 0", 0, false, false},
		"failure":                {"", "exit 7", 7, false, false},
		"command exits with 125": {"", "exit 125", 125, false, false},
		"out of memory":          {"oom", "exit 1", 137, true, false},
		"engine refuses":         {"refuse", "exit 0", 125, false, true},
		"state is unreadable":    {"blind", "exit 7", 7, false, false},
		"client loses contact":   {"lost", "exec sleep 61.5", 125, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newRunStand(t, nil, "podman")
			if tc.fault != "" {
				s.set(tc.fault)
			}
			c := s.run
			c.Args = []string{"sh", "-c", tc.script}
			exit, oom, err := remote.RunContainer(t.Context(), c)
			if exit != tc.exit || oom != tc.oom || (err != nil) != tc.fail {
				t.Errorf("exit = %d, oom = %v, err = %v", exit, oom, err)
			}
			s.gone()
		})
	}
	t.Run("unknown command", func(t *testing.T) {
		s := newRunStand(t, nil, "podman")
		c := s.run
		c.Args = []string{"no-such-command"}
		if exit, _, err := remote.RunContainer(t.Context(), c); exit != 127 || err != nil {
			t.Errorf("exit = %d, err = %v", exit, err)
		}
		s.gone()
	})
}

func TestContainerIsInspectedBeforeItIsRemoved(t *testing.T) {
	s := newRunStand(t, nil, "podman")
	if _, _, err := remote.RunContainer(t.Context(), s.run); err != nil {
		t.Fatal(err)
	}
	var order []string
	for line := range strings.Lines(s.read("calls")) {
		if verb := strings.Fields(line)[0]; verb != "ps" {
			order = append(order, verb)
		}
	}
	if want := []string{"run", "inspect", "rm"}; !slices.Equal(order, want) {
		t.Errorf("calls = %v, want %v", order, want)
	}
}

func TestContainerOutput(t *testing.T) {
	s := newRunStand(t, nil, "podman")
	file, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	original := os.Stdout
	os.Stdout = file
	c := s.run
	c.Args = []string{"sh", "-c", "echo trained; cat"}
	_, _, err = remote.RunContainer(t.Context(), c)
	os.Stdout = original
	if out, _ := os.ReadFile(file.Name()); err != nil || string(out) != "trained\n" {
		t.Errorf("output = %q, err = %v", out, err)
	}
}

func TestContainerCancel(t *testing.T) {
	seconds := func(n time.Duration) func() time.Duration { return func() time.Duration { return n * time.Second } }
	for name, tc := range map[string]struct {
		faults []string
		grace  func() time.Duration
		stop   string
	}{
		"default grace":             {nil, nil, "stop -t 15 "},
		"grace of the caller":       {nil, seconds(3), "stop -t 3 "},
		"part of a second":          {nil, func() time.Duration { return 1200 * time.Millisecond }, "stop -t 2 "},
		"at once":                   {nil, seconds(0), "stop -t 0 "},
		"never without a limit":     {nil, seconds(-1), "stop -t 0 "},
		"command ignores the stop":  {[]string{"deaf"}, seconds(1), "stop -t 1 "},
		"engine cannot stop":        {[]string{"unstoppable"}, nil, "stop -t 15 "},
		"state cannot be inspected": {[]string{"blind"}, nil, "stop -t 15 "},
	} {
		t.Run(name, func(t *testing.T) {
			s := newRunStand(t, nil, "podman")
			for _, fault := range tc.faults {
				s.set(fault)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := s.run
			c.Grace = tc.grace
			c.Args = []string{"sleep", "62.5"}
			pidFile := filepath.Join("c", "rlock-job-"+containerJob, "pid")
			pid := 0
			go func() {
				defer cancel()
				for range 500 {
					if pid, _ = strconv.Atoi(strings.TrimSpace(s.read(pidFile))); pid > 0 {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
			exit, oom, err := remote.RunContainer(ctx, c)
			if exit != 130 || oom || !errors.Is(err, context.Canceled) || errors.Is(err, remote.ErrContainerLeft) {
				t.Errorf("exit = %d, oom = %v, err = %v", exit, oom, err)
			}
			if !strings.Contains(s.read("calls"), tc.stop+"rlock-job-"+containerJob+"\n") {
				t.Errorf("no %q in calls:\n%s", tc.stop, s.read("calls"))
			}
			s.gone()
			for range 50 {
				if syscall.Kill(pid, 0) != nil {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Errorf("process %d of the container is still running", pid)
		})
	}
}

func TestContainerCancelBeforeItExists(t *testing.T) {
	for name, fault := range map[string]string{"while the image downloads": "pull", "while a daemon still creates it": "late"} {
		t.Run(name, func(t *testing.T) {
			s := newRunStand(t, nil, "docker")
			s.set(fault)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go func() {
				defer cancel()
				for range 500 {
					if _, err := os.Stat(filepath.Join(s.state, "pulling")); err == nil {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
			c := s.run
			c.Args = []string{"sleep", "63.5"}
			start := time.Now()
			if exit, _, err := remote.RunContainer(ctx, c); exit != 130 || !errors.Is(err, context.Canceled) {
				t.Errorf("exit = %d, err = %v", exit, err)
			}
			if took := time.Since(start); took > 20*time.Second {
				t.Errorf("took %s", took)
			}
			time.Sleep(500 * time.Millisecond)
			s.gone()
			if removed := strings.Contains(s.read("calls"), "rm -f -v rlock-job-"+containerJob); removed != (fault == "late") {
				t.Errorf("removed = %v, calls:\n%s", removed, s.read("calls"))
			}
		})
	}
	t.Run("before the start", func(t *testing.T) {
		s := newRunStand(t, nil, "docker")
		stop := errors.New("cancelled by the owner")
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(stop)
		if exit, _, err := remote.RunContainer(ctx, s.run); exit != 130 || !errors.Is(err, stop) || s.read("calls") != "" {
			t.Errorf("exit = %d, err = %v, calls = %q", exit, err, s.read("calls"))
		}
	})
}

func TestContainerTimeout(t *testing.T) {
	s := newRunStand(t, nil, "podman")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	c := s.run
	c.Args = []string{"sleep", "64.5"}
	if exit, _, err := remote.RunContainer(ctx, c); exit != 130 || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("exit = %d, err = %v", exit, err)
	}
	s.gone()
}

func TestContainerThatCannotBeRemoved(t *testing.T) {
	s := newRunStand(t, nil, "podman")
	s.set("stuck")
	c := s.run
	c.Args = []string{"sh", "-c", "exit 7"}
	exit, _, err := remote.RunContainer(t.Context(), c)
	if exit != 7 || !errors.Is(err, remote.ErrContainerLeft) || !strings.Contains(err.Error(), "resource busy") {
		t.Errorf("exit = %d, err = %v", exit, err)
	}
	if _, _, err := remote.RunContainer(t.Context(), c); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second run of the same job: %v", err)
	}
}

func TestContainerOfSomeoneElseStays(t *testing.T) {
	s := newRunStand(t, nil, "podman")
	s.set("refuse")
	other := filepath.Join(s.state, "c", "rlock-job-"+containerJob)
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "job"), []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if exit, _, err := remote.RunContainer(t.Context(), s.run); exit != 125 || err == nil {
		t.Errorf("exit = %d, err = %v", exit, err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Error("the container of someone else was removed")
	}
}
