package ec2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	adhocTag      = "RlockAdhoc"
	archTag       = "RlockArch"
	adhocKey      = "adhoc"
	phaseLaunch   = "launching"
	phaseReady    = "ready"
	phaseDraining = "draining"
	phaseSealed   = "sealed"
	phaseLeaving  = "leaving"
)

var (
	errBusy    = errors.New("another rlock ec2 command is starting or removing the worker")
	errAccount = errors.New("the AWS profile belongs to another account than the EC2 worker, so nothing was changed")
	errPending = errors.New("AWS is still completing the snapshot")
	withSSO    = regexp.MustCompile(`(?i)\bsso\b`)
)

type Agent interface {
	Install() error
	Remove() error
}

type Manager struct {
	Global  string
	Poll    time.Duration
	Now     func() time.Time
	Notify  func(text string)
	Agent   Agent
	Address func(context.Context) (netip.Addr, error)
	Out     io.Writer

	Patience time.Duration
}

type state struct {
	Phase     string    `json:"phase"`
	ID        string    `json:"id"`
	Instance  string    `json:"instance,omitempty"`
	Volume    string    `json:"volume,omitempty"`
	Arch      string    `json:"arch,omitempty"`
	Group     string    `json:"group,omitempty"`
	Host      string    `json:"host,omitempty"`
	Address   string    `json:"address,omitempty"`
	IP        string    `json:"ip,omitempty"`
	Hourly    float64   `json:"hourly_usd,omitempty"`
	Launched  time.Time `json:"launched"`
	Until     time.Time `json:"until"`
	Snapshot  string    `json:"snapshot,omitempty"`
	Sealed    time.Time `json:"sealed,omitzero"`
	Problem   string    `json:"problem,omitempty"`
	Cancelled []string  `json:"cancelled,omitempty"`
	Test      string    `json:"test,omitempty"`
	Told      []string  `json:"told,omitempty"`
	Idle      int       `json:"idle_minutes,omitempty"`
}

func (s *state) idleLimit() time.Duration {
	if s == nil || s.Idle == 0 {
		return idleLimit
	}
	return time.Duration(s.Idle) * time.Minute
}

func (m Manager) say(format string, args ...any) {
	fmt.Fprintf(m.Out, "[rlock] "+format+"\n", args...)
}

func (m Manager) dir() string { return filepath.Join(filepath.Dir(m.Global), "ec2") }

func (m Manager) config(s Settings) Config {
	return Config{Profile: s.Profile, Region: s.Region, Account: s.Account, Projects: s.Projects, dir: m.dir()}
}

func (m Manager) lock(ctx context.Context, wait bool) (release func(), err error) {
	if err := os.MkdirAll(m.dir(), 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(m.dir(), "adhoc.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	told := false
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { file.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || !wait {
			file.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				err = errBusy
			}
			return nil, err
		}
		if !told {
			told = true
			m.say("waiting: %v", errBusy)
		}
		if err := m.pause(ctx); err != nil {
			file.Close()
			return nil, err
		}
	}
}

func (m Manager) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(m.Poll):
		return nil
	}
}

func (m Manager) statePath() string { return filepath.Join(m.dir(), "adhoc.json") }

func (m Manager) load() (*state, error) { return loadState(m.dir()) }

func (m Manager) known() (*state, error) {
	s, err := m.load()
	if s != nil || err != nil {
		return s, err
	}
	c, err := Load(m.Global)
	if errors.Is(err, ErrNoWorker) || errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || c.Adhoc == nil {
		return nil, err
	}
	s = &state{Phase: phaseReady, Instance: c.Instance, Hourly: c.Hourly, Launched: c.Adhoc.Launched, Until: c.Adhoc.Until}
	return s, m.save(s)
}

func (m Manager) save(s *state) error { return writeJSON(m.statePath(), s) }

func (m Manager) forget(s *state) error {
	paths := []string{filepath.Join(m.dir(), adhocKey), filepath.Join(m.dir(), adhocKey+".pub")}
	if s != nil && s.Instance != "" {
		paths = append(paths, filepath.Join(m.dir(), s.Instance+".hosts"), filepath.Join(m.dir(), s.Instance+".modules"))
	}
	if c, err := Load(m.Global); err == nil && c.Adhoc != nil {
		paths = append(paths, filepath.Join(filepath.Dir(m.Global), "ec2.json"))
	}
	var failed error
	for _, path := range append(paths, m.statePath()) {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", append(data, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func signedOut(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, sign := range []string{"expired", "aws login", "sso login", "unable to locate credentials", "invalidclienttokenid"} {
		if strings.Contains(text, sign) {
			return true
		}
	}
	return false
}

func signIn(err error, profile string) string {
	if withSSO.MatchString(err.Error()) {
		return "aws sso login --profile " + profile
	}
	return "aws login --profile " + profile
}

func (m Manager) checkLogin(ctx context.Context, c Config) error {
	raw, err := c.aws(ctx, "sts", "get-caller-identity")
	if signedOut(err) {
		return fmt.Errorf("you are signed out of AWS. Sign in and try again: %s", signIn(err, c.Profile))
	}
	if err != nil {
		return err
	}
	var caller struct{ Account string }
	if err := json.Unmarshal(raw, &caller); err != nil {
		return err
	}
	if caller.Account != c.Account {
		return errAccount
	}
	return nil
}
