package usage

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Proc struct {
	PID      int
	PPID     int
	RSSBytes int64
	User     time.Duration
	Sys      time.Duration
}

type Lister func() ([]Proc, error)

type Peak struct {
	MemBytes int64
	Procs    int
	User     time.Duration
	Sys      time.Duration
}

type Totals struct {
	User         time.Duration
	Sys          time.Duration
	MaxProcBytes int64
}

type Watcher struct {
	list  Lister
	root  int
	stop  chan struct{}
	done  chan struct{}
	mu    sync.Mutex
	peak  Peak
	known map[int]bool
	limit int64
	over  chan int64
}

func (p Peak) CPU() time.Duration {
	return p.User + p.Sys
}

func PS() ([]Proc, error) {
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=,rss=").Output()
	if err != nil {
		return nil, err
	}
	return ParsePS(out), nil
}

func ParsePS(out []byte) []Proc {
	var procs []Proc
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		rss, err3 := strconv.ParseInt(f[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		procs = append(procs, Proc{PID: pid, PPID: ppid, RSSBytes: rss * 1024})
	}
	return procs
}

func Watch(list Lister, root int, first, every time.Duration) *Watcher {
	w := &Watcher{list: list, root: root, stop: make(chan struct{}), done: make(chan struct{}), known: map[int]bool{}, over: make(chan int64, 1)}
	go w.loop(first, every)
	return w
}

func (w *Watcher) Limit(bytes int64) <-chan int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.limit = bytes
	return w.over
}

func (w *Watcher) Sample() {
	procs, err := w.list()
	if err != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now, members := Tree(procs, w.root, w.known)
	for _, pid := range members {
		w.known[pid] = true
	}
	w.peak.MemBytes = max(w.peak.MemBytes, now.MemBytes)
	w.peak.Procs = max(w.peak.Procs, now.Procs)
	if now.CPU() > w.peak.CPU() {
		w.peak.User, w.peak.Sys = now.User, now.Sys
	}
	if w.limit > 0 && now.MemBytes > w.limit {
		select {
		case w.over <- now.MemBytes:
		default:
		}
	}
}

func (w *Watcher) Stop() Peak {
	close(w.stop)
	<-w.done
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.peak
}

func Tree(procs []Proc, root int, known map[int]bool) (Peak, []int) {
	children := map[int][]Proc{}
	byPID := map[int]Proc{}
	for _, p := range procs {
		children[p.PPID] = append(children[p.PPID], p)
		byPID[p.PID] = p
	}
	seen := map[int]bool{}
	var members []int
	var total Peak
	var visit func(p Proc)
	visit = func(p Proc) {
		if seen[p.PID] {
			return
		}
		seen[p.PID] = true
		members = append(members, p.PID)
		total.Procs++
		total.MemBytes += p.RSSBytes
		total.User += p.User
		total.Sys += p.Sys
		for _, c := range children[p.PID] {
			visit(c)
		}
	}
	if p, ok := byPID[root]; ok {
		visit(p)
	}
	for pid := range known {
		if p, ok := byPID[pid]; ok && p.PPID == 1 {
			visit(p)
		}
	}
	return total, members
}

func FromState(ps *os.ProcessState) Totals {
	t := Totals{User: ps.UserTime(), Sys: ps.SystemTime()}
	if ru, ok := ps.SysUsage().(*syscall.Rusage); ok {
		t.MaxProcBytes = int64(ru.Maxrss) * maxrssUnit
	}
	return t
}

func (w *Watcher) loop(first, every time.Duration) {
	defer close(w.done)
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-w.stop:
			return
		case <-timer.C:
			w.Sample()
			timer.Reset(every)
		}
	}
}
