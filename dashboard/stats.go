package dashboard

import (
	"cmp"
	"net/url"
	"slices"
	"time"

	"github.com/pubhond/rlock/history"
)

const (
	shortestWait = time.Second
	topBlockers  = 10
	dateLayout   = "2006-01-02"
	thisMachine  = "local"
)

type WaitReport struct {
	Jobs      int       `json:"jobs"`
	WaitedMS  int64     `json:"waited_ms"`
	UnknownMS int64     `json:"unknown_ms"`
	Behind    []Behind  `json:"behind"`
	Blockers  []Blocker `json:"blockers"`
	AtOnce    []AtOnce  `json:"at_once"`
	Idle      []Idle    `json:"idle"`
}

type Behind struct {
	Project string `json:"project"`
	SameMS  int64  `json:"same_ms"`
	OtherMS int64  `json:"other_ms"`
}

type Blocker struct {
	history.Run
	CausedMS int64 `json:"caused_ms"`
	Jobs     int   `json:"jobs"`
}

type AtOnce struct {
	Host string  `json:"host"`
	MS   []int64 `json:"ms"`
}

type Idle struct {
	Host     string `json:"host"`
	Other    string `json:"other"`
	WaitedMS int64  `json:"waited_ms"`
	IdleMS   int64  `json:"idle_ms"`
}

type HourReport struct {
	Hours []Hour `json:"hours"`
	Week  Week   `json:"week"`
}

type Hour struct {
	At     time.Time `json:"at"`
	RunMS  int64     `json:"run_ms"`
	WaitMS int64     `json:"wait_ms"`
}

type Week struct {
	From   string       `json:"from"`
	To     string       `json:"to"`
	Dates  [7]int       `json:"dates"`
	RunMS  [7][24]int64 `json:"run_ms"`
	WaitMS [7][24]int64 `json:"wait_ms"`
}

func Waits(runs []history.Run, counted func(history.Run) bool) WaitReport {
	type queue struct{ host, resource string }
	queues := map[queue][]*history.Run{}
	for i := range runs {
		if r := &runs[i]; !r.FastLane {
			q := queue{r.Host, r.Resource}
			queues[q] = append(queues[q], r)
		}
	}
	report := WaitReport{Behind: []Behind{}, Blockers: []Blocker{}, AtOnce: []AtOnce{}}
	behind := map[string]*Behind{}
	atOnce := map[string][]int64{}
	for q, members := range queues {
		waiting := pick(members, func(r *history.Run) bool { return began(*r).Sub(r.Start) >= shortestWait && counted(*r) })
		if len(waiting) == 0 {
			continue
		}
		running := pick(members, func(r *history.Run) bool { return r.RunMS > 0 })
		slices.SortFunc(running, func(a, b *history.Run) int { return began(*a).Compare(began(*b)) })
		line := newTimeline(running)
		blockers := make([]Blocker, len(running))
		for _, w := range waiting {
			report.Jobs++
			report.WaitedMS += w.WaitMS
			report.UnknownMS += line.share(w.Start, began(*w)).Milliseconds()
			for n, i := range line.among {
				ms, cause := line.shares[n].Milliseconds(), running[i].Project
				blockers[i].CausedMS += ms
				blockers[i].Jobs++
				b, ok := behind[cause]
				if !ok {
					b = &Behind{Project: cause}
					behind[cause] = b
				}
				if cause == w.Project {
					b.SameMS += ms
				} else {
					b.OtherMS += ms
				}
			}
		}
		for i, b := range blockers {
			if b.CausedMS != 0 {
				b.Run = *running[i]
				report.Blockers = append(report.Blockers, b)
			}
		}
		atOnce[q.host] = add(atOnce[q.host], runningWhileWaiting(running, waiting))
	}
	for _, b := range behind {
		report.Behind = append(report.Behind, *b)
	}
	slices.SortFunc(report.Behind, func(a, b Behind) int {
		return cmp.Or(cmp.Compare(b.SameMS+b.OtherMS, a.SameMS+a.OtherMS), cmp.Compare(a.Project, b.Project))
	})
	slices.SortFunc(report.Blockers, func(a, b Blocker) int {
		return cmp.Or(cmp.Compare(b.CausedMS, a.CausedMS), a.Start.Compare(b.Start))
	})
	report.Blockers = report.Blockers[:min(topBlockers, len(report.Blockers))]
	for host, ms := range atOnce {
		report.AtOnce = append(report.AtOnce, AtOnce{Host: host, MS: ms})
	}
	slices.SortFunc(report.AtOnce, func(a, b AtOnce) int { return cmp.Compare(a.Host, b.Host) })
	report.Idle = idleElsewhere(runs, counted)
	return report
}

func Hours(runs []history.Run, counted func(history.Run) bool, now time.Time) HourReport {
	byHour := map[int64]Hour{}
	spread := func(from, to time.Time, store func(*Hour, int64)) {
		for from.Before(to) {
			at := startOfHour(from)
			until := at.Add(time.Hour)
			if until.After(to) {
				until = to
			}
			h := byHour[at.Unix()]
			h.At = at
			store(&h, until.Sub(from).Milliseconds())
			byHour[at.Unix()] = h
			from = until
		}
	}
	for _, r := range runs {
		if r.FastLane || !counted(r) {
			continue
		}
		spread(r.Start, began(r), func(h *Hour, ms int64) { h.WaitMS += ms })
		spread(began(r), ended(r), func(h *Hour, ms int64) { h.RunMS += ms })
	}
	report := HourReport{Hours: make([]Hour, 0, len(byHour))}
	for _, h := range byHour {
		report.Hours = append(report.Hours, h)
	}
	slices.SortFunc(report.Hours, func(a, b Hour) int { return a.At.Compare(b.At) })
	report.Week = typicalWeek(runs, report.Hours, now)
	return report
}

func typicalWeek(runs []history.Run, hours []Hour, now time.Time) Week {
	var week Week
	if len(runs) == 0 {
		return week
	}
	oldest := slices.MinFunc(runs, func(a, b history.Run) int { return a.Start.Compare(b.Start) })
	first, today := startOfDay(oldest.Start).AddDate(0, 0, 1), startOfDay(now)
	if !first.Before(today) {
		return week
	}
	week.From, week.To = first.Format(dateLayout), today.AddDate(0, 0, -1).Format(dateLayout)
	for day := first; day.Before(today); day = day.AddDate(0, 0, 1) {
		week.Dates[weekday(day)]++
	}
	for _, h := range hours {
		if h.At.Before(first) || !h.At.Before(today) {
			continue
		}
		week.RunMS[weekday(h.At)][h.At.Hour()] += h.RunMS
		week.WaitMS[weekday(h.At)][h.At.Hour()] += h.WaitMS
	}
	for day, dates := range week.Dates {
		if dates == 0 {
			continue
		}
		for hour := range 24 {
			week.RunMS[day][hour] /= int64(dates)
			week.WaitMS[day][hour] /= int64(dates)
		}
	}
	return week
}

type timeline struct {
	runs   []stretch
	reach  []time.Time
	among  []int
	shares []time.Duration
	cuts   []time.Time
	active []int
}

func newTimeline(running []*history.Run) *timeline {
	t := &timeline{runs: make([]stretch, len(running)), reach: make([]time.Time, len(running))}
	var latest time.Time
	for i, r := range running {
		t.runs[i] = stretch{began(*r), ended(*r)}
		if t.runs[i].to.After(latest) {
			latest = t.runs[i].to
		}
		t.reach[i] = latest
	}
	return t
}

func (t *timeline) share(from, to time.Time) time.Duration {
	t.among, t.shares, t.active = t.among[:0], t.shares[:0], t.active[:0]
	t.cuts = append(t.cuts[:0], from, to)
	first, _ := slices.BinarySearchFunc(t.reach, from, func(reach, at time.Time) int {
		if reach.After(at) {
			return 1
		}
		return -1
	})
	for i := first; i < len(t.runs) && t.runs[i].from.Before(to); i++ {
		r := t.runs[i]
		if !r.to.After(from) {
			continue
		}
		t.among, t.shares = append(t.among, i), append(t.shares, 0)
		if r.from.After(from) {
			t.cuts = append(t.cuts, r.from)
		}
		if r.to.Before(to) {
			t.cuts = append(t.cuts, r.to)
		}
	}
	slices.SortFunc(t.cuts, time.Time.Compare)
	var unknown time.Duration
	next := 0
	for n, until := range t.cuts[1:] {
		since := t.cuts[n]
		if !until.After(since) {
			continue
		}
		for next < len(t.among) && !t.runs[t.among[next]].from.After(since) {
			t.active = append(t.active, next)
			next++
		}
		t.active = slices.DeleteFunc(t.active, func(n int) bool { return t.runs[t.among[n]].to.Before(until) })
		if len(t.active) == 0 {
			unknown += until.Sub(since)
			continue
		}
		each := until.Sub(since) / time.Duration(len(t.active))
		for _, n := range t.active {
			t.shares[n] += each
		}
	}
	return unknown
}

type stretch struct{ from, to time.Time }

func idleElsewhere(runs []history.Run, counted func(history.Run) bool) []Idle {
	waits, work := map[string][]stretch{}, map[string][]stretch{}
	for _, r := range runs {
		if r.FastLane || r.Host == "EC2" {
			continue
		}
		work[r.Host] = append(work[r.Host], stretch{r.Start, ended(r)})
		if began(r).Sub(r.Start) >= shortestWait && counted(r) {
			waits[r.Host] = append(waits[r.Host], stretch{r.Start, began(r)})
		}
	}
	out := []Idle{}
	for host, waited := range waits {
		waited = join(waited)
		for other, busy := range work {
			if other == host {
				continue
			}
			busy = join(busy)
			known := shared(waited, []stretch{{busy[0].from, waited[len(waited)-1].to}})
			if known > 0 {
				out = append(out, Idle{Host: host, Other: other, WaitedMS: known.Milliseconds(), IdleMS: (known - shared(waited, busy)).Milliseconds()})
			}
		}
	}
	slices.SortFunc(out, func(a, b Idle) int {
		return cmp.Or(cmp.Compare(a.Host, b.Host), cmp.Compare(a.Other, b.Other))
	})
	return out
}

func join(list []stretch) []stretch {
	list = slices.SortedFunc(slices.Values(list), func(a, b stretch) int { return a.from.Compare(b.from) })
	out := list[:1]
	for _, next := range list[1:] {
		last := &out[len(out)-1]
		if next.from.After(last.to) {
			out = append(out, next)
			continue
		}
		if next.to.After(last.to) {
			last.to = next.to
		}
	}
	return out
}

func shared(a, b []stretch) time.Duration {
	var both time.Duration
	for len(a) > 0 && len(b) > 0 {
		from := slices.MaxFunc([]time.Time{a[0].from, b[0].from}, time.Time.Compare)
		to := slices.MinFunc([]time.Time{a[0].to, b[0].to}, time.Time.Compare)
		both += max(0, to.Sub(from))
		if a[0].to.Before(b[0].to) {
			a = a[1:]
		} else {
			b = b[1:]
		}
	}
	return both
}

func runningWhileWaiting(running, waiting []*history.Run) []int64 {
	type change struct {
		at               time.Time
		running, waiting int
	}
	changes := make([]change, 0, 2*(len(running)+len(waiting)))
	for _, r := range running {
		changes = append(changes, change{at: began(*r), running: 1}, change{at: ended(*r), running: -1})
	}
	for _, w := range waiting {
		changes = append(changes, change{at: w.Start, waiting: 1}, change{at: began(*w), waiting: -1})
	}
	slices.SortFunc(changes, func(a, b change) int { return a.at.Compare(b.at) })
	var ms []int64
	var now change
	for _, c := range changes {
		if passed := c.at.Sub(now.at).Milliseconds(); now.waiting > 0 && passed > 0 {
			for len(ms) <= now.running {
				ms = append(ms, 0)
			}
			ms[now.running] += passed
		}
		now = change{at: c.at, running: now.running + c.running, waiting: now.waiting + c.waiting}
	}
	return ms
}

func chosen(q url.Values) func(history.Run) bool {
	project, host, resource := q.Get("project"), q.Get("host"), q.Get("resource")
	return func(r history.Run) bool {
		return (project == "" || r.Project == project) &&
			(host == "" || cmp.Or(r.Host, thisMachine) == host) &&
			(resource == "" || r.Resource == resource)
	}
}

func pick(runs []*history.Run, wanted func(*history.Run) bool) []*history.Run {
	var out []*history.Run
	for _, r := range runs {
		if wanted(r) {
			out = append(out, r)
		}
	}
	return out
}

func add(total, more []int64) []int64 {
	for len(total) < len(more) {
		total = append(total, 0)
	}
	for i, ms := range more {
		total[i] += ms
	}
	return total
}

func began(r history.Run) time.Time {
	return r.Start.Add(time.Duration(r.WaitMS) * time.Millisecond)
}

func ended(r history.Run) time.Time {
	return began(r).Add(time.Duration(r.RunMS) * time.Millisecond)
}

func startOfHour(t time.Time) time.Time {
	t = t.Local()
	return t.Add(-time.Duration(t.Minute())*time.Minute - time.Duration(t.Second())*time.Second - time.Duration(t.Nanosecond()))
}

func startOfDay(t time.Time) time.Time {
	y, m, d := t.Local().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

func weekday(t time.Time) int {
	return (int(t.Weekday()) + 6) % 7
}
