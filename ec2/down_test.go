package ec2_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/ec2"
)

const (
	jobA = "aaaaaaaaaaaaaaaaaaaaaaaa"
	jobB = "bbbbbbbbbbbbbbbbbbbbbbbb"
)

func newRunning(t *testing.T, changes map[string]any) *fakeWorld {
	t.Helper()
	w := newWorld(t, map[string]any{"snapshots": map[string]any{
		"snap-0000aaaa": ours(map[string]any{"SnapshotId": "snap-0000aaaa", "State": "completed", "StartTime": "2026-12-01T00:00:00Z"}),
		"snap-0000bbbb": pools(map[string]any{"SnapshotId": "snap-0000bbbb", "State": "completed", "StartTime": "2026-12-02T00:00:00Z"}),
	}})
	w.up()
	w.out.Reset()
	w.notices = nil
	w.set(map[string]any{"log": []string{}, "jobs": map[string]any{}})
	w.set(changes)
	return w
}

func (w *fakeWorld) idle(d time.Duration) {
	w.set(map[string]any{"status": map[string]any{"running": 0, "queued": 0, "idle_seconds": 2400, "observed": 10000, "stop_at": 10000 - d.Seconds() + 2400}})
}

func (w *fakeWorld) busy() {
	w.set(map[string]any{"status": map[string]any{"running": 1, "queued": 0, "idle_seconds": 2400, "observed": 10000}})
}

func (w *fakeWorld) job(id string, code any) {
	w.t.Helper()
	jobs, _ := w.raw()["jobs"].(map[string]any)
	jobs[id] = map[string]any{"code": code}
	w.set(map[string]any{"jobs": jobs})
	record, err := json.Marshal(ec2.Record{ID: id, Target: "ec2", Queued: w.now, Results: filepath.Join(ec2.ResultsDir(), id), Again: "again " + id})
	if err != nil {
		w.t.Fatal(err)
	}
	writeFiles(w.t, w.dir, map[string]string{"config/batches/" + id + ".json": string(record)})
}

func (w *fakeWorld) record(id string) (r ec2.Record, code int, collected bool) {
	w.t.Helper()
	r, err := ec2.LoadRecord(w.manager.Global, id)
	if err != nil {
		w.t.Fatal(err)
	}
	code, _, collected = r.Collected()
	return r, code, collected
}

func (w *fakeWorld) order(want ...string) {
	w.t.Helper()
	log := w.cloud().Log
	for _, step := range want {
		i := slices.IndexFunc(log, func(line string) bool { return strings.HasPrefix(line, step) })
		if i < 0 {
			w.t.Fatalf("%q is missing or too early in\n%s", step, strings.Join(w.cloud().Log, "\n"))
		}
		log = log[i+1:]
	}
}

func (w *fakeWorld) clean() {
	w.t.Helper()
	if left := w.cloud().billed(); left != nil {
		w.t.Errorf("left %v", left)
	}
	for _, name := range []string{"ec2.json", "ec2/adhoc.json", "ec2/adhoc", "ec2/adhoc.pub"} {
		if w.exists(name) {
			w.t.Errorf("%s is still there", name)
		}
	}
	if hosts, _ := filepath.Glob(filepath.Join(w.dir, "config", "ec2", "*.hosts")); hosts != nil {
		w.t.Errorf("left %v", hosts)
	}
	if w.agent.installed {
		w.t.Error("the clean-up job is still installed")
	}
}

func (w *fakeWorld) snapshots() []string {
	var ids []string
	for id := range w.cloud().Snapshots {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (w *fakeWorld) tidy() {
	w.t.Helper()
	if err := w.manager.Tidy(w.t.Context()); err != nil {
		w.t.Fatalf("tidy: %v\n%s", err, w.out)
	}
}

func TestTidyRemoves(t *testing.T) {
	for name, tc := range map[string]struct {
		after time.Duration
		idle  time.Duration
		busy  bool
		goes  bool
		lost  bool
	}{
		"just idle":                 {after: time.Hour, idle: 9*time.Minute + 59*time.Second},
		"idle":                      {after: time.Hour, idle: 10 * time.Minute, goes: true},
		"busy":                      {after: time.Hour, busy: true},
		"empty with 31 minutes":     {after: 5*time.Hour + 29*time.Minute, idle: time.Minute},
		"empty with 30 minutes":     {after: 5*time.Hour + 30*time.Minute, idle: time.Minute, goes: true},
		"busy with 16 minutes":      {after: 5*time.Hour + 44*time.Minute, busy: true},
		"busy with 15 minutes left": {after: 5*time.Hour + 45*time.Minute, busy: true, goes: true, lost: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, nil)
			w.job(jobA, 3)
			w.idle(tc.idle)
			if tc.busy {
				w.job(jobB, nil)
				w.busy()
			}
			w.now = w.now.Add(tc.after)
			w.tidy()
			if !tc.goes {
				if c := w.cloud(); c.calls("ssh drain") != 0 || c.calls("terminate-instances") != 0 || !w.agent.installed {
					t.Errorf("touched the worker:\n%s", strings.Join(c.Log, "\n"))
				}
				return
			}
			w.order("ssh drain", "ssh scrub", "ssh rlock-seal", "create-snapshot", "terminate-instances", "delete-security-group", "delete-snapshot --snapshot-id snap-0000aaaa")
			w.clean()
			if _, code, ok := w.record(jobA); !ok || code != 3 {
				t.Errorf("finished job: collected %v, code %d", ok, code)
			}
			if tc.lost {
				if r, _, _ := w.record(jobB); !r.Lost {
					t.Error("the cancelled job is not reported as lost")
				}
			}
			if len(w.notices) != 1 {
				t.Errorf("notices %q", w.notices)
			}
		})
	}
}

func TestTidyLeavesAHeldLock(t *testing.T) {
	w := newRunning(t, nil)
	w.idle(time.Hour)
	hold := exec.CommandContext(t.Context(), "python3", "-c", "import fcntl,sys\nf=open(sys.argv[1],'a')\nfcntl.flock(f,fcntl.LOCK_EX)\nprint('held',flush=True)\nsys.stdin.read()", filepath.Join(w.dir, "config", "ec2", "adhoc.lock"))
	in, err := hold.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := hold.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := hold.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Read(make([]byte, 8)); err != nil {
		t.Fatal(err)
	}
	w.tidy()
	if log := w.cloud().Log; len(log) != 0 {
		t.Errorf("calls %v", log)
	}
	in.Close()
	if err := hold.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestTidyAfterAKilledUp(t *testing.T) {
	w := newRunning(t, nil)
	path := filepath.Join(w.dir, "config", "ec2", "adhoc.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, w.dir, map[string]string{"config/ec2/adhoc.json": strings.Replace(string(data), `"ready"`, `"launching"`, 1)})
	if err := os.Remove(filepath.Join(w.dir, "config", "ec2.json")); err != nil {
		t.Fatal(err)
	}
	told := -1
	w.agent.onRemove = func() { told = len(w.notices) }
	w.tidy()
	w.clean()
	if got := w.snapshots(); !slices.Equal(got, []string{"snap-0000aaaa", "snap-0000bbbb"}) {
		t.Errorf("snapshots %v", got)
	}
	if told != 1 {
		t.Errorf("%d notices before the clean-up job ended itself", told)
	}
}

func TestTidyWorkerGone(t *testing.T) {
	w := newRunning(t, nil)
	w.job(jobA, nil)
	instances := w.raw()["instances"].(map[string]any)
	for _, vm := range instances {
		vm.(map[string]any)["State"] = map[string]string{"Name": "terminated"}
	}
	w.set(map[string]any{"instances": instances, "volumes": map[string]any{}})
	w.tidy()
	w.clean()
	if r, _, _ := w.record(jobA); !r.Lost {
		t.Error("the job is not reported as lost")
	}
	if len(w.notices) != 1 || !strings.Contains(w.notices[0], "1 job lost") {
		t.Errorf("notices %q", w.notices)
	}
	if !strings.Contains(w.out.String(), "again "+jobA) {
		t.Errorf("no way to send the job again:\n%s", w.out)
	}
}

func TestTidySignedOut(t *testing.T) {
	w := newRunning(t, map[string]any{"signed_out": true})
	w.job(jobA, 0)
	w.idle(9 * time.Minute)
	w.tidy()
	if w.cloud().calls("ssh drain") != 0 || len(w.notices) != 0 {
		t.Fatal("acted before it had to")
	}
	w.idle(10 * time.Minute)
	for range 3 {
		w.tidy()
	}
	w.order("ssh drain", "ssh poweroff")
	c := w.cloud()
	if c.calls("ssh poweroff") != 1 || c.calls("ssh scrub") != 0 || c.calls("create-snapshot") != 0 {
		t.Errorf("calls:\n%s", strings.Join(c.Log, "\n"))
	}
	if _, code, ok := w.record(jobA); !ok || code != 0 {
		t.Error("results were not collected")
	}
	if len(w.notices) != 1 || !strings.Contains(w.notices[0], "aws login --profile test") {
		t.Errorf("notices %q", w.notices)
	}
	if len(c.Groups) != 1 || !w.agent.installed {
		t.Error("the group or the clean-up job went too early")
	}
	w.set(map[string]any{"signed_out": false})
	w.tidy()
	w.clean()
	if got := w.snapshots(); !slices.Equal(got, []string{"snap-0000aaaa", "snap-0000bbbb"}) {
		t.Errorf("snapshots %v", got)
	}
}

func TestDown(t *testing.T) {
	w := newRunning(t, nil)
	w.job(jobA, 0)
	w.now = w.now.Add(90 * time.Minute)
	if err := w.manager.Down(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	w.clean()
	lines := strings.Split(strings.TrimSpace(w.out.String()), "\n")
	if got, want := lines[len(lines)-1], "[rlock] results collected, snapshot saved (8 GB), worker and disks deleted. Cost $0.92. Nothing is left running."; got != want {
		t.Errorf("last line\n%s\nwant\n%s", got, want)
	}
}

func TestDownBusy(t *testing.T) {
	w := newRunning(t, nil)
	w.job(jobA, nil)
	w.busy()
	err := w.manager.Down(t.Context(), false)
	if err == nil || !strings.Contains(err.Error(), "1 unfinished job") || !strings.Contains(err.Error(), "rlock ec2 down -force") {
		t.Fatalf("error = %v", err)
	}
	if w.cloud().calls("terminate-instances") != 0 || !w.agent.installed {
		t.Fatal("removed a busy worker")
	}
	if err := w.manager.Down(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	w.clean()
	if r, _, _ := w.record(jobA); !r.Lost {
		t.Error("the cancelled job is not reported as lost")
	}
	if !strings.Contains(w.out.String(), "again "+jobA) {
		t.Errorf("no way to send the job again:\n%s", w.out)
	}
}

func TestDownWithoutAnAnswer(t *testing.T) {
	w := newRunning(t, map[string]any{"unreachable": true})
	w.job(jobA, 0)
	if err := w.manager.Down(t.Context(), false); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Fatalf("error = %v", err)
	}
	if w.cloud().calls("terminate-instances") != 0 {
		t.Fatal("deleted a worker with results on it")
	}
	if err := w.manager.Down(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	w.clean()
	if r, _, _ := w.record(jobA); !r.Lost {
		t.Error("the job is not reported as lost")
	}
}

func TestDownNothingUp(t *testing.T) {
	w := newWorld(t, map[string]any{"volumes": map[string]any{
		"vol-0000aaaa": ours(map[string]any{"VolumeId": "vol-0000aaaa", "State": "available"}),
		"vol-0000bbbb": pools(map[string]any{"VolumeId": "vol-0000bbbb", "State": "available"}),
	}})
	if err := w.manager.Down(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if got := w.cloud().billed(); !slices.Equal(got, []string{"vol-0000bbbb"}) {
		t.Errorf("left %v", got)
	}
	for _, want := range []string{"no worker is up", "vol-0000bbbb"} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, w.out)
		}
	}
}

func TestTidySaysHowToSignIn(t *testing.T) {
	for name, tc := range map[string]struct {
		signedOut any
		want      string
	}{
		"console":             {true, ": aws login --profile test"},
		"IAM Identity Center": {ssoExpired, ": aws sso login --profile test"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, map[string]any{"signed_out": tc.signedOut})
			w.idle(10 * time.Minute)
			w.tidy()
			if len(w.notices) != 1 || !strings.HasSuffix(w.notices[0], tc.want) {
				t.Errorf("notices %q, want one ending in %q", w.notices, tc.want)
			}
		})
	}
}

func TestDownSignedOut(t *testing.T) {
	w := newRunning(t, map[string]any{"signed_out": true})
	if err := w.manager.Down(t.Context(), true); err == nil || !strings.Contains(err.Error(), "aws login --profile test") {
		t.Errorf("error = %v", err)
	}
	if c := w.cloud(); c.calls("ssh") != 0 || !w.exists("ec2.json") || !w.agent.installed {
		t.Errorf("changed something: %v", c.Log)
	}
}

func TestRetireResumes(t *testing.T) {
	w := newRunning(t, map[string]any{"snapshot_polls": 1000000})
	w.idle(time.Hour)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- w.manager.Tidy(ctx) }()
	deadline := time.Now().Add(20 * time.Second)
	for {
		data, err := os.ReadFile(filepath.Join(w.dir, "config", "ec2", "adhoc.json"))
		if err == nil && strings.Contains(string(data), `"sealed"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the worker was not sealed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("expected an error")
	}
	if c := w.cloud(); c.calls("terminate-instances") != 0 {
		t.Fatal("deleted the worker before the snapshot was complete")
	}
	w.set(map[string]any{"snapshot_polls": 0})
	w.tidy()
	if got := w.cloud().calls("create-snapshot"); got != 1 {
		t.Errorf("%d snapshots made", got)
	}
	w.clean()
}

func TestRetireRemovesModulesFirst(t *testing.T) {
	for name, tc := range map[string]struct {
		modules string
		fail    map[string]string
		made    bool
	}{
		"removed":        {modules: "example.com/ours/Lib@v1.2.3\nexample.com/ours/Lib@v1.2.3\n", made: true},
		"removal fails":  {modules: "example.com/ours/Lib@v1.2.3\n", fail: map[string]string{"ssh sh": "disk error"}},
		"unusable name":  {modules: "../../x@v1\n"},
		"without a name": {modules: "@v1\n"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, map[string]any{"fail": tc.fail})
			c, err := ec2.Load(w.manager.Global)
			if err != nil {
				t.Fatal(err)
			}
			list := "config/ec2/" + c.Instance + ".modules"
			writeFiles(t, w.dir, map[string]string{list: tc.modules})
			w.idle(time.Hour)
			w.tidy()
			w.clean()
			if made := w.cloud().calls("create-snapshot") == 1; made != tc.made {
				t.Errorf("snapshot made = %v, want %v", made, tc.made)
			}
			if _, err := os.Stat(filepath.Join(w.dir, list)); !os.IsNotExist(err) {
				t.Errorf("the list of modules is still there: %v", err)
			}
			if !tc.made {
				return
			}
			w.order("ssh drain", "ssh sh", "ssh rlock-seal", "create-snapshot")
			script, _ := w.raw()["script"].(string)
			for _, dir := range []string{"'example.com/ours/!lib@v1.2.3'", "'cache/download/example.com/ours/!lib/@v'"} {
				if strings.Count(script, "rm -rf "+dir) != 1 {
					t.Errorf("%s is not removed once by\n%s", dir, script)
				}
			}
		})
	}
}

func TestRetireWithoutSnapshot(t *testing.T) {
	for name, changes := range map[string]map[string]any{
		"cleaning fails": {"fail": map[string]string{"ssh scrub": "docker did not answer"}},
		"sealing fails":  {"fail": map[string]string{"ssh rlock-seal": "fstrim failed"}},
		"not allowed":    {"fail": map[string]string{"create-snapshot": "UnauthorizedOperation"}},
		"ends as error":  {"snapshot_ends": "error"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, changes)
			w.idle(time.Hour)
			w.tidy()
			w.clean()
			if got := w.snapshots(); !slices.Equal(got, []string{"snap-0000aaaa", "snap-0000bbbb"}) {
				t.Errorf("snapshots %v", got)
			}
			if len(w.notices) != 1 || !strings.Contains(w.notices[0], "no new snapshot") {
				t.Errorf("notices %q", w.notices)
			}
		})
	}
}

func TestRetireKeepsResults(t *testing.T) {
	w := newRunning(t, map[string]any{"fail": map[string]string{"ssh cat": "disk error"}})
	w.job(jobA, 0)
	w.idle(time.Hour)
	for range 2 {
		if err := w.manager.Tidy(t.Context()); err == nil {
			t.Fatal("expected an error")
		}
	}
	if c := w.cloud(); c.calls("terminate-instances") != 0 || c.calls("ssh scrub") != 0 {
		t.Fatal("deleted results that were not collected")
	}
	if len(w.notices) != 1 {
		t.Errorf("notices %q", w.notices)
	}
	w.now = w.now.Add(pastLimit)
	w.tidy()
	w.clean()
	if r, _, _ := w.record(jobA); !r.Lost {
		t.Error("the job is not reported as lost")
	}
}

func TestOldSnapshotGoesLast(t *testing.T) {
	w := newRunning(t, map[string]any{"snapshot_polls": 3})
	w.idle(time.Hour)
	blank := ""
	for id, disk := range w.cloud().Volumes {
		if disk.Size == 87 {
			blank = id
		}
	}
	w.tidy()
	for id, snapshot := range w.cloud().Snapshots {
		if id != "snap-0000bbbb" && snapshot.VolumeId != blank {
			t.Errorf("%s was made of %q, not of the disk that never held project files, %q", id, snapshot.VolumeId, blank)
		}
	}
	w.order("ssh rlock-seal 30 "+blank, "create-snapshot", "describe-snapshots", "describe-snapshots", "describe-snapshots", "delete-snapshot --snapshot-id snap-0000aaaa")
	got := w.snapshots()
	if len(got) != 2 || slices.Contains(got, "snap-0000aaaa") || !slices.Contains(got, "snap-0000bbbb") {
		t.Errorf("snapshots %v", got)
	}
}

func TestTheSnapshotOfAnotherProcessorStays(t *testing.T) {
	w := newRunning(t, nil)
	snapshots := w.raw()["snapshots"].(map[string]any)
	snapshots["snap-0000cccc"] = map[string]any{"SnapshotId": "snap-0000cccc", "State": "completed", "StartTime": "2026-12-01T00:00:00Z", "Tags": []map[string]string{
		{"Key": "ManagedBy", "Value": "rlock"}, {"Key": "RlockAdhoc", "Value": "yes"}, {"Key": "RlockArch", "Value": "arm64"},
	}}
	w.set(map[string]any{"snapshots": snapshots})
	w.idle(time.Hour)
	w.tidy()
	got := w.snapshots()
	if slices.Contains(got, "snap-0000aaaa") || !slices.Contains(got, "snap-0000cccc") {
		t.Errorf("snapshots %v", got)
	}
	for id, snapshot := range w.cloud().Snapshots {
		if !strings.HasPrefix(id, "snap-0000") || id == "snap-0000bbbb" || id == "snap-0000cccc" {
			continue
		}
		if arch := snapshot.Tags.get("RlockArch"); arch != "x86_64" {
			t.Errorf("%s is tagged %q", id, arch)
		}
	}
}

func TestNoNewJobs(t *testing.T) {
	for name, tc := range map[string]struct {
		phase string
		left  time.Duration
		fail  map[string]string
		want  string
	}{
		"29 minutes left":    {phase: "ready", left: 29 * time.Minute, want: "takes no new jobs"},
		"being removed":      {phase: "draining", left: 5 * time.Hour, want: "takes no new jobs"},
		"refused at begin":   {phase: "ready", left: 5 * time.Hour, fail: map[string]string{"ssh begin": "refused: the worker is being removed"}, want: "takes no new jobs"},
		"refused at submit":  {phase: "ready", left: 5 * time.Hour, fail: map[string]string{"ssh submit": "refused: the worker is being removed"}, want: "takes no new jobs"},
		"another failure":    {phase: "ready", left: 5 * time.Hour, fail: map[string]string{"ssh submit": "disk full"}, want: "unconfirmed"},
		"taken with an hour": {phase: "ready", left: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, map[string]any{"fail": tc.fail})
			repo := newRepo(t)
			until := time.Now().Add(tc.left)
			config := w.raw()["instances"].(map[string]any)
			var instance string
			for id := range config {
				instance = id
			}
			quoted, err := json.Marshal(repo)
			if err != nil {
				t.Fatal(err)
			}
			at := until.UTC().Format(time.RFC3339)
			writeFiles(t, w.dir, map[string]string{
				"config/ec2.json":       fmt.Sprintf(`{"account":"012345678901","region":"us-east-1","profile":"test","instance":%q,"hourly_usd":0.6,"projects":[%s],"adhoc":{"launched":%q,"until":%q}}`, instance, quoted, at, at),
				"config/ec2/adhoc.json": fmt.Sprintf(`{"phase":%q,"id":"x","launched":%q,"until":%q}`, tc.phase, at, at),
			})
			c, err := ec2.Load(w.manager.Global)
			if err != nil {
				t.Fatal(err)
			}
			code, err := c.Run(t.Context(), repo, []string{"true"}, ec2.Options{Wait: time.Hour, Detach: true})
			if tc.want == "" {
				if err != nil || code != 0 {
					t.Errorf("code %d, error %v", code, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if tc.want == "takes no new jobs" && (code != 2 || !strings.Contains(err.Error(), until.Local().Format("15:04")) || len(ec2.Records(w.manager.Global)) != 0) {
				t.Errorf("code %d, error %v, %d records", code, err, len(ec2.Records(w.manager.Global)))
			}
		})
	}
}

func TestIdleMinutes(t *testing.T) {
	for name, tc := range map[string]struct {
		minutes int
		idle    time.Duration
		gone    bool
		ends    float64
	}{
		"default, after 9":  {idle: 9 * time.Minute, ends: 60},
		"default, after 11": {idle: 11 * time.Minute, gone: true},
		"20, after 11":      {minutes: 20, idle: 11 * time.Minute, ends: 540},
		"20, after 21":      {minutes: 20, idle: 21 * time.Minute, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, nil)
			if tc.minutes > 0 {
				writeFiles(t, w.dir, map[string]string{"config/ec2-adhoc.json": strings.Replace(testSettings, `"slots":24`, fmt.Sprintf(`"slots":24,"idle_minutes":%d`, tc.minutes), 1)})
			}
			w.up()
			w.idle(tc.idle)
			if !tc.gone {
				c, err := ec2.Load(w.manager.Global)
				if err != nil {
					t.Fatal(err)
				}
				s, err := c.Status(t.Context())
				if err != nil || s.StopAt-s.Observed != tc.ends {
					t.Errorf("stops in %v s, want %v: %v", s.StopAt-s.Observed, tc.ends, err)
				}
			}
			if err := w.manager.Tidy(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, err := ec2.Load(w.manager.Global)
			if gone := err != nil; gone != tc.gone {
				t.Errorf("removed = %v, want %v: %v", gone, tc.gone, err)
			}
		})
	}
}

func TestAdhocStatusShowsTheRealEnd(t *testing.T) {
	w := newRunning(t, nil)
	w.idle(4 * time.Minute)
	c, err := ec2.Load(w.manager.Global)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if s.IdleSeconds != 600 || s.StopAt-s.Observed != 360 {
		t.Errorf("idle limit %d, stops in %v s", s.IdleSeconds, s.StopAt-s.Observed)
	}
}

func TestFollowAddress(t *testing.T) {
	for name, tc := range map[string]struct {
		address string
		err     error
		fail    map[string]string
		calls   []string
		open    []string
	}{
		"new address":     {address: "192.0.2.8", calls: []string{"authorize-security-group-ingress", "revoke-security-group-ingress"}, open: []string{"192.0.2.8/32"}},
		"same address":    {address: "192.0.2.7", open: []string{"192.0.2.7/32"}},
		"lookup fails":    {address: "192.0.2.8", err: errStub, open: []string{"192.0.2.7/32"}},
		"already allowed": {address: "192.0.2.8", fail: map[string]string{"authorize-security-group-ingress": "InvalidPermission.Duplicate"}, calls: []string{"authorize-security-group-ingress", "revoke-security-group-ingress"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, map[string]any{"fail": tc.fail})
			w.busy()
			w.manager.Address = func(context.Context) (netip.Addr, error) { return netip.MustParseAddr(tc.address), tc.err }
			for range 2 {
				w.tidy()
			}
			var calls []string
			for _, line := range w.cloud().Log {
				if action, _, _ := strings.Cut(line, " "); strings.HasSuffix(action, "-ingress") {
					calls = append(calls, action)
				}
			}
			if !slices.Equal(calls, tc.calls) {
				t.Errorf("calls %v, want %v", calls, tc.calls)
			}
			for _, group := range w.cloud().Groups {
				if len(group.Open) != len(tc.open) || !slices.Equal(group.Open, tc.open) && len(tc.open) > 0 {
					t.Errorf("open to %v, want %v", group.Open, tc.open)
				}
			}
		})
	}
}

func TestDownDespiteAnAddressProblem(t *testing.T) {
	w := newRunning(t, map[string]any{"fail": map[string]string{"authorize-security-group-ingress": "UnauthorizedOperation"}})
	w.manager.Address = func(context.Context) (netip.Addr, error) { return netip.MustParseAddr("192.0.2.8"), nil }
	if err := w.manager.Down(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	w.clean()
}

func TestDownForceWithoutResults(t *testing.T) {
	w := newRunning(t, map[string]any{"fail": map[string]string{"ssh cat": "disk error"}})
	w.job(jobA, 0)
	if err := w.manager.Down(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	w.clean()
	if r, _, _ := w.record(jobA); !r.Lost {
		t.Error("the job is not reported as lost")
	}
}

func TestStopOfAnAdhocWorker(t *testing.T) {
	w := newRunning(t, nil)
	c, err := ec2.Load(w.manager.Global)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"start", "stop"} {
		if code, err := c.Command(t.Context(), []string{action, "a"}); code != 2 || err == nil || !strings.Contains(err.Error(), "rlock ec2 down") {
			t.Errorf("%s = %d, %v", action, code, err)
		}
	}
	if c := w.cloud(); c.calls("ssh") != 0 {
		t.Errorf("calls %v", c.Log)
	}
}

func (w *fakeWorld) forgetState() {
	w.t.Helper()
	if err := os.Remove(filepath.Join(w.dir, "config", "ec2", "adhoc.json")); err != nil {
		w.t.Fatal(err)
	}
}

func TestRemovalWithoutItsState(t *testing.T) {
	for name, remove := range map[string]func(*fakeWorld) error{
		"down": func(w *fakeWorld) error { return w.manager.Down(w.t.Context(), false) },
		"tidy": func(w *fakeWorld) error { return w.manager.Tidy(w.t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, nil)
			w.job(jobA, 0)
			w.job(jobB, nil)
			w.busy()
			w.forgetState()
			err := remove(w)
			if name == "down" && (err == nil || !strings.Contains(err.Error(), "1 unfinished job")) || name == "tidy" && err != nil {
				t.Fatalf("error = %v", err)
			}
			if w.cloud().calls("terminate-instances") != 0 || !w.agent.installed {
				t.Fatal("removed a busy worker")
			}
			w.job(jobB, 0)
			w.idle(time.Hour)
			if err := remove(w); err != nil {
				t.Fatal(err)
			}
			w.clean()
			for _, id := range []string{jobA, jobB} {
				if _, _, ok := w.record(id); !ok {
					t.Errorf("the results of %s were not collected", id)
				}
			}
			if w.cloud().calls("create-snapshot") != 1 {
				t.Error("no snapshot was made")
			}
		})
	}
}

func TestWorkerWithoutAnyRecord(t *testing.T) {
	w := newRunning(t, nil)
	w.forgetState()
	if err := os.Remove(filepath.Join(w.dir, "config", "ec2.json")); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{"up": w.manager.Up(t.Context(), 6), "down": w.manager.Down(t.Context(), false)} {
		if err == nil || !strings.Contains(err.Error(), "rlock ec2 down -force") {
			t.Errorf("%s = %v", name, err)
		}
	}
	if w.cloud().calls("terminate-instances") != 0 {
		t.Fatal("deleted a worker that may have results")
	}
	if err := w.manager.Down(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if left := w.cloud().billed(); left != nil {
		t.Errorf("left %v", left)
	}
}

func TestTidyInAnotherAccount(t *testing.T) {
	for _, phase := range []string{"launching", "ready", "sealed"} {
		t.Run(phase, func(t *testing.T) {
			w := newRunning(t, map[string]any{"account": "999999999999"})
			path := filepath.Join(w.dir, "config", "ec2", "adhoc.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, w.dir, map[string]string{"config/ec2/adhoc.json": strings.Replace(string(data), `"ready"`, `"`+phase+`"`, 1)})
			w.idle(time.Hour)
			for range 2 {
				if err := w.manager.Tidy(t.Context()); err == nil || !strings.Contains(err.Error(), "another account") {
					t.Errorf("error = %v", err)
				}
			}
			for _, line := range w.cloud().Log {
				if !strings.HasPrefix(line, "get-caller-identity") {
					t.Errorf("called %s", line)
				}
			}
			if !w.exists("ec2.json") || !w.exists("ec2/adhoc.json") || !w.agent.installed {
				t.Error("forgot the worker")
			}
			if len(w.notices) != 1 {
				t.Errorf("notices %q", w.notices)
			}
		})
	}
}

func TestTidyTellsAboutAnOverdueWorker(t *testing.T) {
	w := newRunning(t, map[string]any{"fail": map[string]string{"describe-instances": "UnauthorizedOperation"}})
	w.now = w.now.Add(5*time.Hour + 50*time.Minute)
	for _, want := range []int{0, 1, 1} {
		if err := w.manager.Tidy(t.Context()); err == nil {
			t.Fatal("expected an error")
		}
		if len(w.notices) != want {
			t.Errorf("notices %q, want %d", w.notices, want)
		}
		w.now = w.now.Add(11 * time.Minute)
	}
}

func TestSlowSnapshot(t *testing.T) {
	w := newRunning(t, map[string]any{"snapshot_polls": 1000000})
	w.idle(time.Hour)
	w.manager.Now = func() time.Time {
		w.now = w.now.Add(time.Minute)
		return w.now
	}
	for range 2 {
		w.tidy()
	}
	if left := w.cloud().billed(); left != nil {
		t.Errorf("left %v", left)
	}
	if got := w.snapshots(); len(got) != 3 || !w.agent.installed {
		t.Fatalf("stopped watching the snapshot: %v", got)
	}
	if len(w.notices) != 1 || !strings.Contains(w.notices[0], "still completing the snapshot") {
		t.Errorf("notices %q", w.notices)
	}
	w.set(map[string]any{"snapshot_polls": 0})
	w.tidy()
	w.clean()
	if got := w.snapshots(); len(got) != 2 || slices.Contains(got, "snap-0000aaaa") {
		t.Errorf("snapshots %v", got)
	}
	if len(w.notices) != 2 || !strings.Contains(w.notices[1], "snapshot saved") {
		t.Errorf("notices %q", w.notices)
	}
}

func TestWorkerTakenBackByAWS(t *testing.T) {
	w := newRunning(t, nil)
	w.job(jobA, nil)
	instances := w.raw()["instances"].(map[string]any)
	for _, vm := range instances {
		vm.(map[string]any)["State"] = map[string]string{"Name": "terminated"}
		vm.(map[string]any)["StateReason"] = map[string]string{"Code": "Server.SpotInstanceTermination"}
	}
	w.set(map[string]any{"instances": instances, "volumes": map[string]any{}})
	w.tidy()
	w.clean()
	if len(w.notices) != 1 || !strings.Contains(w.notices[0], "AWS took the worker back") || !strings.Contains(w.notices[0], "1 job lost") {
		t.Errorf("notices %q", w.notices)
	}
}
