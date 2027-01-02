package ec2

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pubhond/rlock/remote"
)

var errCapacity = errors.New("AWS has no capacity for this worker in its availability zone")

type Config struct {
	Profile  string   `json:"profile"`
	Region   string   `json:"region"`
	Account  string   `json:"account"`
	Instance string   `json:"instance"`
	Hourly   float64  `json:"hourly_usd"`
	Projects []string `json:"projects"`
	Adhoc    *Adhoc   `json:"adhoc,omitempty"`
	dir      string
	mayStart bool
	pod      *podSettings // set for a RunPod pod
}

type Interruption struct {
	At            int64  `json:"at"`
	Resumed       int64  `json:"resumed,omitempty"`
	InstanceType  string `json:"instance_type"`
	Parts         int    `json:"parts"`
	Saved         int    `json:"saved"`
	Redo          int    `json:"redo"`
	WindowSeconds int    `json:"window_seconds"`
}

type Status struct {
	Name          string         `json:"name,omitempty"`
	Workers       []Status       `json:"workers,omitempty"`
	ReadySeconds  int64          `json:"ready_seconds,omitempty"`
	Periods       []SpotPeriod   `json:"spot_periods,omitempty"`
	Boot          string         `json:"boot,omitempty"`
	Compute       *ComputeCost   `json:"compute,omitempty"`
	Interruptions []Interruption `json:"interruptions,omitempty"`
	Interrupted   bool           `json:"interrupted,omitempty"`
	InstanceType  string         `json:"instance_type,omitempty"`
	Zone          string         `json:"zone,omitempty"`
	Market        string         `json:"market,omitempty"`
	IdleSeconds   int            `json:"idle_seconds,omitempty"`
	StopAt        float64        `json:"stop_at,omitempty"`
	Observed      float64        `json:"observed,omitempty"`
	Jobs          []JobStatus    `json:"jobs,omitempty"`
	CPU           float64        `json:"cpu_pct"`
	Cores         int            `json:"cores"`
	ReservedCores int            `json:"reserved_cores"`
	ReservedMB    int            `json:"reserved_mb"`
	Memory        int            `json:"memory_mb"`
	Used          int            `json:"used_mb"`
	State         string         `json:"state"`
	Slots         int            `json:"slots"`
	Running       int            `json:"running"`
	Queued        int            `json:"queued"`
	Uptime        float64        `json:"uptime"`
	Free          float64        `json:"free_gb"`
	Hourly        float64        `json:"hourly_usd"`
	Spend         float64        `json:"spend"`
}

type connection struct {
	interrupted                bool
	instanceType, zone, market string
	hourly                     float64
	host                       string
	options                    []string
	started                    *time.Time // of a pod
}

func Load(global string) (Config, error) {
	dir := filepath.Dir(global)
	path := filepath.Join(dir, "ec2.json")
	var c Config
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, missing := os.Stat(settingsPath(global)); missing == nil {
			return c, ErrNoWorker
		}
	}
	if err != nil {
		return c, fmt.Errorf("EC2 needs a private %s: %w", path, err)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil || !json.Valid(data) {
		return c, fmt.Errorf("invalid %s", path)
	}
	if !accountID.MatchString(c.Account) || !regexp.MustCompile(`^i-[0-9a-f]{8,17}$`).MatchString(c.Instance) || c.Profile == "" || c.Region == "" || c.Hourly <= 0 {
		return c, fmt.Errorf("invalid EC2 account, instance, profile, region or rate in %s", path)
	}
	c.dir = filepath.Join(dir, "ec2")
	return c, nil
}

func (c Config) Approves(root string) bool {
	if slices.Contains(c.Projects, root) {
		return true
	}
	return c.pod == nil && slices.ContainsFunc(c.Projects, func(main string) bool { return remote.SameProject(main, root) })
}

func (c Config) workerStatus(ctx context.Context) (Status, error) {
	s := Status{Hourly: c.Hourly}
	conn, state, err := c.connect(ctx, false)
	s.State = state
	s.Interrupted = conn.interrupted
	if conn.hourly > 0 {
		s.Hourly = conn.hourly
	}
	s.InstanceType, s.Zone, s.Market = conn.instanceType, conn.zone, conn.market
	if err != nil || state != "running" {
		return s, err
	}
	raw, err := conn.readStatus(ctx)
	if err != nil {
		return s, err
	}
	known := s
	err = json.Unmarshal(raw, &s)
	s.State, s.Market, s.InstanceType, s.Zone, s.Hourly, s.Interrupted = known.State, known.Market, known.InstanceType, known.Zone, known.Hourly, known.Interrupted
	s.Name, s.Workers, s.Compute, s.ReadySeconds, s.Spend = "", nil, nil, 0, 0
	if err != nil {
		return s, err
	}
	if c.pod != nil && conn.started != nil {
		// A container reports how long its host has been up.
		s.Uptime = time.Since(*conn.started).Seconds()
	}
	if c.Adhoc != nil {
		worker, _ := loadState(c.dir)
		s.adhocEnd(worker.idleLimit())
	}
	s.Spend = s.Uptime * s.Hourly / 3600
	return s, nil
}

func (c Config) aws(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	binary, err := exec.LookPath("aws")
	if err != nil {
		for _, path := range []string{"/opt/homebrew/bin/aws", "/usr/local/bin/aws"} {
			if binary, err = exec.LookPath(path); err == nil {
				break
			}
		}
		if err != nil {
			return nil, err
		}
	}
	cmd := exec.CommandContext(ctx, binary, append([]string{"--profile", c.Profile, "--region", c.Region, "--output", "json", "--no-cli-pager"}, args...)...)
	data, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if bytes.Contains(exit.Stderr, []byte("(InsufficientInstanceCapacity)")) {
			return nil, errCapacity
		}
		return nil, fmt.Errorf("AWS %s: %s", args[1], strings.TrimSpace(string(exit.Stderr)))
	}
	return data, err
}

func (c *Config) start(ctx context.Context) error {
	return c.launcher(ctx, "--start", c.Instance)
}

func (c *Config) launcher(ctx context.Context, args ...string) error {
	launcher := filepath.Join(c.dir, "provisioning", "ec2", "launch.py")
	if _, err := os.Stat(launcher); errors.Is(err, os.ErrNotExist) && args[0] == "--start" {
		_, err = c.aws(ctx, "ec2", "start-instances", "--instance-ids", c.Instance)
		return err
	} else if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "python3", append([]string{"-B", launcher, filepath.Join(c.dir, "spot.json")}, args...)...)
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 75 {
		return errCapacity
	}
	if err != nil {
		return err
	}
	fresh, err := Load(filepath.Join(filepath.Dir(c.dir), "config.json"))
	if err != nil {
		return err
	}
	if fresh.Account != c.Account || fresh.Region != c.Region || fresh.Profile != c.Profile {
		return errors.New("worker identity changed during start")
	}
	*c = fresh
	return nil
}

func (c Config) connect(ctx context.Context, start bool) (connection, string, error) {
	if c.pod != nil {
		return c.connectPod(ctx, start)
	}
	var conn connection
	identity, err := c.aws(ctx, "sts", "get-caller-identity")
	if err != nil {
		return conn, "", err
	}
	var caller struct{ Account string }
	if json.Unmarshal(identity, &caller) != nil || caller.Account != c.Account {
		return conn, "", errors.New("AWS profile account mismatch")
	}
	deadline := time.Now().Add(8 * time.Minute)
	requested, discovered := false, false
	for {
		if _, err := os.Stat(filepath.Join(c.dir, "replacement.json")); c.mayStart && err == nil {
			if err = c.start(ctx); err != nil {
				return conn, "", err
			}
		}
		vm, err := c.instance(ctx)
		if err != nil {
			return conn, "", err
		}
		if c.Adhoc != nil && vm.isGone() {
			if start {
				return conn, "terminated", fmt.Errorf("the worker was deleted: %w", ErrNoWorker)
			}
			return conn, "terminated", nil
		}
		if !discovered && (vm.InstanceId == "" || vm.State.Name == "terminated" || vm.State.Name == "shutting-down") {
			if _, err := os.Stat(filepath.Join(c.dir, "spot.json")); err == nil {
				if err := c.launcher(ctx, "--discover"); err != nil {
					return conn, "recovering", err
				}
				discovered = true
				continue
			}
		}
		if vm.InstanceId != c.Instance {
			return conn, "", errors.New("configured instance missing or lacks ManagedBy=rlock")
		}
		conn.instanceType, conn.zone, conn.hourly = vm.InstanceType, vm.Placement.AvailabilityZone, c.Hourly
		conn.market = vm.InstanceLifecycle
		if conn.market == "" {
			conn.market = "on-demand"
		}
		state := vm.State.Name
		conn.interrupted = (state == "stopping" || state == "stopped") && vm.StateReason.Code == "Server.SpotInstanceShutdown"
		delay := 4 * time.Second
		if start && !c.mayStart && (state == "stopped" || state == "stopping") {
			return conn, state, fmt.Errorf("the worker is %s, and only rlock ec2 start wakes it: %w", state, ErrNoWorker)
		}
		switch state {
		case "stopped":
			if !start {
				return conn, state, nil
			}
			if !requested {
				for _, name := range []string{"worker", c.Instance + ".hosts"} {
					if _, err := os.Stat(filepath.Join(c.dir, name)); err != nil {
						return conn, state, err
					}
				}
				err := c.start(ctx)
				switch {
				case errors.Is(err, errCapacity):
					delay = 30 * time.Second
					if time.Until(deadline) < delay {
						return conn, state, err
					}
					fmt.Fprintln(os.Stderr, "[rlock]", err, "– retrying in 30s")
				case err != nil:
					return conn, state, err
				default:
					requested = true
				}
			}
		case "pending", "stopping":
			if !start {
				return conn, state, nil
			}
		case "running":
			if ip, err := netip.ParseAddr(vm.PublicIpAddress); err == nil && ip.Is4() {
				reached := c.reach(ip.String())
				conn.host, conn.options = reached.host, reached.options
				if !start || conn.ssh(ctx, "status").Run() == nil {
					return conn, state, nil
				}
			}
		default:
			return conn, state, fmt.Errorf("worker state %q", state)
		}
		if !start || time.Now().After(deadline) {
			return conn, state, errors.New("worker unavailable, check SSH key and security group source IP")
		}
		select {
		case <-ctx.Done():
			return conn, state, ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (c connection) ssh(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "ssh", slices.Concat(c.options, []string{c.host, "/usr/local/bin/rlock-worker"}, args)...)
}

func (c connection) sync(ctx context.Context, local, remote string, upload bool) error {
	opts := []string{"ssh"}
	for _, arg := range c.options {
		opts = append(opts, "'"+strings.ReplaceAll(arg, "'", "'\\''")+"'")
	}
	from, to := local+"/", c.host+":queue/"+remote+"/"
	flags := []string{"-rltpc", "--delete"}
	if !upload {
		from, to = to, from
		flags = []string{"-rt", "--partial", "--exclude=/done.json"}
	}
	cmd := exec.CommandContext(ctx, "rsync", append(flags, "--rsync-path=flock -s queue/transfer rsync", "-z", "-e", strings.Join(opts, " "), "--", from, to)...)
	cmd.Stderr = os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
}
