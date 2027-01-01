package ec2_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pubhond/rlock/ec2"
)

var errStub = errors.New("stub")

type labels []struct{ Key, Value string }

func (l labels) get(key string) string {
	for _, t := range l {
		if t.Key == key {
			return t.Value
		}
	}
	return ""
}

type cloudVM struct {
	State        struct{ Name string }
	InstanceType string
	Tags         labels
}

type cloudDisk struct {
	Size   int
	Tags   labels
	Device struct {
		DeviceName string
		Ebs        struct {
			SnapshotId, VolumeType         string
			Encrypted, DeleteOnTermination bool
		}
	} `json:"device"`
}

type cloudGroup struct {
	Tags labels
	Open []string `json:"open"`
}

type cloudSnapshot struct {
	State, VolumeId string
	Tags            labels
}

type cloudRequest struct {
	State string
	Tags  labels
}

type cloud struct {
	Instances map[string]cloudVM       `json:"instances"`
	Volumes   map[string]cloudDisk     `json:"volumes"`
	Groups    map[string]cloudGroup    `json:"groups"`
	Snapshots map[string]cloudSnapshot `json:"snapshots"`
	Requests  map[string]cloudRequest  `json:"requests"`
	Log       []string                 `json:"log"`
	Launched  struct {
		Flags map[string][]string `json:"flags"`
		Data  string              `json:"data"`
	} `json:"launched"`
}

func (c cloud) calls(prefix string) int {
	n := 0
	for _, line := range c.Log {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func (c cloud) billed() []string {
	var ids []string
	for id, vm := range c.Instances {
		if vm.State.Name != "terminated" {
			ids = append(ids, id)
		}
	}
	for id := range c.Volumes {
		ids = append(ids, id)
	}
	for id := range c.Groups {
		ids = append(ids, id)
	}
	return ids
}

type agent struct {
	mu        sync.Mutex
	err       error
	installed bool
	installs  int
	removes   int
	onRemove  func()
}

func (a *agent) Install() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.installs++
	a.installed = a.err == nil
	return a.err
}

func (a *agent) Remove() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.removes++
	if a.onRemove != nil {
		a.onRemove()
	}
	a.installed = false
	return nil
}

type fakeWorld struct {
	t       *testing.T
	dir     string
	agent   *agent
	out     *bytes.Buffer
	notices []string
	now     time.Time
	manager ec2.Manager
}

const readyConsole = "RLOCK_HOST ssh-ed25519 AAAAB3\nRLOCK_READY\n"

func newWorld(t *testing.T, changes map[string]any) *fakeWorld {
	t.Helper()
	w := &fakeWorld{t: t, dir: t.TempDir(), agent: &agent{}, out: &bytes.Buffer{}, now: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)}
	t.Setenv("FAKE_AWS", w.dir)
	t.Setenv("RLOCK_DIR", filepath.Join(w.dir, "state"))
	bin := filepath.Join(w.dir, "bin")
	onPath(t, bin)
	files := map[string]string{
		"bin/rsync": `#!/bin/sh
for arg; do to=$arg; done
case "$to" in
 rlock@*) exit 0;;
 *) mkdir -p "$to/main" && echo hello > "$to/main/run.log";;
esac
`,
		"config/ec2-adhoc.json": testSettings,
	}
	for name, source := range map[string]string{"aws": "fake_aws.py", "ssh": "fake_ssh.py", "world.py": "world.py"} {
		data, err := os.ReadFile(filepath.Join("testdata", source))
		if err != nil {
			t.Fatal(err)
		}
		files["bin/"+name] = string(data)
	}
	writeFiles(t, w.dir, files)
	state := map[string]any{
		"console": readyConsole,
		"subnets": []map[string]string{{"SubnetId": "subnet-a", "AvailabilityZone": "us-east-1a", "AvailabilityZoneId": "use1-az1"}, {"SubnetId": "subnet-d", "AvailabilityZone": "us-east-1d", "AvailabilityZoneId": "use1-az4"}},
		"prices": []map[string]string{
			{"AvailabilityZone": "us-east-1a", "InstanceType": "c7i.8xlarge", "SpotPrice": "0.7000"},
			{"AvailabilityZone": "us-east-1d", "InstanceType": "c7a.8xlarge", "SpotPrice": "0.6500"},
			{"AvailabilityZone": "us-east-1d", "InstanceType": "c7i.8xlarge", "SpotPrice": "0.6131"},
			{"AvailabilityZone": "us-east-1f", "InstanceType": "c7i.8xlarge", "SpotPrice": "0.1000"},
		},
		"status": map[string]any{"slots": 24, "running": 0, "queued": 0},
	}
	w.set(state)
	w.set(changes)
	w.manager = ec2.Manager{
		Global:  filepath.Join(w.dir, "config", "config.json"),
		Poll:    5 * time.Millisecond,
		Now:     func() time.Time { return w.now },
		Notify:  func(text string) { w.notices = append(w.notices, text) },
		Agent:   w.agent,
		Address: func(context.Context) (netip.Addr, error) { return netip.MustParseAddr("192.0.2.7"), nil },
		Out:     w.out,
	}
	return w
}

func (w *fakeWorld) raw() map[string]any {
	w.t.Helper()
	state := map[string]any{}
	data, err := os.ReadFile(filepath.Join(w.dir, "world.json"))
	if os.IsNotExist(err) {
		return state
	}
	if err != nil {
		w.t.Fatal(err)
	}
	if err := json.Unmarshal(data, &state); err != nil {
		w.t.Fatal(err)
	}
	return state
}

func (w *fakeWorld) set(changes map[string]any) {
	w.t.Helper()
	state := w.raw()
	for k, v := range changes {
		state[k] = v
	}
	data, err := json.Marshal(state)
	if err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.dir, "world.json"), data, 0600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *fakeWorld) cloud() cloud {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.dir, "world.json"))
	if err != nil {
		w.t.Fatal(err)
	}
	var c cloud
	if err := json.Unmarshal(data, &c); err != nil {
		w.t.Fatal(err)
	}
	return c
}

func (w *fakeWorld) exists(name string) bool {
	_, err := os.Stat(filepath.Join(w.dir, "config", name))
	return err == nil
}

func (w *fakeWorld) up() {
	w.t.Helper()
	if err := w.manager.Up(w.t.Context(), 6); err != nil {
		w.t.Fatalf("up: %v\n%s", err, w.out)
	}
}

func ours(extra map[string]any) map[string]any {
	extra["Tags"] = []map[string]string{{"Key": "ManagedBy", "Value": "rlock"}, {"Key": "RlockAdhoc", "Value": "yes"}}
	return extra
}

func pools(extra map[string]any) map[string]any {
	extra["Tags"] = []map[string]string{{"Key": "ManagedBy", "Value": "rlock"}}
	return extra
}
