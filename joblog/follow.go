package joblog

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	Tail    = 10
	MaxLine = 64 << 10

	chunk      = 32 << 10
	commandCut = 70
	reset      = "\x1b[0m"
	idleNotice = "[rlock] no jobs are running; new ones will appear here"
)

var (
	ErrNoJob = errors.New("no such job")
	control  = regexp.MustCompile("(\x1b\\[[0-9;:]*m)|\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)?|.)?|[\x00-\x08\x0b-\x1f\x7f-\u009f]")
)

type Follower struct {
	Dir       string
	Locks     string
	Out       io.Writer
	PID       int
	Poll      time.Duration
	Color     bool
	nextColor int
	said      int64
}

type view struct {
	job     Job
	label   string
	color   string
	sources []*source
	shown   bool
	over    bool
}

type source struct {
	path    string
	file    *os.File
	offset  int64
	partial []byte
	muted   bool
	afterCR bool
}

type owner struct {
	source *source
	over   bool
	ended  time.Time
}

func (f Follower) Run(ctx context.Context) error {
	views := map[string]*view{}
	f.said = max(size(filepath.Join(f.Dir, eventsFile)), 0)
	defer func() {
		for _, v := range views {
			v.close()
		}
	}()
	for attach := true; ; attach = false {
		jobs, err := all(f.Dir, f.Locks)
		if err != nil {
			return err
		}
		if attach {
			if err := f.begin(views, jobs); err != nil {
				return err
			}
		}
		f.events()
		if f.poll(views, jobs, attach) {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(f.Poll):
		}
	}
}

func (f Follower) begin(views map[string]*view, jobs []Job) error {
	live, running := false, false
	for _, job := range jobs {
		if job.Done || job.Lost {
			views[job.ID] = &view{over: true}
			continue
		}
		if f.PID == 0 || job.PID == f.PID {
			live = true
			running = running || job.Running
		}
	}
	if f.PID != 0 && !live {
		return ErrNoJob
	}
	if f.PID == 0 && !running {
		fmt.Fprintln(f.Out, idleNotice)
	}
	return nil
}

func (f *Follower) poll(views map[string]*view, jobs []Job, attach bool) (finished bool) {
	listed := map[string]bool{}
	for _, job := range jobs {
		listed[job.ID] = true
		if f.PID != 0 && job.PID != f.PID {
			continue
		}
		v := views[job.ID]
		if v == nil {
			v = &view{}
			views[job.ID] = v
		}
		if !v.over {
			v.job = job
		}
	}
	ids := make([]string, 0, len(views))
	for id, v := range views {
		if !listed[id] && !v.over && v.job.ID != "" {
			v.job.Lost = f.lost(v.job)
		}
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int {
		return cmp.Or(views[a].job.Started.Compare(views[b].job.Started), cmp.Compare(a, b))
	})
	owners := map[string]owner{}
	for _, id := range ids {
		v := views[id]
		if v.over || v.job.ID == "" {
			continue
		}
		f.show(v, owners, attach)
		if f.PID != 0 && v.over {
			return true
		}
	}
	return false
}

func (f Follower) lost(job Job) bool {
	if job.Blind == unrecorded {
		return exited(job.PID)
	}
	_, err := os.Stat(filepath.Join(f.Dir, job.ID+recordExt))
	return errors.Is(err, fs.ErrNotExist)
}

func (f *Follower) show(v *view, owners map[string]owner, attach bool) {
	over := v.job.Done || v.job.Lost
	if !v.job.Running {
		if !over {
			return
		}
		if f.PID == 0 {
			v.over = true
			return
		}
	}
	f.name(v)
	if !v.shown {
		f.announce(v, attach)
	}
	for _, s := range v.sources {
		f.drain(v, s, owners, over)
	}
	if !over {
		return
	}
	end := fmt.Sprintf("ended  exit %d", v.job.Exit)
	style := "\x1b[1;32m"
	switch {
	case v.job.Blind == unrecorded:
		style = "\x1b[1m"
		end = "ended"
	case v.job.Lost:
		end = "ended  rlock was killed"
		style = "\x1b[1;31m"
	case v.job.Exit != 0:
		style = "\x1b[1;31m"
	}
	if f.Color {
		end = style + end
	}
	f.print(v.label, end)
	v.over = true
	v.close()
}

func (f *Follower) name(v *view) {
	v.label = fmt.Sprintf("[%s %d", Who(v.job.Project, v.job.Worktree), v.job.PID)
	if v.job.Place != "" {
		v.label += " " + v.job.Place
	}
	v.label += "]"
	if !f.Color {
		return
	}
	if v.color == "" {
		palette := [...]string{"\x1b[36m", "\x1b[35m", "\x1b[33m", "\x1b[94m", "\x1b[32m", "\x1b[95m"}
		v.color = palette[f.nextColor]
		f.nextColor = (f.nextColor + 1) % len(palette)
	}
	v.label = v.color + v.label + reset
}

func (f *Follower) announce(v *view, attach bool) {
	v.shown = true
	command := []rune(strings.Join(strings.Fields(v.job.Command), " "))
	if len(command) > commandCut {
		command = append(command[:commandCut], '…')
	}
	switch v.job.Blind {
	case terminal:
		f.print(v.label, "cannot be followed: its output goes to a terminal  "+string(command))
	case nowhere:
		f.print(v.label, "cannot be followed: its output is discarded  "+string(command))
	case unrecorded:
		f.print(v.label, "cannot be followed: not recorded, it probably started before rlock was updated  "+string(command))
	default:
		start := "started  " + string(command)
		if f.Color {
			start = "\x1b[1;36m" + start
		}
		f.print(v.label, start)
	}
	for _, stream := range v.job.Streams {
		s := &source{path: stream.Path, offset: stream.From}
		if attach && s.open() {
			s.offset = tail(s.file, stream.From)
		}
		v.sources = append(v.sources, s)
	}
}

func (f Follower) drain(v *view, s *source, owners map[string]owner, over bool) {
	o, owned := owners[s.path]
	if owned && !o.over {
		s.offset, s.muted = o.source.offset, true
		return
	}
	switch {
	case owned && s.muted:
		s.offset, s.muted = o.source.offset, false
	case owned && v.job.Started.Before(o.ended):
		s.offset = max(s.offset, o.source.offset)
	}
	owners[s.path] = owner{source: s, over: over, ended: v.job.Ended}
	if !s.open() {
		return
	}
	info, err := s.file.Stat()
	if err != nil {
		return
	}
	limit := info.Size()
	if limit < s.offset {
		s.offset, s.partial = 0, nil
	}
	if over && !v.job.Lost {
		for _, stream := range v.job.Streams {
			if stream.Path == s.path && stream.To >= 0 {
				limit = min(limit, stream.To)
			}
		}
	}
	buf := make([]byte, chunk)
	for s.offset < limit {
		n, err := s.file.ReadAt(buf[:min(int64(len(buf)), limit-s.offset)], s.offset)
		s.offset += int64(n)
		f.feed(v.label, s, buf[:n])
		if err != nil {
			break
		}
	}
	if over && len(s.partial) > 0 {
		f.print(v.label, string(s.partial))
		s.partial = nil
	}
}

func (f Follower) feed(label string, s *source, data []byte) {
	for len(data) > 0 {
		i := bytes.IndexAny(data, "\r\n")
		text := data
		if i >= 0 {
			text = data[:i]
		}
		if room := MaxLine - len(s.partial); len(text) >= room {
			s.partial = append(s.partial, text[:room]...)
			data = data[room:]
			f.print(label, string(s.partial))
			s.partial, s.afterCR = s.partial[:0], true
			continue
		}
		s.partial = append(s.partial, text...)
		if len(text) > 0 {
			s.afterCR = false
		}
		if i < 0 {
			return
		}
		blankAfterBreak := data[i] == '\n' && s.afterCR && len(s.partial) == 0
		s.afterCR = data[i] == '\r'
		data = data[i+1:]
		if !blankAfterBreak {
			f.print(label, string(s.partial))
			s.partial = s.partial[:0]
		}
	}
}

func (f Follower) print(label, line string) {
	safe := control.ReplaceAllString(line, "$1")
	if strings.Contains(safe, "\x1b") {
		safe += reset
	}
	fmt.Fprintf(f.Out, "%s  %s\n", label, safe)
}

func (s *source) open() bool {
	if s.file != nil {
		return true
	}
	file, err := os.Open(s.path)
	if err != nil {
		return false
	}
	s.file = file
	return true
}

func (v *view) close() {
	for _, s := range v.sources {
		if s.file != nil {
			s.file.Close()
			s.file = nil
		}
	}
}

func tail(file *os.File, from int64) int64 {
	info, err := file.Stat()
	if err != nil || info.Size() < from {
		return from
	}
	end := info.Size()
	floor := max(from, end-MaxLine)
	buf := make([]byte, end-floor)
	if _, err := file.ReadAt(buf, floor); err != nil {
		return from
	}
	cut := len(bytes.TrimSuffix(buf, []byte("\n")))
	for range Tail {
		cut = bytes.LastIndexByte(buf[:cut], '\n')
		if cut < 0 {
			return floor
		}
	}
	return floor + int64(cut) + 1
}
