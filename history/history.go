package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	Retention = 30 * 24 * time.Hour
	dayLayout = "2006-01-02"
	ext       = ".jsonl"
)

const (
	OK          = "ok"
	Failed      = "failed"
	Unknown     = "unknown"
	GaveUp      = "gave_up"
	Interrupted = "interrupted"
	Withdrawn   = "withdrawn"
)

type Run struct {
	Host         string    `json:"host,omitempty"`
	JobID        string    `json:"job_id,omitempty"`
	Start        time.Time `json:"start"`
	WaitMS       int64     `json:"wait_ms"`
	RunMS        int64     `json:"run_ms"`
	Resource     string    `json:"resource"`
	Project      string    `json:"project"`
	Worktree     string    `json:"worktree,omitempty"`
	Name         string    `json:"name,omitempty"`
	Cwd          string    `json:"cwd"`
	Command      string    `json:"command"`
	Script       string    `json:"script,omitempty"`
	Steps        []string  `json:"steps,omitempty"`
	Outcome      string    `json:"outcome"`
	ExitCode     int       `json:"exit_code"`
	UserCPUMS    int64     `json:"user_cpu_ms"`
	SysCPUMS     int64     `json:"sys_cpu_ms"`
	PeakMemBytes int64     `json:"peak_mem_bytes"`
	MaxProcBytes int64     `json:"max_proc_bytes"`
	PeakProcs    int       `json:"peak_procs"`
	FastLane     bool      `json:"fast_lane,omitempty"`
	OOMKilled    bool      `json:"oom_killed,omitempty"`
	GPUIndices   []int     `json:"gpu_indices,omitempty"`
	TimedOut     bool      `json:"timed_out,omitempty"`
	Alone        bool      `json:"alone,omitempty"`
	MustFinish   bool      `json:"must_finish,omitempty"`
	// WaitedFor is how long the run waited in ms, by the kind of reason.
	WaitedFor map[string]int64 `json:"waited_for,omitempty"`
	// What the caller expected.
	SaidMS       int64   `json:"said_ms,omitempty"`
	SaidMemBytes int64   `json:"said_mem_bytes,omitempty"`
	SaidCores    float64 `json:"said_cores,omitempty"`
}

type Store struct {
	Dir   string
	Now   func() time.Time
	Cache *Cache
}

func (r Run) Finished() bool {
	return r.Outcome == OK || r.Outcome == Failed || r.Outcome == Unknown
}

func DefaultDir(stateRoot string) string {
	return filepath.Join(stateRoot, "history")
}

func (s Store) Append(r Run) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(s.Dir, r.Start.Local().Format(dayLayout)+ext)
	_, statErr := os.Stat(path)
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		return err
	}
	if errors.Is(statErr, os.ErrNotExist) {
		return s.Prune()
	}
	return nil
}

func (s Store) Prune() error {
	files, err := s.files()
	if err != nil {
		return err
	}
	cutoff := s.cutoff()
	for _, f := range files {
		if f.day.Before(cutoff) {
			if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (s Store) Since(since time.Time) ([]Run, error) {
	files, err := s.files()
	if err != nil {
		return nil, err
	}
	if c := s.cutoff(); since.Before(c) {
		since = c
	}
	firstDay := dayStart(since)
	s.Cache.keep(s.Dir, files)
	files = slices.DeleteFunc(files, func(f dayFile) bool { return f.day.Before(firstDay) })
	days, errs := make([][]Run, len(files)), make([]error, len(files))
	var wg sync.WaitGroup
	for i, f := range files {
		wg.Go(func() { days[i], errs[i] = s.Cache.read(f.path) })
	}
	wg.Wait()
	total := 0
	for i, err := range errs {
		if err != nil {
			return nil, err
		}
		total += len(days[i])
	}
	runs := make([]Run, 0, total)
	for _, day := range days {
		for i := range day {
			if !day[i].Start.Before(since) {
				runs = append(runs, day[i])
			}
		}
	}
	slices.SortStableFunc(runs, func(a, b Run) int { return a.Start.Compare(b.Start) })
	return runs, nil
}

type dayFile struct {
	path string
	day  time.Time
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s Store) cutoff() time.Time {
	return dayStart(s.now().Add(-Retention))
}

func (s Store) files() ([]dayFile, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []dayFile
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ext)
		if !ok || e.IsDir() {
			continue
		}
		day, err := time.ParseInLocation(dayLayout, name, time.Local)
		if err != nil {
			continue
		}
		files = append(files, dayFile{path: filepath.Join(s.Dir, e.Name()), day: day})
	}
	return files, nil
}

func dayStart(t time.Time) time.Time {
	y, m, d := t.Local().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

func readFile(path string) ([]Run, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	runs := make([]Run, 0, bytes.Count(data, []byte{'\n'})+1)
	for line := range bytes.Lines(data) {
		var r Run
		if json.Unmarshal(line, &r) == nil {
			runs = append(runs, r)
		}
	}
	return runs, nil
}
