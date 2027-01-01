package fastlane

import (
	"cmp"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
)

const (
	Light     = "light"
	Heavy     = "heavy"
	Learning  = "learning"
	Exclusive = "exclusive"
	Off       = "off"
	Script    = "script"
)

type Rules struct {
	MinRuns          int
	Window           int
	MaxP95           time.Duration
	MaxCores         float64
	MaxMem           int64
	MaxOverShare     float64
	MaxLast          time.Duration
	WeightPercentile int
	AssumedCores     float64
	AssumedMem       int64
	QuickP95         time.Duration
	QuickMem         int64
}

const (
	SmallMem      = 1 << 30
	AssumedMem    = 3 << 30
	UsualMem      = 3 << 29
	unknownMemory = 12 << 30
	minAlone      = time.Minute
	MostIdle      = 0.5
)

var Default = Rules{
	MinRuns:          5,
	Window:           20,
	MaxP95:           30 * time.Second,
	MaxCores:         4,
	MaxMem:           3 << 30,
	MaxOverShare:     0.5,
	MaxLast:          2 * time.Minute,
	WeightPercentile: 75,
	AssumedCores:     2,
	AssumedMem:       2 << 30,
	QuickP95:         10 * time.Second,
	QuickMem:         1 << 30,
}

func RulesFor(cfg match.Config) Rules {
	r, limits := Default, cfg.FastLaneLimits
	if limits.Seconds > 0 {
		r.MaxP95 = time.Duration(limits.Seconds * float64(time.Second))
		r.MaxLast = 4 * r.MaxP95
	}
	if limits.Cores > 0 {
		r.MaxCores = limits.Cores
	}
	if limits.MemoryGB > 0 {
		r.MaxMem = int64(limits.MemoryGB * (1 << 30))
	}
	return r
}

type Index struct {
	projects map[string]*project
}

type project struct {
	once     sync.Once
	matcher  *match.Matcher
	runs     []*history.Run
	commands map[string][]*history.Run
	types    map[string][]*history.Run
	peaks    map[string][]int64
	timed    map[string][]*history.Run
	alone    map[string][]*history.Run
	last     map[string]*history.Run
}

func NewIndex(runs []history.Run, isolated []string) Index {
	m, err := match.New(match.Config{Isolated: isolated})
	if err != nil {
		m = &match.Matcher{}
	}
	x := Index{projects: map[string]*project{}}
	for i := range runs {
		p, ok := x.projects[runs[i].Project]
		if !ok {
			p = &project{matcher: m}
			x.projects[runs[i].Project] = p
		}
		p.runs = append(p.runs, &runs[i])
	}
	return x
}

func (x Index) of(name string) *project {
	p, ok := x.projects[name]
	if !ok {
		return &project{}
	}
	p.once.Do(p.build)
	return p
}

func (p *project) build() {
	p.commands, p.types = map[string][]*history.Run{}, map[string][]*history.Run{}
	p.peaks, p.timed = map[string][]int64{}, map[string][]*history.Run{}
	p.alone, p.last = map[string][]*history.Run{}, map[string]*history.Run{}
	type target struct {
		name  string
		paths []string
	}
	targets := map[string]target{}
	for _, r := range p.runs {
		steps := stepsName(r.Steps)
		if r.Finished() && r.PeakMemBytes > 0 {
			p.peaks[r.Command] = append(p.peaks[r.Command], r.PeakMemBytes)
			if steps != "" {
				p.peaks[steps] = append(p.peaks[steps], r.PeakMemBytes)
			}
		}
		if r.Finished() && r.RunMS > 0 {
			p.timed[r.Command] = append(p.timed[r.Command], r)
			if steps != "" {
				p.timed[steps] = append(p.timed[steps], r)
			}
			if r.RunMS >= minAlone.Milliseconds() {
				if packages := match.GoPackages(r.Command); len(packages) == 1 && p.matcher.OnlyGoTests(r.Command) {
					name := strings.TrimSuffix(packages[0], "/...")
					p.alone[name] = append(p.alone[name], r)
				}
			}
		}
		if r.Host != "" {
			continue
		}
		p.commands[r.Command] = append(p.commands[r.Command], r)
		if r.Script != "" {
			continue
		}
		t, seen := targets[r.Command]
		if !seen {
			t.name, t.paths, _ = p.matcher.TargetedPaths(r.Command)
			targets[r.Command] = t
		}
		if t.name != "" && measured(r) {
			p.types[t.name] = append(p.types[t.name], r)
		}
		if r.RunMS == 0 || !r.Finished() && duration(*r) <= Default.MaxLast {
			continue
		}
		for _, path := range t.paths {
			if last := p.last[path]; last == nil || !r.Start.Before(last.Start) {
				p.last[path] = r
			}
		}
	}
	for _, runs := range p.types {
		slices.SortStableFunc(runs, func(a, b *history.Run) int { return a.Start.Compare(b.Start) })
	}
}

func measured(r *history.Run) bool {
	return r.RunMS > 0 && r.Finished()
}

func copied(runs []*history.Run) []history.Run {
	out := make([]history.Run, len(runs))
	for i, r := range runs {
		out[i] = *r
	}
	return out
}

func (x Index) Memory(project, command string, steps []string) (int64, int) {
	p := x.of(project)
	for _, name := range []string{command, stepsName(steps)} {
		if name == "" || len(p.peaks[name]) == 0 {
			continue
		}
		recent := p.peaks[name][max(0, len(p.peaks[name])-Default.Window):]
		return slices.Max(recent), len(recent)
	}
	return AssumedMem, 0
}

func (x Index) Cores(project, command string, steps []string) (float64, int) {
	p := x.of(project)
	for _, name := range []string{command, stepsName(steps)} {
		if name == "" {
			continue
		}
		cores, runs := average(p.timed[name])
		if runs == 0 {
			continue
		}
		packages := match.GoPackages(command)
		for alone, past := range p.alone {
			if slices.ContainsFunc(packages, func(pattern string) bool { return covers(pattern, alone) }) {
				heaviest, _ := average(past)
				cores = max(cores, heaviest)
			}
		}
		return cores, runs
	}
	return 0, 0
}

func average(runs []*history.Run) (float64, int) {
	var cpu, ran int64
	counted := 0
	for _, r := range slices.Backward(runs) {
		used := r.UserCPUMS + r.SysCPUMS
		if used == 0 {
			continue
		}
		cpu, ran, counted = cpu+used, ran+r.RunMS, counted+1
		if counted == Default.Window {
			break
		}
	}
	if counted == 0 {
		return 0, 0
	}
	return float64(cpu) / float64(ran), counted
}

func covers(pattern, name string) bool {
	dir, wide := strings.CutSuffix(pattern, "...")
	dir = strings.TrimSuffix(dir, "/")
	return name == dir || wide && (dir == "" || strings.HasPrefix(name, dir+"/"))
}

func stepsName(steps []string) string {
	if len(steps) == 0 {
		return ""
	}
	return "steps\x00" + strings.Join(steps, "\x00")
}

type Verdict struct {
	Status string        `json:"status"`
	Reason string        `json:"reason"`
	Runs   int           `json:"runs"`
	P95    time.Duration `json:"p95_ns"`
	Cores  float64       `json:"cores"`
	Mem    int64         `json:"mem_bytes"`
}

func (v Verdict) Light() bool {
	return v.Status == Light
}

func (v Verdict) Small() bool {
	return v.Light() && v.Runs >= Default.MinRuns && v.Mem <= SmallMem
}

func (v Verdict) Weight() float64 {
	return max(v.Cores, 0.25)
}

func Budget(totalMem int64) lock.Budget {
	if totalMem <= 0 {
		totalMem = unknownMemory
	}
	return lock.Budget{Cores: max(1, float64(runtime.NumCPU())/2), MemBytes: totalMem / 3}
}

func IdleNeeded(cores float64, threads int) float64 {
	if cores <= 0 {
		return MostIdle
	}
	return min(MostIdle, max(cores, 1)/float64(threads))
}

type Lane struct {
	cfg     match.Config
	matcher *match.Matcher
	err     error
	index   Index
	rules   Rules
}

func NewLane(cfg match.Config, index Index, rules Rules) Lane {
	l := Lane{cfg: cfg, index: index, rules: rules}
	if cfg.FastLaneEnabled() {
		l.matcher, l.err = match.New(cfg)
	}
	return l
}

func Decide(cfg match.Config, index Index, project, command string, rules Rules) Verdict {
	return NewLane(cfg, index, rules).Decide(project, command)
}

func (l Lane) Decide(project, command string) Verdict {
	if !l.cfg.FastLaneEnabled() {
		return Verdict{Status: Off, Reason: "fast lane is turned off in the config"}
	}
	if l.err != nil {
		return Verdict{Status: Off, Reason: l.err.Error()}
	}
	p := l.index.of(project)
	runs := copied(p.commands[command])
	if slices.ContainsFunc(runs, func(r history.Run) bool { return r.Script != "" }) {
		return Verdict{Status: Script, Reason: "runs a script whose steps change from run to run, so there is no history of the same work to trust"}
	}
	if hit, ok := l.matcher.Exclusive(command); ok {
		return Verdict{Status: Exclusive, Reason: fmt.Sprintf("matches %q, which likely uses ports, browsers or Docker", hit)}
	}
	name, paths, targeted := l.matcher.TargetedPaths(command)
	for _, path := range paths {
		if run := p.last[path]; run != nil && duration(*run) > l.rules.MaxLast {
			last := duration(*run)
			return Verdict{Status: Heavy, Reason: fmt.Sprintf("the last run of %s took %s (limit %s)", path, last.Round(time.Second), l.rules.MaxLast), Runs: 1, P95: last}
		}
	}
	v := l.rules.Judge(runs)
	if v.Status != Learning {
		return v
	}
	if quick, ok := l.rules.JudgeQuick(runs, l.cfg.QuickRuns); ok {
		return quick
	}
	if targeted {
		alike := p.types[name]
		return l.rules.JudgeTargeted(name, copied(alike[max(0, len(alike)-l.rules.Window):]))
	}
	return v
}

func (r Rules) JudgeTargeted(name string, runs []history.Run) Verdict {
	var counted []history.Run
	for _, run := range runs {
		if measured(&run) {
			counted = append(counted, run)
		}
	}
	counted = r.latest(counted)
	v := Verdict{Status: Light, Runs: len(counted), Cores: r.AssumedCores, Mem: r.AssumedMem}
	if len(counted) < r.MinRuns {
		v.Reason = fmt.Sprintf("runs only named tests or checks (%s), so it skips the lock unless that type proves heavy (%d of %d runs measured)", name, len(counted), r.MinRuns)
		return v
	}
	durs := make([]time.Duration, len(counted))
	cores := make([]float64, len(counted))
	mems := make([]int64, len(counted))
	over := 0
	for i, run := range counted {
		durs[i], cores[i], mems[i] = duration(run), coresOf(run), run.PeakMemBytes
		if r.over(run) {
			over++
		}
	}
	v.P95 = percentile(durs, 95)
	v.Cores, v.Mem = percentile(cores, r.WeightPercentile), percentile(mems, r.WeightPercentile)
	v.Reason = fmt.Sprintf("%d of the last %d runs of named tests or checks (%s) went over %s, %.1f CPU cores or %d MB",
		over, len(counted), name, r.MaxP95, r.MaxCores, r.MaxMem>>20)
	if float64(over) > r.MaxOverShare*float64(len(counted)) {
		v.Status = Heavy
	}
	return v
}

func (r Rules) Judge(runs []history.Run) Verdict {
	var ok []history.Run
	for _, run := range runs {
		if run.Outcome == history.OK && run.RunMS > 0 {
			ok = append(ok, run)
		}
	}
	ok = r.latest(ok)
	v := Verdict{Runs: len(ok)}
	if len(ok) < r.MinRuns {
		v.Status = Learning
		v.Reason = fmt.Sprintf("%d of the %d successful runs needed to judge", len(ok), r.MinRuns)
		return v
	}
	durs := make([]time.Duration, len(ok))
	var cpu, wall int64
	for i, run := range ok {
		durs[i] = duration(run)
		cpu += run.UserCPUMS + run.SysCPUMS
		wall += run.RunMS
		v.Mem = max(v.Mem, run.PeakMemBytes)
	}
	v.P95 = percentile(durs, 95)
	if len(durs) > 1 && v.P95 <= r.MaxLast {
		v.P95 = min(v.P95, durs[len(durs)-2])
	}
	v.Cores = float64(cpu) / float64(wall)
	var heavy []string
	if v.P95 > r.MaxP95 {
		heavy = append(heavy, fmt.Sprintf("slowest 5%% take %s (limit %s)", v.P95.Round(time.Second), r.MaxP95))
	}
	if v.Cores > r.MaxCores {
		heavy = append(heavy, fmt.Sprintf("uses %.1f CPU cores (limit %.1f)", v.Cores, r.MaxCores))
	}
	if v.Mem > r.MaxMem {
		heavy = append(heavy, fmt.Sprintf("peaks at %d MB (limit %d MB)", v.Mem>>20, r.MaxMem>>20))
	}
	if len(heavy) > 0 {
		v.Status = Heavy
		v.Reason = strings.Join(heavy, ", ")
		return v
	}
	v.Status = Light
	v.Reason = fmt.Sprintf("last %d successful runs: slowest 5%% %s, %.1f CPU cores, peak %d MB",
		len(ok), v.P95.Round(100*time.Millisecond), v.Cores, v.Mem>>20)
	return v
}

// JudgeQuick needs fewer runs than Judge, but every one of them must have been short and small.
func (r Rules) JudgeQuick(runs []history.Run, enough int) (Verdict, bool) {
	if enough < 1 {
		return Verdict{}, false
	}
	r.MinRuns = enough
	v := r.Judge(runs)
	for _, run := range runs {
		if duration(run) > r.QuickP95 || run.PeakMemBytes > r.QuickMem {
			return Verdict{}, false
		}
	}
	return v, v.Light()
}

func (r Rules) latest(runs []history.Run) []history.Run {
	slices.SortFunc(runs, func(a, b history.Run) int { return a.Start.Compare(b.Start) })
	return runs[max(0, len(runs)-r.Window):]
}

func (r Rules) over(run history.Run) bool {
	return duration(run) > r.MaxP95 || coresOf(run) > r.MaxCores || run.PeakMemBytes > r.MaxMem
}

func duration(run history.Run) time.Duration {
	return time.Duration(run.RunMS) * time.Millisecond
}

func coresOf(run history.Run) float64 {
	return float64(run.UserCPUMS+run.SysCPUMS) / float64(run.RunMS)
}

func percentile[T cmp.Ordered](values []T, p int) T {
	slices.Sort(values)
	return values[(len(values)*p+99)/100-1]
}

// Longest is how long the longest of the last few finished runs of the command took.
func (x Index) Longest(project, command string) time.Duration {
	var longest time.Duration
	runs := x.of(project).timed[command]
	for _, r := range runs[max(0, len(runs)-5):] {
		longest = max(longest, duration(*r))
	}
	return longest
}

// Last is how long the newest finished run of the command took.
func (x Index) Last(project, command string) time.Duration {
	runs := x.of(project).timed[command]
	if len(runs) == 0 {
		return 0
	}
	return duration(*slices.MaxFunc(runs, func(a, b *history.Run) int { return a.Start.Compare(b.Start) }))
}
