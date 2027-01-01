package joblog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pubhond/rlock/lock"
)

const (
	Keep = time.Minute

	recordExt = ".json"
	terminal  = "terminal"
	nowhere   = "nowhere"
)

type Stream struct {
	Path string `json:"path"`
	From int64  `json:"from"`
	To   int64  `json:"to"`
}

type Job struct {
	ID       string    `json:"-"`
	PID      int       `json:"pid"`
	Project  string    `json:"project"`
	Worktree string    `json:"worktree,omitempty"`
	Command  string    `json:"command"`
	Streams  []Stream  `json:"streams,omitempty"`
	Blind    string    `json:"blind,omitempty"`
	Running  bool      `json:"running"`
	Place    string    `json:"place,omitempty"`
	Started  time.Time `json:"started"`
	Done     bool      `json:"done"`
	Exit     int       `json:"exit"`
	Ended    time.Time `json:"ended"`
	Lost     bool      `json:"-"`
}

type Entry struct {
	record  *os.File
	job     Job
	pending []func()
	finish  []func() error
}

func Who(project, worktree string) string {
	who := lock.Printable(project, 80)
	if worktree != "" {
		who += "/" + lock.Printable(worktree, 80)
	}
	return who
}

func Here() string {
	if runtime.GOOS == "darwin" {
		return "mac"
	}
	return runtime.GOOS
}

func Dir(stateRoot string) string {
	return filepath.Join(stateRoot, "logs")
}

func Open(dir string, job Job, stdout, stderr **os.File, broken func()) (*Entry, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	sweep(dir)
	job.ID = fmt.Sprintf("%020d-%d", time.Now().UnixNano(), job.PID)
	e := &Entry{job: job}
	e.attach(dir, stdout, stderr, broken)
	if err := e.create(dir); err != nil {
		return nil, err
	}
	return e, nil
}

func List(dir string) ([]Job, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var jobs []Job
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), recordExt)
		if !ok || strings.HasPrefix(id, ".") {
			continue
		}
		job, err := read(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		job.ID = id
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func (e *Entry) StartAt(place string) error {
	if e == nil {
		return nil
	}
	e.job.Place = place
	return e.SetRunning(true)
}

func (e *Entry) SetRunning(running bool) error {
	if e == nil {
		return nil
	}
	e.job.Running = running
	if running {
		if e.job.Started.IsZero() {
			e.job.Started = time.Now()
		}
		for _, start := range e.pending {
			start()
		}
		e.pending = nil
		for i := range e.job.Streams {
			e.job.Streams[i].From = max(size(e.job.Streams[i].Path), 0)
		}
	}
	return e.save()
}

func (e *Entry) Close(exit int) error {
	if e == nil {
		return nil
	}
	copyErr := e.drain()
	e.job.Done, e.job.Exit, e.job.Ended = true, exit, time.Now()
	for i := range e.job.Streams {
		e.job.Streams[i].To = size(e.job.Streams[i].Path)
	}
	return errors.Join(copyErr, e.save(), e.record.Close())
}

func (e *Entry) attach(dir string, stdout, stderr **os.File, broken func()) {
	warn := *stderr
	streams := []struct {
		file **os.File
		ext  string
	}{{stdout, ".out"}, {stderr, ".err"}}
	var seen os.FileInfo
	var piped **os.File
	for _, s := range streams {
		f := *s.file
		info, err := f.Stat()
		if err != nil {
			continue
		}
		if seen != nil && os.SameFile(seen, info) {
			if piped != nil {
				primary, alias := piped, s.file
				e.pending = append(e.pending, func() {
					original := *alias
					*alias = *primary
					e.finish = append(e.finish, func() error {
						*alias = original
						return nil
					})
				})
			}
			continue
		}
		seen, piped = info, nil
		switch {
		case info.Mode().IsRegular():
			if path, err := pathOf(f); err == nil {
				e.job.Streams = append(e.job.Streams, Stream{Path: path, From: info.Size()})
			}
		case info.Mode()&(fs.ModeNamedPipe|fs.ModeSocket) != 0:
			e.copy(filepath.Join(dir, e.job.ID+s.ext), s.file, warn, broken)
			piped = s.file
		case info.Mode()&fs.ModeCharDevice != 0:
			if path, err := pathOf(f); err == nil && path == os.DevNull {
				if e.job.Blind == "" {
					e.job.Blind = nowhere
				}
				continue
			}
			e.job.Blind = terminal
		}
	}
	if len(e.job.Streams) > 0 {
		e.job.Blind = ""
	} else if e.job.Blind == "" {
		e.job.Blind = nowhere
	}
}

func (e *Entry) copy(path string, stream **os.File, warn io.Writer, broken func()) {
	e.job.Streams = append(e.job.Streams, Stream{Path: path})
	e.pending = append(e.pending, func() {
		if err := e.tee(path, stream, broken); err != nil {
			fmt.Fprintln(warn, "[rlock] could not copy output for rlock logs:", err)
		}
	})
}

func (e *Entry) tee(path string, stream **os.File, broken func()) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	finish, err := split(stream, file, broken)
	if err != nil {
		return err
	}
	e.finish = append(e.finish, finish)
	return nil
}

func (e *Entry) drain() error {
	var errs []error
	for _, finish := range slices.Backward(e.finish) {
		errs = append(errs, finish())
	}
	e.finish = nil
	return errors.Join(errs...)
}

func (e *Entry) create(dir string) error {
	tmp := filepath.Join(dir, ".new-"+e.job.ID)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_RDWR|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	e.record = f
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	if err == nil {
		err = e.save()
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(dir, e.job.ID+recordExt))
	}
	if err != nil {
		f.Close()
		os.Remove(tmp)
	}
	return err
}

func (e *Entry) save() error {
	data, err := json.Marshal(e.job)
	if err != nil {
		return err
	}
	if _, err := e.record.WriteAt(data, 0); err != nil {
		return err
	}
	return e.record.Truncate(int64(len(data)))
}

func read(path string) (Job, error) {
	var job Job
	f, err := os.Open(path)
	if err != nil {
		return job, err
	}
	defer f.Close()
	free := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == nil
	if err := json.NewDecoder(f).Decode(&job); err != nil {
		return job, err
	}
	job.Lost = free && !job.Done
	return job, nil
}

func size(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return info.Size()
}

func sweep(dir string) {
	jobs, err := List(dir)
	if err != nil {
		return
	}
	for _, job := range jobs {
		ended := job.Ended
		if job.Lost {
			info, err := os.Stat(filepath.Join(dir, job.ID+recordExt))
			if err != nil {
				continue
			}
			ended = info.ModTime()
		}
		if !job.Done && !job.Lost || time.Since(ended) <= Keep {
			continue
		}
		files, err := filepath.Glob(filepath.Join(dir, job.ID+".*"))
		if err != nil {
			continue
		}
		for _, file := range files {
			os.Remove(file)
		}
	}
}
