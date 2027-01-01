package ec2

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	ec2scripts "github.com/pubhond/rlock/provisioning/ec2"
)

var batchID = regexp.MustCompile(`^[0-9a-f]{24}$`)

// IsBatch tells the ID of a batch from that of another job.
func IsBatch(id string) bool { return batchID.MatchString(id) }

// Name is what -target calls the workers of this config.
func (c Config) Name() string {
	if c.pod != nil {
		return "runpod"
	}
	return "ec2"
}

// Record is what this machine remembers about a batch that it sent.
type Record struct {
	ID       string    `json:"id"`
	Target   string    `json:"target"`
	Project  string    `json:"project"`
	Worktree string    `json:"worktree,omitempty"`
	Name     string    `json:"name,omitempty"`
	Root     string    `json:"root"`
	Command  string    `json:"command"`
	Parts    []string  `json:"parts"`
	Queued   time.Time `json:"queued"`
	WaitSec  float64   `json:"wait_sec"`
	Results  string    `json:"results,omitempty"`
	Again    string    `json:"again,omitempty"`
	Lost     bool      `json:"lost,omitempty"`
	Moved    bool      `json:"moved,omitempty"`
	Reads    bool      `json:"reads,omitempty"`
}

// recordDir is beside the config files, for global is the path of config.json.
func recordDir(global string) string { return filepath.Join(filepath.Dir(global), "batches") }

func (c Config) saveRecord(r Record) error {
	if c.dir == "" {
		return nil
	}
	dir := filepath.Join(filepath.Dir(c.dir), "batches")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, r.ID+".json"), data, 0600)
}

// LoadRecord finds a batch that this machine sent.
func LoadRecord(global, id string) (Record, error) {
	var r Record
	if !IsBatch(id) {
		return r, errors.New("invalid batch ID")
	}
	data, err := os.ReadFile(filepath.Join(recordDir(global), id+".json"))
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(data, &r)
}

// Records lists the batches that this machine sent, the newest first.
func Records(global string) []Record {
	names, _ := filepath.Glob(filepath.Join(recordDir(global), "*.json"))
	var found []Record
	for _, name := range names {
		if r, err := LoadRecord(global, strings.TrimSuffix(filepath.Base(name), ".json")); err == nil {
			found = append(found, r)
		}
	}
	slices.SortFunc(found, func(a, b Record) int { return b.Queued.Compare(a.Queued) })
	return found
}

// Collected gives the exit code of a batch whose results are already here.
func (r Record) Collected() (code int, at time.Time, ok bool) {
	path := filepath.Join(r.Dir(), "done.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, at, false
	}
	var done struct {
		Code *int `json:"code"`
	}
	if json.Unmarshal(data, &done) != nil || done.Code == nil {
		return 0, at, false
	}
	if info, err := os.Stat(path); err == nil {
		at = info.ModTime()
	}
	return *done.Code, at, true
}

type PartState struct {
	State   string  `json:"state"` // queued, running or done
	Code    *int    `json:"code,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
}

// State is how a batch stands on the workers that could be asked.
type State struct {
	Parts        map[string]PartState `json:"parts"`
	Queued       float64              `json:"queued"`
	Wait         float64              `json:"wait"`
	Cores        int                  `json:"cores"`
	MemoryMB     int                  `json:"memory_mb"`
	Cancelled    bool                 `json:"cancelled"`
	Done         bool                 `json:"done"`
	ExpectedWait *float64             `json:"expected_wait"`
	// Stopped names the workers that hold parts of the batch and do not run.
	Stopped []string `json:"-"`
}

func (s *State) merge(other State) {
	if s.Parts == nil {
		parts, stopped := s.Parts, s.Stopped
		*s = other
		s.Parts, s.Stopped = parts, stopped
		s.Parts = map[string]PartState{}
	} else {
		s.Done = s.Done && other.Done
		s.Cancelled = s.Cancelled || other.Cancelled
		if e := other.ExpectedWait; e != nil && (s.ExpectedWait == nil || *e > *s.ExpectedWait) {
			s.ExpectedWait = e
		}
	}
	maps.Copy(s.Parts, other.Parts)
}

type refusal struct{ text string }

func (r refusal) Error() string { return r.text }

// ask runs one of the actions on a batch and returns what it printed. It sends
// the script of this version along, so that a worker that was set up with an
// older one can be asked too. words must be safe for a shell.
const longestAnswer = 16 << 20

var errLongAnswer = errors.New("the answer of the worker is too long")

type answer struct {
	text bytes.Buffer
	full bool
}

func (a *answer) Write(p []byte) (int, error) {
	if a.text.Len()+len(p) > longestAnswer {
		a.full = true
		return 0, io.ErrShortWrite
	}
	return a.text.Write(p)
}

func output(cmd *exec.Cmd) ([]byte, error) {
	var data answer
	cmd.Stdout = &data
	err := cmd.Run()
	if data.full {
		return nil, errLongAnswer
	}
	return data.text.Bytes(), err
}

func (c connection) ask(ctx context.Context, words ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "ssh", slices.Concat(c.options, []string{c.host, "python3", "-I", "-B", "-"}, words)...)
	cmd.Stdin = strings.NewReader(ec2scripts.Worker)
	var said answer
	cmd.Stderr = &said
	data, err := output(cmd)
	if said.full {
		return nil, errLongAnswer
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if exit.ExitCode() == 3 {
			return nil, refusal{strings.TrimSpace(said.text.String())}
		}
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(said.text.String()))
	}
	return data, err
}

// holders connects to the workers that hold a batch. With needed a stopped worker
// is an error, and a stopped pod is woken; without, they are named instead.
func (c Config) holders(ctx context.Context, id string, needed bool) (names []string, connections map[string]connection, stopped []string, err error) {
	if !IsBatch(id) {
		return nil, nil, nil, errors.New("invalid batch ID")
	}
	pool, err := c.members()
	if err != nil {
		return nil, nil, nil, err
	}
	owners, err := c.owners(pool, id)
	if err != nil {
		return nil, nil, nil, err
	}
	connections = map[string]connection{}
	for _, m := range owners {
		conn, state, err := m.config.connect(ctx, needed)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("worker %s: %w", m.name, err)
		}
		if state != "running" && !needed {
			stopped = append(stopped, m.name)
			continue
		}
		names = append(names, m.name)
		connections[m.name] = conn
	}
	return names, connections, stopped, nil
}

func (c Config) each(ctx context.Context, id string, needed bool, words ...string) (State, error) {
	var s State
	names, connections, stopped, err := c.holders(ctx, id, needed)
	if err != nil {
		return s, err
	}
	var refused error
	answered := 0
	for _, name := range names {
		data, err := connections[name].ask(ctx, words...)
		var no refusal
		if errors.As(err, &no) {
			// Another worker may still have parts that this concerns.
			refused = fmt.Errorf("worker %s: %w", name, err)
			continue
		}
		if err != nil {
			return s, fmt.Errorf("worker %s: %w", name, err)
		}
		var one State
		if err := json.Unmarshal(data, &one); err != nil {
			return s, fmt.Errorf("worker %s: invalid answer: %w", name, err)
		}
		s.merge(one)
		answered++
	}
	s.Stopped = stopped
	if answered == 0 && refused != nil {
		return s, refused
	}
	return s, nil
}

// Show asks how a batch stands, without starting a stopped worker.
func (c Config) Show(ctx context.Context, id string) (State, error) {
	return c.each(ctx, id, false, "show", id)
}

// Cancel ends the parts that wait and stops those that run.
func (c Config) Cancel(ctx context.Context, id string) (State, error) {
	// A batch that work stealing moves meanwhile would be missed.
	if err := c.freezeRoute(id); err != nil {
		return State{}, err
	}
	return c.each(ctx, id, true, "cancel", id)
}

// Change is what can be altered about parts that still wait. Zero means unchanged.
type Change struct {
	Wait     time.Duration
	Cores    int
	MemoryMB int
}

func (c Config) Edit(ctx context.Context, id string, change Change) (State, error) {
	if err := c.freezeRoute(id); err != nil {
		return State{}, err
	}
	return c.each(ctx, id, true, "edit", id, strconv.Itoa(int(change.Wait.Seconds())), strconv.Itoa(change.Cores), strconv.Itoa(change.MemoryMB))
}

// Logs writes the last lines of each part, without starting a stopped worker.
func (c Config) Logs(ctx context.Context, id string, lines int, out io.Writer) error {
	names, connections, stopped, err := c.holders(ctx, id, false)
	if err != nil {
		return err
	}
	for _, name := range names {
		data, err := connections[name].ask(ctx, "logs", id, strconv.Itoa(lines))
		if err != nil {
			return fmt.Errorf("worker %s: %w", name, err)
		}
		if _, err := out.Write(data); err != nil {
			return err
		}
	}
	if len(stopped) > 0 {
		return fmt.Errorf("worker %s is stopped. The logs are kept on its disk. %s", strings.Join(stopped, ", "), WakeHint(c.Name()))
	}
	return nil
}

func WakeHint(target string) string {
	if target == "runpod" {
		return "rlock job collect starts it and copies the results here"
	}
	return "Only the user starts it, with rlock ec2 start"
}

// Collect waits for a batch to end and copies its results here.
func (c Config) Collect(ctx context.Context, id, root string) (int, error) {
	if err := c.freezeRoute(id); err != nil {
		return 125, err
	}
	names, connections, _, err := c.holders(ctx, id, true)
	if err != nil {
		return 125, err
	}
	if len(names) == 0 {
		return 125, errors.New("no assigned workers")
	}
	return c.collectPool(ctx, connections, id, root)
}
