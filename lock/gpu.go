package lock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pubhond/rlock/usage"
)

const (
	AllGPUs = -1

	// The leading dot keeps the pool out of List and out of reach of -resource.
	gpuDir     = ".gpu"
	gpuHeldDir = "held"

	gpuExternal     = "external_gpu_usage"
	gpuReadAttempts = 5
)

var (
	gpuPoll    = 250 * time.Millisecond
	gpuRecheck = 2 * time.Second
)

type GPULease struct {
	Indices []int

	path string
	file *os.File
	once sync.Once
}

// GPUReport has the state of every card and of the queue for them.
type GPUReport struct {
	GPUs       []GPUSlot            `json:"gpus"`
	Holders    map[string]GPUHolder `json:"holders"`
	QueueDepth int                  `json:"queue_depth"`
}

// GPUSlot is one card. On a card without a job every process is external. On one
// with a job only those that were there before the job are, because processes in a
// container cannot be traced back to their job by PID.
type GPUSlot struct {
	usage.GPU
	JobID         string             `json:"job_id,omitempty"`
	External      []usage.GPUProcess `json:"external_processes,omitempty"`
	BlockedReason string             `json:"blocked_reason,omitempty"`
}

type GPUHolder struct {
	Indices []int     `json:"indices"`
	PID     int       `json:"pid"`
	Since   time.Time `json:"since"`
}

type gpuTicket struct {
	JobID    string    `json:"job_id"`
	PID      int       `json:"pid"`
	Since    time.Time `json:"since"`
	Count    int       `json:"count"`
	Indices  []int     `json:"indices,omitempty"`
	External []int     `json:"external,omitempty"`
}

type gpuPool struct {
	*Resource
	limit int
}

// AcquireGPU waits in strict arrival order for count cards (AllGPUs for all of
// them) and takes them together. A card counts as free when no job has it and at
// most a tenth of its memory is in use. blocked may be nil; it gets the reason for
// waiting each time that changes.
func AcquireGPU(ctx context.Context, root, id string, count int, blocked func(string)) (*GPULease, error) {
	if id == "" {
		return nil, errors.New("a GPU job needs an ID")
	}
	if count != AllGPUs && count < 1 {
		return nil, fmt.Errorf("invalid number of GPUs %d", count)
	}
	limit, err := gpuJobLimit(os.Getenv("RLOCK_JOBS"))
	if err != nil {
		return nil, err
	}
	pool := openGPUPool(root)
	pool.limit = limit
	for _, sub := range []string{queueDir, gpuHeldDir} {
		if err := os.MkdirAll(filepath.Join(pool.dir, sub), 0o700); err != nil {
			return nil, err
		}
	}
	ticket, file, err := pool.enqueue(gpuTicket{JobID: id, PID: os.Getpid(), Since: time.Now(), Count: count})
	if err != nil {
		return nil, err
	}
	defer func() {
		os.Remove(ticket)
		file.Close()
	}()
	last := ""
	say := func(reason string) {
		if reason != "" && reason != last && blocked != nil {
			blocked(reason)
		}
		last = reason
	}
	gpus, err := readGPUs(ctx, say)
	if err != nil {
		return nil, err
	}
	for {
		need, err := gpusNeeded(count, len(gpus))
		if err != nil {
			return nil, err
		}
		wait, held := gpuPoll, pool.held()
		reason := pool.queued(ticket, gpus, held, need)
		if reason == "" {
			// The cards are read after the leases, so the memory of a job that
			// ends in between is not taken for an external process.
			if gpus, err = readGPUs(ctx, say); err != nil {
				return nil, err
			}
			if need, err = gpusNeeded(count, len(gpus)); err != nil {
				return nil, err
			}
			var idle []usage.GPU
			if idle, reason = idleGPUs(gpus, held, need); reason == "" {
				lease, err := pool.take(ticket, idle[:need], id, count)
				if err != nil || lease != nil {
					return lease, err
				}
			} else {
				wait = gpuRecheck
			}
		}
		say(reason)
		if err := pause(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func readGPUs(ctx context.Context, say func(string)) ([]usage.GPU, error) {
	for attempt := 1; ; attempt++ {
		gpus, err := usage.GPUs(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil || attempt == gpuReadAttempts || errors.Is(err, exec.ErrNotFound) {
			return gpus, err
		}
		say("cannot read the GPUs: " + err.Error())
		if err := pause(ctx, gpuRecheck); err != nil {
			return nil, err
		}
	}
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// Release gives the cards back. Calling it again does nothing.
func (l *GPULease) Release() {
	l.once.Do(func() {
		os.Remove(l.path)
		l.file.Close()
	})
}

// GPUStatus creates nothing under root. When the cards cannot be read it still
// returns the holders and the queue, along with the error.
func GPUStatus(ctx context.Context, root string) (GPUReport, error) {
	pool := openGPUPool(root)
	held := pool.held()
	report := GPUReport{GPUs: []GPUSlot{}, Holders: map[string]GPUHolder{}}
	for _, t := range held {
		report.Holders[t.JobID] = GPUHolder{Indices: t.Indices, PID: t.PID, Since: t.Since}
	}
	for _, t := range pool.tickets(queueDir) {
		if _, running := report.Holders[t.JobID]; !running {
			report.QueueDepth++
		}
	}
	gpus, err := usage.GPUs(ctx)
	if err != nil {
		return report, err
	}
	for _, g := range gpus {
		slot := GPUSlot{GPU: g}
		if owner, ok := gpuOwner(held, g.Index); ok {
			slot.JobID = owner.JobID
			for _, p := range g.Processes {
				if slices.Contains(owner.External, p.PID) {
					slot.External = append(slot.External, p)
				}
			}
		} else {
			slot.External = g.Processes
			if g.Busy() {
				slot.BlockedReason = gpuExternal
			}
		}
		report.GPUs = append(report.GPUs, slot)
	}
	return report, nil
}

func openGPUPool(root string) gpuPool {
	return gpuPool{Resource: &Resource{Name: "gpu", dir: filepath.Join(root, gpuDir)}}
}

func gpuJobLimit(setting string) (int, error) {
	if setting == "" {
		return 0, nil
	}
	jobs, err := strconv.Atoi(setting)
	if err != nil || jobs < 1 {
		return 0, fmt.Errorf("RLOCK_JOBS must be a whole number above 0, not %q", setting)
	}
	return jobs, nil
}

func gpusNeeded(count, present int) (int, error) {
	if present == 0 {
		return 0, errors.New("this machine has no GPUs")
	}
	if count == AllGPUs {
		return present, nil
	}
	if count > present {
		return 0, fmt.Errorf("the job needs %d GPUs and this machine has %d", count, present)
	}
	return count, nil
}

func (p gpuPool) held() []gpuTicket {
	return p.tickets(gpuHeldDir)
}

func (p gpuPool) tickets(dir string) []gpuTicket {
	var tickets []gpuTicket
	for _, path := range liveTickets(filepath.Join(p.dir, dir)) {
		var t gpuTicket
		if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &t) == nil {
			tickets = append(tickets, t)
		}
	}
	return tickets
}

func (p gpuPool) enqueue(t gpuTicket) (string, *os.File, error) {
	gate, err := p.gate()
	if err != nil {
		return "", nil, err
	}
	defer gate.Close()
	for _, other := range append(p.held(), p.tickets(queueDir)...) {
		if other.JobID == t.JobID {
			return "", nil, fmt.Errorf("job %s already has or waits for a GPU", t.JobID)
		}
	}
	return p.write(queueDir, t)
}

func (p gpuPool) queued(ticket string, gpus []usage.GPU, held []gpuTicket, need int) string {
	if ahead := len(p.ahead(ticket)); ahead > 0 {
		return fmt.Sprintf("waiting behind %d other GPU job(s)", ahead)
	}
	if p.limit > 0 && len(held) >= p.limit {
		return fmt.Sprintf("RLOCK_JOBS allows %d GPU job(s) at once, running: %s", p.limit, jobIDs(held))
	}
	free := 0
	for _, g := range gpus {
		if _, taken := gpuOwner(held, g.Index); !taken {
			free++
		}
	}
	if free < need {
		return fmt.Sprintf("needs %d GPU(s), %d free, running: %s", need, free, jobIDs(held))
	}
	return ""
}

func idleGPUs(gpus []usage.GPU, held []gpuTicket, need int) ([]usage.GPU, string) {
	var idle []usage.GPU
	var busy []string
	for _, g := range gpus {
		if _, taken := gpuOwner(held, g.Index); taken {
			continue
		}
		if g.Busy() {
			busy = append(busy, describeBusy(g))
			continue
		}
		idle = append(idle, g)
	}
	if len(idle) >= need {
		return idle, ""
	}
	if len(busy) == 0 {
		return nil, fmt.Sprintf("needs %d GPU(s), %d free", need, len(idle))
	}
	return nil, fmt.Sprintf("needs %d GPU(s), %d free: %s", need, len(idle), strings.Join(busy, "; "))
}

func describeBusy(g usage.GPU) string {
	s := fmt.Sprintf("GPU %d is in use outside rlock", g.Index)
	if g.VRAMTotalMB > 0 && g.VRAMUsedMB > 0 {
		s = fmt.Sprintf("GPU %d has %d%% of its memory in use outside rlock", g.Index, (g.VRAMUsedMB*100+g.VRAMTotalMB-1)/g.VRAMTotalMB)
	}
	var names []string
	for _, p := range g.Processes {
		names = append(names, p.String())
	}
	if len(names) > 0 {
		s += " (" + strings.Join(names, "; ") + ")"
	}
	return s
}

func (p gpuPool) take(ticket string, gpus []usage.GPU, id string, count int) (*GPULease, error) {
	gate, err := p.gate()
	if err != nil {
		return nil, err
	}
	defer gate.Close()
	held := p.held()
	if len(p.ahead(ticket)) > 0 || p.limit > 0 && len(held) >= p.limit {
		return nil, nil
	}
	t := gpuTicket{JobID: id, PID: os.Getpid(), Since: time.Now(), Count: count}
	for _, g := range gpus {
		if _, taken := gpuOwner(held, g.Index); taken {
			return nil, nil
		}
		t.Indices = append(t.Indices, g.Index)
		for _, process := range g.Processes {
			t.External = append(t.External, process.PID)
		}
	}
	path, file, err := p.write(gpuHeldDir, t)
	if err != nil {
		return nil, err
	}
	return &GPULease{Indices: slices.Clone(t.Indices), path: path, file: file}, nil
}

// write needs the gate. The name sorts after every live ticket, also when the
// clock has been set back.
func (p gpuPool) write(dir string, t gpuTicket) (string, *os.File, error) {
	dir = filepath.Join(p.dir, dir)
	stamp := time.Now().UnixNano()
	if live := liveTickets(dir); len(live) > 0 {
		newest, _, _ := strings.Cut(filepath.Base(live[len(live)-1]), "-")
		if n, err := strconv.ParseInt(newest, 10, 64); err == nil {
			stamp = max(stamp, n+1)
		}
	}
	data, err := json.Marshal(t)
	if err != nil {
		return "", nil, err
	}
	name := fmt.Sprintf("%020d-%d", stamp, os.Getpid())
	tmp, final := filepath.Join(dir, ".new-"+name), filepath.Join(dir, name)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_RDWR|os.O_EXCL, 0o600)
	if err != nil {
		return "", nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = os.Rename(tmp, final)
	}
	if err != nil {
		f.Close()
		os.Remove(tmp)
		return "", nil, err
	}
	return final, f, nil
}

func gpuOwner(held []gpuTicket, index int) (gpuTicket, bool) {
	for _, t := range held {
		if slices.Contains(t.Indices, index) {
			return t, true
		}
	}
	return gpuTicket{}, false
}

func jobIDs(held []gpuTicket) string {
	var ids []string
	for _, t := range held {
		ids = append(ids, t.JobID)
	}
	return strings.Join(ids, ", ")
}
