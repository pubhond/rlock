package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/pubhond/rlock/fastlane"
	"github.com/pubhond/rlock/history"
)

const (
	needsHelp   = "what the command needs, roughly, so that it can start sooner next to others: cores=4,mem=3g,time=10m,ports=none, or ports=5432+8080. Add writes=none if it changes no file"
	shortRun    = 5 * time.Minute
	needsAdvice = "rlock run -needs cores=2,mem=2g,time=5m,ports=none -- ..."
)

// needs is what the caller says about a run. A zero value means that it said nothing.
type needs struct {
	cores    float64
	mem      int64
	time     time.Duration
	ports    []int
	noPorts  bool
	readOnly bool
	given    bool
	raw      string
}

func (n *needs) Set(text string) error {
	if n.raw != "" {
		n.raw += ","
	}
	n.raw += text
	for part := range strings.SplitSeq(text, ",") {
		key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		var err error
		switch key {
		case "cores":
			n.cores, err = strconv.ParseFloat(value, 64)
			if err != nil || !(n.cores > 0 && n.cores <= 1024) {
				return fmt.Errorf("cores=%s is not a number of cores", value)
			}
		case "mem":
			if n.mem, err = parseMemory(value); err != nil {
				return err
			}
		case "time":
			if n.time, err = time.ParseDuration(value); err != nil || n.time <= 0 {
				return fmt.Errorf("time=%s is not a duration such as 90s or 10m", value)
			}
		case "ports":
			if value == "none" {
				n.noPorts = true
				break
			}
			for text := range strings.SplitSeq(value, "+") {
				port, err := strconv.Atoi(text)
				if err != nil || port < 1 || port > 65535 {
					return fmt.Errorf("ports=%s is not none or port numbers such as 5020+5021", value)
				}
				n.ports = append(n.ports, port)
			}
		case "writes":
			if value != "none" {
				return errors.New("writes only takes none, for a command that changes nothing in its worktree")
			}
			n.readOnly = true
		default:
			return fmt.Errorf("unknown %q, expected cores, mem, time, ports or writes", key)
		}
	}
	if n.noPorts && len(n.ports) > 0 {
		return errors.New("ports is either none or a list")
	}
	n.given = true
	return nil
}

func (n *needs) String() string { return "" }

func parseMemory(text string) (int64, error) {
	number, unit := strings.TrimSuffix(strings.ToLower(text), "b"), float64(0)
	switch {
	case strings.HasSuffix(number, "g"):
		unit = 1 << 30
	case strings.HasSuffix(number, "m"):
		unit = 1 << 20
	}
	n, err := strconv.ParseFloat(strings.TrimRight(number, "gm"), 64)
	if err != nil || unit == 0 || !(n > 0 && n*unit <= 1<<42) {
		return 0, fmt.Errorf("mem=%s is not an amount of memory such as 500m or 3g", text)
	}
	return int64(n * unit), nil
}

// apply uses the estimate where rlock has nothing better. What a script did
// before says little about it, so there the estimate goes first.
func (n needs) apply(l *localRun, index fastlane.Index, r fastlane.Rules, measured bool) {
	if !n.given {
		return
	}
	guess := l.rec.Script != "" || !measured
	if n.mem > 0 && guess {
		l.need, l.told = n.mem, true
	}
	if n.cores > 0 && guess {
		l.idle = fastlane.IdleNeeded(n.cores, runtime.NumCPU())
	}
	switch {
	case n.noPorts:
		l.me.Browser = false
	case len(n.ports) > 0:
		l.me.Browser, l.me.Ports = true, n.ports
	}
	if n.noPorts || len(n.ports) > 0 {
		l.me.Shares = true
	}
	l.me.Reads = n.readOnly
	l.rec.SaidMS, l.rec.SaidMemBytes, l.rec.SaidCores = n.time.Milliseconds(), n.mem, n.cores
	long := index.Last(l.rec.Project, l.rec.Command) > r.MaxLast
	l.me.Short = n.time > 0 && n.time <= shortRun && !long
	if guess && !long && !l.me.Browser && n.time > 0 && n.time <= r.MaxP95 && n.cores > 0 && n.cores <= r.MaxCores && n.mem > 0 && n.mem <= r.MaxMem {
		l.verdict = fastlane.Verdict{Status: fastlane.Light, Reason: "it is expected to be short and small", Cores: n.cores, Mem: n.mem, P95: n.time}
	}
}

// ask tells the caller of a script how to start sooner.
func (n needs) ask(l *localRun) {
	if n.given || l.rec.Script == "" {
		return
	}
	fmt.Fprintf(os.Stderr, "[rlock] rlock cannot tell what a script needs, so it is careful with this one. A rough estimate lets it start sooner: %s\n", needsAdvice)
}

// review compares the estimate with what happened, or suggests one for the next time.
func (n needs) review(l *localRun, run history.Run) {
	if run.RunMS < 1000 || run.PeakMemBytes == 0 || !run.Finished() || !n.given && l.rec.Script == "" {
		return
	}
	cores := float64(run.UserCPUMS+run.SysCPUMS) / float64(run.RunMS)
	took := time.Duration(run.RunMS) * time.Millisecond
	off := func(said, was float64) bool { return said > 0 && (was > 1.3*said || was < said/3) }
	if n.given && !off(n.cores, max(cores, 1)) && !off(float64(n.mem), max(float64(run.PeakMemBytes), 1<<29)) && !off(n.time.Seconds(), max(took.Seconds(), 20)) {
		return
	}
	fmt.Fprintf(os.Stderr, "[rlock] it used %.1f cores, %s and %s. Estimate for the next time: %s\n", cores, gib(run.PeakMemBytes), took.Round(time.Second), suggest(cores, run.PeakMemBytes, took))
}

func suggest(cores float64, mem int64, took time.Duration) string {
	minutes := math.Ceil(took.Minutes() * 1.2)
	length := fmt.Sprintf("%.0fm", minutes)
	if took < 25*time.Second {
		length = "30s"
	}
	return fmt.Sprintf("-needs cores=%.0f,mem=%.1fg,time=%s", max(1, math.Ceil(cores)), math.Ceil(float64(mem)*1.1/(1<<29))/2, length)
}
