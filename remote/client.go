package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/lock"
)

type Config struct {
	Host       string             `json:"host,omitempty"`
	Hosts      []string           `json:"hosts,omitempty"`
	UserBinary bool               `json:"user_binary,omitempty"`
	Local      []string           `json:"local,omitempty"`
	MLSync     bool               `json:"ml_sync,omitempty"`
	Projects   map[string]Project `json:"projects"`
}

type Project struct {
	Auto          []Rule            `json:"auto"`
	Worktrees     bool              `json:"worktrees,omitempty"`
	LocalEnv      []string          `json:"local_env,omitempty"`
	ForwardEnv    []string          `json:"forward_env,omitempty"`
	NpmSetup      string            `json:"npm_setup,omitempty"`
	Exclude       []string          `json:"exclude"`
	Include       []string          `json:"include,omitempty"`
	Artifacts     []string          `json:"artifacts"`
	SendGoModules []string          `json:"send_go_modules,omitempty"`
	SendFolders   map[string]string `json:"send_folders,omitempty"`
}

type Rule struct {
	Dir      string   `json:"dir"`
	Args     []string `json:"args"`
	ExtraArg string   `json:"extra_arg,omitempty"`
	NpmCI    bool     `json:"npm_ci,omitempty"`
	Reports  []string `json:"reports,omitempty"`
}

type Plan struct {
	Host, Root, Cwd string
	Project         Project
	NpmCI           bool
	LocalReason     string
	UserBinary      bool
	// Detachable says that -detach is on here, so messages may suggest it.
	Detachable bool
	// Library says that datasets are on here.
	Library bool
	bundle  *bundle
}

var (
	ErrUnavailable = errors.New("not reachable")
	ErrNotSent     = errors.New("could not send the job")
)

var validHost = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]*$")

var validArtifact = regexp.MustCompile("^[a-zA-Z0-9_./-]+$")

const sshFailed = 255

const sshOptions = "-T -oBatchMode=yes -oStrictHostKeyChecking=yes -oConnectTimeout=4 -oServerAliveInterval=10 -oServerAliveCountMax=3"

func Resolve(path, cwd, target string, args []string) (Plan, error) {
	if target == "local" {
		return Plan{}, nil
	}
	if target != "pc" && target != "auto" {
		return Plan{}, fmt.Errorf("invalid target %q", target)
	}
	cfg, err := readConfig(path)
	if err == nil {
		err = checkHost(cfg.Host)
	}
	if errors.Is(err, os.ErrNotExist) && target == "auto" {
		return Plan{}, nil
	}
	if err != nil {
		return Plan{}, err
	}
	b := cfg.bundle(cwd, args)
	if b.reason == "" && len(b.trees) == 0 {
		b.reason = "this checkout is not enabled in remote.json"
	}
	if target == "auto" && b.reason == "" {
		if b.reason, err = cfg.stays(b); err != nil {
			return Plan{}, err
		}
	}
	if b.reason != "" {
		if target == "pc" {
			return Plan{}, errors.New(b.reason)
		}
		return Plan{LocalReason: b.reason}, nil
	}
	return cfg.plan(b, cwd, args)
}

func (c Config) plan(b *bundle, cwd string, args []string) (Plan, error) {
	root, project := b.trees[0].root, b.trees[0].project
	var rule Rule
	if dir, err := filepath.Rel(root, canonical(cwd)); err == nil && filepath.IsLocal(dir) {
		if rule, err = project.rule(dir, args); err != nil {
			return Plan{}, err
		}
	}
	project.Artifacts = append(slices.Clone(project.Artifacts), rule.Reports...)
	if err := checkPaths(append(slices.Clone(project.Exclude), project.Artifacts...)); err != nil {
		return Plan{}, err
	}
	for _, path := range project.Artifacts {
		if !validArtifact.MatchString(path) || excluded(path, project.Exclude) {
			return Plan{}, fmt.Errorf("invalid artifact path %q", path)
		}
	}
	return Plan{Host: c.Host, Root: root, Cwd: cwd, Project: project, NpmCI: rule.NpmCI, UserBinary: c.UserBinary, bundle: b}, nil
}

func Uploads(path, root string) (Project, error) {
	cfg, err := readConfig(path)
	if errors.Is(err, os.ErrNotExist) {
		return Project{}, nil
	}
	if err != nil {
		return Project{}, fmt.Errorf("cannot tell what to leave out of the upload, %s: %w", path, err)
	}
	project, ok := cfg.entry(root)
	if !ok {
		return Project{}, fmt.Errorf("%s has %w for %s, so rlock cannot tell what to leave out of the upload", path, ErrNoEntry, root)
	}
	if err := checkPaths(project.Exclude); err != nil {
		return Project{}, fmt.Errorf("%s: %w", path, err)
	}
	return Project{Exclude: project.Exclude, Include: project.Include, SendGoModules: project.SendGoModules, SendFolders: project.SendFolders}, nil
}

func (p Plan) Installs(ctx context.Context) []string {
	dirs := p.bundle.installs(ctx, p.Cwd)
	if cwd := p.bundle.place(p.Cwd); p.NpmCI && !slices.Contains(dirs, cwd) {
		dirs = append(dirs, cwd)
	}
	return dirs
}

func checkPaths(paths []string) error {
	for _, p := range paths {
		if !filepath.IsLocal(p) || filepath.Clean(p) != p || p == "." {
			return fmt.Errorf("invalid project path %q", p)
		}
	}
	return nil
}

func (c Config) stays(b *bundle) (string, error) {
	text := b.text.String()
	for _, pattern := range c.Local {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return "", fmt.Errorf("remote.json local: %w", err)
		}
		if hit := re.FindString(text); hit != "" {
			return fmt.Sprintf("remote.json keeps %q on this machine", hit), nil
		}
	}
	for _, t := range b.trees {
		for _, k := range t.project.LocalEnv {
			if k != "" && os.Getenv(k) != "" {
				return k + " is set on this machine", nil
			}
		}
	}
	return "", nil
}

func (p Project) rule(dir string, args []string) (Rule, error) {
	for _, rule := range p.Auto {
		if rule.Dir != dir || len(rule.Args) == 0 || len(args) < len(rule.Args) || !slices.Equal(args[:len(rule.Args)], rule.Args) {
			continue
		}
		extra := args[len(rule.Args):]
		if len(extra) == 0 {
			return rule, nil
		}
		if rule.ExtraArg == "" {
			continue
		}
		pattern, err := regexp.Compile("^(?:" + rule.ExtraArg + ")$")
		if err != nil {
			return Rule{}, err
		}
		if !slices.ContainsFunc(extra, func(arg string) bool { return !pattern.MatchString(arg) || strings.Contains(arg, "..") }) {
			return rule, nil
		}
	}
	return Rule{}, nil
}

func (p Project) forwarded(fix func(string) string) (map[string]string, error) {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		for _, pattern := range p.ForwardEnv {
			ok, err := path.Match(pattern, name)
			if err != nil {
				return nil, fmt.Errorf("forward_env %q: %w", pattern, err)
			}
			if ok {
				env[name] = fix(value)
			}
		}
	}
	return env, nil
}

func gitRoot(p string) string {
	for {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return ""
		}
		p = parent
	}
}

func (c Config) lookup(root string) (Project, bool) {
	for name, project := range c.Projects {
		if canonical(name) == canonical(root) {
			return project, true
		}
	}
	if info, err := os.Lstat(filepath.Join(root, ".git")); err != nil || !info.Mode().IsRegular() {
		return Project{}, false
	}
	return c.worktree(root)
}

func (c Config) worktree(root string) (Project, bool) {
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return Project{}, false
	}
	for main, project := range c.Projects {
		if !project.Worktrees {
			continue
		}
		out, err := exec.Command("git", "-C", main, "worktree", "list", "--porcelain", "-z").Output()
		if err != nil {
			continue
		}
		for field := range bytes.SplitSeq(out, []byte{0}) {
			if string(field) == "worktree "+canonical {
				return project, true
			}
		}
	}
	return Project{}, false
}

func (p Plan) binary() string {
	binary := "rlock"
	if p.UserBinary {
		binary = ".local/bin/rlock"
	}
	return binary
}

func (p Plan) command(ctx context.Context, action, id string, more ...string) *exec.Cmd {
	args := append(strings.Fields(sshOptions), p.Host, p.binary(), "worker", action, id)
	args = append(args, more...)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stderr = os.Stderr
	return cmd
}

func (p Plan) control(action, id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return p.command(ctx, action, id).Run()
}

const prepareDependencies = `n=$1; setup=$2; shift 2
while [ "$n" -gt 0 ]; do
  (cd "$1" && npm ci --prefer-offline --no-audit --no-fund && if [ -n "$setup" ]; then sh -ec "$setup"; fi) >&2
  shift; n=$((n-1))
done
exec "$@"`

func (p Plan) Reachable(ctx context.Context) bool {
	args := append(strings.Fields(sshOptions), p.Host, "true")
	return exec.CommandContext(ctx, "ssh", args...).Run() == nil
}

func (p Plan) State(ctx context.Context, resource string) (lock.State, error) {
	all, err := states(ctx, p.Host, p.binary())
	if err != nil {
		return lock.State{}, err
	}
	for _, state := range all {
		if state.Resource == resource {
			return state, nil
		}
	}
	return lock.State{Resource: resource}, nil
}

func (p Plan) Run(ctx context.Context, job Job) (history.Run, error) {
	var nonce [16]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	var rec history.Run
	if err := CheckRsync(); err != nil {
		return rec, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	prepare := p.command(ctx, "prepare", id)
	out, err := prepare.Output()
	if err != nil {
		if prepare.ProcessState != nil && prepare.ProcessState.ExitCode() == sshFailed {
			return rec, fmt.Errorf("%s: %w", p.Host, ErrUnavailable)
		}
		return rec, fmt.Errorf("%w: prepare %s: %w", ErrNotSent, p.Host, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			if err := p.control("clean", id); err != nil {
				fmt.Fprintln(os.Stderr, "[rlock] remote cleanup:", id, err)
			} else if job.tracked() {
				forget(id)
			}
		}
	}()
	home := strings.TrimSpace(string(out))
	if !filepath.IsAbs(home) {
		return rec, fmt.Errorf("%w: rlock on %s is out of date", ErrNotSent, p.Host)
	}
	fmt.Fprintf(os.Stderr, "[rlock] syncing %s to %s for job %s\n", job.Project, p.Host, id)
	shipped, err := os.MkdirTemp("", "rlock-src-")
	if err != nil {
		return rec, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	defer os.RemoveAll(shipped)
	if err := p.fill(ctx, &job, shipped, home); err != nil {
		return rec, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	dest := p.Host + ":" + workspace(id) + "/"
	base := path.Join(baseCache, job.Base)
	remote := fmt.Sprintf("mkdir -p %s && flock -s %s.lock rsync", base, base)
	sync := exec.CommandContext(ctx, "rsync", "-rltpzc", "--copy-dest="+path.Join(home, "..", "..", "..", "..", base), "--rsync-path="+remote, "-e", "ssh "+sshOptions, shipped+"/", dest)
	sync.Stderr = os.Stderr
	if err := sync.Run(); err != nil {
		return rec, fmt.Errorf("%w: sync: %w", ErrNotSent, err)
	}
	if job.tracked() {
		p.reportNotSent(ctx)
	}
	job.Attended = !job.Detach
	action, wait := "start", cancelWait
	if job.tracked() {
		action, wait, job.ID = "submit", cancelWait+defaultGrace, id
		if err := p.remember(id, home, shipped); err != nil {
			return rec, fmt.Errorf("%w: %w", ErrNotSent, err)
		}
	}
	data, err := json.Marshal(job)
	if err != nil {
		return rec, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	fmt.Fprintf(os.Stderr, "[rlock] dispatching %s to %s\n", id, p.Host)
	cleanup = false
	start := p.command(ctx, action, id)
	start.Stdin = bytes.NewReader(data)
	err = start.Run()
	if job.tracked() && refused(ctx, err) {
		cleanup = true
		return rec, fmt.Errorf("%w: %s did not accept it: %w", ErrNotSent, p.Host, err)
	}
	if job.Detach {
		cleanup, err = p.submitted(ctx, id, err)
		return history.Run{JobID: id, Host: p.Host}, err
	}
	var lost time.Duration
	if err == nil {
		restore := func(line string) string { return p.bundle.restore(line, home) }
		stdout, stderr := &lineWriter{to: os.Stdout, fix: restore}, &lineWriter{to: os.Stderr, fix: restore}
		lost, err = p.attend(ctx, id, stdout, stderr)
		stdout.Flush()
		stderr.Flush()
	}
	if ctx.Err() != nil {
		if e := p.control("cancel", id); e != nil {
			fmt.Fprintln(os.Stderr, "[rlock] cancellation unconfirmed:", e)
		} else if rec, e := p.stopped(id, wait); e == nil {
			cleanup = true
			return rec, fmt.Errorf("job %s was cancelled on %s", id, p.Host)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] checking result after disconnect:", err)
	}
	rec, err = p.Result(id)
	if err != nil && ctx.Err() != nil {
		return rec, fmt.Errorf("job %s cancellation requested, verify on %s: %w", id, p.Host, ctx.Err())
	}
	if err != nil {
		return rec, fmt.Errorf("%s: %w", goneMessage(id, p.Host, lost, p.Detachable), err)
	}
	collectCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer stop()
	returned := p.bringBack(collectCtx, id, home, shipped)
	cleanup = p.collect(collectCtx, id, rec) && returned == nil
	if job.tracked() {
		cleanup = p.attachedArtifacts(ctx, id) && cleanup
	}
	if returned != nil {
		return rec, fmt.Errorf("the job finished on %s with exit code %d, but not every file it changed was copied back: %w", p.Host, rec.ExitCode, returned)
	}
	return rec, nil
}

func (p Plan) stopped(id string, wait time.Duration) (history.Run, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	follow := p.command(ctx, "follow", id)
	follow.Stderr = nil
	if err := follow.Run(); err != nil {
		return history.Run{}, err
	}
	return p.Result(id)
}

func (p Plan) fill(ctx context.Context, job *Job, dst, home string) error {
	job.Branch = p.revision(ctx, "--abbrev-ref")
	job.Commit = p.revision(ctx, "--short")
	job.Base = p.baseName(ctx)
	for _, t := range p.bundle.trees {
		job.Trees = append(job.Trees, t.at)
	}
	if err := p.pack(ctx, job, dst, home); err != nil {
		return err
	}
	return p.bundle.shipGit(ctx, p.Host, dst, home)
}

func (p Plan) pack(ctx context.Context, job *Job, dst, home string) error {
	job.Cwd = p.bundle.place(p.Cwd)
	fix := func(text string) string { return p.bundle.rewrite(text, home) }
	args := make([]string, 0, len(job.Args))
	for _, arg := range job.Args {
		args = append(args, fix(arg))
	}
	var err error
	if job.Env, err = p.Project.forwarded(fix); err != nil {
		return err
	}
	if installs := p.Installs(ctx); len(installs) > 0 && job.Image == "" {
		prefix := []string{"sh", "-ec", prepareDependencies, "rlock-prepare", strconv.Itoa(len(installs)), p.Project.NpmSetup}
		for _, dir := range installs {
			prefix = append(prefix, home+"/"+dir)
		}
		args = append(prefix, args...)
	}
	job.Args = args
	return p.bundle.stage(ctx, dst, home, p.Cwd)
}

type lineWriter struct {
	to   io.Writer
	fix  func(string) string
	rest []byte
	seen int64
}

func (w *lineWriter) Write(data []byte) (int, error) {
	w.seen += int64(len(data))
	w.rest = append(w.rest, data...)
	end := bytes.LastIndexByte(w.rest, '\n') + 1
	if end == 0 {
		return len(data), nil
	}
	_, err := io.WriteString(w.to, w.fix(string(w.rest[:end])))
	w.rest = append(w.rest[:0], w.rest[end:]...)
	return len(data), err
}

func (w *lineWriter) Flush() {
	io.WriteString(w.to, w.fix(string(w.rest)))
	w.rest = nil
}

func (p Plan) revision(ctx context.Context, option string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", p.Root, "rev-parse", option, "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (p Plan) collect(ctx context.Context, id string, rec history.Run) bool {
	saveLog := rec.Outcome != history.OK
	if !saveLog && len(p.Project.Artifacts) == 0 {
		return true
	}
	out, err := artifactDir(p.Root, id)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] project artifact directory:", err)
		out, err = os.MkdirTemp("", "rlock-artifacts-"+id+"-")
		if err != nil {
			fmt.Fprintln(os.Stderr, "[rlock] could not save output, retained job", id, err)
			return false
		}
		fmt.Fprintln(os.Stderr, "[rlock] saving output to", out)
	}
	ok := true
	pull := func(part, from, folder string, pick func(string) string) bool {
		err := Receive(id+"-"+part, out, func(dir string) error {
			dst := filepath.Join(dir, folder)
			if err := os.MkdirAll(dst, 0700); err != nil {
				return err
			}
			cmd := exec.CommandContext(ctx, "rsync", "-rt", "--partial", "-e", "ssh "+sshOptions, p.Host+":"+workspace(id)+"/"+from, dst+"/")
			cmd.Stderr = os.Stderr
			return cmd.Run()
		}, pick)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[rlock] retrieval failed, retained job", id, err)
			return false
		}
		return true
	}
	if saveLog {
		rec.Cwd = p.Cwd
		data, err := json.Marshal(rec)
		if err == nil {
			err = os.WriteFile(filepath.Join(out, "result.json"), data, 0600)
		}
		if err != nil {
			ok = false
			fmt.Fprintln(os.Stderr, "[rlock] could not save result:", err)
		}
		log := filepath.Join(out, "run.log")
		if pull("log", "log", ".", func(name string) string {
			if name == "log" {
				return "run.log"
			}
			return ""
		}) {
			fmt.Fprintln(os.Stderr, "[rlock] output:", log)
		} else {
			ok = false
		}
	}
	for i, path := range p.Project.Artifacts {
		probe := append(strings.Fields(sshOptions), p.Host, "test", "-e", workspace(id)+"/src/"+path)
		check := exec.CommandContext(ctx, "ssh", probe...)
		if err := check.Run(); err != nil && check.ProcessState != nil && check.ProcessState.ExitCode() == 1 {
			continue
		}
		if pull(fmt.Sprint("report", i), "src/"+path, filepath.Dir(path), func(name string) string {
			if within(name, filepath.Clean(path)) {
				return name
			}
			return ""
		}) {
			fmt.Fprintln(os.Stderr, "[rlock] report:", filepath.Join(out, heldName(path)))
		} else {
			ok = false
		}
	}
	return ok
}

func artifactDir(root, id string) (string, error) {
	if !validID.MatchString(id) {
		return "", errors.New("invalid job id")
	}
	base := filepath.Join(root, ".rlock-artifacts")
	if err := os.Mkdir(base, 0700); err != nil && !os.IsExist(err) {
		return "", err
	}
	if info, err := os.Lstat(base); err != nil || !info.IsDir() {
		return "", errors.New("unsafe artifact directory")
	}
	ignore, err := os.OpenFile(filepath.Join(base, ".gitignore"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		_, err = ignore.WriteString("*\n")
		err = errors.Join(err, ignore.Close())
	}
	if err != nil && !os.IsExist(err) {
		return "", err
	}
	out := filepath.Join(base, id)
	if err := os.Mkdir(out, 0700); err != nil && !os.IsExist(err) {
		return "", err
	}
	return out, nil
}

func (p Plan) Result(id string) (history.Run, error) {
	var rec history.Run
	if !validID.MatchString(id) {
		return rec, errors.New("invalid job id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	data, err := p.command(ctx, "result", id).Output()
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, err
	}
	if rec.Outcome == "" {
		return rec, errors.New("missing job outcome")
	}
	rec.Host = p.Host
	rec.JobID = id
	return rec, nil
}

func readConfig(path string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, err
	}
	return cfg, cfg.normalize()
}

type noPC struct{}

func (noPC) Error() string { return `remote.json has no "host", so there is no PC` }

func (noPC) Is(target error) bool { return target == os.ErrNotExist }

func checkHost(host string) error {
	if host == "" {
		return noPC{}
	}
	if !validHost.MatchString(host) {
		return errors.New("expected an SSH host alias")
	}
	return nil
}

// loadConfig is readConfig without the rejection of fields this version does
// not use yet, for commands that only need the host list. It fails without a host.
func loadConfig(path string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	if err := cfg.normalize(); err != nil {
		return cfg, err
	}
	return cfg, checkHost(cfg.Host)
}

// normalize fills the hosts list from host, or picks the default host from it,
// and checks every alias. Neither is needed: EC2 and RunPod only use the projects.
func (c *Config) normalize() error {
	if c.Host != "" && !validHost.MatchString(c.Host) {
		return errors.New("expected an SSH host alias")
	}
	if len(c.Hosts) == 0 {
		if c.Host != "" {
			c.Hosts = []string{c.Host}
		}
		return nil
	}
	seen := make(map[string]bool, len(c.Hosts))
	hosts := make([]string, 0, len(c.Hosts))
	for _, host := range c.Hosts {
		if !validHost.MatchString(host) {
			return errors.New("expected an SSH host alias")
		}
		if !seen[host] {
			seen[host] = true
			hosts = append(hosts, host)
		}
	}
	if c.Host == "" {
		c.Host = hosts[0]
	}
	if !seen[c.Host] {
		hosts = append([]string{c.Host}, hosts...)
	}
	c.Hosts = hosts
	return nil
}

// Targets lists the configured hosts, with the default host first.
func (c Config) Targets() []string {
	hosts := slices.Clone(c.Hosts)
	if c.Host == "" {
		return hosts
	}
	if !slices.Contains(hosts, c.Host) {
		hosts = append([]string{c.Host}, hosts...)
	}
	return hosts
}

// Hosts reads the configured host aliases from remote.json, with the default
// host first.
func Hosts(path string) ([]string, error) {
	cfg, err := loadConfig(path)
	if err != nil {
		return nil, err
	}
	return cfg.Targets(), nil
}

type WorkerStatus struct {
	Host      string       `json:"host"`
	Resources []lock.State `json:"resources"`
	Offline   bool         `json:"offline"`
}

func Status(ctx context.Context, path string) (WorkerStatus, error) {
	cfg, err := loadConfig(path)
	if err != nil {
		return WorkerStatus{}, err
	}
	status := WorkerStatus{Host: cfg.Host}
	status.Resources, err = states(ctx, cfg.Host, Plan{UserBinary: cfg.UserBinary}.binary())
	if err != nil {
		status.Offline = true
		return status, fmt.Errorf("%s: %w", cfg.Host, err)
	}
	return status, nil
}

func explained(err error) error {
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return err
	}
	if exit.ExitCode() == sshFailed {
		err = ErrUnavailable
	}
	if said := strings.Join(strings.Fields(string(exit.Stderr)), " "); said != "" {
		err = fmt.Errorf("%w: %s", err, said)
	}
	return err
}

func states(ctx context.Context, host, binary string) ([]lock.State, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := append(strings.Fields(sshOptions), host, binary, "status", "-json")
	data, err := exec.CommandContext(ctx, "ssh", args...).Output()
	if err != nil {
		return nil, explained(err)
	}
	var found []lock.State
	if err := json.Unmarshal(data, &found); err != nil {
		return nil, err
	}
	return found, nil
}
