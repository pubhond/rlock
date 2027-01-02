package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pubhond/rlock/ec2"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
)

const (
	onlyHere    = "here"
	onlyHereToo = "mac"
	moveTries   = 3
)

var (
	moveEvery  = 5 * time.Second
	moveAgain  = time.Minute
	moveSettle = 2 * time.Second
	leaveEvery = 15 * time.Second

	usesDocker   = regexp.MustCompile(`\b(?:docker|docker-compose|podman|supabase|testcontainers)\b`)
	shellText    = regexp.MustCompile(`\b(ba|da|z)?sh\s+(-\S+\s+(\w+\s+)?)*-\w*c\s+$`)
	unescape     = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\$`, `$`, "\\`", "`")
	separator    = regexp.MustCompile("[\n;|&(){}`\"]")
	expansion    = regexp.MustCompile(`\$(?:\(([^(){}]*)\)|\{[^(){}]*\})`)
	makeVariable = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	assignment   = regexp.MustCompile(`^\w+\+?=`)
	duration     = regexp.MustCompile(`^[0-9.]+[smhd]?$`)
	program      = regexp.MustCompile(`^[A-Za-z0-9][\w.+-]*$`)
	textEnd      = regexp.MustCompile(`(?:^|[^<])<<-?[ \t]*["'\\]?(\w+)`)
	choices      = regexp.MustCompile(`(\bcase\s+\S+\s+in\b|;;&?|;&)\s*\(?[^();\n]*\)`)
	lastChoice   = regexp.MustCompile(`^(?:;;&?|;&)\s*esac\b`)
	function     = regexp.MustCompile(`(?:^|[\s;&|{}])(?:function[ \t]+([\w.+-]+)|([\w.+-]+)[ \t]*\([ \t]*\))`)
	leading      = strings.Fields("if then do else elif while until ! exec env time nohup command builtin xargs sudo timeout")
	skipFunction = strings.Fields("exec env nohup command xargs sudo timeout")
	builtins     = strings.Fields("[ alias bg break cd continue declare done echo esac eval exit export false fc fg fi for case function getopts hash in jobs kill let local printf pwd read readonly return set shift source test times trap true type typeset ulimit umask unalias unset wait")
)

type mover struct {
	args     []string
	cwd      string
	command  string
	project  string
	worktree string
	need     ec2.Need
	noPorts  bool
	stays    string
	next     time.Time
	reads    bool
	carry    *remote.Carry
	checked  time.Time
	has      string
	full     string
	tries    int
	sent     *ec2.Sent
}

func keepsHere(asked string) bool { return asked == onlyHere || asked == onlyHereToo }

func whyHere(asked, resource string, alone, mustFinish, detached, managed bool) string {
	cfg, err := match.Load(match.GlobalPath(), "")
	switch {
	case alone:
		return "it was started with -alone"
	case mustFinish:
		return "it was started with -must-finish"
	case keepsHere(asked):
		return "it was started with -target " + asked
	case resource != match.DefaultResource:
		return "it uses a lock of its own (-resource)"
	case detached:
		return "it was started with -detach"
	case managed:
		return "it was started with options for runs on this machine, such as -timeout or -env"
	case err != nil:
		return "the config cannot be read, so nothing is sent away"
	case !cfg.Allows("ec2"):
		return "EC2 is off in " + match.GlobalPath()
	}
	return ""
}

func needOnEC2(said needs, cores float64, measured bool, job *localRun, browser bool) ec2.Need {
	n := ec2.Need{Cores: 4, MemoryMB: 8192, Ports: job.me.Browser}
	if browser {
		n = ec2.Need{Cores: 8, MemoryMB: 16384, Ports: job.me.Browser}
	}
	if c := cmp.Or(said.cores, cores); said.cores > 0 || measured {
		n.Cores = max(1, int(math.Ceil(c)))
	}
	if said.mem > 0 || job.basis > 0 {
		n.MemoryMB = int(math.Ceil(float64(cmp.Or(said.mem, job.need)) / (1 << 20)))
	}
	return n
}

func (m *mover) ask(ctx context.Context, p lock.Place) bool {
	now := time.Now()
	if now.Before(m.next) {
		return false
	}
	m.next = now.Add(moveEvery)
	moved, err := m.try(ctx, p, now)
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "[rlock] could not look whether this run can move to EC2:", err)
		m.next = now.Add(moveAgain)
	}
	return moved
}

func (m *mover) try(ctx context.Context, p lock.Place, now time.Time) (bool, error) {
	worker, ok := ec2.Running(match.GlobalPath(), now)
	if !ok || m.stays != "" {
		if !ok {
			return false, p.Stays("")
		}
		return false, p.Stays(m.stays)
	}
	if hasInput(os.Stdin) {
		return false, p.Stays("it gets something on standard input, which does not go along")
	}
	if m.carry == nil || now.Sub(m.checked) >= moveAgain {
		if why, err := m.pack(worker); why != "" || err != nil {
			return false, errors.Join(err, m.later(p, why))
		}
	}
	if p.SameWorktree() || worker.SameRoot(m.carry.Root(), m.reads) {
		return false, p.Stays("another run of the same worktree goes first, and may change its files")
	}
	want, err := json.Marshal(m.need)
	if err != nil {
		return false, err
	}
	if err := p.Offer(want, m.full); err != nil {
		return false, err
	}
	turn, err := os.OpenFile(filepath.Join(lock.DefaultRoot(), "ec2-move.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	if syscall.Flock(int(turn.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return false, turn.Close()
	}
	moved, err := m.send(ctx, p, worker, want)
	if moved {
		time.AfterFunc(moveSettle, func() { turn.Close() })
		return true, nil
	}
	return false, errors.Join(err, turn.Close())
}

func hasInput(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	switch mode := info.Mode(); {
	case mode.IsRegular():
		at, err := f.Seek(0, io.SeekCurrent)
		return err != nil || at < info.Size()
	case mode&os.ModeSocket != 0:
		n, _, err := syscall.Recvfrom(int(f.Fd()), make([]byte, 1), syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		return err == nil && n > 0
	default:
		return mode&os.ModeNamedPipe != 0
	}
}

func (m *mover) later(p lock.Place, why string) error {
	m.next, m.carry = time.Now().Add(moveAgain), nil
	return p.Stays(why)
}

func (m *mover) pack(worker *ec2.Worker) (string, error) {
	carry, why, err := remote.NewCarry(remoteConfig(), m.cwd, m.args, worker.Approves)
	if why != "" || err != nil {
		return why, err
	}
	m.carry, m.checked = carry, time.Now()
	m.need.Ports = m.need.Ports || !m.noPorts && usesDocker.MatchString(carry.Text())
	return "", nil
}

func (m *mover) lacks(ctx context.Context, worker *ec2.Worker) ([]string, error) {
	names := slices.DeleteFunc(programs(append([]string{m.args[0], m.command}, m.carry.Shell()...)...), func(name string) bool {
		_, err := exec.LookPath(name)
		return err != nil
	})
	list := worker.Instance + " " + strings.Join(names, " ")
	if m.has == list {
		return nil, nil
	}
	lacks, err := worker.Lacks(ctx, names)
	if err == nil && len(lacks) == 0 {
		m.has = list
	}
	return lacks, err
}

func (m *mover) beats(ctx context.Context, plan remote.Plan, resource string) bool {
	worker := m.worker()
	if worker == nil {
		return false
	}
	pc, err := plan.State(ctx, resource)
	return err == nil && len(pc.Running())+len(pc.Queue) > 0 && m.fits(ctx, worker)
}

func (m *mover) leaves(ctx context.Context, plan remote.Plan, resource string) bool {
	mine := func(i lock.Info) bool {
		return i.Project == m.project && i.Worktree == m.worktree && i.Command == m.command
	}
	tick := time.NewTicker(leaveEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
		worker := m.worker()
		if worker == nil {
			continue
		}
		pc, err := plan.State(ctx, resource)
		if err != nil {
			continue
		}
		if slices.ContainsFunc(slices.Concat(pc.Running(), pc.Light), mine) {
			return false
		}
		if slices.ContainsFunc(pc.Queue, mine) && m.fits(ctx, worker) {
			return true
		}
	}
}

func (m *mover) worker() *ec2.Worker {
	if m.stays != "" || hasInput(os.Stdin) {
		return nil
	}
	worker, _ := ec2.Running(match.GlobalPath(), time.Now())
	return worker
}

func (m *mover) fits(ctx context.Context, worker *ec2.Worker) bool {
	if why, err := m.pack(worker); why != "" || err != nil || worker.SameRoot(m.carry.Root(), m.reads) {
		return false
	}
	room, err := worker.Room(ctx)
	if err != nil || room.Full(nil, m.need) != "" {
		return false
	}
	lacks, err := m.lacks(ctx, worker)
	return err == nil && len(lacks) == 0
}

func (m *mover) send(ctx context.Context, p lock.Place, worker *ec2.Worker, want json.RawMessage) (bool, error) {
	room, err := worker.Room(ctx)
	if err != nil {
		m.next, m.full = time.Now().Add(moveAgain), "the EC2 worker does not answer"
		return false, p.Offer(want, m.full)
	}
	if !room.Carries {
		return false, m.later(p, "the EC2 worker was started by an older rlock, which cannot take waiting jobs")
	}
	if lacks, err := m.lacks(ctx, worker); err != nil {
		return false, err
	} else if len(lacks) > 0 {
		return false, m.later(p, "the EC2 worker does not have "+strings.Join(lacks, ", "))
	}
	var ahead []ec2.Need
	for _, raw := range p.Ahead() {
		var n ec2.Need
		if err := json.Unmarshal(raw, &n); err != nil {
			return false, err
		}
		ahead = append(ahead, n)
	}
	if m.full = room.Full(ahead, m.need); m.full != "" {
		return false, p.Offer(want, m.full)
	}
	if why, err := m.pack(worker); why != "" || err != nil {
		return false, errors.Join(err, m.later(p, why))
	}
	if err := p.Leaving(true); err != nil {
		return false, err
	}
	fmt.Fprintln(os.Stderr, "[rlock] there is room on the EC2 worker, so this run goes there.")
	sent, err := worker.Send(ctx, ec2.Move{Carry: m.carry, Need: m.need, Command: m.command, Project: m.project, Worktree: m.worktree, Again: m.again("auto"), Reads: m.reads})
	if err == nil {
		m.sent = sent
		return true, nil
	}
	if ctx.Err() != nil {
		return false, p.Leaving(false)
	}
	fmt.Fprintf(os.Stderr, "[rlock] %v. This run keeps its place in the queue here.\n", err)
	m.tries++
	m.next, m.full = time.Now().Add(moveAgain), "sending it to the EC2 worker failed, and rlock tries again"
	if m.tries == moveTries {
		m.stays = fmt.Sprintf("sending it to the EC2 worker failed %d times", moveTries)
		return false, p.Stays(m.stays)
	}
	return false, errors.Join(p.Leaving(false), p.Offer(want, m.full))
}

func (m *mover) again(target string) string {
	return "cd " + match.Quote(m.cwd) + " && rlock run -target " + target + " -- " + match.Join(m.args)
}

func (m *mover) attend(ctx context.Context, waited time.Duration) (int, error) {
	defer m.sent.Close()
	fmt.Fprintf(os.Stderr, "[rlock] moved to EC2 after waiting %s: %s. To see it: rlock job status %s\n", waited.Round(time.Second), m.command, m.sent.ID())
	code, err := m.sent.Attend(ctx, os.Stdout)
	if errors.Is(err, ec2.ErrBack) {
		m.stays = "it already came back from EC2 once"
		return code, err
	}
	if code != 0 && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "[rlock] it ran on Linux, on the EC2 worker, and ended with exit code %d. To run it on this machine: %s\n", code, m.again(onlyHere))
	}
	return code, err
}

func withoutExpansions(text string) string {
	for expansion.MatchString(text) {
		var inside strings.Builder
		text = expansion.ReplaceAllStringFunc(text, func(found string) string {
			if commands := expansion.FindStringSubmatch(found)[1]; !makeVariable.MatchString(commands) {
				inside.WriteString("\n" + commands)
			}
			return "$_"
		})
		text += inside.String()
	}
	return text
}

func programs(texts ...string) []string {
	var names []string
	for _, text := range texts {
		for _, name := range programsOf(text) {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

func programsOf(text string) []string {
	text = strings.ReplaceAll(text, "\\\n", " ")
	text = withoutExpansions(withoutQuotes(withoutTextEnds(text)))
	text = choices.ReplaceAllStringFunc(text, func(found string) string {
		if lastChoice.MatchString(found) {
			return found
		}
		return ";"
	})
	var names, functions []string
	for _, m := range function.FindAllStringSubmatch(text, -1) {
		functions = append(functions, m[1]+m[2])
	}
	for _, step := range separator.Split(text, -1) {
		words, always := strings.Fields(step), false
		for len(words) > 0 {
			word := strings.TrimLeft(words[0], "@")
			if !slices.Contains(leading, word) && !assignment.MatchString(word) && !duration.MatchString(word) && !strings.HasPrefix(word, "-") {
				if program.MatchString(word) && !slices.Contains(builtins, word) && (always || !slices.Contains(functions, word)) {
					names = append(names, word)
				}
				break
			}
			always = always || slices.Contains(skipFunction, word)
			words = words[1:]
		}
	}
	return names
}

func withoutTextEnds(text string) string {
	var out strings.Builder
	var ends []string
	for line := range strings.SplitSeq(text, "\n") {
		if len(ends) > 0 && strings.TrimLeft(line, "\t") == ends[0] {
			ends = ends[1:]
			continue
		}
		if len(ends) == 0 {
			for _, m := range textEnd.FindAllStringSubmatch(line, -1) {
				ends = append(ends, m[1])
			}
		}
		out.WriteString(line + "\n")
	}
	return out.String()
}

func withoutQuotes(text string) string {
	var plain strings.Builder
	var inside []string
	for i := 0; i < len(text); i++ {
		if end, commands := quote(text[i:]); end > 0 {
			before := plain.String()
			if shellText.MatchString(before[max(0, len(before)-40):]) {
				commands = []string{unescape.Replace(text[i+1 : i+end-1])}
			}
			plain.WriteByte('_')
			inside = append(inside, commands...)
			i += end - 1
			continue
		}
		plain.WriteByte(text[i])
		if text[i] == '\\' && i+1 < len(text) {
			i++
			plain.WriteByte(text[i])
		}
	}
	for _, commands := range inside {
		plain.WriteString("\n" + withoutQuotes(commands))
	}
	return plain.String()
}

func quote(text string) (end int, commands []string) {
	if text[0] == '\'' {
		if n := strings.IndexAny(text[1:], "'\n"); n >= 0 && text[n+1] == '\'' {
			return n + 2, nil
		}
		return 0, nil
	}
	if text[0] != '"' {
		return 0, nil
	}
	for i := 1; i < len(text); i++ {
		start, size := i+1, 0
		switch {
		case text[i] == '"':
			return i + 1, commands
		case text[i] == '\n':
			return 0, nil
		case text[i] == '\\':
			i++
			continue
		case text[i] == '`':
			size = strings.IndexByte(text[start:], '`')
		case strings.HasPrefix(text[i:], "$("):
			start++
			size = closing(text[start:])
		default:
			continue
		}
		if size < 0 {
			return 0, nil
		}
		commands = append(commands, text[start:start+size])
		i = start + size
	}
	return 0, nil
}

func closing(text string) int {
	depth := 0
	for i := 0; i < len(text); i++ {
		if end, _ := quote(text[i:]); end > 0 {
			i += end - 1
			continue
		}
		switch text[i] {
		case '\'', '"':
			return -1
		case '\\':
			i++
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

func whoMoved(before, now []lock.Info) []string {
	if len(before) == 0 {
		return nil
	}
	reasons, stay := map[string]int{}, 0
	for _, q := range now {
		if slices.ContainsFunc(before, func(b lock.Info) bool { return b.PID == q.PID }) {
			reasons[cmp.Or(lock.Printable(q.Stays, 500), "it does not say, so an older rlock may have started it")]++
			stay++
		}
	}
	said := []string{fmt.Sprintf("%d of %d waiting jobs went to the worker", len(before)-stay, len(before))}
	order := slices.SortedFunc(maps.Keys(reasons), func(a, b string) int {
		return cmp.Or(cmp.Compare(reasons[b], reasons[a]), strings.Compare(a, b))
	})
	for _, why := range order {
		verb := "wait"
		if reasons[why] == 1 {
			verb = "waits"
		}
		said = append(said, fmt.Sprintf("%d %s here because %s", reasons[why], verb, why))
	}
	return said
}

func sayWhoMoves(ctx context.Context) error {
	res, err := lock.Open(lock.DefaultRoot(), match.DefaultResource)
	if err != nil {
		return err
	}
	before := res.State().Queue
	if len(before) == 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(3 * moveEvery):
	}
	for _, line := range whoMoved(before, res.State().Queue) {
		fmt.Println("[rlock]", line)
	}
	return nil
}
