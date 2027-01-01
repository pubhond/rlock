package draw

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/match"
)

type Kind int

const (
	Tests Kind = iota
	Browser
	Checks
	Other
)

const (
	projects   = 5
	minSeconds = 0.1
	minMB      = 10
	lineRunes  = 60
	labelRunes = 150
)

var (
	browserRe = regexp.MustCompile(`agent-browser|chrome`)
	testsRe   = regexp.MustCompile(`\bgo test|vitest|pytest|test_run|gremlins|stryker|mutat|\bmake (test|integration)|\b(npm|pnpm)( run)? test|smoke-`)
	checksRe  = regexp.MustCompile(`lint|eslint|prettier|\bgo (vet|build)|svelte-check|\btsc\b|knip|\bcheck|format|\bfmt\b|build|generat|sqlc|\bbuf\b|proto|\bsync\b|\bmake image|trivy|govulncheck`)
	markup    = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	outcomes  = map[string]string{history.OK: "passed", history.Interrupted: "stopped early", history.GaveUp: "gave up", history.Unknown: "result unknown"}
)

type Point struct {
	Kind    Kind    `json:"kind"`
	Seconds float64 `json:"seconds"`
	Cores   float64 `json:"cores"`
	MB      float64 `json:"mb"`
	Label   string  `json:"label"`
	day     int64
}

type Project struct {
	Name   string
	Jobs   int
	Points []Point
}

type Kinds struct {
	browser, tests, checks []*regexp.Regexp
}

func NewKinds(more match.DrawPatterns) (Kinds, error) {
	var k Kinds
	for _, set := range []struct {
		name     string
		patterns []string
		into     *[]*regexp.Regexp
	}{{"browser", more.Browser, &k.browser}, {"tests", more.Tests, &k.tests}, {"checks", more.Checks, &k.checks}} {
		for _, p := range set.patterns {
			re, err := regexp.Compile(p)
			if err != nil {
				return Kinds{}, fmt.Errorf("draw.%s %q: %w", set.name, p, err)
			}
			*set.into = append(*set.into, re)
		}
	}
	return k, nil
}

func (k Kinds) of(r history.Run) Kind {
	text := strings.Join(append(slices.Clone(r.Steps), r.Command), "\n")
	fits := func(usual *regexp.Regexp, more []*regexp.Regexp) bool {
		return usual.MatchString(text) || slices.ContainsFunc(more, func(re *regexp.Regexp) bool { return re.MatchString(text) })
	}
	switch {
	case match.UsesBrowser(r.Command, r.Steps), fits(browserRe, k.browser):
		return Browser
	case fits(testsRe, k.tests):
		return Tests
	case fits(checksRe, k.checks):
		return Checks
	}
	return Other
}

func Biggest(runs []history.Run, kinds Kinds) []Project {
	found, seen := map[string]*Project{}, map[string]bool{}
	for _, r := range runs {
		if r.JobID != "" && seen[r.JobID] {
			continue
		}
		seen[r.JobID] = true
		p := found[r.Project]
		if p == nil {
			p = &Project{Name: r.Project}
			found[r.Project] = p
		}
		p.Jobs++
		if at, ok := point(r, kinds.of(r)); ok {
			p.Points = append(p.Points, at)
		}
	}
	all := slices.SortedFunc(maps.Values(found), func(a, b *Project) int {
		return cmp.Or(cmp.Compare(b.Jobs, a.Jobs), cmp.Compare(a.Name, b.Name))
	})
	var biggest []Project
	for _, p := range all[:min(projects, len(all))] {
		biggest = append(biggest, *p)
	}
	return biggest
}

func point(r history.Run, kind Kind) (Point, bool) {
	p := Point{Kind: kind, Seconds: float64(r.RunMS) / 1000, MB: float64(r.PeakMemBytes) / (1 << 20), day: r.Start.Unix()}
	cpu := r.UserCPUMS + r.SysCPUMS
	if cpu <= 0 || p.Seconds < minSeconds || p.MB < minMB {
		return p, false
	}
	p.Cores = float64(cpu) / float64(r.RunMS)
	p.Label = label(r, p)
	return p, true
}

func label(r history.Run, p Point) string {
	command := []rune(strings.Join(strings.Fields(r.Command), " "))
	if len(command) > labelRunes {
		command = append(command[:labelRunes-1:labelRunes-1], '…')
	}
	lines := []string{fmt.Sprintf("<b>%s · %.1f cores · %s</b>", duration(p.Seconds), p.Cores, size(p.MB))}
	for part := range slices.Chunk(command, lineRunes) {
		lines = append(lines, markup.Replace(string(part)))
	}
	about := []string{r.Start.Local().Format("2 Jan 15:04"), machine(r.Host), markup.Replace(r.Worktree), cmp.Or(outcomes[r.Outcome], r.Outcome)}
	about = slices.DeleteFunc(about, func(s string) bool { return s == "" })
	return strings.Join(append(lines, strings.Join(about, " · ")), "<br>")
}

func machine(host string) string {
	if host == "" || host == "EC2" {
		return host
	}
	return "PC"
}

func duration(seconds float64) string {
	switch {
	case seconds < 10:
		return fmt.Sprintf("%.1f s", seconds)
	case seconds < 60:
		return fmt.Sprintf("%.0f s", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%.0f min", seconds/60)
	}
	return fmt.Sprintf("%.1f h", seconds/3600)
}

func size(mb float64) string {
	if mb < 1024 {
		return fmt.Sprintf("%.0f MB", mb)
	}
	return fmt.Sprintf("%.1f GB", mb/1024)
}

func median(points []Point, of func(Point) float64) float64 {
	values := make([]float64, len(points))
	for i, p := range points {
		values[i] = of(p)
	}
	slices.Sort(values)
	half := len(values) / 2
	if len(values)%2 == 1 {
		return values[half]
	}
	return (values[half-1] + values[half]) / 2
}

func most(points []Point, of func(Point) float64) float64 {
	top := math.Inf(-1)
	for _, p := range points {
		top = max(top, of(p))
	}
	return top
}
