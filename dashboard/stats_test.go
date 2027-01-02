package dashboard_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/pubhond/rlock/dashboard"
	"github.com/pubhond/rlock/dashboard/dashtest"
	"github.com/pubhond/rlock/history"
)

const minute = int64(60_000)

func clock(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.ParseInLocation("2006-01-02 15:04", value, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func job(t *testing.T, project, submitted string, wait, run int64) history.Run {
	t.Helper()
	return history.Run{Start: clock(t, submitted), Project: project, Resource: "heavy", Command: "make " + project, Outcome: history.OK, WaitMS: wait, RunMS: run}
}

func everyJob(history.Run) bool { return true }

func TestWaits(t *testing.T) {
	t.Parallel()
	fast := job(t, "cedar", "2026-12-14 09:00", 0, 60*minute)
	fast.FastLane = true
	elsewhere := job(t, "cedar", "2026-12-14 09:00", 0, 60*minute)
	elsewhere.Host = "pc"
	otherLock := job(t, "cedar", "2026-12-14 09:00", 0, 60*minute)
	otherLock.Resource = "port-3000"
	gaveUp := job(t, "cedar", "2026-12-14 09:05", 15*minute, 0)
	gaveUp.Outcome = history.GaveUp

	tests := map[string]struct {
		runs    []history.Run
		counted func(history.Run) bool
		want    dashboard.WaitReport
		blocked map[string]int64
	}{
		"a wait belongs to the job that was running": {
			runs:    []history.Run{job(t, "atlas", "2026-12-14 09:00", 0, 30*minute), job(t, "birch", "2026-12-14 09:10", 20*minute, minute)},
			want:    dashboard.WaitReport{Jobs: 1, WaitedMS: 20 * minute, Behind: []dashboard.Behind{{Project: "atlas", OtherMS: 20 * minute}}, AtOnce: []dashboard.AtOnce{{MS: []int64{0, 20 * minute}}}},
			blocked: map[string]int64{"atlas": 20 * minute},
		},
		"jobs that run at once share a wait": {
			runs:    []history.Run{job(t, "atlas", "2026-12-14 09:00", 0, 30*minute), job(t, "cedar", "2026-12-14 09:00", 0, 30*minute), job(t, "birch", "2026-12-14 09:10", 20*minute, minute)},
			want:    dashboard.WaitReport{Jobs: 1, WaitedMS: 20 * minute, Behind: []dashboard.Behind{{Project: "atlas", OtherMS: 10 * minute}, {Project: "cedar", OtherMS: 10 * minute}}, AtOnce: []dashboard.AtOnce{{MS: []int64{0, 0, 20 * minute}}}},
			blocked: map[string]int64{"atlas": 10 * minute, "cedar": 10 * minute},
		},
		"a wait behind the same project is kept apart": {
			runs:    []history.Run{job(t, "atlas", "2026-12-14 09:00", 0, 30*minute), job(t, "atlas", "2026-12-14 09:20", 10*minute, minute), job(t, "birch", "2026-12-14 09:25", 5*minute, minute)},
			want:    dashboard.WaitReport{Jobs: 2, WaitedMS: 15 * minute, Behind: []dashboard.Behind{{Project: "atlas", SameMS: 10 * minute, OtherMS: 5 * minute}}, AtOnce: []dashboard.AtOnce{{MS: []int64{0, 10 * minute}}}},
			blocked: map[string]int64{"atlas": 15 * minute},
		},
		"time without a job on record stays unknown": {
			runs:    []history.Run{job(t, "atlas", "2026-12-14 09:00", 0, 10*minute), job(t, "birch", "2026-12-14 09:00", 30*minute, minute)},
			want:    dashboard.WaitReport{Jobs: 1, WaitedMS: 30 * minute, UnknownMS: 20 * minute, Behind: []dashboard.Behind{{Project: "atlas", OtherMS: 10 * minute}}, AtOnce: []dashboard.AtOnce{{MS: []int64{20 * minute, 10 * minute}}}},
			blocked: map[string]int64{"atlas": 10 * minute},
		},
		"the fast lane, other machines and other locks hold nobody up": {
			runs:    []history.Run{fast, elsewhere, otherLock, job(t, "birch", "2026-12-14 09:10", 5*minute, minute)},
			want:    dashboard.WaitReport{Jobs: 1, WaitedMS: 5 * minute, UnknownMS: 5 * minute, Behind: []dashboard.Behind{}, AtOnce: []dashboard.AtOnce{{MS: []int64{5 * minute}}}, Idle: []dashboard.Idle{{Other: "pc", WaitedMS: 5 * minute}}},
			blocked: map[string]int64{},
		},
		"a job that gave up has waited but holds nobody up": {
			runs:    []history.Run{job(t, "atlas", "2026-12-14 09:00", 0, 30*minute), gaveUp},
			want:    dashboard.WaitReport{Jobs: 1, WaitedMS: 15 * minute, Behind: []dashboard.Behind{{Project: "atlas", OtherMS: 15 * minute}}, AtOnce: []dashboard.AtOnce{{MS: []int64{0, 15 * minute}}}},
			blocked: map[string]int64{"atlas": 15 * minute},
		},
		"a wait under a second is no wait": {
			runs:    []history.Run{job(t, "atlas", "2026-12-14 09:00", 999, 30*minute)},
			want:    dashboard.WaitReport{Behind: []dashboard.Behind{}, AtOnce: []dashboard.AtOnce{}},
			blocked: map[string]int64{},
		},
		"only the chosen jobs count, whatever they waited behind": {
			runs:    []history.Run{job(t, "atlas", "2026-12-14 09:00", 0, 30*minute), job(t, "birch", "2026-12-14 09:20", 10*minute, minute), job(t, "cedar", "2026-12-14 09:00", 31*minute, minute)},
			counted: func(r history.Run) bool { return r.Project == "birch" },
			want:    dashboard.WaitReport{Jobs: 1, WaitedMS: 10 * minute, Behind: []dashboard.Behind{{Project: "atlas", OtherMS: 10 * minute}}, AtOnce: []dashboard.AtOnce{{MS: []int64{0, 10 * minute}}}},
			blocked: map[string]int64{"atlas": 10 * minute},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			counted := everyJob
			if tc.counted != nil {
				counted = tc.counted
			}
			got := dashboard.Waits(tc.runs, counted)
			blocked := map[string]int64{}
			for _, b := range got.Blockers {
				blocked[b.Project] += b.CausedMS
			}
			if !reflect.DeepEqual(blocked, tc.blocked) {
				t.Errorf("blockers = %v, want %v", blocked, tc.blocked)
			}
			got.Blockers = nil
			if len(got.Idle) == 0 {
				got.Idle = nil
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("report = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestIdleElsewhere(t *testing.T) {
	t.Parallel()
	on := func(host string, r history.Run) history.Run {
		r.Host = host
		return r
	}
	light := on("pc", job(t, "cedar", "2026-12-14 09:00", 0, 60*minute))
	light.FastLane = true
	waiting := []history.Run{
		on("pc", job(t, "atlas", "2026-12-14 08:00", 0, 90*minute)),
		on("pc", job(t, "birch", "2026-12-14 09:00", 30*minute, minute)),
	}

	tests := map[string]struct {
		runs    []history.Run
		counted func(history.Run) bool
		want    []dashboard.Idle
	}{
		"the other machine had nothing to do for a part of the wait": {
			runs: append(waiting[:2:2], job(t, "cedar", "2026-12-14 08:30", 0, 40*minute)),
			want: []dashboard.Idle{{Host: "pc", WaitedMS: 30 * minute, IdleMS: 20 * minute}},
		},
		"a queue on the other machine is work too": {
			runs: append(waiting[:2:2], job(t, "cedar", "2026-12-14 08:30", 45*minute, 5*minute)),
			want: []dashboard.Idle{{Other: "pc", WaitedMS: 45 * minute}, {Host: "pc", WaitedMS: 30 * minute, IdleMS: 10 * minute}},
		},
		"jobs that wait at once count once": {
			runs: append(waiting[:2:2], on("pc", job(t, "cedar", "2026-12-14 09:10", 20*minute, minute)), job(t, "cedar", "2026-12-14 08:00", 0, minute)),
			want: []dashboard.Idle{{Host: "pc", WaitedMS: 30 * minute, IdleMS: 30 * minute}},
		},
		"time before the first job on the other machine is left out": {
			runs: append(waiting[:2:2], job(t, "cedar", "2026-12-14 09:10", 0, 5*minute)),
			want: []dashboard.Idle{{Host: "pc", WaitedMS: 20 * minute, IdleMS: 15 * minute}},
		},
		"the fast lane does not keep a machine busy": {
			runs: []history.Run{
				job(t, "atlas", "2026-12-14 08:00", 0, 90*minute),
				job(t, "birch", "2026-12-14 09:00", 30*minute, minute),
				on("pc", job(t, "cedar", "2026-12-14 08:00", 0, minute)),
				light,
			},
			want: []dashboard.Idle{{Other: "pc", WaitedMS: 30 * minute, IdleMS: 30 * minute}},
		},
		"only the chosen jobs wait, but every job keeps the other machine busy": {
			runs:    append(waiting[:2:2], on("pc", job(t, "cedar", "2026-12-14 08:50", 40*minute, minute)), job(t, "cedar", "2026-12-14 08:30", 0, 50*minute)),
			counted: func(r history.Run) bool { return r.Project == "birch" },
			want:    []dashboard.Idle{{Host: "pc", WaitedMS: 30 * minute, IdleMS: 10 * minute}},
		},
		"paid workers are excluded from automatic routing comparisons": {
			runs: append(waiting[:2:2], on("EC2", job(t, "cloud", "2026-12-14 08:00", 45*minute, minute))),
			want: []dashboard.Idle{},
		},
		"one machine has no other": {
			runs: waiting,
			want: []dashboard.Idle{},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			counted := everyJob
			if tc.counted != nil {
				counted = tc.counted
			}
			if got := dashboard.Waits(tc.runs, counted).Idle; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("idle = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestHours(t *testing.T) {
	t.Parallel()
	fast := job(t, "atlas", "2026-12-14 09:00", 0, 10*minute)
	fast.FastLane = true
	tests := map[string]struct {
		runs []history.Run
		want map[string][2]int64
	}{
		"time counts in the hours it passed, not in the hour of submission": {
			runs: []history.Run{job(t, "atlas", "2026-12-14 09:50", 20*minute, 90*minute)},
			want: map[string][2]int64{"2026-12-14 09:00": {0, 10 * minute}, "2026-12-14 10:00": {50 * minute, 10 * minute}, "2026-12-14 11:00": {40 * minute, 0}},
		},
		"a run across midnight between two weeks is split by date": {
			runs: []history.Run{job(t, "atlas", "2026-12-13 23:30", 0, 60*minute)},
			want: map[string][2]int64{"2026-12-13 23:00": {30 * minute, 0}, "2026-12-14 00:00": {30 * minute, 0}},
		},
		"the same weekday and hour of three weeks stays apart": {
			runs: []history.Run{job(t, "atlas", "2026-11-30 09:00", 0, 10*minute), job(t, "atlas", "2026-12-07 09:00", 0, 20*minute), job(t, "atlas", "2026-12-14 09:00", 0, 40*minute)},
			want: map[string][2]int64{"2026-11-30 09:00": {10 * minute, 0}, "2026-12-07 09:00": {20 * minute, 0}, "2026-12-14 09:00": {40 * minute, 0}},
		},
		"runs at the same time add up": {
			runs: []history.Run{job(t, "atlas", "2026-12-14 09:00", 0, 60*minute), job(t, "birch", "2026-12-14 09:00", 0, 60*minute)},
			want: map[string][2]int64{"2026-12-14 09:00": {120 * minute, 0}},
		},
		"the fast lane does not use the lock": {
			runs: []history.Run{fast},
			want: map[string][2]int64{},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := map[string][2]int64{}
			for _, h := range dashboard.Hours(tc.runs, everyJob, clock(t, "2026-12-22 12:00")).Hours {
				got[h.At.Local().Format("2006-01-02 15:04")] = [2]int64{h.RunMS, h.WaitMS}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("hours = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTypicalWeek(t *testing.T) {
	t.Parallel()
	const monday, tuesday, wednesday = 0, 1, 2
	runs := []history.Run{
		job(t, "atlas", "2026-11-29 15:00", 0, 60*minute),
		job(t, "atlas", "2026-12-07 09:00", 0, 40*minute),
		job(t, "atlas", "2026-12-14 09:00", 0, 20*minute),
		job(t, "birch", "2026-12-15 09:00", 30*minute, 30*minute),
		job(t, "atlas", "2026-12-22 09:00", 0, 50*minute),
	}
	tests := map[string]struct {
		counted func(history.Run) bool
		runMS   map[int]int64
		waitMS  map[int]int64
	}{
		"each weekday is an average over its full days on record": {
			counted: everyJob,
			runMS:   map[int]int64{monday: 15 * minute, tuesday: 10 * minute, wednesday: 0},
			waitMS:  map[int]int64{monday: 0, tuesday: 10 * minute, wednesday: 0},
		},
		"days without a chosen job still count": {
			counted: func(r history.Run) bool { return r.Project == "birch" },
			runMS:   map[int]int64{monday: 0, tuesday: 10 * minute, wednesday: 0},
			waitMS:  map[int]int64{monday: 0, tuesday: 10 * minute, wednesday: 0},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			week := dashboard.Hours(runs, tc.counted, clock(t, "2026-12-22 12:00")).Week
			if week.From != "2026-11-30" || week.To != "2026-12-21" {
				t.Errorf("week covers %s to %s, want 2026-11-30 to 2026-12-21", week.From, week.To)
			}
			if want := [7]int{4, 3, 3, 3, 3, 3, 3}; week.Dates != want {
				t.Errorf("dates = %v, want %v", week.Dates, want)
			}
			for day, want := range tc.runMS {
				if got := sum(week.RunMS[day]); got != want {
					t.Errorf("weekday %d ran %d ms, want %d", day, got, want)
				}
			}
			for day, want := range tc.waitMS {
				if got := week.WaitMS[day][9]; got != want {
					t.Errorf("weekday %d waited %d ms at 09:00, want %d", day, got, want)
				}
			}
		})
	}
}

func sum(hours [24]int64) int64 {
	var total int64
	for _, ms := range hours {
		total += ms
	}
	return total
}

func TestStatsEndpoints(t *testing.T) {
	t.Parallel()
	now := clock(t, "2026-12-14 12:00")
	store := history.Store{Dir: t.TempDir(), Now: func() time.Time { return now }}
	onPC := job(t, "birch", "2026-12-14 09:10", 5*minute, minute)
	onPC.Host = "pc"
	for _, r := range []history.Run{
		job(t, "atlas", "2026-12-01 09:00", 0, 30*minute),
		job(t, "birch", "2026-12-01 09:10", 20*minute, minute),
		job(t, "atlas", "2026-12-14 09:00", 0, 30*minute),
		job(t, "birch", "2026-12-14 09:20", 10*minute, minute),
		onPC,
	} {
		if err := store.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	h := dashtest.SignedIn(t, dashboard.Server{Store: store, LockRoot: t.TempDir(), Now: func() time.Time { return now }})
	today := "since=" + url.QueryEscape(now.Add(-12*time.Hour).Format(time.RFC3339))
	tests := map[string]struct {
		path       string
		wantCode   int
		wantWaited int64
		wantHours  int
	}{
		"waits of 30 days":          {path: "/api/waiting", wantCode: http.StatusOK, wantWaited: 35 * minute},
		"waits since a moment":      {path: "/api/waiting?" + today, wantCode: http.StatusOK, wantWaited: 15 * minute},
		"waits on this machine":     {path: "/api/waiting?host=local&" + today, wantCode: http.StatusOK, wantWaited: 10 * minute},
		"waits on the PC":           {path: "/api/waiting?host=pc&" + today, wantCode: http.StatusOK, wantWaited: 5 * minute},
		"waits of a project":        {path: "/api/waiting?project=atlas", wantCode: http.StatusOK},
		"waits for another lock":    {path: "/api/waiting?resource=port-3000", wantCode: http.StatusOK},
		"waits with a bad moment":   {path: "/api/waiting?since=soon", wantCode: http.StatusBadRequest},
		"hours of every day":        {path: "/api/hours", wantCode: http.StatusOK, wantHours: 2},
		"hours of a project's jobs": {path: "/api/hours?project=cedar", wantCode: http.StatusOK},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:7373"+tc.path, nil))
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantCode, rec.Body)
			}
			if tc.wantCode != http.StatusOK {
				return
			}
			var got struct {
				WaitedMS int64            `json:"waited_ms"`
				Hours    []dashboard.Hour `json:"hours"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.WaitedMS != tc.wantWaited || len(got.Hours) != tc.wantHours {
				t.Errorf("waited %d ms in %d hours, want %d ms in %d hours", got.WaitedMS, len(got.Hours), tc.wantWaited, tc.wantHours)
			}
		})
	}
}
