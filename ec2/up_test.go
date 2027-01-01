package ec2_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pubhond/rlock/ec2"
)

func startScript(t *testing.T, c cloud) string {
	t.Helper()
	data, err := hex.DecodeString(c.Launched.Data)
	if err != nil {
		t.Fatal(err)
	}
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	script, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(script)
}

func TestUpFirstStart(t *testing.T) {
	w := newWorld(t, nil)
	w.up()
	c := w.cloud()
	if len(c.Instances) != 1 || len(c.Volumes) != 3 || len(c.Groups) != 1 || len(c.Requests) != 1 {
		t.Fatalf("made %+v", c)
	}
	tagged := map[string]labels{}
	for id, vm := range c.Instances {
		tagged[id] = vm.Tags
	}
	for id, disk := range c.Volumes {
		tagged[id] = disk.Tags
		if !disk.Device.Ebs.DeleteOnTermination || !disk.Device.Ebs.Encrypted || disk.Device.Ebs.VolumeType != "gp3" || disk.Device.Ebs.SnapshotId != "" {
			t.Errorf("disk %+v", disk.Device)
		}
	}
	for id, group := range c.Groups {
		tagged[id] = group.Tags
		if !slices.Equal(group.Open, []string{"192.0.2.7/32"}) {
			t.Errorf("open to %v", group.Open)
		}
	}
	for id, request := range c.Requests {
		tagged[id] = request.Tags
	}
	for id, l := range tagged {
		if l.get("ManagedBy") != "rlock" || l.get("RlockAdhoc") != "yes" {
			t.Errorf("%s has tags %v", id, l)
		}
	}
	for flag, want := range map[string]string{
		"subnet-id": "subnet-d", "instance-type": "c7i.8xlarge", "image-id": "ami-0123456789abcdef0",
		"instance-initiated-shutdown-behavior": "terminate",
		"instance-market-options":              "MarketType=spot,SpotOptions={SpotInstanceType=one-time,InstanceInterruptionBehavior=terminate}",
		"metadata-options":                     "HttpTokens=required,HttpPutResponseHopLimit=1",
	} {
		if got := c.Launched.Flags[flag]; !slices.Equal(got, []string{want}) {
			t.Errorf("--%s = %v, want %s", flag, got, want)
		}
	}
	if token := c.Launched.Flags["client-token"]; len(token) != 1 || token[0] == "" {
		t.Errorf("client token %v", token)
	}
	script := startScript(t, c)
	for _, want := range []string{"[[ yes == yes ]]", "serve 24 2400", "1798740000"} {
		if !strings.Contains(script, want) {
			t.Errorf("start script lacks %q", want)
		}
	}
	config, err := ec2.Load(w.manager.Global)
	if err != nil {
		t.Fatal(err)
	}
	if config.Adhoc == nil || !config.Adhoc.Until.Equal(w.now.Add(6*time.Hour)) || config.Hourly != 0.6131 || !slices.Equal(config.Projects, []string{"/p"}) {
		t.Errorf("config %+v, %+v", config, config.Adhoc)
	}
	if !w.agent.installed || len(w.notices) != 1 || !strings.Contains(w.notices[0], "$0.61 an hour") {
		t.Errorf("clean-up job installed %v, notices %q", w.agent.installed, w.notices)
	}
	for _, want := range []string{"[rlock] c7i.8xlarge in us-east-1d, $0.61 an hour, deleted after 10 idle minutes or 6 hours\n", "[rlock] ready after "} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, w.out)
		}
	}
	order := strings.Join(c.Log, "\n")
	if strings.Index(order, "ssh follow") < strings.Index(order, "run-instances") {
		t.Error("no test job after the launch")
	}
	info, err := os.Stat(filepath.Join(w.dir, "config", "ec2", "adhoc"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Errorf("key: %v, %v", info, err)
	}
}

func TestUpSnapshot(t *testing.T) {
	snapshot := func(id, state, at string) map[string]any {
		return map[string]any{"SnapshotId": id, "State": state, "VolumeSize": 88, "Encrypted": true, "StartTime": at}
	}
	for name, tc := range map[string]struct {
		snapshots map[string]any
		want      string
	}{
		"newest of ours": {want: "snap-00000002", snapshots: map[string]any{
			"snap-00000001": ours(snapshot("snap-00000001", "completed", "2026-12-01T00:00:00Z")),
			"snap-00000002": ours(snapshot("snap-00000002", "completed", "2026-12-02T00:00:00Z")),
			"snap-00000003": pools(snapshot("snap-00000003", "completed", "2026-12-03T00:00:00Z")),
		}},
		"only somebody else's": {snapshots: map[string]any{
			"snap-00000003": pools(snapshot("snap-00000003", "completed", "2026-12-03T00:00:00Z")),
		}},
		"unfinished": {want: "snap-00000001", snapshots: map[string]any{
			"snap-00000001": ours(snapshot("snap-00000001", "completed", "2026-12-01T00:00:00Z")),
			"snap-00000004": ours(snapshot("snap-00000004", "error", "2026-12-04T00:00:00Z")),
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, map[string]any{"snapshots": tc.snapshots})
			w.up()
			c := w.cloud()
			got := ""
			for _, disk := range c.Volumes {
				got += disk.Device.Ebs.SnapshotId
			}
			fresh := "[[ yes == yes ]]"
			if tc.want != "" {
				fresh = "[[ no == yes ]]"
			}
			if got != tc.want || !strings.Contains(startScript(t, c), fresh) {
				t.Errorf("snapshot %q, want %q and %s", got, tc.want, fresh)
			}
			if _, stays := tc.snapshots["snap-00000003"]; stays && c.Snapshots["snap-00000003"].State != "completed" {
				t.Error("a snapshot that is not ours was deleted")
			}
		})
	}
}

func TestUpPicksTheProcessor(t *testing.T) {
	made := func(id, arch string) map[string]any {
		tags := []map[string]string{{"Key": "ManagedBy", "Value": "rlock"}, {"Key": "RlockAdhoc", "Value": "yes"}}
		if arch != "" {
			tags = append(tags, map[string]string{"Key": "RlockArch", "Value": arch})
		}
		return map[string]any{"SnapshotId": id, "State": "completed", "StartTime": "2026-12-0" + id[len(id)-1:] + "T00:00:00Z", "Tags": tags}
	}
	old, x86, arm := made("snap-00000001", ""), made("snap-00000002", "x86_64"), made("snap-00000003", "arm64")
	price := func(kind, zone, usd string) map[string]string {
		return map[string]string{"AvailabilityZone": zone, "InstanceType": kind, "SpotPrice": usd}
	}
	cheapARM := []map[string]string{price("c7i.8xlarge", "us-east-1a", "0.6"), price("c8g.8xlarge", "us-east-1d", "0.4")}
	for name, tc := range map[string]struct {
		snapshots   map[string]any
		prices      []map[string]string
		fail        map[string]string
		image, disk string
	}{
		"arm64":                       {prices: cheapARM, snapshots: map[string]any{"snap-00000003": arm, "snap-00000002": x86}, image: "ami-0000000000000arm6", disk: "snap-00000003"},
		"arm64 without a snapshot":    {prices: cheapARM, snapshots: map[string]any{"snap-00000001": old, "snap-00000002": x86}, image: "ami-0000000000000arm6"},
		"x86_64 after a full arm64":   {prices: cheapARM, snapshots: map[string]any{"snap-00000002": x86, "snap-00000003": arm}, fail: map[string]string{"run-instances subnet-d": "InsufficientInstanceCapacity"}, image: "ami-0123456789abcdef0", disk: "snap-00000002"},
		"x86_64 with an old snapshot": {prices: cheapARM[:1], snapshots: map[string]any{"snap-00000001": old, "snap-00000003": arm}, image: "ami-0123456789abcdef0", disk: "snap-00000001"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, map[string]any{"snapshots": tc.snapshots, "prices": tc.prices, "fail": tc.fail})
			settings := strings.NewReplacer(`"ami-0123456789abcdef0"`, bothImages, "c7a.8xlarge", "c8g.8xlarge").Replace(testSettings)
			writeFiles(t, w.dir, map[string]string{"config/ec2-adhoc.json": settings})
			w.up()
			c := w.cloud()
			disk := ""
			for _, d := range c.Volumes {
				disk += d.Device.Ebs.SnapshotId
			}
			fresh := "[[ no == yes ]]"
			if tc.disk == "" {
				fresh = "[[ yes == yes ]]"
			}
			if got := c.Launched.Flags["image-id"]; !slices.Equal(got, []string{tc.image}) || disk != tc.disk || !strings.Contains(startScript(t, c), fresh) {
				t.Errorf("image %v, snapshot %q, want %s, %q and %s", got, disk, tc.image, tc.disk, fresh)
			}
		})
	}
}

const ssoExpired = "The SSO session associated with this profile has expired or is otherwise invalid. To refresh this SSO session run aws sso login with the corresponding profile."

func TestUpFails(t *testing.T) {
	const full = "InsufficientInstanceCapacity"
	for name, tc := range map[string]struct {
		world map[string]any
		agent error
		want  string
		tries int
	}{
		"no capacity anywhere":      {world: map[string]any{"fail": map[string]string{"run-instances subnet-a": full, "run-instances subnet-d": full}}, want: "no capacity", tries: 3},
		"not allowed":               {world: map[string]any{"fail": map[string]string{"run-instances": "UnauthorizedOperation"}}, want: "UnauthorizedOperation", tries: 1},
		"signed out":                {world: map[string]any{"signed_out": true}, want: "aws login --profile test"},
		"signed out of SSO":         {world: map[string]any{"signed_out": ssoExpired}, want: "aws sso login --profile test"},
		"no clean-up job":           {agent: errStub, want: "run rlock ec2 up in your own terminal"},
		"failed bootstrap":          {world: map[string]any{"console": "RLOCK_HOST ssh-ed25519 AAAAB3\nRLOCK_FAILED line 12\n"}, want: "RLOCK_FAILED line 12", tries: 1},
		"failed test job":           {world: map[string]any{"test_code": 4}, want: "test job", tries: 1},
		"security group not opened": {world: map[string]any{"fail": map[string]string{"authorize-security-group-ingress": "UnauthorizedOperation"}}, want: "UnauthorizedOperation"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, tc.world)
			w.agent.err = tc.agent
			err := w.manager.Up(t.Context(), 6)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			c := w.cloud()
			if left := c.billed(); left != nil {
				t.Errorf("left %v", left)
			}
			if got := c.calls("run-instances"); got != tc.tries {
				t.Errorf("%d launches, want %d", got, tc.tries)
			}
			if w.exists("ec2.json") || w.exists("ec2/adhoc.json") || w.agent.installed || len(w.notices) != 0 {
				t.Errorf("left local files or a job, notices %q", w.notices)
			}
		})
	}
}

func TestUpTellsWhatIsMissing(t *testing.T) {
	w := newWorld(t, map[string]any{"console": "RLOCK_NOTE the tools could not be installed\r\n" + readyConsole})
	w.up()
	if !strings.Contains(w.out.String(), "[rlock] the tools could not be installed\n") {
		t.Errorf("output:\n%s", w.out)
	}
}

func TestUpNextZone(t *testing.T) {
	w := newWorld(t, map[string]any{"fail": map[string]string{"run-instances subnet-d": "InsufficientInstanceCapacity"}})
	w.up()
	c := w.cloud()
	if got := c.Launched.Flags["subnet-id"]; !slices.Equal(got, []string{"subnet-a"}) || !strings.Contains(w.out.String(), "$0.70 an hour") {
		t.Errorf("subnet %v\n%s", got, w.out)
	}
	seen := map[string]bool{}
	for _, line := range c.Log {
		if _, rest, ok := strings.Cut(line, "--client-token "); ok {
			token, _, _ := strings.Cut(rest, " ")
			if seen[token] {
				t.Errorf("token %s was used for two different requests", token)
			}
			seen[token] = true
		}
	}
}

func TestUpInterrupted(t *testing.T) {
	w := newWorld(t, map[string]any{"console": ""})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for w.t.Context().Err() == nil {
			if data, err := os.ReadFile(filepath.Join(w.dir, "world.json")); err == nil && bytes.Contains(data, []byte("get-console-output")) {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	if err := w.manager.Up(ctx, 6); err == nil {
		t.Error("expected an error")
	}
	if left := w.cloud().billed(); left != nil || w.agent.installed || w.exists("ec2/adhoc.json") {
		t.Errorf("left %v, job %v", left, w.agent.installed)
	}
}

func TestUpAgain(t *testing.T) {
	w := newWorld(t, nil)
	w.up()
	w.out.Reset()
	w.up()
	if got := w.cloud().calls("run-instances"); got != 1 || !strings.Contains(w.out.String(), "already up") || !strings.Contains(w.out.String(), "$0.61 an hour") {
		t.Errorf("%d launches\n%s", got, w.out)
	}
}

func TestUpTwiceAtOnce(t *testing.T) {
	w := newWorld(t, nil)
	other := w.manager
	other.Out = io.Discard
	other.Notify = func(string) {}
	var wg sync.WaitGroup
	for _, m := range []ec2.Manager{w.manager, other} {
		wg.Go(func() {
			if err := m.Up(t.Context(), 6); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := w.cloud().calls("run-instances"); got != 1 {
		t.Errorf("%d launches", got)
	}
}

func TestUpBesideAPool(t *testing.T) {
	w := newWorld(t, nil)
	writeFiles(t, w.dir, map[string]string{"config/ec2.json": `{"account":"012345678901","region":"us-east-1","profile":"test","hourly_usd":1,"instance":"i-bbbbbbbb","projects":[]}`})
	if err := w.manager.Up(t.Context(), 6); err == nil || !strings.Contains(err.Error(), "not started by rlock ec2 up") {
		t.Errorf("error = %v", err)
	}
	if got := w.cloud().Log; got != nil {
		t.Errorf("calls %v", got)
	}
}

func TestUpLeftovers(t *testing.T) {
	stopped := map[string]string{"Name": "stopped"}
	w := newWorld(t, map[string]any{
		"instances": map[string]any{
			"i-0000aaaa": ours(map[string]any{"InstanceId": "i-0000aaaa", "State": map[string]string{"Name": "running"}}),
			"i-0000bbbb": pools(map[string]any{"InstanceId": "i-0000bbbb", "State": stopped}),
		},
		"volumes": map[string]any{
			"vol-0000aaaa": ours(map[string]any{"VolumeId": "vol-0000aaaa", "State": "available", "Size": 88}),
			"vol-0000bbbb": pools(map[string]any{"VolumeId": "vol-0000bbbb", "State": "available", "Size": 88}),
		},
		"groups": map[string]any{
			"sg-0000aaaa": ours(map[string]any{"GroupId": "sg-0000aaaa"}),
			"sg-0000bbbb": pools(map[string]any{"GroupId": "sg-0000bbbb"}),
		},
	})
	writeFiles(t, w.dir, map[string]string{"config/ec2/adhoc.json": `{"phase":"launching","id":"x","instance":"i-0000aaaa","launched":"2026-12-31T11:00:00Z","until":"2026-12-31T17:00:00Z"}`})
	w.up()
	c := w.cloud()
	if c.Instances["i-0000aaaa"].State.Name != "terminated" || c.Instances["i-0000bbbb"].State.Name != "stopped" {
		t.Errorf("instances %+v", c.Instances)
	}
	for id, want := range map[string]bool{"vol-0000aaaa": false, "vol-0000bbbb": true} {
		if _, got := c.Volumes[id]; got != want {
			t.Errorf("%s exists: %v, want %v", id, got, want)
		}
	}
	for id, want := range map[string]bool{"sg-0000aaaa": false, "sg-0000bbbb": true} {
		if _, got := c.Groups[id]; got != want {
			t.Errorf("%s exists: %v, want %v", id, got, want)
		}
	}
	for _, id := range []string{"i-0000bbbb", "vol-0000bbbb"} {
		if !strings.Contains(w.out.String(), id) {
			t.Errorf("%s is not named:\n%s", id, w.out)
		}
	}
}

func TestUpBeforeAWSListsTheWorker(t *testing.T) {
	w := newWorld(t, map[string]any{"unlisted": 4})
	w.up()
	if got := w.cloud().calls("run-instances"); got != 1 {
		t.Errorf("%d launches", got)
	}
}

func TestUpKeepsTheFilesOfAKeptWorker(t *testing.T) {
	w := newWorld(t, nil)
	kept := map[string]string{"config/ec2/worker": "private", "config/ec2/worker.pub": "public", "config/ec2/pool.json": `{"workers":["b"]}`}
	writeFiles(t, w.dir, kept)
	w.up()
	c, err := ec2.Load(w.manager.Global)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := c.Status(t.Context()); err != nil || s.State != "running" {
		t.Errorf("status %+v, %v", s, err)
	}
	if err := w.manager.Down(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	for name, want := range kept {
		if got, err := os.ReadFile(filepath.Join(w.dir, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
}

func TestUpAfterAWorkerVanished(t *testing.T) {
	w := newRunning(t, map[string]any{"instances": map[string]any{}, "volumes": map[string]any{}})
	w.job(jobA, nil)
	w.up()
	if r, _, _ := w.record(jobA); !r.Lost {
		t.Error("the job is not reported as lost")
	}
}

func TestUpPrefersCapacityOverPrice(t *testing.T) {
	for name, tc := range map[string]struct {
		changes map[string]any
		want    string
	}{
		"better rating wins":       {changes: map[string]any{"scores": map[string]any{"c7i.8xlarge": map[string]int{"use1-az1": 3, "use1-az4": 1}, "c7a.8xlarge": map[string]int{"use1-az4": 2}}}, want: "c7i.8xlarge in us-east-1a"},
		"equal ratings, by price":  {changes: map[string]any{"scores": map[string]any{"c7i.8xlarge": map[string]int{"use1-az1": 3, "use1-az4": 3}, "c7a.8xlarge": map[string]int{"use1-az4": 3}}}, want: "c7i.8xlarge in us-east-1d"},
		"no ratings, by price":     {want: "c7i.8xlarge in us-east-1d"},
		"not allowed to read them": {changes: map[string]any{"fail": map[string]string{"get-spot-placement-scores": "UnauthorizedOperation"}}, want: "c7i.8xlarge in us-east-1d"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, tc.changes)
			w.up()
			if !strings.Contains(w.out.String(), tc.want) {
				t.Errorf("want %q in\n%s", tc.want, w.out)
			}
		})
	}
}
