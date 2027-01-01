package fastlane_test

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/pubhond/rlock/fastlane"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/match"
)

func runs(n int, outcome string, runMS, cpuMS, mem int64) []history.Run {
	out := make([]history.Run, n)
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for i := range out {
		out[i] = history.Run{Start: base.Add(time.Duration(i) * time.Hour), Outcome: outcome, RunMS: runMS, UserCPUMS: cpuMS, PeakMemBytes: mem}
	}
	return out
}

func TestJudge(t *testing.T) {
	t.Parallel()
	const mb = 1 << 20
	tests := map[string]struct {
		runs []history.Run
		want string
	}{
		"no history":                      {runs: nil, want: fastlane.Learning},
		"four light runs":                 {runs: runs(4, history.OK, 3000, 2000, 300*mb), want: fastlane.Learning},
		"five light runs":                 {runs: runs(5, history.OK, 3000, 2000, 300*mb), want: fastlane.Light},
		"failures do not count":           {runs: append(runs(4, history.OK, 3000, 2000, 300*mb), runs(5, history.Failed, 500, 100, 50*mb)...), want: fastlane.Learning},
		"hidden exit codes do not count":  {runs: append(runs(4, history.OK, 3000, 2000, 300*mb), runs(5, history.Unknown, 3000, 2000, 300*mb)...), want: fastlane.Learning},
		"slow":                            {runs: runs(6, history.OK, 40000, 20000, 300*mb), want: fastlane.Heavy},
		"many cores":                      {runs: runs(6, history.OK, 3000, 15000, 300*mb), want: fastlane.Heavy},
		"too much memory":                 {runs: runs(6, history.OK, 3000, 2000, 4096*mb), want: fastlane.Heavy},
		"one slow run in 20 is tolerated": {runs: append(runs(19, history.OK, 3000, 2000, 300*mb), runs(1, history.OK, 60000, 2000, 300*mb)...), want: fastlane.Light},
		"two slow runs in 20 are not":     {runs: append(runs(18, history.OK, 3000, 2000, 300*mb), runs(2, history.OK, 60000, 2000, 300*mb)...), want: fastlane.Heavy},
		"one slow run in 5 is tolerated":  {runs: append(runs(4, history.OK, 3000, 2000, 300*mb), shift(runs(1, history.OK, 35000, 2000, 300*mb), 48*time.Hour)...), want: fastlane.Light},
		"one slow run in 17 is tolerated": {runs: append(runs(16, history.OK, 10000, 2000, 300*mb), shift(runs(1, history.OK, 35000, 2000, 300*mb), 48*time.Hour)...), want: fastlane.Light},
		"two slow runs in 10 are not":     {runs: append(runs(8, history.OK, 3000, 2000, 300*mb), shift(runs(2, history.OK, 35000, 2000, 300*mb), 48*time.Hour)...), want: fastlane.Heavy},
		"one run over two minutes is not": {runs: append(runs(8, history.OK, 3000, 2000, 300*mb), shift(runs(1, history.OK, 121000, 2000, 300*mb), 48*time.Hour)...), want: fastlane.Heavy},
		"old slow run left the window":    {runs: append(runs(1, history.OK, 60000, 2000, 300*mb), shift(runs(20, history.OK, 3000, 2000, 300*mb), 48*time.Hour)...), want: fastlane.Light},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := fastlane.Default.Judge(tc.runs)
			if got.Status != tc.want {
				t.Errorf("Judge = %s (%s), want %s", got.Status, got.Reason, tc.want)
			}
		})
	}
}

func shift(rs []history.Run, d time.Duration) []history.Run {
	for i := range rs {
		rs[i].Start = rs[i].Start.Add(d)
	}
	return rs
}

func TestDecide(t *testing.T) {
	t.Parallel()
	light := runs(6, history.OK, 2000, 1000, 100<<20)
	off := false
	tests := map[string]struct {
		cfg     match.Config
		command string
		runs    []history.Run
		want    string
	}{
		"light unit test":          {cfg: match.Builtin(), command: "go test ./internal/report/...", want: fastlane.Light},
		"e2e is always locked":     {cfg: match.Builtin(), command: "make ui-e2e", want: fastlane.Exclusive},
		"compose is always locked": {cfg: match.Builtin(), command: "docker compose run api go test", want: fastlane.Exclusive},
		"project exclusive":        {cfg: withExclusive(`smoke`), command: "make smoke-test", want: fastlane.Exclusive},
		"turned off":               {cfg: match.Config{FastLane: &off}, command: "go test ./x", want: fastlane.Off},
		"script never skips":       {cfg: match.Builtin(), command: "bash /tmp/gate.sh", runs: scriptRuns(light), want: fastlane.Script},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runs := tc.runs
			if runs == nil {
				runs = light
			}
			got := fastlane.Decide(tc.cfg, index(tc.command, runs), "acme", tc.command, fastlane.Default)
			if got.Status != tc.want {
				t.Errorf("Decide(%q) = %s (%s), want %s", tc.command, got.Status, got.Reason, tc.want)
			}
		})
	}
}

func withExclusive(p string) match.Config {
	c := match.Builtin()
	c.Exclusive = append(c.Exclusive, p)
	return c
}

func TestWeight(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		cores float64
		want  float64
	}{
		"idle command still counts": {cores: 0.01, want: 0.25},
		"uses its cores":            {cores: 1.2, want: 1.2},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := (fastlane.Verdict{Cores: tc.cores}).Weight(); got != tc.want {
				t.Errorf("Weight = %v, want %v", got, tc.want)
			}
		})
	}
}

func scriptRuns(rs []history.Run) []history.Run {
	out := slices.Clone(rs)
	for i := range out {
		out[i].Script = "/tmp/gate.sh"
	}
	return out
}

func index(command string, rs []history.Run) fastlane.Index {
	return fastlane.NewIndex(named(command, rs), nil)
}

func named(command string, rs []history.Run) []history.Run {
	out := slices.Clone(rs)
	for i := range out {
		out[i].Project, out[i].Command = "acme", command
	}
	return out
}

func TestDecideTargetedTests(t *testing.T) {
	t.Parallel()
	const (
		mb     = 1 << 20
		file   = "npx vitest run src/lib/a.test.ts"
		other  = "npx vitest run src/lib/b.test.ts"
		suite  = "npx vitest run"
		browse = "npx vitest run --project browser src/lib/b.test.ts"
		owndb  = "../scripts/with-db.sh go test -tags=integration -run TestX ./internal/store"
		owndb2 = "../scripts/with-db.sh go test -tags=integration -run TestY ./internal/service"
		lint   = "golangci-lint run --build-tags=integration ./internal/store/..."
		lint2  = "golangci-lint run ./internal/service"
	)
	wrapper := []string{`(\S*/)?with-db\.sh`}
	light := func(n int) []history.Run { return runs(n, history.OK, 3000, 3000, 900*mb) }
	slow := func(n int) []history.Run { return runs(n, history.OK, 90000, 90000, 900*mb) }
	tests := map[string]struct {
		command  string
		isolated []string
		past     []history.Run
		want     string
		wantCore float64
		wantMem  int64
	}{
		"first run skips with an assumed weight":  {command: file, want: fastlane.Light, wantCore: 2, wantMem: 2 << 30},
		"full suite keeps the lock":               {command: suite, want: fastlane.Learning},
		"measured type uses its own weight":       {command: file, past: named(other, light(8)), want: fastlane.Light, wantCore: 1, wantMem: 900 * mb},
		"heavy type goes back to the lock":        {command: file, past: named(other, slow(5)), want: fastlane.Heavy},
		"four heavy runs are not enough":          {command: file, past: named(other, slow(4)), want: fastlane.Light, wantCore: 2, wantMem: 2 << 30},
		"half over the limit is tolerated":        {command: file, past: append(named(other, light(4)), named(other, slow(4))...), want: fastlane.Light, wantCore: 1, wantMem: 900 * mb},
		"more than half is not":                   {command: file, past: append(named(other, light(3)), named(other, slow(4))...), want: fastlane.Heavy},
		"failed runs count":                       {command: file, past: named(other, runs(5, history.Failed, 90000, 90000, 900*mb)), want: fastlane.Heavy},
		"interrupted runs do not count":           {command: file, past: named(other, runs(8, history.Interrupted, 90000, 90000, 900*mb)), want: fastlane.Light, wantCore: 2, wantMem: 2 << 30},
		"weight covers the larger runs":           {command: file, past: append(named(other, light(5)), named(other, runs(3, history.OK, 3000, 9000, 2000*mb))...), want: fastlane.Light, wantCore: 3, wantMem: 2000 * mb},
		"another test type does not count":        {command: file, past: named(browse, slow(8)), want: fastlane.Light, wantCore: 2, wantMem: 2 << 30},
		"the full suite does not count":           {command: file, past: named(suite, slow(8)), want: fastlane.Light, wantCore: 2, wantMem: 2 << 30},
		"a file known to be heavy keeps the lock": {command: file, past: append(named(file, slow(5)), named(other, light(20))...), want: fastlane.Heavy},
		"a file known to be light skips":          {command: file, past: append(named(file, light(5)), named(other, slow(20))...), want: fastlane.Light, wantCore: 1, wantMem: 900 * mb},
		"integration tests keep the lock":         {command: "go test -tags=integration -run TestX ./internal/store", want: fastlane.Exclusive},
		"unlisted wrapper keeps the lock":         {command: owndb, want: fastlane.Exclusive},
		"isolated integration tests skip":         {command: owndb, isolated: wrapper, want: fastlane.Light, wantCore: 2, wantMem: 2 << 30},
		"isolated tests learn from their type":    {command: owndb, isolated: wrapper, past: named(owndb2, light(8)), want: fastlane.Light, wantCore: 1, wantMem: 900 * mb},
		"slow isolated tests go back to the lock": {command: owndb, isolated: wrapper, past: named(owndb2, slow(8)), want: fastlane.Heavy},
		"isolated whole package keeps the lock":   {command: "../scripts/with-db.sh go test -tags=integration ./internal/store", isolated: wrapper, want: fastlane.Exclusive},
		"isolated suite keeps the lock":           {command: "../scripts/with-db.sh go test -tags=integration -run TestX ./...", isolated: wrapper, want: fastlane.Exclusive},
		"isolated browser tests keep the lock":    {command: "../scripts/with-db.sh make ui-e2e", isolated: wrapper, want: fastlane.Exclusive},
		"isolated and not isolated together":      {command: owndb + " && go test -tags=integration -run TestX ./internal/store", isolated: wrapper, want: fastlane.Exclusive},
		"first check of a few files skips":        {command: lint, want: fastlane.Light, wantCore: 2, wantMem: 2 << 30},
		"checks learn from their type":            {command: lint, past: named(lint2, light(8)), want: fastlane.Light, wantCore: 1, wantMem: 900 * mb},
		"slow checks go back to the lock":         {command: lint, past: named(lint2, slow(8)), want: fastlane.Heavy},
		"a check of everything does not count":    {command: lint, past: named("golangci-lint run ./...", slow(8)), want: fastlane.Light, wantCore: 2, wantMem: 2 << 30},
		"a check of everything keeps the lock":    {command: "golangci-lint run --build-tags=integration ./...", want: fastlane.Exclusive},
		"hidden exit codes still show the weight": {command: file, past: named(other, runs(5, history.Unknown, 90000, 90000, 900*mb)), want: fastlane.Heavy},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := match.Builtin()
			cfg.Isolated = tc.isolated
			got := fastlane.Decide(cfg, fastlane.NewIndex(tc.past, tc.isolated), "acme", tc.command, fastlane.Default)
			if got.Status != tc.want {
				t.Fatalf("Decide = %s (%s), want %s", got.Status, got.Reason, tc.want)
			}
			if got.Light() && (got.Cores != tc.wantCore || got.Mem != tc.wantMem) {
				t.Errorf("weight = %.1f cores, %d MB; want %.1f cores, %d MB", got.Cores, got.Mem/mb, tc.wantCore, tc.wantMem/mb)
			}
		})
	}
}

func TestDecideAfterALongRun(t *testing.T) {
	t.Parallel()
	const (
		pkg    = "go test ./internal/catalog -count=1 -timeout 30m"
		narrow = "go test ./internal/catalog -count=1 -v -run 'EmptyName|SlowQuery'"
		both   = "cd api && go test ./internal/basket ./internal/catalog"
		other  = "go test ./internal/basket"
		file   = "npx vitest run src/lib/a.test.ts --reporter=dot"
		file2  = "cd web && npx vitest run ./src/lib/a.test.ts"
	)
	minutes := func(n int64, outcome string) []history.Run { return runs(1, outcome, n*60_000, n*60_000, 900<<20) }
	quick := shift(runs(1, history.OK, 5000, 5000, 900<<20), 24*time.Hour)
	tests := map[string]struct {
		command string
		past    []history.Run
		want    string
	}{
		"the same command":                   {command: pkg, past: named(pkg, minutes(25, history.OK)), want: fastlane.Heavy},
		"other flags, same package":          {command: narrow, past: named(pkg, minutes(25, history.OK)), want: fastlane.Heavy},
		"one of several packages":            {command: both, past: named(pkg, minutes(25, history.OK)), want: fastlane.Heavy},
		"a failed run counts":                {command: pkg, past: named(pkg, minutes(25, history.Failed)), want: fastlane.Heavy},
		"a cancelled long run counts":        {command: pkg, past: named(pkg, minutes(25, history.Interrupted)), want: fastlane.Heavy},
		"the same test file":                 {command: file2, past: named(file, minutes(3, history.OK)), want: fastlane.Heavy},
		"another package":                    {command: other, past: named(pkg, minutes(25, history.OK)), want: fastlane.Light},
		"under the limit":                    {command: pkg, past: named(pkg, minutes(1, history.OK)), want: fastlane.Light},
		"quick again since":                  {command: pkg, past: append(named(pkg, minutes(25, history.OK)), named(narrow, quick)...), want: fastlane.Light},
		"a cancelled quick run says nothing": {command: pkg, past: append(named(pkg, minutes(25, history.OK)), named(narrow, shift(runs(1, history.Interrupted, 5000, 5000, 0), 24*time.Hour))...), want: fastlane.Heavy},
		"a run that never started":           {command: pkg, past: append(named(pkg, minutes(25, history.OK)), named(narrow, shift(runs(1, history.GaveUp, 0, 0, 0), 24*time.Hour))...), want: fastlane.Heavy},
		"a long run of a wide command":       {command: pkg, past: named("go test ./...", minutes(25, history.OK)), want: fastlane.Light},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := fastlane.Decide(match.Builtin(), fastlane.NewIndex(tc.past, nil), "acme", tc.command, fastlane.Default)
			if got.Status != tc.want {
				t.Errorf("Decide = %s (%s), want %s", got.Status, got.Reason, tc.want)
			}
		})
	}
}

func TestDecideIgnoresOtherProjects(t *testing.T) {
	t.Parallel()
	past := named("npx vitest run src/lib/b.test.ts", runs(8, history.OK, 90000, 90000, 900<<20))
	got := fastlane.Decide(match.Builtin(), fastlane.NewIndex(past, nil), "shop", "npx vitest run src/lib/a.test.ts", fastlane.Default)
	if got.Status != fastlane.Light {
		t.Errorf("Decide = %s (%s), want light", got.Status, got.Reason)
	}
}

func TestIdleNeeded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cores   float64
		threads int
		want    float64
	}{
		"nothing known about it":  {cores: 0, threads: 8, want: 0.5},
		"what it usually uses":    {cores: 2, threads: 8, want: 0.25},
		"a small run needs one":   {cores: 0.2, threads: 8, want: 0.125},
		"half is always enough":   {cores: 6, threads: 8, want: 0.5},
		"half of a small machine": {cores: 1, threads: 1, want: 0.5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := fastlane.IdleNeeded(tc.cores, tc.threads); got != tc.want {
				t.Errorf("IdleNeeded(%v, %d) = %v, want %v", tc.cores, tc.threads, got, tc.want)
			}
		})
	}
}

func TestBudget(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		total int64
		want  int64
	}{
		"a third of memory": {total: 18 << 30, want: 6 << 30},
		"unknown memory":    {total: 0, want: 4 << 30},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := fastlane.Budget(tc.total).MemBytes; got != tc.want {
				t.Errorf("Budget(%d).MemBytes = %d, want %d", tc.total, got, tc.want)
			}
		})
	}
}

func TestIndexMemory(t *testing.T) {
	t.Parallel()
	const mb = 1 << 20
	steps := []string{"golangci-lint", "go test [integration]"}
	past := []history.Run{
		{Project: "acme", Command: "/tmp/a.sh", Steps: steps, Outcome: history.Unknown, RunMS: 1000, PeakMemBytes: 3000 * mb},
		{Project: "acme", Command: "/tmp/a.sh", Steps: steps, Outcome: history.Failed, RunMS: 1000, PeakMemBytes: 2000 * mb},
		{Project: "acme", Command: "/tmp/b.sh", Steps: steps, Outcome: history.OK, RunMS: 1000, PeakMemBytes: 5000 * mb, Host: "pc"},
		{Project: "acme", Command: "/tmp/b.sh", Steps: steps, Outcome: history.GaveUp, PeakMemBytes: 9000 * mb},
	}
	for name, tc := range map[string]struct {
		project, command string
		steps            []string
		want             int64
		runs             int
	}{
		"same command":            {"acme", "/tmp/a.sh", steps, 3000 * mb, 2},
		"new script, known steps": {"acme", "/tmp/c.sh", steps, 5000 * mb, 3},
		"other project":           {"shop", "/tmp/a.sh", steps, fastlane.AssumedMem, 0},
		"nothing known":           {"acme", "/tmp/d.sh", nil, fastlane.AssumedMem, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, n := fastlane.NewIndex(past, nil).Memory(tc.project, tc.command, tc.steps)
			if got != tc.want || n != tc.runs {
				t.Errorf("Memory = %d MB from %d runs, want %d MB from %d", got/mb, n, tc.want/mb, tc.runs)
			}
		})
	}
}

func TestIndexCores(t *testing.T) {
	t.Parallel()
	steps := []string{"go test [integration]"}
	run := func(command string, cores float64, outcome string) history.Run {
		return history.Run{Project: "acme", Command: command, Steps: steps, Outcome: outcome, RunMS: 1000, UserCPUMS: int64(cores * 1000)}
	}
	past := []history.Run{
		run("a", 1, history.OK),
		run("a", 1.5, history.Failed),
		run("a", 7, history.Interrupted),
		run("b", 6, history.OK),
		run("b", 5, history.Unknown),
		{Project: "acme", Command: "c", Steps: steps, Outcome: history.GaveUp},
		{Project: "acme", Command: "e", Steps: steps, Outcome: history.OK, RunMS: 11000, UserCPUMS: 12500, SysCPUMS: 4000},
	}
	past[3].Host = "pc"
	past = append(past, history.Run{Project: "acme", Command: "a", Steps: steps, Outcome: history.OK, RunMS: 60000, Host: "EC2"})
	for name, tc := range map[string]struct {
		project, command string
		steps            []string
		want             float64
		runs             int
	}{
		"same command":             {"acme", "a", steps, 1.25, 2},
		"runs on the other host":   {"acme", "b", steps, 5.5, 2},
		"new command, known steps": {"acme", "d", steps, 2, 5},
		"other project":            {"shop", "a", steps, 0, 0},
		"nothing known":            {"acme", "d", nil, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, n := fastlane.NewIndex(past, nil).Cores(tc.project, tc.command, tc.steps)
			if got != tc.want || n != tc.runs {
				t.Errorf("Cores = %v from %d runs, want %v from %d", got, n, tc.want, tc.runs)
			}
		})
	}
}

func TestIndexCoresOfHeavyPackages(t *testing.T) {
	t.Parallel()
	const minute = 60_000
	plain, tagged := []string{"go test"}, []string{"go test [integration]"}
	run := func(command string, steps []string, minutes, cores float64, outcome string) history.Run {
		return history.Run{Project: "acme", Command: command, Steps: steps, Outcome: outcome, RunMS: int64(minutes * minute), UserCPUMS: int64(minutes * cores * minute)}
	}
	past := []history.Run{
		run("go test ./internal/catalog", plain, 10, 6, history.OK),
		run("go test -timeout 40m ./internal/catalog/...", plain, 10, 7, history.Failed),
		run("go test ./internal/catalog", plain, 10, 0, history.Interrupted),
		run("../scripts/with-db.sh go test -tags=integration ./internal/store", tagged, 20, 1, history.OK),
		run("../scripts/with-db.sh go test -tags=integration ./internal/service", tagged, 0.5, 4, history.OK),
		run("go test ./internal/engine && make lint", []string{"go test", "make lint"}, 10, 7, history.OK),
		run("go test ./internal/report ./internal/sanity", plain, 10, 5, history.OK),
	}
	const light, heavy = 22 / 20.5, 6.5
	for name, tc := range map[string]struct {
		command string
		want    float64
	}{
		"only light packages":               {"go test -tags=integration ./internal/store ./internal/service", light},
		"a heavy package":                   {"go test -tags=integration ./internal/catalog", heavy},
		"a heavy package and what is below": {"go test -tags=integration ./internal/catalog/...", heavy},
		"a heavy package among light ones":  {"bash -c 'go test -tags=integration ./internal/catalog/...; echo $?\n../scripts/with-db.sh go test -tags=integration ./internal/store'", heavy},
		"a pattern above a heavy package":   {"go test -tags=integration ./internal/...", heavy},
		"every package":                     {"go test -tags=integration ./...", heavy},
		"a package with a similar name":     {"go test -tags=integration ./internal/catalogs/...", light},
		"heavy because of another step":     {"go test -tags=integration ./internal/engine", light},
		"heavy together, unknown alone":     {"go test -tags=integration ./internal/report", light},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, n := fastlane.NewIndex(past, []string{`(\S*/)?with-db\.sh`}).Cores("acme", tc.command, tagged)
			if math.Abs(got-tc.want) > 0.001 || n == 0 {
				t.Errorf("Cores(%q) = %v from %d runs, want %v", tc.command, got, n, tc.want)
			}
		})
	}
	if _, n := fastlane.NewIndex(past, nil).Cores("acme", "go test -race ./internal/catalog", []string{"go test [race]"}); n != 0 {
		t.Errorf("a new kind of test counts %d past runs, want none", n)
	}
}

func TestIndexKeepsTheTimeOfARunWithoutCPU(t *testing.T) {
	t.Parallel()
	x := fastlane.NewIndex([]history.Run{{Project: "acme", Command: "sleep 4", Outcome: history.OK, RunMS: 4000}}, nil)
	if got := x.Longest("acme", "sleep 4"); got != 4*time.Second {
		t.Errorf("Longest = %s, want 4s", got)
	}
	if cores, runs := x.Cores("acme", "sleep 4", nil); cores != 0 || runs != 0 {
		t.Errorf("Cores = %v from %d runs, want none", cores, runs)
	}
}
