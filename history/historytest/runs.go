package historytest

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/pubhond/rlock/history"
)

const (
	projects = 80
	places   = 1100
	distinct = 7400
	days     = 15
)

var shapes = []string{
	"go test ./internal/%[1]s/...",
	"go test -count=1 -run 'Test%[2]s' ./internal/%[1]s",
	"cd api && go vet ./internal/%[1]s && go test -race -run 'Test%[2]s' ./internal/%[1]s 2>&1 | tail -40",
	"npx vitest run src/lib/%[1]s/%[2]s.test.ts --reporter=dot",
	"make check-%[1]s ARGS='%[2]s' > /tmp/%[1]s.log 2>&1",
	"scripts/with-db.sh go test -run 'Test%[2]s' ./internal/%[1]s",
	"docker compose -f deploy/%[1]s.yml up -d && npm run test:e2e -- --grep \"%[2]s\"",
	"for i in 1 2 3; do echo \"round $i\"; go test -count=1 -run 'Test%[2]s' ./internal/%[1]s || exit 1; done",
	"set -o pipefail\nexport PORT=5432\ngolangci-lint run ./internal/%[1]s\nnpx svelte-check --threshold error | tee /tmp/%[2]s.log\nnpm run build",
}

var steps = []string{"go test", "go test [race]", "vitest", "make check", "docker compose", "golangci-lint", "svelte-check"}

func Runs(n int, now time.Time) []history.Run {
	r := rand.New(rand.NewPCG(1, uint64(n)))
	runs := make([]history.Run, n)
	for i := range runs {
		project := r.IntN(projects)
		name := fmt.Sprintf("project-%02d", project)
		place := project + projects*r.IntN(places/projects)
		command := fmt.Sprintf(shapes[r.IntN(len(shapes))], fmt.Sprintf("pkg%d", r.IntN(40)), fmt.Sprintf("Case%d", r.IntN(distinct)))
		if r.IntN(8) == 0 {
			command += " # " + strings.Repeat("why this run matters ", 1+r.IntN(20))
		}
		run := history.Run{
			Start:        now.Add(-time.Duration(n-i) * days * 24 * time.Hour / time.Duration(n)),
			WaitMS:       skewed(r, 1_400, 5, 27_000_000),
			RunMS:        skewed(r, 13_000, 2.2, 25_000_000),
			Resource:     "heavy",
			Project:      name,
			Cwd:          fmt.Sprintf("/nowhere/code/%s/.worktrees/task-%d/api", name, place),
			Worktree:     fmt.Sprintf("task-%d", place),
			Command:      command,
			Outcome:      history.OK,
			PeakMemBytes: skewed(r, 400<<20, 1, 12<<30),
			MaxProcBytes: 200 << 20,
			PeakProcs:    1 + r.IntN(30),
			FastLane:     r.IntN(10) < 3,
		}
		run.UserCPUMS, run.SysCPUMS = run.RunMS*int64(1+r.IntN(4)), run.RunMS/4
		if r.IntN(10) == 0 {
			run.Host = "pc"
		}
		if r.IntN(6) == 0 {
			run.Outcome, run.ExitCode = history.Failed, 1
		}
		if r.IntN(10) < 4 {
			run.Script = "scripts/check.sh"
		}
		if r.IntN(10) < 9 {
			run.Steps = steps[r.IntN(len(steps)-1):][:1+r.IntN(2)]
		}
		if run.WaitMS > 1000 && r.IntN(6) == 0 {
			run.WaitedFor = map[string]int64{"memory": run.WaitMS / 2, "threads": run.WaitMS / 2}
		}
		runs[i] = run
	}
	return runs
}

func skewed(r *rand.Rand, median, spread, limit float64) int64 {
	return int64(min(limit, median*math.Exp(spread*r.NormFloat64())))
}

func Fill(store history.Store, runs []history.Run) error {
	for _, run := range runs {
		if err := store.Append(run); err != nil {
			return err
		}
	}
	return nil
}
