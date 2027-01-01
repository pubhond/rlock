package usage

import (
	"syscall"
	"time"
)

const Reserve = 1 << 30

type Memory struct {
	Total     int64
	Available int64
	SwapUsed  int64
	Critical  bool
}

type MemoryReader func() (Memory, error)

func (m Memory) Fits(need int64) bool {
	return !m.Exhausted() && m.Available >= min(need, m.Total/3)+Reserve
}

func (m Memory) Exhausted() bool {
	return m.Critical || m.Total > 0 && m.SwapUsed > m.Total
}

func (m Memory) HoldsBoth(need, running int64) bool {
	return !m.Exhausted() && m.Available >= need+Reserve && m.Total >= need+running+Reserve
}

func CriticalBelow(floor int64, read MemoryReader) MemoryReader {
	return func() (Memory, error) {
		m, err := read()
		m.Critical = m.Critical || err == nil && m.Available < floor
		return m, err
	}
}

func Guard(read MemoryReader, every time.Duration, strikes int, done <-chan struct{}) <-chan Memory {
	tripped := make(chan Memory, 1)
	go func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for seen := 0; ; {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			m, err := read()
			if err != nil || !m.Exhausted() {
				seen = 0
				continue
			}
			if seen++; seen >= strikes {
				tripped <- m
				return
			}
		}
	}()
	return tripped
}

func (w *Watcher) Terminate(grace time.Duration) {
	w.signal(syscall.SIGTERM)
	deadline := time.After(grace)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline:
			w.signal(syscall.SIGKILL)
			return
		case <-tick.C:
			if w.signal(0) == 0 {
				return
			}
		}
	}
}

func (w *Watcher) members() []int {
	procs, err := w.list()
	if err != nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, members := Tree(procs, w.root, w.known)
	for _, pid := range members {
		w.known[pid] = true
	}
	return members
}

func (w *Watcher) signal(s syscall.Signal) int {
	alive := 0
	for _, pid := range w.members() {
		if syscall.Kill(pid, s) == nil {
			alive++
		}
	}
	return alive
}
