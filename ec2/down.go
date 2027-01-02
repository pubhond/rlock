package ec2

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	noNewJobs     = 30 * time.Minute
	lastCall      = 15 * time.Minute
	cancelLimit   = 2 * time.Minute
	collectLimit  = 10 * time.Minute
	cleanLimit    = 20 * time.Minute
	snapshotLimit = 30 * time.Minute
	longestSeal   = 30
)

var errNoAnswer = errors.New("the worker does not answer")

func (m Manager) current(s *state) (Config, error) {
	if c, err := Load(m.Global); err == nil && c.Adhoc != nil {
		return c, nil
	}
	settings, err := LoadSettings(m.Global)
	if err != nil {
		return Config{}, err
	}
	c := m.config(settings)
	if s != nil {
		c.Instance, c.Hourly, c.Adhoc = s.Instance, s.Hourly, &Adhoc{Launched: s.Launched, Until: s.Until}
	}
	return c, nil
}

func (m Manager) Down(ctx context.Context, force bool) error {
	release, err := m.lock(ctx, true)
	if err != nil {
		return err
	}
	defer release()
	s, err := m.known()
	if err != nil {
		return err
	}
	c, err := m.current(s)
	if err != nil {
		return err
	}
	if err := m.checkLogin(ctx, c); err != nil {
		return err
	}
	if s == nil {
		return m.nothingUp(ctx, c, force)
	}
	if s.Phase == phaseLaunch {
		return m.abandon(ctx, c, s, "")
	}
	m.followAddress(ctx, c, s)
	err = m.retire(ctx, c, s, force, force)
	var no refusal
	switch {
	case errors.Is(err, errPending):
		m.say("the worker and its disks are deleted. %v, and rlock checks every minute", err)
		return nil
	case errors.As(err, &no):
		return fmt.Errorf("%w. Wait for that, or cancel it with rlock ec2 down -force", err)
	case errors.Is(err, errNoAnswer):
		return fmt.Errorf("%w. To delete it without its results: rlock ec2 down -force", err)
	}
	return err
}

func (m Manager) nothingUp(ctx context.Context, c Config, force bool) error {
	if !force {
		if err := c.refuseUnknown(ctx); err != nil {
			return err
		}
	}
	m.say("no worker is up")
	left, err := m.sweep(ctx, c)
	if err != nil || len(left) > 0 {
		return errors.Join(fmt.Errorf("still in AWS: %v", left), err)
	}
	all, err := c.inventory(ctx)
	if err != nil {
		return err
	}
	if others := all.others(); len(others) > 0 {
		m.say("in AWS, and not made by rlock ec2 up: %v", others)
	}
	return m.Agent.Remove()
}

func (m Manager) Tidy(ctx context.Context) error {
	release, err := m.lock(ctx, false)
	if errors.Is(err, errBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	s, err := m.known()
	if err != nil {
		return err
	}
	if s == nil {
		return m.Agent.Remove()
	}
	c, err := m.current(s)
	if err != nil {
		return err
	}
	err = m.tidy(ctx, c, s)
	if errors.Is(err, errPending) {
		return m.tell(s, "snapshot", "The EC2 worker and its disks are deleted. AWS is still completing the snapshot, and rlock checks every minute.")
	}
	if err != nil && ctx.Err() == nil && (s.Phase != phaseReady || errors.Is(err, errAccount) || m.Now().After(s.Until)) {
		key, text := "failed", fmt.Sprintf("The EC2 worker could not be removed yet, and rlock tries again every minute: %v", err)
		if signedOut(err) {
			key, text = "signed out", signInText(err, c)
		}
		err = errors.Join(err, m.tell(s, key, text))
	}
	return err
}

func signInText(err error, c Config) string {
	return "rlock cannot finish removing the EC2 worker, because you are signed out of AWS. The worker deletes itself. Sign in to remove the rest: " + signIn(err, c.Profile)
}

func (m Manager) tell(s *state, key, text string) error {
	if slices.Contains(s.Told, key) {
		return nil
	}
	m.Notify(text)
	s.Told = append(s.Told, key)
	return m.save(s)
}

func (m Manager) tidy(ctx context.Context, c Config, s *state) error {
	login := m.checkLogin(ctx, c)
	out := signedOut(login)
	if login != nil && (!out || s.Phase == phaseLaunch || s.Phase == phaseSealed) {
		return login
	}
	switch s.Phase {
	case phaseLaunch:
		return m.abandon(ctx, c, s, "Starting an EC2 worker was interrupted. What was made has been deleted.")
	case phaseSealed:
		return m.retire(ctx, c, s, false, false)
	}
	if out && s.Phase == phaseLeaving {
		return nil
	}
	if !out {
		vm, err := c.instance(ctx)
		if err != nil {
			return err
		}
		if vm.isGone() {
			return m.retire(ctx, c, s, false, false)
		}
		s.Host = cmp.Or(vm.PublicIpAddress, s.Host)
		m.followAddress(ctx, c, s)
	}
	conn := c.reach(s.Host)
	left := s.Until.Sub(m.Now())
	force := left <= lastCall
	if s.Phase == phaseReady && !force {
		limited, cancel := context.WithTimeout(ctx, min(answerLimit, m.patience()))
		defer cancel()
		empty, idle, err := conn.idleness(limited)
		if err != nil {
			return err
		}
		if !empty || idle < s.idleLimit() && left > noNewJobs {
			return nil
		}
	}
	var err error
	if out {
		err = m.dismiss(ctx, c, s, conn, force, signInText(login, c))
		if err != nil && ctx.Err() == nil && m.Now().After(s.Until) {
			return m.tell(s, "overdue", "The EC2 worker is past its time limit and does not confirm that it stops. Sign in to AWS, so that rlock can delete it: "+signIn(login, c.Profile))
		}
	} else {
		err = m.retire(ctx, c, s, force, false)
	}
	var no refusal
	if errors.As(err, &no) {
		return nil
	}
	return err
}

func (m Manager) followAddress(ctx context.Context, c Config, s *state) {
	if err := m.moveAddress(ctx, c, s); err != nil {
		m.say("SSH could not be opened for the new address of this machine: %v", err)
	}
}

func (m Manager) moveAddress(ctx context.Context, c Config, s *state) error {
	now, err := m.Address(ctx)
	if err != nil || s.Group == "" || now.String() == s.Address {
		return nil
	}
	if err := c.ingress(ctx, "authorize", s.Group, now); err != nil && !strings.Contains(err.Error(), "InvalidPermission.Duplicate") {
		return err
	}
	if old, err := netip.ParseAddr(s.Address); err == nil {
		if err := c.ingress(ctx, "revoke", s.Group, old); err != nil && !strings.Contains(err.Error(), "InvalidPermission.NotFound") {
			return err
		}
	}
	s.Address = now.String()
	return m.save(s)
}

func (m Manager) dismiss(ctx context.Context, c Config, s *state, conn connection, force bool, notice string) error {
	if err := m.empty(ctx, c, s, conn, force, false); err != nil {
		return err
	}
	limited, cancel := context.WithTimeout(ctx, min(answerLimit, m.patience()))
	defer cancel()
	if _, err := conn.ask(limited, "poweroff"); err != nil {
		return fmt.Errorf("%w: %w", errNoAnswer, err)
	}
	s.Phase, s.Problem = phaseLeaving, "you were signed out of AWS"
	if err := m.save(s); err != nil {
		return err
	}
	return m.tell(s, "signed out", notice)
}

func (c connection) idleness(ctx context.Context) (empty bool, idle time.Duration, err error) {
	raw, err := c.readStatus(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("%w: %w", errNoAnswer, err)
	}
	var s Status
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, 0, err
	}
	if s.StopAt > 0 {
		idle = time.Duration((s.Observed - s.StopAt + float64(s.IdleSeconds)) * float64(time.Second))
	}
	return s.Running == 0 && s.Queued == 0, idle, nil
}

func (s *Status) adhocEnd(idle time.Duration) {
	if s.IdleSeconds == 0 {
		return
	}
	limit := int(idle.Seconds())
	if s.StopAt > 0 {
		s.StopAt -= float64(s.IdleSeconds - limit)
	}
	s.IdleSeconds = limit
}

func (m Manager) patience() time.Duration { return cmp.Or(m.Patience, collectLimit) }

func (m Manager) retire(ctx context.Context, c Config, s *state, force, discard bool) error {
	if s.Phase != phaseSealed {
		vm, err := c.instance(ctx)
		if err != nil {
			return err
		}
		if vm.isGone() {
			if s.Problem == "" {
				s.Problem = "the worker was already gone"
				if vm.StateReason.Code == "Server.SpotInstanceTermination" {
					s.Problem = "AWS took the worker back, as it can at any time with Spot"
				}
			}
			return m.finish(ctx, c, s)
		}
		s.Volume = cmp.Or(s.Volume, vm.disk(blankDisk))
		conn := c.reach(vm.PublicIpAddress)
		s.Problem = ""
		err = m.empty(ctx, c, s, conn, force, discard)
		if err == nil {
			err = m.seal(ctx, c, s, conn)
		}
		if err != nil {
			if ctx.Err() != nil || !discard && !m.Now().After(s.Until) {
				return err
			}
			s.Problem = err.Error()
			if errors.Is(err, errNoAnswer) {
				s.Problem = errNoAnswer.Error()
			}
		}
	}
	if s.Snapshot != "" && s.Problem == "" {
		if err := m.awaitSnapshot(ctx, c, s); err != nil {
			return err
		}
	}
	return m.finish(ctx, c, s)
}

func (m Manager) empty(ctx context.Context, c Config, s *state, conn connection, force, discard bool) error {
	words := []string{"drain"}
	if force || discard || m.Now().After(s.Until) {
		words = append(words, "force")
	}
	var batches []string
	limited, cancel := context.WithTimeout(ctx, m.patience())
	defer cancel()
	for deadline := time.Now().Add(cancelLimit); ; {
		data, err := conn.ask(limited, words...)
		var no refusal
		if errors.As(err, &no) {
			return err
		}
		if err != nil {
			return fmt.Errorf("%w: %w", errNoAnswer, err)
		}
		var answer struct{ Batches, Cancelled []string }
		if err := json.Unmarshal(data, &answer); err != nil || answer.Batches == nil || answer.Cancelled == nil {
			return errors.Join(errors.New("invalid answer to drain"), err)
		}
		batches = answer.Batches
		for _, id := range answer.Cancelled {
			if !slices.Contains(s.Cancelled, id) {
				s.Cancelled = append(s.Cancelled, id)
			}
		}
		s.Phase = phaseDraining
		if err := errors.Join(m.save(s), m.lose(c, answer.Cancelled)); err != nil {
			return err
		}
		if len(answer.Cancelled) == 0 || time.Now().After(deadline) {
			break
		}
		if err := m.pause(ctx); err != nil {
			return err
		}
	}
	var failed error
	for _, id := range batches {
		if id == s.Test || slices.Contains(s.Cancelled, id) || !IsBatch(id) {
			continue
		}
		if err := c.fetch(limited, conn, id); err != nil {
			failed = errors.Join(failed, fmt.Errorf("the results of batch %s could not be collected: %w", id, err))
		}
	}
	if failed != nil && !discard && !m.Now().After(s.Until) {
		return failed
	}
	if failed != nil {
		m.say("%v", failed)
	}
	return ctx.Err()
}

func (c Config) fetch(ctx context.Context, conn connection, id string) error {
	r, err := LoadRecord(c.global(), id)
	if err != nil {
		r = Record{ID: id, Results: filepath.Join(ResultsDir(), id)}
	}
	if _, _, ok := r.Collected(); ok {
		return nil
	}
	if err := os.MkdirAll(r.Dir(), 0700); err != nil {
		return err
	}
	if err := conn.results(ctx, id, id, r.Dir()); err != nil {
		return err
	}
	code, err := conn.exitCode(ctx, id)
	if err != nil {
		return err
	}
	return writeJSON(filepath.Join(r.Dir(), "done.json"), map[string]int{"code": code})
}

func (m Manager) lose(c Config, ids []string) error {
	var failed error
	for _, id := range ids {
		r, err := LoadRecord(m.Global, id)
		if err != nil || r.Lost {
			continue
		}
		failed = errors.Join(failed, c.markLost(r))
		if !r.Moved {
			m.say("%v", r.LostError())
		}
	}
	return failed
}

func (m Manager) lostForGood(ids []string) int {
	n := 0
	for _, id := range ids {
		if r, err := LoadRecord(m.Global, id); err == nil && !r.Moved {
			n++
		}
	}
	return n
}

func (m Manager) uncollected(s *state) []string {
	var ids []string
	for _, r := range Records(m.Global) {
		if _, _, ok := r.Collected(); !ok && !r.Lost && r.Target == "ec2" && !r.Queued.Before(s.Launched) {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

func (m Manager) seal(ctx context.Context, c Config, s *state, conn connection) error {
	minutes := min(longestSeal, max(1, int(s.Until.Sub(m.Now()).Minutes())))
	err := func() error {
		limited, cancel := context.WithTimeout(ctx, cleanLimit)
		defer cancel()
		if _, err := conn.ask(limited, "scrub"); err != nil {
			return fmt.Errorf("Docker could not be cleaned: %w", err)
		}
		if err := c.forgetModules(limited, conn); err != nil {
			return fmt.Errorf("the Go modules that were sent along could not be removed: %w", err)
		}
		if err := conn.root(limited, "/usr/local/sbin/rlock-seal", strconv.Itoa(minutes), s.Volume); err != nil {
			return fmt.Errorf("the downloads could not be copied: %w", err)
		}
		raw, err := c.aws(ctx, "ec2", "create-snapshot", "--volume-id", s.Volume, "--description", "Downloads of an ad hoc rlock worker", "--tag-specifications", tagSpec("snapshot", tag{archTag, cmp.Or(s.Arch, archX86)}))
		if err != nil {
			return err
		}
		var made struct{ SnapshotId string }
		if err := json.Unmarshal(raw, &made); err != nil || made.SnapshotId == "" {
			return errors.Join(errors.New("AWS did not name the snapshot"), err)
		}
		s.Snapshot = made.SnapshotId
		return nil
	}()
	if ctx.Err() != nil && s.Snapshot == "" {
		return ctx.Err()
	}
	if signedOut(err) {
		return err
	}
	if err != nil {
		s.Problem = err.Error()
	}
	s.Phase, s.Sealed = phaseSealed, m.Now()
	return m.save(s)
}

func (c connection) root(ctx context.Context, words ...string) error {
	cmd := exec.CommandContext(ctx, "ssh", slices.Concat(c.options, []string{c.host, "sudo", "-n"}, words)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func (m Manager) awaitSnapshot(ctx context.Context, c Config, s *state) error {
	for {
		late := m.Now().After(s.Sealed.Add(snapshotLimit))
		all, err := c.inventory(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(all, func(i item) bool { return i.id == s.Snapshot })
		switch {
		case i >= 0 && all[i].state == "completed":
			return nil
		case i >= 0 && all[i].state == "error":
			s.Problem = "AWS could not complete it"
		case i < 0 && late:
			s.Problem = "AWS no longer has it"
		case late:
			left, err := m.sweep(ctx, c)
			if err != nil || len(left) > 0 {
				return errors.Join(fmt.Errorf("still in AWS: %v", left), err)
			}
			return errPending
		}
		if s.Problem != "" {
			return m.save(s)
		}
		if err := m.pause(ctx); err != nil {
			return err
		}
	}
}

func (m Manager) finish(ctx context.Context, c Config, s *state) error {
	unsaved := m.save(s)
	left, err := m.sweep(ctx, c)
	if err != nil || len(left) > 0 {
		return errors.Join(fmt.Errorf("still in AWS: %v", left), err, unsaved)
	}
	if unsaved != nil {
		return unsaved
	}
	all, err := c.inventory(ctx)
	if err != nil {
		return err
	}
	saved := "no new snapshot (" + s.Problem + ")"
	if s.Problem == "" {
		saved = "snapshot saved"
		for _, snapshot := range all.snapshots(cmp.Or(s.Arch, archX86)) {
			if snapshot.id == s.Snapshot {
				if size := snapshot.bytes >> 30; size > 0 {
					saved += fmt.Sprintf(" (%d GB)", size)
				}
				continue
			}
			if _, err := c.aws(ctx, "ec2", "delete-snapshot", "--snapshot-id", snapshot.id); err != nil {
				m.say("an older snapshot stays until the next worker is removed: %v", err)
			}
		}
	}
	missing := m.uncollected(s)
	if err := m.lose(c, missing); err != nil {
		return err
	}
	results := "results collected"
	switch n := m.lostForGood(append(missing, s.Cancelled...)); n {
	case 0:
	case 1:
		results = "1 job lost, rlock job list shows it"
	default:
		results = fmt.Sprintf("%d jobs lost, rlock job list shows them", n)
	}
	rest := "Nothing is left running."
	if others := all.others(); len(others) > 0 {
		rest = fmt.Sprintf("Also in AWS, and not made by rlock ec2 up: %v", others)
	}
	end := m.Now()
	if last := s.Sealed.Add(snapshotLimit); !s.Sealed.IsZero() && end.After(last) {
		end = last
	}
	text := fmt.Sprintf("%s, %s, worker and disks deleted. Cost $%.2f. %s", results, saved, end.Sub(s.Launched).Hours()*s.Hourly, rest)
	if err := m.forget(s); err != nil {
		return err
	}
	m.say("%s", text)
	m.Notify("EC2 worker removed: " + text)
	return m.Agent.Remove()
}

func loadState(dir string) (*state, error) {
	path := filepath.Join(dir, "adhoc.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := new(state)
	if err := strictJSON(data, s); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", path, err)
	}
	return s, nil
}

func (c Config) closing(now time.Time) error {
	if c.Adhoc == nil {
		return nil
	}
	s, err := loadState(c.dir)
	if err != nil {
		return err
	}
	if (s == nil || s.Phase == phaseReady) && c.Adhoc.Until.Sub(now) >= noNewJobs {
		return nil
	}
	return c.closed()
}

func (c Config) closed() error {
	return fmt.Errorf("the EC2 worker is being removed, at %s at the latest, and takes no new jobs", c.Adhoc.Until.Local().Format("15:04"))
}

func (c Config) turnedAway(err error) bool {
	var exit *exec.ExitError
	return c.Adhoc != nil && errors.As(err, &exit) && exit.ExitCode() == 3
}

func (c Config) dropRecord(id string) error {
	err := os.Remove(filepath.Join(recordDir(c.global()), id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (c Config) reach(ip string) connection {
	key := "worker"
	if c.Adhoc != nil {
		key = adhocKey
	}
	return connection{host: "rlock@" + ip, options: []string{"-F", "/dev/null", "-T", "-i", filepath.Join(c.dir, key), "-oIdentitiesOnly=yes", "-oBatchMode=yes", "-oConnectTimeout=5", "-oServerAliveInterval=10", "-oServerAliveCountMax=3", "-oStrictHostKeyChecking=yes", "-oHostKeyAlias=" + c.Instance, "-oUserKnownHostsFile=" + filepath.Join(c.dir, c.Instance+".hosts")}}
}
