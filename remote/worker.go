package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/usage"
)

type Job struct {
	Args     []string
	Display  string
	Cwd      string
	Env      map[string]string
	Resource string
	Wait     time.Duration
	Project  string
	Worktree string
	Branch   string
	Commit   string
	Base     string
	Trees    []string
	Attended bool
	GoChecks bool
	Detach   bool          `json:",omitempty"`
	Timeout  time.Duration `json:",omitempty"`
	ID       string        `json:",omitempty"`
	Tags     []string      `json:",omitempty"`
	Image    string        `json:",omitempty"`
	// The rest applies to jobs with a container or GPUs.
	GPU     int               `json:",omitempty"`
	Engine  string            `json:",omitempty"`
	ShmSize string            `json:",omitempty"`
	Caches  []string          `json:",omitempty"`
	Vars    map[string]string `json:",omitempty"`

	Leave     func(context.Context) bool `json:"-"`
	Withdrawn func() bool                `json:"-"`
}

const (
	withdrawFile = "withdraw"
	baseCache    = ".cache/rlock/base"
	driveLimit   = 5 << 30
	cancelWait   = 25 * time.Second
)

var (
	validID   = regexp.MustCompile("^[a-f0-9]{32}$")
	validBase = regexp.MustCompile("^w?[a-f0-9]{16}$")
)

const jobNice = "10"

func workspace(id string) string {
	return filepath.Join(".cache", "rlock", "jobs", id)
}

func Worker(args []string, run func(Job) history.Run) error {
	if handled, err := jobAction(args); handled {
		return err
	}
	if len(args) < 2 || !validID.MatchString(args[1]) {
		return errors.New("invalid worker request")
	}
	action, id := args[0], args[1]
	var from [2]int64
	if len(args) > 2 {
		if action != "attend" || len(args) != 4 {
			return errors.New("invalid worker request")
		}
		for i, arg := range args[2:] {
			n, err := strconv.ParseInt(arg, 10, 64)
			if err != nil || n < 0 {
				return errors.New("invalid worker request")
			}
			from[i] = n
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, workspace(id))
	source := filepath.Join(dir, "src")
	pidFile := filepath.Join(dir, "pid")
	result := filepath.Join(dir, "result")
	switch action {
	case "prepare":
		if err := checkJobDisk(home); err != nil {
			return err
		}
		if free, err := usage.ReadDrive(usage.DriveFile(home)); err == nil && free < driveLimit {
			return fmt.Errorf("the Windows drive of this PC has only %s free, so it takes no new jobs until there is %s", size(free), size(driveLimit))
		}
		if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
			return err
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
		if err := os.Mkdir(source, 0700); err != nil {
			return err
		}
		_, err := fmt.Println(dir)
		return err
	case "start", "submit":
		var job Job
		if err := json.NewDecoder(os.Stdin).Decode(&job); err != nil {
			return err
		}
		if !filepath.IsLocal(job.Cwd) || len(job.Args) == 0 {
			return errors.New("invalid job")
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		input, err := os.OpenFile(filepath.Join(dir, "request"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		defer input.Close()
		if err := json.NewEncoder(input).Encode(job); err != nil {
			return err
		}
		if _, err := input.Seek(0, io.SeekStart); err != nil {
			return err
		}
		settings, err := workerSettings(home, job.Project)
		if err != nil {
			return err
		}
		run := []string{"nice", "-n", jobNice, exe, "worker", "execute", id}
		if cpus := settings["RLOCK_CPUS"]; cpus != "" {
			run = append([]string{"taskset", "-c", cpus}, run...)
		}
		cmd := exec.Command(run[0], run[1:]...)
		cmd.Stdin = input
		cmd.Dir = filepath.Join(dir, job.Cwd)
		cmd.Env = append(cmd.Environ(), "RLOCK_SOURCE="+source, "RLOCK_BRANCH="+job.Branch, "RLOCK_COMMIT="+job.Commit)
		for k, v := range job.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		for k, v := range settings {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		log, err := os.Create(filepath.Join(dir, "log"))
		if err != nil {
			return err
		}
		defer log.Close()
		for _, name := range []string{"stdout", "stderr"} {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
				return err
			}
		}
		cmd.Stdout, cmd.Stderr = log, log
		if job.tracked() {
			lock, err := enqueue(dir, id, job, cmd)
			if err != nil {
				return err
			}
			defer lock.Close()
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	case "execute":
		var job Job
		if err := json.NewDecoder(os.Stdin).Decode(&job); err != nil {
			return err
		}
		tracked := job.tracked()
		if tracked {
			claim()
			job.ID = id
		}
		early := make(chan os.Signal, 1)
		signal.Notify(early, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
		pid := []byte(strconv.Itoa(os.Getpid()))
		if err := os.WriteFile(pidFile, pid, 0600); err != nil {
			return err
		}
		defer os.Remove(pidFile)
		stopOut, err := mirror(&os.Stdout, filepath.Join(dir, "stdout"))
		if err != nil {
			return err
		}
		stopErr, err := mirror(&os.Stderr, filepath.Join(dir, "stderr"))
		if err != nil {
			stopOut()
			return err
		}
		if err := keepBase(home, dir, job.Base); err != nil {
			fmt.Fprintln(os.Stderr, "[rlock] could not keep a copy for the next job:", err)
		}
		before := manifest(dir)
		rec := history.Run{Start: time.Now(), Resource: job.Resource, Project: job.Project, Worktree: job.Worktree, Command: job.Display, Outcome: history.Interrupted, ExitCode: 130}
		abandoned := false
		if tracked && cancelRequested(dir) {
			select {
			case early <- syscall.SIGINT:
			default:
			}
		}
		select {
		case <-early:
		default:
			finished, left := make(chan struct{}), make(chan bool, 1)
			go func() {
				gone := job.Attended && callerOf(dir).Left(finished)
				if gone {
					syscall.Kill(-os.Getpid(), syscall.SIGINT)
				}
				left <- gone
			}()
			if tracked {
				go remind(dir, finished)
			}
			job.Withdrawn = func() bool {
				_, err := os.Stat(filepath.Join(dir, withdrawFile))
				return err == nil
			}
			rec = run(job)
			close(finished)
			abandoned = <-left
		}
		stopOut()
		stopErr()
		if abandoned {
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
			return startCleanup(home)
		}
		changes := compare(before, manifest(dir))
		if err := changes.dropIgnored(dir, job.Trees, before); err != nil {
			fmt.Fprintln(os.Stderr, "[rlock] could not check for ignored files:", err)
		}
		changed, err := json.Marshal(changes)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, changesFile), changed, 0600); err != nil {
			return err
		}
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if err := os.WriteFile(result+".tmp", data, 0600); err != nil {
			return err
		}
		if err := os.Rename(result+".tmp", result); err != nil || !tracked {
			return err
		}
		if err := finishJob(dir, rec); err != nil {
			return err
		}
		if !job.Detach {
			return nil
		}
		if err := os.Remove(pidFile); err != nil {
			return err
		}
		return startCleanup(home)
	case "attend":
		gone, err := callerOf(dir).Attend(os.Stdin)
		if err != nil {
			return err
		}
		return follow(dir, gone, from)
	case "follow":
		return follow(dir, nil, from)
	case "result", "changes":
		data, err := os.ReadFile(filepath.Join(dir, action))
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(data)
		return err
	case "cancel":
		if isTracked(dir) {
			return requestCancel(dir, defaultGrace)
		}
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return err
		}
		pid, err := strconv.Atoi(string(data))
		if err != nil || pid < 2 {
			return errors.New("invalid worker pid")
		}
		return syscall.Kill(-pid, syscall.SIGINT)
	case "withdraw":
		return os.WriteFile(filepath.Join(dir, withdrawFile), nil, 0600)
	case "clean":
		for tries := 0; ; tries++ {
			if !living(dir) {

				break
			}
			if tries == 20 {
				return errors.New("job may still be running")
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		return startCleanup(home)
	default:
		return fmt.Errorf("unknown worker action %q", action)
	}
}

func follow(dir string, gone <-chan struct{}, from [2]int64) error {
	out, err := os.Open(filepath.Join(dir, "stdout"))
	if err != nil {
		return err
	}
	defer out.Close()
	diagnostic, err := os.Open(filepath.Join(dir, "stderr"))
	if err != nil {
		return err
	}
	defer diagnostic.Close()
	for i, f := range []*os.File{out, diagnostic} {
		if _, err := f.Seek(from[i], io.SeekStart); err != nil {
			return err
		}
	}
	for misses := 0; ; {
		_, err := os.Stat(filepath.Join(dir, "result"))
		if _, e := io.Copy(os.Stdout, out); e != nil {
			return e
		}
		if _, e := io.Copy(os.Stderr, diagnostic); e != nil {
			return e
		}
		if err == nil {
			return nil
		}
		if !running(filepath.Join(dir, "pid")) {
			misses++
			if misses > 40 {
				return errors.New("worker did not finish")
			}
		}
		select {
		case <-gone:
			return errors.New("the caller is gone")
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func running(pidFile string) bool {
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(string(data))
	return err == nil && pid > 1 && syscall.Kill(pid, 0) == nil
}

func SpareSettings(home, project string) (map[string]map[string]string, error) {
	all, err := readSettings(home)
	if err != nil || project == "" {
		return nil, err
	}
	spare := map[string]map[string]string{}
	for section, settings := range all {
		if name, ok := strings.CutPrefix(section, project+":"); ok && name != "" {
			spare[name] = settings
		}
	}
	return spare, nil
}

func readSettings(home string) (map[string]map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(home, ".config", "rlock", "worker.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all map[string]map[string]string
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	return all, nil
}

func workerSettings(home, project string) (map[string]string, error) {
	all, err := readSettings(home)
	if err != nil || all == nil {
		return nil, err
	}
	settings := map[string]string{}
	maps.Copy(settings, all["*"])
	maps.Copy(settings, all[project])
	return settings, nil
}

func baseName(ctx context.Context, root string) string {
	common, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		common = []byte(root)
	}
	return fmt.Sprintf("%x", sha256.Sum256(bytes.TrimSpace(common)))[:16]
}

func keepBase(home, dir, name string) error {
	if !validBase.MatchString(name) {
		return nil
	}
	base := filepath.Join(home, baseCache, name)
	for _, top := range []string{sourceDir, outsideDir} {
		if _, err := os.Stat(filepath.Join(dir, top)); err != nil {
			continue
		}
		if err := os.MkdirAll(filepath.Join(base, top), 0700); err != nil {
			return err
		}
		out, err := exec.Command("flock", "-n", "-E", "0", base+".lock", "rsync", "-a", "--delete", filepath.Join(dir, top)+"/", filepath.Join(base, top)+"/").CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
		}
	}
	if strings.HasPrefix(name, ownBase) {
		return dropOldBases(home, name)
	}
	return nil
}

func mirror(stream **os.File, path string) (func(), error) {
	original := *stream
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		file.Close()
		return nil, err
	}
	*stream = w
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer file.Close()
		defer r.Close()
		io.Copy(io.MultiWriter(file, original), r)
	}()
	return func() {
		*stream = original
		w.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			r.Close()
			<-done
		}
	}, nil
}
