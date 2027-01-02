package ec2

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	LongestHours = 24
	startLimit   = 25 * time.Minute
	listedLimit  = time.Minute
	blankDisk    = "/dev/sdg"
	testJob      = `set -e; docker info >/dev/null; psql "$DATABASE_URL" -tc 'select 1' >/dev/null; go version; node --version`
)

var (
	hostKey     = regexp.MustCompile(`RLOCK_HOST (ssh-ed25519 [A-Za-z0-9+/=]+)`)
	startNote   = regexp.MustCompile(`RLOCK_NOTE ([^\r\n]*)`)
	failedStart = regexp.MustCompile(`RLOCK_FAILED[^\r\n]*`)
)

type offer struct {
	kind, zone, subnet string
	hourly             float64
	score              int
}

type boot struct {
	image, snapshot string
	script          []byte
}

func newID() string {
	var id [12]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func (m Manager) Up(ctx context.Context, hours int) error {
	if hours < 1 || hours > LongestHours {
		return fmt.Errorf("-hours must be from 1 to %d", LongestHours)
	}
	settings, err := LoadSettings(m.Global)
	if err != nil {
		return err
	}
	release, err := m.lock(ctx, true)
	if err != nil {
		return err
	}
	defer release()
	c := m.config(settings)
	existing, err := Load(m.Global)
	switch {
	case errors.Is(err, ErrNoWorker):
	case err != nil:
		return err
	case existing.Adhoc == nil:
		return errors.New("ec2.json names a worker that was not started by rlock ec2 up. Remove that one first, see provisioning/ec2/maintenance.md")
	default:
		if err := m.checkLogin(ctx, c); err != nil {
			return err
		}
		vm, err := existing.instance(ctx)
		if err != nil {
			return err
		}
		if !vm.isGone() {
			m.say("a worker is already up: %s in %s, $%.2f an hour, deleted at %s at the latest", vm.InstanceType, vm.Placement.AvailabilityZone, existing.Hourly, existing.Adhoc.Until.Local().Format("15:04"))
			return nil
		}
	}
	if err := m.checkLogin(ctx, c); err != nil {
		return err
	}
	before, err := m.known()
	if err != nil {
		return err
	}
	if before == nil {
		if err := c.refuseUnknown(ctx); err != nil {
			return err
		}
	}
	left, err := m.sweep(ctx, c)
	if err != nil || len(left) > 0 {
		return errors.Join(fmt.Errorf("an earlier worker could not be removed: %v", left), err)
	}
	if before != nil {
		if err := m.lose(c, m.uncollected(before)); err != nil {
			return err
		}
	}
	if err := m.forget(before); err != nil {
		return err
	}
	if err := m.Agent.Install(); err != nil {
		return errors.Join(fmt.Errorf("the job that removes the worker could not be installed, so nothing was started. If this is a sandbox, run rlock ec2 up in your own terminal: %w", err), m.Agent.Remove())
	}
	s := &state{Phase: phaseLaunch, ID: newID(), Idle: settings.Idle, Launched: m.Now(), Until: m.Now().Add(time.Duration(hours) * time.Hour)}
	if err := m.start(ctx, c, settings, s, hours); err != nil {
		m.say("starting the worker failed, removing what was made")
		return errors.Join(err, m.abandon(context.WithoutCancel(ctx), c, s, ""))
	}
	m.say("ready after %s", m.Now().Sub(s.Launched).Round(time.Second))
	m.Notify(fmt.Sprintf("An EC2 worker is up for $%.2f an hour. It is deleted after %d idle minutes, or at %s.", s.Hourly, int(s.idleLimit().Minutes()), s.Until.Local().Format("15:04")))
	return nil
}

func (m Manager) abandon(ctx context.Context, c Config, s *state, notice string) error {
	ctx, cancel := context.WithTimeout(ctx, removalLimit)
	defer cancel()
	left, err := m.sweep(ctx, c)
	if err != nil || len(left) > 0 {
		return errors.Join(fmt.Errorf("still in AWS, and tried again every minute: %v", left), err)
	}
	err = m.forget(s)
	if notice != "" {
		m.Notify(notice)
	}
	return errors.Join(err, m.Agent.Remove())
}

func (m Manager) start(ctx context.Context, c Config, settings Settings, s *state, hours int) error {
	if err := m.save(s); err != nil {
		return err
	}
	all, err := c.inventory(ctx)
	if err != nil {
		return err
	}
	if others := all.others(); len(others) > 0 {
		m.say("also in AWS, and not made by rlock ec2 up: %v", others)
	}
	offers, err := c.offers(ctx, settings)
	if err != nil {
		return err
	}
	public, err := m.newKey(ctx)
	if err != nil {
		return err
	}
	boots := map[string]boot{}
	for arch, image := range settings.AMI {
		b := boot{image: image}
		if found := all.snapshots(arch); len(found) > 0 {
			b.snapshot = found[0].id
		}
		if b.script, err = UserData(BootOptions{Key: public, Arch: arch, Fresh: b.snapshot == "", Slots: settings.Slots, Until: s.Until}); err != nil {
			return err
		}
		boots[arch] = b
	}
	if err := m.openGroup(ctx, c, settings, s); err != nil {
		return err
	}
	used, err := m.launch(ctx, c, s, offers, boots)
	if err != nil {
		return err
	}
	c.Instance, c.Hourly, c.Adhoc = s.Instance, s.Hourly, &Adhoc{Launched: s.Launched, Until: s.Until}
	m.say("%s in %s, $%.2f an hour, deleted after %d idle minutes or %d hours", used.kind, used.zone, s.Hourly, int(s.idleLimit().Minutes()), hours)
	if err := m.awaitReady(ctx, c, s); err != nil {
		return err
	}
	conn, _, err := c.connect(ctx, true)
	if err != nil {
		return err
	}
	if err := m.test(ctx, conn, s); err != nil {
		return err
	}
	s.Phase, s.Host = phaseReady, strings.TrimPrefix(conn.host, "rlock@")
	if err := m.save(s); err != nil {
		return err
	}
	return writeJSON(filepath.Join(filepath.Dir(m.Global), "ec2.json"), c)
}

func (c Config) offers(ctx context.Context, settings Settings) ([]offer, error) {
	raw, err := c.aws(ctx, "ec2", "describe-subnets", "--filters", "Name=vpc-id,Values="+settings.VPC, "Name=default-for-az,Values=true")
	if err != nil {
		return nil, err
	}
	var network struct {
		Subnets []struct{ SubnetId, AvailabilityZone, AvailabilityZoneId string }
	}
	if err := json.Unmarshal(raw, &network); err != nil {
		return nil, err
	}
	subnets, zones := map[string]string{}, map[string]string{}
	for _, s := range network.Subnets {
		subnets[s.AvailabilityZone], zones[s.AvailabilityZone] = s.SubnetId, s.AvailabilityZoneId
	}
	args := append([]string{"ec2", "describe-spot-price-history", "--product-descriptions", "Linux/UNIX", "--start-time", time.Now().UTC().Format(time.RFC3339), "--instance-types"}, settings.Types...)
	if raw, err = c.aws(ctx, args...); err != nil {
		return nil, err
	}
	var prices struct {
		SpotPriceHistory []struct{ AvailabilityZone, InstanceType, SpotPrice string }
	}
	if err := json.Unmarshal(raw, &prices); err != nil {
		return nil, err
	}
	scores := c.capacity(ctx, settings.Types)
	var offers []offer
	for _, p := range prices.SpotPriceHistory {
		hourly, err := strconv.ParseFloat(p.SpotPrice, 64)
		if subnet := subnets[p.AvailabilityZone]; err == nil && hourly > 0 && subnet != "" {
			offers = append(offers, offer{kind: p.InstanceType, zone: p.AvailabilityZone, subnet: subnet, hourly: hourly, score: scores[p.InstanceType+" "+zones[p.AvailabilityZone]]})
		}
	}
	if len(offers) == 0 {
		return nil, errors.New("AWS offers none of the instance types in this network")
	}
	slices.SortStableFunc(offers, func(a, b offer) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.hourly, b.hourly))
	})
	return offers, nil
}

func (c Config) capacity(ctx context.Context, types []string) map[string]int {
	answers := make([]struct {
		SpotPlacementScores []struct {
			AvailabilityZoneId string
			Score              int
		}
	}, len(types))
	var wg sync.WaitGroup
	for i, kind := range types {
		wg.Go(func() {
			raw, err := c.aws(ctx, "ec2", "get-spot-placement-scores", "--instance-types", kind, "--target-capacity", "1", "--single-availability-zone", "--region-names", c.Region)
			if err == nil {
				json.Unmarshal(raw, &answers[i])
			}
		})
	}
	wg.Wait()
	scores := map[string]int{}
	for i, answer := range answers {
		for _, s := range answer.SpotPlacementScores {
			scores[types[i]+" "+s.AvailabilityZoneId] = s.Score
		}
	}
	return scores
}

func (m Manager) newKey(ctx context.Context) (string, error) {
	path := filepath.Join(m.dir(), adhocKey)
	if out, err := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "rlock-worker", "-f", path).CombinedOutput(); err != nil {
		return "", fmt.Errorf("ssh-keygen: %w: %s", err, bytes.TrimSpace(out))
	}
	public, err := os.ReadFile(path + ".pub")
	return string(public), err
}

type tag struct{ key, value string }

func tagSpec(kind string, more ...tag) string {
	spec := "ResourceType=" + kind + ",Tags=[{Key=ManagedBy,Value=rlock},{Key=" + adhocTag + ",Value=yes},{Key=Name,Value=rlock-adhoc}"
	for _, t := range more {
		spec += ",{Key=" + t.key + ",Value=" + t.value + "}"
	}
	return spec + "]"
}

func (m Manager) openGroup(ctx context.Context, c Config, settings Settings, s *state) error {
	address, err := m.Address(ctx)
	if err != nil {
		return fmt.Errorf("could not find the public address of this machine: %w", err)
	}
	raw, err := c.aws(ctx, "ec2", "create-security-group", "--group-name", "rlock-adhoc-"+s.ID[:8], "--description", "SSH to an ad hoc rlock worker", "--vpc-id", settings.VPC, "--tag-specifications", tagSpec("security-group"))
	if err != nil {
		return err
	}
	var group struct{ GroupId string }
	if err := json.Unmarshal(raw, &group); err != nil {
		return err
	}
	s.Group, s.Address = group.GroupId, address.String()
	if err := m.save(s); err != nil {
		return err
	}
	return c.ingress(ctx, "authorize", s.Group, address)
}

func (c Config) ingress(ctx context.Context, action, group string, address netip.Addr) error {
	_, err := c.aws(ctx, "ec2", action+"-security-group-ingress", "--group-id", group, "--protocol", "tcp", "--port", "22", "--cidr", netip.PrefixFrom(address, address.BitLen()).String())
	return err
}

func disks(snapshot string) (string, error) {
	type ebs struct {
		VolumeSize          int
		VolumeType          string
		Encrypted           bool
		DeleteOnTermination bool
		SnapshotId          string `json:",omitempty"`
	}
	type device struct {
		DeviceName string
		Ebs        ebs
	}
	devices, err := json.Marshal([]device{
		{"/dev/sda1", ebs{VolumeSize: 12, VolumeType: "gp3", Encrypted: true, DeleteOnTermination: true}},
		{"/dev/sdf", ebs{VolumeSize: 88, VolumeType: "gp3", Encrypted: true, DeleteOnTermination: true, SnapshotId: snapshot}},
		{blankDisk, ebs{VolumeSize: 87, VolumeType: "gp3", Encrypted: true, DeleteOnTermination: true}},
	})
	return string(devices), err
}

func (m Manager) launch(ctx context.Context, c Config, s *state, offers []offer, boots map[string]boot) (offer, error) {
	dir, err := os.MkdirTemp("", "rlock-start-")
	if err != nil {
		return offer{}, err
	}
	defer os.RemoveAll(dir)
	for i, o := range offers {
		arch := Arch(o.kind)
		b, script := boots[arch], filepath.Join(dir, arch)
		devices, err := disks(b.snapshot)
		if err := errors.Join(err, os.WriteFile(script, b.script, 0600)); err != nil {
			return offer{}, err
		}
		raw, err := c.aws(ctx, "ec2", "run-instances", "--client-token", s.ID+"-"+strconv.Itoa(i),
			"--image-id", b.image, "--instance-type", o.kind, "--subnet-id", o.subnet, "--security-group-ids", s.Group,
			"--metadata-options", "HttpTokens=required,HttpPutResponseHopLimit=1",
			"--instance-initiated-shutdown-behavior", "terminate",
			"--instance-market-options", "MarketType=spot,SpotOptions={SpotInstanceType=one-time,InstanceInterruptionBehavior=terminate}",
			"--block-device-mappings", devices, "--user-data", "fileb://"+script,
			"--tag-specifications", tagSpec("instance"), tagSpec("volume"), tagSpec("spot-instances-request"))
		if errors.Is(err, errCapacity) {
			m.say("no capacity for %s in %s", o.kind, o.zone)
			continue
		}
		if err != nil {
			return offer{}, err
		}
		var made struct {
			Instances []struct{ InstanceId string }
		}
		if err := json.Unmarshal(raw, &made); err != nil || len(made.Instances) != 1 {
			return offer{}, errors.Join(errors.New("AWS did not say which worker it started"), err)
		}
		s.Instance, s.Hourly, s.Arch = made.Instances[0].InstanceId, o.hourly, arch
		return o, m.save(s)
	}
	return offer{}, errors.New("AWS has no capacity for any of the instance types now. Try again later")
}

func (m Manager) awaitReady(ctx context.Context, c Config, s *state) error {
	ctx, cancel := context.WithTimeout(ctx, startLimit)
	defer cancel()
	for listed := time.Now().Add(listedLimit); ; {
		vm, err := c.instance(ctx)
		if err != nil {
			return err
		}
		if vm.InstanceId == "" && time.Now().Before(listed) {
			if err := m.pause(ctx); err != nil {
				return err
			}
			continue
		}
		if vm.State.Name != "pending" && vm.State.Name != "running" {
			return fmt.Errorf("the worker is %s before it was ready", cmp.Or(vm.State.Name, "gone"))
		}
		raw, err := c.aws(ctx, "ec2", "get-console-output", "--latest", "--instance-id", s.Instance)
		if err != nil {
			return err
		}
		var console struct{ Output string }
		if err := json.Unmarshal(raw, &console); err != nil {
			return err
		}
		if failed := failedStart.FindString(console.Output); failed != "" {
			return fmt.Errorf("the setup of the worker failed: %s", failed)
		}
		keys := hostKey.FindAllStringSubmatch(console.Output, -1)
		if len(keys) > 0 && strings.Contains(console.Output, "RLOCK_READY") {
			if s.Volume = vm.disk(blankDisk); s.Volume == "" {
				return errors.New("AWS does not name the disk for the snapshot")
			}
			if note := startNote.FindStringSubmatch(console.Output); note != nil {
				m.say("%s", note[1])
			}
			s.IP = vm.PublicIpAddress
			line := s.Instance + " " + keys[len(keys)-1][1] + "\n"
			if err := os.WriteFile(filepath.Join(m.dir(), s.Instance+".hosts"), []byte(line), 0600); err != nil {
				return err
			}
			return m.save(s)
		}
		if err := m.pause(ctx); err != nil {
			return fmt.Errorf("the worker did not get ready: %w", err)
		}
	}
}

func (m Manager) test(ctx context.Context, conn connection, s *state) error {
	stage, err := os.MkdirTemp("", "rlock-ec2-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := os.Mkdir(filepath.Join(stage, "src"), 0700); err != nil {
		return err
	}
	s.Test = newID()
	job, err := json.Marshal(Request{Args: []string{"bash", "-c", testJob}, Parts: []string{"main"}, Wait: 300, Cwd: ".", Project: "rlock"})
	if err != nil {
		return err
	}
	var said bytes.Buffer
	run := func(cmd *exec.Cmd) error {
		cmd.Stdout, cmd.Stderr = &said, &said
		return cmd.Run()
	}
	if err := run(conn.ssh(ctx, "begin", s.Test)); err != nil {
		return fmt.Errorf("the test job could not be sent: %w: %s", err, said.Bytes())
	}
	if err := conn.sync(ctx, stage, "incoming/"+s.Test, true); err != nil {
		return fmt.Errorf("the test job could not be sent: %w", err)
	}
	submit := conn.ssh(ctx, "submit", s.Test)
	submit.Stdin = bytes.NewReader(job)
	if err := errors.Join(run(submit), run(conn.ssh(ctx, "follow", s.Test))); err != nil {
		return fmt.Errorf("the test job failed: %w: %s", err, said.Bytes())
	}
	code, err := conn.exitCode(ctx, s.Test)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the test job failed with exit code %d: %s", code, said.Bytes())
	}
	return nil
}
