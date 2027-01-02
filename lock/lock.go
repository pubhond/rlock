package lock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const (
	lockFile    = "lock"
	holderFile  = "holder.json"
	queueDir    = "queue"
	lightDir    = "light"
	overflowDir = "overflow"
	besideDir   = "beside"
	whyDir      = "why"
	turnsFile   = "turns.json"
	gateFile    = "light.lock"
	unknown     = "unknown"
	nameLimit   = 80
	whyLimit    = 500
)

// A run that waits for room, or to be alone, may be passed for this long.
const passPatience = 30 * time.Minute

const (
	eagerFor = 10 * time.Second // after this a waiting run looks less often
	slower   = 4
	whyEvery = 5 * time.Second
)

var (
	validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	reserved  = map[string]bool{"history": true, "incoming": true, "extensions": true}
)

type Info struct {
	Project  string    `json:"project"`
	Worktree string    `json:"worktree,omitempty"`
	Cwd      string    `json:"cwd"`
	Command  string    `json:"command"`
	PID      int       `json:"pid"`
	Since    time.Time `json:"since"`
	Weight   float64   `json:"weight,omitempty"`
	MemBytes int64     `json:"mem_bytes,omitempty"`
	Browser  bool      `json:"browser,omitempty"`
	Spare    []string  `json:"spare,omitempty"`
	Slot     string    `json:"slot,omitempty"`
	Free     bool      `json:"free,omitempty"`
	Logged   bool      `json:"logged,omitempty"`
	Shares   bool      `json:"shares,omitempty"`
	Alone    bool      `json:"alone,omitempty"`
	Ports    []int     `json:"ports,omitempty"`
	Reads    bool      `json:"reads,omitempty"`
	Short    bool      `json:"short,omitempty"`
	ExpectMS int64     `json:"expect_ms,omitempty"` // how long it should run
	Owner    string    `json:"owner,omitempty"`
	Fair     bool      `json:"fair,omitempty"`
	// MustFinish says that rlock never stops this run for want of memory.
	MustFinish bool      `json:"must_finish,omitempty"`
	LockWhy    string    `json:"lock_why,omitempty"`
	Why        string    `json:"why,omitempty"` // why it waits, filled in when the queue is read
	Stays      string    `json:"stays,omitempty"`
	Arrived    time.Time `json:"-"`
}

// Reason is why a run waits: a kind to count by, and a text for people. It is empty when the run can start.
type Reason struct {
	Kind string
	Text string
}

// Kinds of Reason.
const (
	WaitWorktree   = "worktree"    // another run of the same project or worktree
	WaitPorts      = "ports"       // a run that may use the same ports
	WaitAlone      = "alone"       // a run that wants the machine to itself, or it is one
	WaitMustFinish = "must_finish" // a run that must finish goes first
	WaitOrder      = "order"       // an earlier run goes first
	WaitPlaces     = "places"
	WaitThreads    = "threads"
	WaitCores      = "cores"
	WaitMemory     = "memory"
	WaitPause      = "pause" // the short pause between two starts
	WaitOther      = "other"
)

type Budget struct {
	Cores    float64
	MemBytes int64
}

type State struct {
	Resource string `json:"resource"`
	Holder   *Info  `json:"holder,omitempty"`
	Beside   []Info `json:"beside"`
	Queue    []Info `json:"queue"`
	Light    []Info `json:"light"`
}

type Wait struct {
	Holder   *Info
	Position int
	Elapsed  time.Duration
	Why      Reason
}

type Resource struct {
	Name string
	Poll time.Duration
	Jobs int
	// Room and Crowded tell why a run cannot start next to others, or nothing if it can.
	// Crowded also counts when the run would take the lock itself.
	Room    func(running []Info) Reason
	Crowded func() Reason
	Enough  func() Reason
	// FillGaps lets a run pass one that waits for the machine if it should end before that one could start.
	FillGaps bool
	Leave    func(ctx context.Context, p Place) bool
	patience time.Duration
	dir      string
}

type Lease struct {
	res    *Resource
	file   *os.File
	beside *LightLease
	slot   string
}

type LightLease struct {
	path string
	file *os.File
}

func (i Info) Label() string {
	cmd := Printable(strings.Join(strings.Fields(i.Command), " "), 70)
	return fmt.Sprintf("%s (`%s`, pid %d)", i.name(), cmd, i.PID)
}

func (i Info) name() string {
	who := Printable(i.Project, nameLimit)
	if i.Worktree != "" {
		who += " [" + Printable(i.Worktree, nameLimit) + "]"
	}
	return who
}

func (i Info) Age() time.Duration {
	return time.Since(i.Since).Round(time.Second)
}

func DefaultRoot() string {
	if d := os.Getenv("RLOCK_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.TempDir()
	}
	return filepath.Join(home, ".local", "state", "rlock")
}

func ValidName(name string) bool {
	return validName.MatchString(name) && !reserved[name]
}

func Printable(text string, limit int) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsGraphic(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		}
		return -1
	}, text)
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

func Open(root, name string) (*Resource, error) {
	if !ValidName(name) {
		return nil, fmt.Errorf("invalid resource name %q", name)
	}
	dir := filepath.Join(root, name)
	for _, sub := range []string{queueDir, lightDir, overflowDir, besideDir} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return nil, err
		}
	}
	return &Resource{Name: name, Poll: 250 * time.Millisecond, patience: passPatience, dir: dir}, nil
}

func List(root string) ([]State, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var states []State
	for _, e := range entries {
		if !e.IsDir() || !ValidName(e.Name()) {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, e.Name(), queueDir)); err != nil {
			continue
		}
		r, err := Open(root, e.Name())
		if err != nil {
			return nil, err
		}
		states = append(states, r.State())
	}
	return states, nil
}

func (r *Resource) Acquire(ctx context.Context, me Info, onWait func(Wait)) (*Lease, error) {
	start := time.Now()
	arrived := start
	if !me.Arrived.IsZero() {
		arrived = me.Arrived
	}
	queued := me
	queued.Since, queued.Why = arrived, ""
	ticket, ticketFile, err := newTicket(filepath.Join(r.dir, queueDir), queued, arrived)
	if err != nil {
		return nil, err
	}
	defer func() {
		forget(ticket)
		ticketFile.Close()
	}()

	tick := time.NewTicker(r.Poll)
	defer tick.Stop()
	eager := true
	var told string
	var toldAt time.Time
	for {
		lease, why, err := r.admit(ticket, me)
		if err != nil || lease != nil {
			return lease, err
		}
		if why.Text != told && time.Since(toldAt) >= whyEvery {
			told, toldAt = why.Text, time.Now()
			r.tellWhy(ticket, why.Text)
		}
		if onWait != nil {
			w := r.wait(ticket, arrived)
			w.Why = why
			onWait(w)
		}
		if r.Leave != nil && r.Leave(ctx, Place{res: r, ticket: ticket, me: me}) {
			return nil, ErrLeft
		}
		if eager && time.Since(start) > eagerFor {
			eager = false
			tick.Reset(slower * r.Poll)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}

func (r *Resource) State() State {
	return State{
		Resource: r.Name,
		Holder:   r.holder(),
		Beside:   readTickets(filepath.Join(r.dir, besideDir)),
		Queue:    r.queue(),
		Light:    readTickets(filepath.Join(r.dir, lightDir)),
	}
}

func (r *Resource) TryLight(me Info, budget Budget) (*LightLease, bool, error) {
	gate, err := r.gate()
	if err != nil {
		return nil, false, err
	}
	defer gate.Close()
	if r.aloneNow() {
		return nil, false, nil
	}
	me.Weight, me.MemBytes = min(me.Weight, budget.Cores), min(me.MemBytes, budget.MemBytes)
	used := Budget{Cores: me.Weight, MemBytes: me.MemBytes}
	for _, info := range readTickets(filepath.Join(r.dir, lightDir)) {
		used.Cores += info.Weight
		used.MemBytes += info.MemBytes
	}
	if used.Cores > budget.Cores || used.MemBytes > budget.MemBytes {
		return nil, false, nil
	}
	me.Since = time.Now()
	path, f, err := newTicket(filepath.Join(r.dir, lightDir), me, me.Since)
	if err != nil {
		return nil, false, err
	}
	return &LightLease{path: path, file: f}, true, nil
}

// aloneNow tells whether a run that wants the machine to itself is going, or is next with nothing in its way.
func (r *Resource) aloneNow() bool {
	running, queue := r.State().Running(), r.inTurn("")
	if len(running) > 0 {
		return slices.ContainsFunc(running, func(i Info) bool { return i.Alone })
	}
	return len(queue) > 0 && queue[0].Alone
}

func (r *Resource) TryOverflow(me Info, limit int) (*LightLease, bool, error) {
	gate, err := r.gate()
	if err != nil {
		return nil, false, err
	}
	defer gate.Close()
	present := map[int]bool{}
	for _, dir := range []string{overflowDir, queueDir, besideDir} {
		for _, info := range readTickets(filepath.Join(r.dir, dir)) {
			present[info.PID] = true
		}
	}
	if holder := r.holder(); holder != nil {
		present[holder.PID] = true
	}
	if len(present) >= limit {
		return nil, false, nil
	}
	me.Since = time.Now()
	path, f, err := newTicket(filepath.Join(r.dir, overflowDir), me, me.Since)
	if err != nil {
		return nil, false, err
	}
	return &LightLease{path: path, file: f}, true, nil
}

func (s State) Running() []Info {
	if s.Holder == nil {
		return s.Beside
	}
	return append([]Info{*s.Holder}, s.Beside...)
}

func (l *LightLease) Release() {
	os.Remove(l.path)
	l.file.Close()
}

func (r *Resource) gate() (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(r.dir, gateFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func readTickets(dir string) []Info {
	infos := []Info{}
	for _, path := range liveTickets(dir) {
		if info, ok := readTicket(path); ok {
			infos = append(infos, info)
		}
	}
	return infos
}

func readTicket(path string) (Info, bool) {
	var info Info
	data, err := os.ReadFile(path)
	return info, err == nil && json.Unmarshal(data, &info) == nil
}

func (l *Lease) Beside() bool {
	return l.beside != nil
}

func (l *Lease) Slot() string {
	return l.slot
}

func (l *Lease) Release() {
	if l.beside != nil {
		l.beside.Release()
		return
	}
	os.Remove(filepath.Join(l.res.dir, holderFile))
	syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	l.file.Close()
}

func newTicket(qd string, me Info, at time.Time) (string, *os.File, error) {
	name := fmt.Sprintf("%020d-%d", at.UnixNano(), os.Getpid())
	tmp := filepath.Join(qd, ".new-"+name)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_RDWR|os.O_EXCL, 0o600)
	if err != nil {
		return "", nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		os.Remove(tmp)
		return "", nil, err
	}
	data, err := json.Marshal(me)
	if err == nil {
		_, err = f.Write(data)
	}
	final := filepath.Join(qd, name)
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

func (r *Resource) admit(ticket string, me Info) (*Lease, Reason, error) {
	gate, err := r.gate()
	if err != nil {
		return nil, Reason{}, err
	}
	defer gate.Close()
	short := false
	lease, why, err := r.turn(ticket, me, &short)
	if lease == nil && err == nil {
		err = Place{res: r, ticket: ticket}.change(func(l *leave) { l.Short = short })
	}
	return lease, why, err
}

func (r *Resource) turn(ticket string, me Info, short *bool) (*Lease, Reason, error) {
	enough := func() Reason {
		if r.Enough == nil {
			return Reason{}
		}
		lacks := r.Enough()
		*short = lacks != (Reason{})
		return lacks
	}
	state := r.State()
	running := state.Running()
	if why := clash(me, state); why != (Reason{}) {
		return nil, why, nil
	}
	for _, first := range r.ahead(ticket) {
		if (first.Alone || clash(first.Info, state) == Reason{}) && (len(running) == 0 || !r.passes(me, first.Info) && !(r.FillGaps && fills(me, first.Info, running))) {
			*short = first.leave.Short
			return nil, after(first.Info), nil
		}
	}
	if len(running) > 0 && r.Crowded != nil {
		if why := r.Crowded(); why != (Reason{}) {
			return nil, why, nil
		}
	}
	me.Since = time.Now()
	if !me.Free {
		me.Slot, _ = state.slot(me)
	}
	if state.Holder == nil {
		if why := enough(); why != (Reason{}) {
			return nil, why, nil
		}
		lease, err := r.hold(me)
		return lease, Reason{WaitPause, "the lock is just changing hands"}, err
	}
	if len(running) >= r.Jobs {
		return nil, places(len(running)), nil
	}
	if why := r.Room(running); why != (Reason{}) {
		return nil, why, nil
	}
	if why := enough(); why != (Reason{}) {
		return nil, why, nil
	}
	path, f, err := newTicket(filepath.Join(r.dir, besideDir), me, me.Since)
	if err != nil {
		return nil, Reason{}, err
	}
	return &Lease{res: r, beside: &LightLease{path: path, file: f}, slot: me.Slot}, Reason{}, nil
}

func (r *Resource) hold(me Info) (*Lease, error) {
	f, err := os.OpenFile(filepath.Join(r.dir, lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, nil
	}
	if err := r.writeHolder(me); err != nil {
		f.Close()
		return nil, err
	}
	return &Lease{res: r, file: f, slot: me.Slot}, nil
}

// fills tells whether me should end before first could start anyway, so that passing it costs nothing.
// It needs to know how long the runs take. A run that is over its time may end at any moment, so
// it leaves no gap, and as nothing that passes ends later than the rest, first always gets its turn.
func fills(me, first Info, running []Info) bool {
	if me.Alone || me.ExpectMS <= 0 || !first.Alone && !first.MustFinish {
		return false
	}
	now := time.Now()
	var last, next time.Time
	for i, other := range running {
		end := now
		if other.ExpectMS > 0 {
			end = other.Since.Add(time.Duration(other.ExpectMS) * time.Millisecond)
		}
		last = later(last, end)
		if i == 0 || end.Before(next) {
			next = end
		}
	}
	// The one that wants the machine to itself waits for all of them, the other one
	// only for enough memory, which it may have as soon as the next run ends.
	until := last
	if !first.Alone {
		until = next
	}
	return now.Add(time.Duration(me.ExpectMS) * time.Millisecond * 3 / 2).Before(until)
}

func (r *Resource) wait(ticket string, start time.Time) Wait {
	w := Wait{Position: len(r.ahead(ticket)), Elapsed: time.Since(start)}
	if running := r.State().Running(); len(running) > 0 {
		w.Holder = &running[0]
	}
	return w
}

// clash tells why a run cannot go together with what is running, or nothing if it can.
func clash(me Info, s State) Reason {
	for _, other := range s.Running() {
		switch {
		case me.Project == unknown || other.Project == unknown:
			return Reason{WaitOther, "the record of a run cannot be read, so rlock lets nothing go next to it"}
		case other.Alone:
			return Reason{WaitAlone, other.name() + " has the machine to itself"}
		case me.Alone:
			return Reason{WaitAlone, "it wants the machine to itself, and " + other.name() + " is still running"}
		case me.Browser && other.Browser && !portsDiffer(me.Ports, other.Ports):
			if len(me.Ports) > 0 && len(other.Ports) > 0 {
				return Reason{WaitPorts, "it uses a port that " + other.name() + " uses too"}
			}
			return Reason{WaitPorts, "it may use the same ports as " + other.name() + ", because not both said which ones they use"}
		}
	}
	if me.Alone && len(s.Light) > 0 {
		return Reason{WaitAlone, "it wants the machine to itself, and a small run is still going"}
	}
	if me.Free {
		return Reason{}
	}
	if _, ok := s.slot(me); !ok {
		return Reason{WaitWorktree, "another run of the same project or worktree is still going" + s.readHint(me)}
	}
	return Reason{}
}

// readHint tells how two runs of one worktree may go together, where that is all that keeps them apart.
func (s State) readHint(me Info) string {
	for _, other := range s.Running() {
		if other.Project != me.Project || apart(me, other) {
			continue
		}
		if !me.Shares || !other.Shares || other.Worktree != me.Worktree {
			return ""
		}
	}
	return " (two runs of one worktree may go together if both say -needs writes=none, for commands that change no files in it)"
}

func after(first Info) Reason {
	why := Reason{WaitOrder, "it comes after " + first.name() + ", which waits too"}
	switch {
	case first.Alone:
		why.Kind = WaitAlone
	case first.MustFinish:
		why.Kind = WaitMustFinish
	}
	if first.Why != "" && !strings.HasPrefix(first.Why, "it comes after ") {
		why.Text += ": " + Printable(first.Why, whyLimit)
	}
	return why
}

func places(n int) Reason {
	if n == 1 {
		return Reason{WaitPlaces, "one run at a time may go, and one is going"}
	}
	return Reason{WaitPlaces, fmt.Sprintf("all %d places are taken", n)}
}

func (s State) slot(me Info) (string, bool) {
	taken := map[string]bool{}
	for _, other := range s.Running() {
		if other.Project == me.Project && !other.Free && !apart(me, other) {
			taken[other.Slot] = true
		}
	}
	for _, name := range append(slices.Clone(me.Spare), "") {
		if !taken[name] {
			return name, true
		}
	}
	return "", false
}

// apart tells whether two runs of one project may go together: each has a worktree of its own, or neither changes it.
func apart(a, b Info) bool {
	return a.Shares && b.Shares && (a.Worktree != b.Worktree || a.Reads && b.Reads)
}

// portsDiffer is false unless both runs said which ports they use.
func portsDiffer(a, b []int) bool {
	return len(a) > 0 && len(b) > 0 && !slices.ContainsFunc(a, func(p int) bool { return slices.Contains(b, p) })
}

// passes tells whether me may start before first, which came earlier but cannot start yet.
// A run that must finish needs more room than others, so it does not hold them up at once either.
func (r *Resource) passes(me, first Info) bool {
	return (first.Alone || first.MustFinish || me.Short) && !me.Alone && time.Since(first.Since) < r.patience
}

// ahead lists the runs that go before this one.
func (r *Resource) ahead(ticket string) []queued {
	line := r.inTurn(ticket)
	for i, q := range line {
		if q.path == ticket {
			return line[:i]
		}
	}
	// Its own ticket is gone or unreadable, so go by its name.
	return slices.DeleteFunc(line, func(q queued) bool { return filepath.Base(q.path) >= filepath.Base(ticket) })
}

func liveTickets(qd string) []string {
	entries, err := os.ReadDir(qd)
	if err != nil {
		return nil
	}
	var live []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		path := filepath.Join(qd, e.Name())
		if ticketAlive(path) {
			live = append(live, path)
		}
	}
	return live
}

func ticketAlive(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		return true
	}
	forget(path)
	return false
}

func (r *Resource) holder() *Info {
	f, err := os.Open(filepath.Join(r.dir, lockFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return nil
	}
	data, err := os.ReadFile(filepath.Join(r.dir, holderFile))
	if err != nil {
		return &Info{Project: unknown}
	}
	var info Info
	if json.Unmarshal(data, &info) != nil {
		return &Info{Project: unknown}
	}
	return &info
}

func (r *Resource) writeHolder(info Info) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	tmp := filepath.Join(r.dir, ".holder.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(r.dir, holderFile))
}
