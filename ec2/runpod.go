package ec2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	ec2scripts "github.com/pubhond/rlock/provisioning/ec2"
)

const (
	runpodAPI = "https://api.runpod.io/v2"
	// setupLease stops a pod that was started but never got its worker, say
	// because rlock was killed meanwhile.
	setupLease  = 30 * time.Minute
	podPatience = 10 * time.Minute
	otherQueue  = 73
)

// podSettings is runpod.json, for one pod that rlock starts when there is work.
type podSettings struct {
	APIKeyFile    string   `json:"api_key_file"`
	Image         string   `json:"image"`
	GPU           string   `json:"gpu"`
	GPUCount      int      `json:"gpu_count"`
	CPU           string   `json:"cpu"`
	VCPUs         int      `json:"vcpus"`
	DiskGB        int      `json:"disk_gb"`
	VolumeGB      int      `json:"volume_gb"`
	NetworkVolume string   `json:"network_volume_id"`
	Cloud         string   `json:"cloud"`
	DataCenters   []string `json:"data_centers"`
	Projects      []string `json:"projects"`
	MaxHours      float64  `json:"max_hours"`
	IdleMinutes   int      `json:"idle_minutes"`
	Jobs          int      `json:"jobs"`
	MaxHourlyUSD  float64  `json:"max_hourly_usd"`

	dir string
	// mayCreate is set where a new pod is wanted. Looking at or cancelling a
	// batch must never rent a machine that cannot hold it.
	mayCreate bool
}

// LoadRunPod reads runpod.json beside the global config.
func LoadRunPod(global string) (Config, error) {
	base := filepath.Dir(global)
	path := filepath.Join(base, "runpod.json")
	var c Config
	data, err := os.ReadFile(path)
	if err != nil {
		return c, fmt.Errorf("RunPod needs a private %s: %w", path, err)
	}
	p := podSettings{GPUCount: 1, VCPUs: 4, DiskGB: 40, VolumeGB: 50, Cloud: "SECURE", MaxHours: 24, IdleMinutes: 10, Jobs: 1}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil || !json.Valid(data) {
		return c, fmt.Errorf("invalid %s: %v", path, err)
	}
	switch {
	case p.Image == "" || (p.GPU == "") == (p.CPU == ""):
		err = errors.New(`"image" and one of "gpu" or "cpu" are needed`)
	case p.CPU != "" && p.NetworkVolume == "":
		err = errors.New(`a CPU pod needs a "network_volume_id", or its results are lost when it stops`)
	case p.GPUCount < 1 || p.VCPUs < 2 || p.DiskGB < 10 || p.VolumeGB < 10 || p.Jobs < 1:
		err = errors.New(`"gpu_count" and "jobs" must be at least 1, "vcpus" 2, "disk_gb" and "volume_gb" 10`)
	case p.MaxHours < 1 || p.MaxHours > 168 || p.IdleMinutes < 1:
		err = errors.New(`"max_hours" must be 1 to 168 and "idle_minutes" at least 1`)
	case len(p.Projects) == 0 || slices.ContainsFunc(p.Projects, func(s string) bool { return !filepath.IsAbs(s) }):
		err = errors.New(`"projects" needs the full paths of the checkouts that may be sent`)
	}
	if err != nil {
		return c, fmt.Errorf("invalid %s: %w", path, err)
	}
	p.dir = filepath.Join(base, "runpod")
	return Config{Projects: p.Projects, dir: p.dir, pod: &p}, nil
}

type pod struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Image     string     `json:"image"`
	Status    string     `json:"status"`
	Cost      float64    `json:"cost"` // per hour of running, shown when stopped too
	StartedAt *time.Time `json:"startedAt"`
	StopAt    *time.Time `json:"stopAt"`
	SSH       struct {
		Direct *struct {
			Host     string `json:"host"`
			Port     int    `json:"port"`
			Username string `json:"username"`
		} `json:"direct"`
	} `json:"ssh"`
	GPU *podSize `json:"gpu"`
	CPU *podSize `json:"cpu"`
}

type podSize struct {
	VCPUs  float64 `json:"vcpuCount"`
	Memory float64 `json:"memory"` // GB
}

var errNoPod = errors.New("there is no such pod")

func apiBase() string {
	// For tests only, so it must not be able to send the key to another host.
	if u, err := url.Parse(os.Getenv("RLOCK_RUNPOD_API")); err == nil && u.Hostname() == "127.0.0.1" {
		return u.String()
	}
	return runpodAPI
}

func (p *podSettings) key() (string, error) {
	if p.APIKeyFile != "" {
		path := p.APIKeyFile
		if rest, ok := strings.CutPrefix(path, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			path = filepath.Join(home, rest)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("RunPod API key: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	if key := os.Getenv("RUNPOD_API_KEY"); key != "" {
		return key, nil
	}
	return "", errors.New(`set "api_key_file" in runpod.json, or RUNPOD_API_KEY`)
}

func (p *podSettings) call(ctx context.Context, method, path string, body, answer any) error {
	key, err := p.key()
	if err != nil {
		return err
	}
	var send io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		send = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, apiBase()+path, send)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("User-Agent", "rlock")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("RunPod: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("RunPod: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		return errNoPod
	}
	if resp.StatusCode >= 300 {
		var problem struct{ Title, Detail string }
		json.Unmarshal(data, &problem)
		said := strings.TrimSpace(problem.Title + " " + problem.Detail)
		return fmt.Errorf("RunPod %s %s: %d %s", method, path, resp.StatusCode, said)
	}
	if answer == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, answer)
}

func (p *podSettings) action(ctx context.Context, id, action string, stopAt time.Time) error {
	body := map[string]any{"action": action}
	if !stopAt.IsZero() {
		body["stopAt"] = stopAt.UTC().Format(time.RFC3339)
	}
	return p.call(ctx, http.MethodPost, "/pods/"+id+"/action", body, nil)
}

// lease moves the time at which RunPod stops the pod by itself, whatever happens here.
func (p *podSettings) lease(ctx context.Context, id string, until time.Time) error {
	return p.call(ctx, http.MethodPatch, "/pods/"+id, map[string]any{"stopAt": until.UTC().Format(time.RFC3339)}, nil)
}

// sshKey makes the key of this machine for its pod, and returns the public part.
func (p *podSettings) sshKey(ctx context.Context) (string, error) {
	if err := os.MkdirAll(filepath.Join(p.dir, "hosts"), 0700); err != nil {
		return "", err
	}
	path := filepath.Join(p.dir, "key")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		cmd := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "rlock", "-f", path)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("ssh-keygen: %w: %s", err, out)
		}
	} else if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path + ".pub")
	return strings.TrimSpace(string(data)), err
}

// name tells the pods of this machine from others in the same account.
func podName(publicKey string) string {
	sum := sha256.Sum256([]byte(publicKey))
	return fmt.Sprintf("rlock-%x", sum[:4])
}

// savedPod is pod.json. Ready is set once the pod has had a worker: until then it
// holds nothing that would be lost with it.
type savedPod struct {
	ID    string `json:"id"`
	Ready bool   `json:"ready"`
}

func (p *podSettings) saved() savedPod {
	var s savedPod
	data, err := os.ReadFile(filepath.Join(p.dir, "pod.json"))
	if err != nil || json.Unmarshal(data, &s) != nil {
		return savedPod{}
	}
	return s
}

func (p *podSettings) save(id string, ready bool) error {
	data, err := json.Marshal(savedPod{id, ready})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(p.dir, "pod.json"), data, 0600)
}

// find returns the pod of this machine, or nil when there is none.
func (p *podSettings) find(ctx context.Context) (*pod, error) {
	if id := p.saved().ID; id != "" {
		var found pod
		err := p.call(ctx, http.MethodGet, "/pods/"+id, nil, &found)
		switch {
		case errors.Is(err, errNoPod) || err == nil && found.Status == "TERMINATED":
		case err != nil:
			return nil, err
		default:
			return &found, nil
		}
	}
	// A create whose answer got lost still made a pod, which is billed.
	data, err := os.ReadFile(filepath.Join(p.dir, "key.pub"))
	if err != nil {
		return nil, nil
	}
	name := podName(strings.TrimSpace(string(data)))
	var list struct {
		Pods []pod `json:"pods"`
	}
	if err := p.call(ctx, http.MethodGet, "/pods?limit=1000", nil, &list); err != nil {
		return nil, err
	}
	for _, found := range list.Pods {
		if found.Name == name && found.Status != "TERMINATED" {
			return &found, p.save(found.ID, true)
		}
	}
	return nil, nil
}

func (p *podSettings) create(ctx context.Context, publicKey string) (*pod, error) {
	body := map[string]any{
		"name":  podName(publicKey),
		"image": p.Image,
		"disk":  p.DiskGB,
		"cloud": p.Cloud,
		"ports": []string{"22/tcp"},
		"env":   map[string]string{"PUBLIC_KEY": publicKey},
		// Set on the pod itself, so that it stops even if this machine never returns.
		"stopAt": time.Now().Add(setupLease).UTC().Format(time.RFC3339),
		// A restart wipes the container disk, and with it the worker.
		"restarts": map[string]string{"policy": "NEVER"},
	}
	mounts := map[string]any{}
	if p.NetworkVolume != "" {
		mounts["network"] = []map[string]string{{"volumeId": p.NetworkVolume, "path": "/workspace"}}
	} else {
		mounts["persistent"] = map[string]any{"size": p.VolumeGB, "path": "/workspace"}
	}
	body["mounts"] = mounts
	if p.GPU != "" {
		body["gpu"] = map[string]any{"id": p.GPU, "count": p.GPUCount}
	} else {
		body["cpu"] = map[string]any{"id": p.CPU, "vcpuCount": p.VCPUs}
	}
	if len(p.DataCenters) > 0 {
		body["dataCenterIds"] = p.DataCenters
	}
	var made pod
	if err := p.call(ctx, http.MethodPost, "/pods", body, &made); err != nil {
		return nil, err
	}
	if made.ID == "" {
		return nil, errors.New("RunPod made no pod")
	}
	return &made, p.save(made.ID, false)
}

// A stopped pod comes back with a new host key, so keys are kept per start.
func (p *podSettings) knownHosts(found pod) string {
	var started int64
	if found.StartedAt != nil {
		started = found.StartedAt.Unix()
	}
	return filepath.Join(p.dir, "hosts", found.ID+"-"+strconv.FormatInt(started, 10)+".keys")
}

var podHostKey = regexp.MustCompile(`(?m)^(?:ssh|ecdsa)-[a-z0-9@.-]+ [A-Za-z0-9+/=]+`)

func (p *podSettings) trust(ctx context.Context, found pod) error {
	hosts := p.knownHosts(found)
	if _, err := os.Stat(hosts); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var answer struct{ Stdout string }
	body := map[string]any{"command": []string{"sh", "-c", "cat /etc/ssh/ssh_host_*_key.pub"}}
	err := p.call(ctx, http.MethodPost, "/pods/"+found.ID+"/exec", body, &answer)
	var known []byte
	for _, key := range podHostKey.FindAllString(answer.Stdout, -1) {
		known = fmt.Appendf(known, "%s %s\n", found.ID, key)
	}
	if err == nil && known == nil {
		err = errors.New("it gave none")
	}
	if err != nil {
		return fmt.Errorf("could not get the host key of pod %s from RunPod: %w", found.ID, err)
	}
	if err := os.WriteFile(hosts+".new", known, 0600); err != nil {
		return err
	}
	return os.Rename(hosts+".new", hosts)
}

func (p *podSettings) connection(found pod) connection {
	direct := found.SSH.Direct
	return connection{
		started: found.StartedAt,
		host:    direct.Username + "@" + direct.Host, hourly: found.Cost, instanceType: cmpGPU(p), market: "on-demand",
		options: []string{"-F", "/dev/null", "-T", "-i", filepath.Join(p.dir, "key"), "-p", strconv.Itoa(direct.Port), "-oIdentitiesOnly=yes", "-oBatchMode=yes", "-oConnectTimeout=10", "-oServerAliveInterval=10", "-oServerAliveCountMax=3", "-oStrictHostKeyChecking=yes", "-oHostKeyAlias=" + found.ID, "-oUserKnownHostsFile=" + p.knownHosts(found)},
	}
}

func cmpGPU(p *podSettings) string {
	if p.GPU != "" {
		return p.GPU
	}
	return p.CPU
}

// bootstrap installs the worker and starts its queue, which is kept on the
// volume so that it outlasts a stop of the pod. Each machine has a queue of its
// own, because a network volume can be shared by several pods.
func (p *podSettings) bootstrap(ctx context.Context, conn connection, found pod, name string) error {
	var size podSize
	for _, s := range []*podSize{found.CPU, found.GPU} {
		if s != nil {
			size = *s
		}
	}
	script := fmt.Sprintf(`set -eu
if ! command -v rsync >/dev/null || ! command -v flock >/dev/null || ! command -v python3 >/dev/null; then
  apt-get update -qq >/dev/null
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq rsync util-linux python3 >/dev/null
fi
home=/workspace/rlock/%s
for other in /workspace/rlock/*/queue; do
  if %t && [ -d "$other" ] && [ "$other" != "$home/queue" ]; then
    echo "[rlock] $other belongs to another machine. A job there could change what this machine gets back, so each machine needs a network volume of its own. If that machine no longer uses this one, remove its folder." >&2
    exit %d
  fi
done
mkdir -p "$home/queue" /workspace/rlock/cache /usr/local/lib/rlock
ln -sfn "$home/queue" "$HOME/queue"
cat >/usr/local/lib/rlock/worker.py.new <<'RLOCK_WORKER_PY'
%sRLOCK_WORKER_PY
mv /usr/local/lib/rlock/worker.py.new /usr/local/lib/rlock/worker.py
cat >/usr/local/bin/rlock-worker <<'RLOCK_WRAPPER'
#!/bin/sh
export RLOCK_POD=runpod RLOCK_CORES=%d RLOCK_MEMORY_MB=%d RLOCK_WORK=/tmp/rlock-work
exec python3 -I -B /usr/local/lib/rlock/worker.py "$@"
RLOCK_WRAPPER
chmod 755 /usr/local/bin/rlock-worker
# The lock, not the status file, tells whether a scheduler runs: the file can be
# left from just before a stop.
if flock -n "$home/queue/scheduler.lock" true; then
  rm -f "$home/queue/status.json"
  nohup /usr/local/bin/rlock-worker serve %d %d >>"$home/serve.log" 2>&1 </dev/null &
fi
for i in $(seq 30); do
  /usr/local/bin/rlock-worker status >/dev/null 2>&1 && exit 0
  sleep 1
done
tail -n 20 "$home/serve.log" >&2
exit 1
`, name, p.mayCreate, otherQueue, ec2scripts.Worker, int(size.VCPUs), int(size.Memory*1024), p.Jobs, p.IdleMinutes*60)
	cmd := exec.CommandContext(ctx, "ssh", slices.Concat(conn.options, []string{conn.host, "bash", "-s"})...)
	cmd.Stdin = strings.NewReader(script)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}

// connectPod is connect for a pod. With start it wakes or, where wanted, makes
// the pod and sets up its worker.
func (c Config) connectPod(ctx context.Context, start bool) (connection, string, error) {
	p := c.pod
	var none connection
	var publicKey string
	if start {
		var err error
		if publicKey, err = p.sshKey(ctx); err != nil {
			return none, "", err
		}
		// Two submissions at once must not rent two machines.
		lock, err := os.OpenFile(filepath.Join(p.dir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return none, "", err
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			return none, "", err
		}
	}
	found, err := p.find(ctx)
	if err != nil {
		return none, "", err
	}
	woken := false
	if found == nil {
		switch {
		case !start:
			return none, "none", nil
		case !p.mayCreate && p.NetworkVolume != "":
			return none, "none", errors.New("the pod no longer exists. What it saved is still on the network volume: rlock runpod start rents a new pod, which also runs what still waits there, and then try again")
		case !p.mayCreate:
			return none, "none", errors.New("the pod no longer exists, so what was on its disk is gone")
		}
		fmt.Fprintln(os.Stderr, "[rlock] renting a RunPod pod")
		if found, err = p.create(ctx, publicKey); err != nil {
			return none, "", err
		}
		woken = true
	}
	unused := start && !p.saved().Ready
	// A machine that this call started must not stay on if it cannot be used. One
	// that never worked is deleted, so that its disk is not paid for and the next
	// call rents what runpod.json says by then.
	give := func(err error) (connection, string, error) {
		stopping, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		switch {
		case unused:
			if e := p.call(stopping, http.MethodDelete, "/pods/"+found.ID, nil, nil); e != nil && !errors.Is(e, errNoPod) {
				return none, "", errors.Join(err, fmt.Errorf("could not delete pod %s, check the RunPod console: %w", found.ID, e))
			}
			os.Remove(filepath.Join(p.dir, "pod.json"))
			err = fmt.Errorf("%w. The pod was deleted again", err)
		case woken:
			if e := p.action(stopping, found.ID, "stop", time.Time{}); e != nil {
				err = errors.Join(err, fmt.Errorf("could not stop pod %s, check the RunPod console: %w", found.ID, e))
			}
		}
		return none, "", err
	}
	// Collecting and cancelling stay possible whatever the price, new work does not.
	if start && p.mayCreate {
		if p.MaxHourlyUSD > 0 && found.Cost > p.MaxHourlyUSD {
			err := fmt.Errorf("pod %s costs $%.2f an hour, more than max_hourly_usd ($%.2f)", found.ID, found.Cost, p.MaxHourlyUSD)
			if !unused {
				err = fmt.Errorf("%w. Raise the limit, or collect its results and run rlock runpod delete -force", err)
			}
			return give(err)
		}
		if !unused && found.Image != "" && found.Image != p.Image {
			fmt.Fprintf(os.Stderr, "[rlock] pod %s was made with image %s, not the one in runpod.json. A new pod takes the new settings: collect its results, then rlock runpod delete -force.\n", found.ID, found.Image)
		}
	}
	deadline, told := time.Now().Add(podPatience), false
	for {
		switch found.Status {
		case "EXITED", "ERROR":
			if !start {
				return none, "stopped", nil
			}
			if !woken {
				fmt.Fprintln(os.Stderr, "[rlock] starting RunPod pod", found.ID)
				if err := p.action(ctx, found.ID, "start", time.Now().Add(setupLease)); err != nil {
					return none, "", err
				}
				woken = true
			}
		case "RUNNING":
			if found.SSH.Direct == nil {
				break
			}
			conn := p.connection(*found)
			err := p.trust(ctx, *found)
			if !start {
				if err != nil {
					return none, "", err
				}
				return conn, "running", nil
			}
			// The server for SSH can take a moment after the container is up.
			if err == nil {
				err = p.bootstrap(ctx, conn, *found, podName(publicKey))
			}
			if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == otherQueue {
				return give(fmt.Errorf("the network volume of pod %s serves another machine", found.ID))
			}
			if err == nil {
				// New work and a start move the stop time, and so does a pod that
				// still has the short one of a start that was cut off.
				if woken || p.mayCreate || found.StopAt != nil && time.Until(*found.StopAt) <= setupLease {
					if err = p.lease(ctx, found.ID, time.Now().Add(time.Duration(p.MaxHours*float64(time.Hour)))); err != nil {
						return give(fmt.Errorf("could not set when the pod stops: %w", err))
					}
				}
				return conn, "running", p.save(found.ID, true)
			}
			if !told && time.Until(deadline) < podPatience-time.Minute {
				told = true
				fmt.Fprintf(os.Stderr, "[rlock] still waiting for pod %s: %v\n", found.ID, err)
			}
			if time.Now().After(deadline) {
				return give(fmt.Errorf("could not set up the worker on pod %s: %w", found.ID, err))
			}
		case "PROVISIONING", "STARTING":
		default:
			return give(fmt.Errorf("pod %s is %q", found.ID, found.Status))
		}
		if !start {
			return none, "pending", nil
		}
		if time.Now().After(deadline) {
			return give(fmt.Errorf("pod %s was not ready after %s. It needs a public IP and an image that runs sshd", found.ID, podPatience))
		}
		select {
		case <-ctx.Done():
			return give(ctx.Err())
		case <-time.After(podPoll):
		}
		var next pod
		if err := p.call(ctx, http.MethodGet, "/pods/"+found.ID, nil, &next); err != nil {
			return give(err)
		}
		found = &next
	}
}

var podPoll = 5 * time.Second

const podIdleScript = `
import fcntl, json, subprocess, time
from pathlib import Path
root=Path.home()/"queue"
with (root/"lock").open("a") as lock, (root/"transfer").open("a") as transfer:
    fcntl.flock(lock,fcntl.LOCK_EX)
    try:
        fcntl.flock(transfer,fcntl.LOCK_EX|fcntl.LOCK_NB)
    except BlockingIOError:
        raise SystemExit("worker has an active transfer")
    status=json.loads(subprocess.check_output(["/usr/local/bin/rlock-worker","status"]))
    if status["running"] or status["queued"] or any(not (p/"results/done.json").exists() for p in (root/"jobs").iterdir()):
        raise SystemExit("worker has unfinished jobs")
    if any(time.time()-p.stat().st_mtime<600 for p in (root/"incoming").iterdir()):
        raise SystemExit("worker is receiving a batch")
    (root/"stopping").touch()
`

// stopPod stops the pod if it has nothing left to do.
func (c Config) stopPod(ctx context.Context) (string, error) {
	p := c.pod
	conn, state, err := c.connect(ctx, false)
	if err != nil || state == "stopped" || state == "none" {
		return state, err
	}
	found, err := p.find(ctx)
	if err != nil || found == nil {
		return "none", err
	}
	remote := func(script string) error {
		cmd := exec.CommandContext(ctx, "ssh", slices.Concat(conn.options, []string{conn.host, "python3", "-"})...)
		cmd.Stdin = strings.NewReader(script)
		return command(cmd)
	}
	switch {
	case state == "running":
		if err := remote(podIdleScript); err != nil {
			return state, err
		}
	case p.saved().Ready:
		return state, errors.New("the pod is still starting, so whether it has unfinished work cannot be checked. Try again shortly, or stop it in the RunPod console")
	}
	if err := p.action(ctx, found.ID, "stop", time.Time{}); err != nil {
		if state == "running" {
			// Or the worker would refuse new batches until it stops by itself.
			err = errors.Join(err, remote(`from pathlib import Path; (Path.home()/"queue/stopping").unlink(missing_ok=True)`))
		}
		return state, err
	}
	return "stopping", nil
}

// deletePod ends the billing for the disk of a stopped pod too, and loses it.
func (c Config) deletePod(ctx context.Context, force bool) error {
	p := c.pod
	found, err := p.find(ctx)
	if err != nil {
		return err
	}
	if found == nil {
		return errors.New("there is no pod")
	}
	if !force {
		lost := "with its disk: results that were not collected, and caches, are lost"
		if p.NetworkVolume != "" {
			lost = "and keeps the network volume, so results and caches stay there: rlock runpod start then rents a new pod to collect them"
		}
		return fmt.Errorf("this deletes pod %s %s. To go ahead: rlock runpod delete -force", found.ID, lost)
	}
	if err := p.call(ctx, http.MethodDelete, "/pods/"+found.ID, nil, nil); err != nil && !errors.Is(err, errNoPod) {
		return err
	}
	return os.Remove(filepath.Join(p.dir, "pod.json"))
}
