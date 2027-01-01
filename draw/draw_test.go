package draw_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/draw"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/match"
)

func job(project, command string, change func(*history.Run)) history.Run {
	r := history.Run{
		Start: time.Date(2026, 12, 30, 9, 15, 0, 0, time.Local), Project: project, Command: command, Outcome: history.OK,
		RunMS: 20000, UserCPUMS: 30000, SysCPUMS: 10000, PeakMemBytes: 512 << 20,
	}
	if change != nil {
		change(&r)
	}
	return r
}

func TestKinds(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		command string
		steps   []string
		more    match.DrawPatterns
		want    draw.Kind
	}{
		"go tests":            {command: "go test ./...", want: draw.Tests},
		"vitest":              {command: "cd web && npx vitest run", want: draw.Tests},
		"mutation":            {command: "bash /x/gremlins/part.sh", want: draw.Tests},
		"playwright":          {command: "npx playwright test", want: draw.Browser},
		"end to end script":   {command: "bash /tmp/e2e.sh", want: draw.Browser},
		"steps of a script":   {command: "bash /tmp/gate.sh", steps: []string{"golangci-lint run ./..."}, want: draw.Checks},
		"browser before unit": {command: "bash /tmp/all.sh", steps: []string{"go test ./...", "npx playwright test"}, want: draw.Browser},
		"vet":                 {command: "go vet ./...", want: draw.Checks},
		"build":               {command: "npm run build", want: draw.Checks},
		"database":            {command: "psql -c 'select 1'", want: draw.Other},
		"unknown script":      {command: "make preview", want: draw.Other},
		"named as a browser":  {command: "make preview", more: match.DrawPatterns{Browser: []string{"make preview"}}, want: draw.Browser},
		"named as a test":     {command: "make ui-check", more: match.DrawPatterns{Tests: []string{`\bmake ui-`}}, want: draw.Tests},
		"named as a check":    {command: "make tidy", more: match.DrawPatterns{Checks: []string{"make tidy"}}, want: draw.Checks},
		"browser goes first":  {command: "make all", more: match.DrawPatterns{Browser: []string{"make all"}, Checks: []string{"make all"}}, want: draw.Browser},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kinds, err := draw.NewKinds(tc.more)
			if err != nil {
				t.Fatal(err)
			}
			got := draw.Biggest([]history.Run{job("app", tc.command, func(r *history.Run) { r.Steps = tc.steps })}, kinds)
			if len(got) != 1 || len(got[0].Points) != 1 || got[0].Points[0].Kind != tc.want {
				t.Errorf("projects = %+v, want kind %v", got, tc.want)
			}
		})
	}
}

func TestBadPatterns(t *testing.T) {
	t.Parallel()
	for name, more := range map[string]match.DrawPatterns{
		"browser": {Browser: []string{"("}},
		"tests":   {Tests: []string{"ok", "("}},
		"checks":  {Checks: []string{"("}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := draw.NewKinds(more); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("err = %v, want one that names %s", err, name)
			}
		})
	}
}

func TestPoints(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		change func(*history.Run)
		label  string
		shown  int
	}{
		"on the Mac or here":   {label: "<b>20 s · 2.0 cores · 512 MB</b><br>go test ./...<br>30 Dec 09:15 · passed", shown: 1},
		"on the PC":            {change: func(r *history.Run) { r.Host, r.Worktree = "some-host", "fix" }, label: "<b>20 s · 2.0 cores · 512 MB</b><br>go test ./...<br>30 Dec 09:15 · PC · fix · passed", shown: 1},
		"long and large":       {change: func(r *history.Run) { r.RunMS, r.PeakMemBytes = 5400000, 3<<30 }, label: "<b>1.5 h · 0.0 cores · 3.0 GB</b><br>go test ./...<br>30 Dec 09:15 · passed", shown: 1},
		"markup in a command":  {change: func(r *history.Run) { r.Command = "a <b> & c" }, label: "<b>20 s · 2.0 cores · 512 MB</b><br>a &lt;b&gt; &amp; c<br>30 Dec 09:15 · passed", shown: 1},
		"no processor time":    {change: func(r *history.Run) { r.UserCPUMS, r.SysCPUMS = 0, 0 }},
		"no memory":            {change: func(r *history.Run) { r.PeakMemBytes = 0 }},
		"gave up":              {change: func(r *history.Run) { r.RunMS = 0 }},
		"over in a moment":     {change: func(r *history.Run) { r.RunMS = 99 }},
		"less than 10 MB used": {change: func(r *history.Run) { r.PeakMemBytes = 9 << 20 }},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := draw.Biggest([]history.Run{job("app", "go test ./...", tc.change)}, draw.Kinds{})
			if len(got) != 1 || got[0].Jobs != 1 || len(got[0].Points) != tc.shown {
				t.Fatalf("projects = %+v, want %d points", got, tc.shown)
			}
			if tc.shown == 1 && got[0].Points[0].Label != tc.label {
				t.Errorf("label = %q, want %q", got[0].Points[0].Label, tc.label)
			}
		})
	}
}

func TestLongCommandsWrap(t *testing.T) {
	t.Parallel()
	got := draw.Biggest([]history.Run{job("app", "go test "+strings.Repeat("é", 400), nil)}, draw.Kinds{})[0].Points[0].Label
	lines := strings.Split(got, "<br>")
	if len(lines) != 5 || len([]rune(lines[1])) != 60 || !strings.HasSuffix(lines[3], "…") {
		t.Errorf("label = %q", got)
	}
}

func TestBiggest(t *testing.T) {
	t.Parallel()
	var runs []history.Run
	for i, project := range []string{"six", "five", "four", "three", "two", "one"} {
		for n := range 6 - i {
			runs = append(runs, job(project, "make check", func(r *history.Run) { r.Host, r.JobID = "EC2", fmt.Sprint(project, n) }))
		}
	}
	runs = append(runs, runs[0], runs[1])
	var got []string
	for _, p := range draw.Biggest(runs, draw.Kinds{}) {
		got = append(got, fmt.Sprint(p.Name, p.Jobs))
	}
	if want := "six6 five5 four4 three3 two2"; strings.Join(got, " ") != want {
		t.Errorf("projects = %v, want %s", got, want)
	}
}

func TestPage(t *testing.T) {
	t.Parallel()
	projects := draw.Biggest([]history.Run{
		job("app", "echo </script><script>alert(1)</script>", nil),
		job("app", "go test ./...", func(r *history.Run) { r.RunMS = 60000 }),
		job("app", "go test ./a", nil),
		job("<img src=x>", "go vet ./...", nil),
	}, draw.Kinds{})
	var out bytes.Buffer
	if err := draw.Page(&out, projects); err != nil {
		t.Fatal(err)
	}
	page := out.String()
	for _, want := range []string{"plotly.js (gl3d", "3 of 3 jobs", "30 December 2026", "&lt;img src=x&gt;", "<td>Tests</td><td>2</td><td>40 s</td>"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, bad := range []string{"<script>alert(1)", "<img src=x>", "ZgotmplZ"} {
		if strings.Contains(page, bad) {
			t.Errorf("the page has %q", bad)
		}
	}
}
