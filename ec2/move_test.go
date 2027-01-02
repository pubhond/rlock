package ec2_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/ec2"
	"github.com/pubhond/rlock/remote"
)

type crossing struct {
	*fakeWorld
	repo   string
	worker *ec2.Worker
	carry  *remote.Carry
}

func newCrossing(t *testing.T, changes map[string]any) *crossing {
	t.Helper()
	w := newWorld(t, map[string]any{"status": map[string]any{"slots": 24, "cores": 32, "memory_mb": 65536, "carries": true}})
	x := &crossing{fakeWorld: w, repo: newRepo(t)}
	writeFiles(t, x.repo, map[string]string{"a.txt": "one"})
	remotes, err := json.Marshal(map[string]any{"host": "pc", "projects": map[string]any{x.repo: map[string]any{}}})
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, w.dir, map[string]string{
		"config/remote.json":        string(remotes),
		"config/ec2-adhoc.json":     strings.Replace(testSettings, "/p", x.repo, 1),
		"results/main/run.log":      "",
		"results/main/changes.json": `{"Changed":[],"Deleted":[],"omitted":""}`,
		"results/main/.keep":        "",
		"bin/rsync": `#!/bin/sh
for arg; do from=$to; to=$arg; done
case "$to" in
 --version) ;;
 rlock@*) test -z "$(cat "$FAKE_AWS/no-upload" 2>/dev/null)";;
 *) cp -R "$FAKE_AWS/results/." "$to";;
esac
`,
	})
	w.up()
	w.set(map[string]any{"log": []string{}})
	w.set(changes)
	w.now = time.Now()
	x.now = w.now
	until := w.now.Add(5 * time.Hour)
	path := filepath.Join(w.dir, "config", "ec2.json")
	var config map[string]any
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	config["adhoc"] = map[string]any{"launched": w.now, "until": until}
	if data, err = json.Marshal(config); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, w.dir, map[string]string{"config/ec2.json": string(data)})
	var ok bool
	if x.worker, ok = ec2.Running(w.manager.Global, w.now); !ok {
		t.Fatal("no worker is running")
	}
	x.worker.Retry = 10 * time.Millisecond
	x.worker.Settle = 100 * time.Millisecond
	var why string
	x.carry, why, err = remote.NewCarry(filepath.Join(w.dir, "config", "remote.json"), x.repo, []string{"make", "check"}, x.worker.Approves)
	if err != nil || why != "" {
		t.Fatal(why, err)
	}
	return x
}

func (x *crossing) send(ctx context.Context) (*ec2.Sent, error) {
	return x.worker.Send(ctx, ec2.Move{Carry: x.carry, Need: ec2.Need{Cores: 4, MemoryMB: 8192, Ports: true}, Command: "make check", Project: "app", Worktree: "feature"})
}

func (x *crossing) sent() []string {
	var jobs []string
	for key := range x.raw()["jobs"].(map[string]any) {
		jobs = append(jobs, key)
	}
	return jobs
}

func (x *crossing) called(prefix string) int { return x.cloud().calls(prefix) }

func TestRunning(t *testing.T) {
	w := newWorld(t, nil)
	if _, ok := ec2.Running(w.manager.Global, w.now); ok {
		t.Error("running before up")
	}
	w.up()
	for name, tc := range map[string]struct {
		at    time.Duration
		phase string
		want  bool
	}{
		"ready":           {phase: "ready", want: true},
		"being removed":   {phase: "draining"},
		"last 30 minutes": {phase: "ready", at: 5*time.Hour + 31*time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(w.dir, "config", "ec2", "adhoc.json")
			var state map[string]any
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &state); err != nil {
				t.Fatal(err)
			}
			state["phase"] = tc.phase
			if data, err = json.Marshal(state); err != nil {
				t.Fatal(err)
			}
			writeFiles(t, w.dir, map[string]string{"config/ec2/adhoc.json": string(data)})
			if _, ok := ec2.Running(w.manager.Global, w.now.Add(tc.at)); ok != tc.want {
				t.Errorf("Running = %v, want %v", ok, tc.want)
			}
		})
	}
}

func TestNothingMovesWithAnOldRsync(t *testing.T) {
	x := newCrossing(t, nil)
	writeFiles(t, x.dir, map[string]string{"bin/rsync": "#!/bin/sh\necho 'rsync  version 3.2.7  protocol version 31'\n"})
	_, err := x.send(t.Context())
	if !errors.Is(err, ec2.ErrStays) || !strings.Contains(err.Error(), "rsync") {
		t.Errorf("err = %v", err)
	}
	if n := x.called("ssh begin"); n != 0 {
		t.Errorf("%d jobs were announced to the worker", n)
	}
}

func TestRunningIgnoresAPool(t *testing.T) {
	dir, _, _ := workerHome(t, strings.Replace(adhocWorker, `,"adhoc":{"launched":"2026-12-31T08:00:00Z","until":"2099-12-31T14:00:00Z"}`, "", 1))
	if _, ok := ec2.Running(filepath.Join(dir, "config.json"), time.Now()); ok {
		t.Error("a worker of a pool takes jobs from the Mac")
	}
}

func TestRoomAndTools(t *testing.T) {
	x := newCrossing(t, map[string]any{"tools": []string{"go", "npm"}})
	room, err := x.worker.Room(t.Context())
	if err != nil || !room.Carries || room.Cores != 32 || room.Slots != 24 {
		t.Errorf("room = %+v, %v", room, err)
	}
	lacks, err := x.worker.Lacks(t.Context(), []string{"go", "buf", "npm", "atlas"})
	if err != nil || !slices.Equal(lacks, []string{"buf", "atlas"}) {
		t.Errorf("lacks = %q, %v", lacks, err)
	}
	if n := x.called("aws") + x.called("sts") + x.called("ec2"); n != 0 {
		t.Errorf("%d calls to AWS: %q", n, x.cloud().Log)
	}
}

func TestSendStays(t *testing.T) {
	for name, tc := range map[string]struct {
		world    map[string]any
		noUpload bool
		held     bool
	}{
		"turned away":            {world: map[string]any{"fail": map[string]string{"ssh begin": "refused: being removed"}}},
		"upload fails":           {noUpload: true},
		"submission turned away": {world: map[string]any{"fail": map[string]string{"ssh submit": "refused: being removed"}}},
		"submission fails":       {world: map[string]any{"fail": map[string]string{"ssh submit": "broken"}}},
		"the answer is lost":     {world: map[string]any{"lose_answer": true}, held: true},
		"no answer at all":       {world: map[string]any{"fail": map[string]string{"ssh submit": "broken", "ssh withdraw": "broken"}}},
	} {
		t.Run(name, func(t *testing.T) {
			x := newCrossing(t, tc.world)
			if tc.noUpload {
				writeFiles(t, x.dir, map[string]string{"no-upload": "yes"})
			}
			sent, err := x.send(t.Context())
			if sent != nil || !errors.Is(err, ec2.ErrStays) {
				t.Fatalf("send = %v, %v, want ErrStays", sent, err)
			}
			if records := ec2.Records(x.manager.Global); len(records) != 0 {
				t.Errorf("records = %+v", records)
			}
			for _, job := range x.raw()["jobs"].(map[string]any) {
				if job := job.(map[string]any); job["withdrawn"] != true && job["code"] == nil {
					t.Errorf("still there: %v", job)
				}
			}
			if tc.held && x.called("ssh withdraw") == 0 {
				t.Error("the job was not withdrawn")
			}
		})
	}
}

func TestSendDescribesTheJob(t *testing.T) {
	x := newCrossing(t, map[string]any{"jobs": map[string]any{}})
	sent, err := x.send(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sent.Close()
	keys := x.sent()
	if len(keys) != 1 {
		t.Fatalf("jobs = %q", keys)
	}
	data, err := json.Marshal(x.raw()["jobs"].(map[string]any)[keys[0]].(map[string]any)["sent"])
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Carried  bool
		Args     []string
		Cwd      string
		Cores    int
		Memory   int `json:"memory_mb"`
		Resource string
		Parts    []string
		Project  string
		Worktree string
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Carried || !slices.Equal(got.Args, []string{"make", "check"}) || got.Cwd != "src" || got.Cores != 4 || got.Memory != 8192 || got.Resource != "host-ports" || !slices.Equal(got.Parts, []string{"main"}) || got.Project != "app" || got.Worktree != "feature" {
		t.Errorf("job = %s", data)
	}
	records := ec2.Records(x.manager.Global)
	if len(records) != 1 || !records[0].Moved || records[0].Command != "make check" || records[0].Root != x.repo {
		t.Errorf("records = %+v", records)
	}
}

func TestJobsTakePackagesAlong(t *testing.T) {
	for name, send := range map[string]func(*crossing) error{
		"moved": func(x *crossing) error {
			carry, why, err := remote.NewCarry(filepath.Join(x.dir, "config", "remote.json"), x.repo, []string{"go", "test", "./..."}, x.worker.Approves)
			if err != nil || why != "" {
				return errors.Join(err, errors.New(why))
			}
			x.carry = carry
			sent, err := x.send(t.Context())
			if err == nil {
				sent.Close()
			}
			return err
		},
		"sent": func(x *crossing) error {
			_, err := x.worker.Run(t.Context(), x.repo, []string{"go", "test", "./..."}, ec2.Options{Wait: time.Hour, Detach: true})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newCrossing(t, map[string]any{"jobs": map[string]any{}})
			cache, wheels := t.TempDir(), t.TempDir()
			t.Setenv("GOMODCACHE", cache)
			t.Setenv("GOPRIVATE", "example.com/ours")
			writeFiles(t, cache, map[string]string{"cache/download/example.com/ours/lib/@v/v1.0.0.zip": "zip"})
			writeFiles(t, wheels, map[string]string{"a.whl": "wheel"})
			writeFiles(t, x.repo, map[string]string{"go.mod": "module app\n\ngo 1.26\n\nrequire example.com/ours/lib v1.0.0\n"})
			settings, err := json.Marshal(map[string]any{"projects": map[string]any{x.repo: map[string]any{
				"send_go_modules": []string{"example.com/ours"}, "send_folders": map[string]string{"PIP_FIND_LINKS": wheels},
			}}})
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, x.dir, map[string]string{"config/remote.json": string(settings)})
			if err := send(x); err != nil {
				t.Fatal(err)
			}
			keys := x.sent()
			if len(keys) != 1 {
				t.Fatalf("jobs = %q", keys)
			}
			job := x.raw()["jobs"].(map[string]any)[keys[0]].(map[string]any)["sent"].(map[string]any)
			env, _ := job["env"].(map[string]any)
			at := "/home/rlock/queue/jobs/" + keys[0] + "/root/rlock-packages/"
			if env["GOPROXY"] != "file://"+at+"go-modules,https://proxy.golang.org,direct" || env["GONOSUMDB"] != "example.com/ours" || env["PIP_FIND_LINKS"] != at+"PIP_FIND_LINKS" {
				t.Errorf("env = %v", env)
			}
			noted, err := os.ReadFile(filepath.Join(x.dir, "config", "ec2", x.worker.Instance+".modules"))
			if err != nil || string(noted) != "example.com/ours/lib@v1.0.0\n" {
				t.Errorf("noted modules = %q, %v", noted, err)
			}
		})
	}
}

type step = map[string]any

func TestAttend(t *testing.T) {
	const (
		neverRan = `{"code":%d,"seconds":0}`
		ran      = `{"code":%d,"seconds":2.5}`
	)
	for name, tc := range map[string]struct {
		follow []step
		world  map[string]any
		code   any
		result string
		want   int
		back   bool
		out    string
	}{
		"passes":                     {follow: []step{{"text": "one\ntwo\n"}}, code: 0, out: "one\ntwo\n"},
		"fails":                      {follow: []step{{"text": "one\n"}}, code: 3, want: 3, out: "one\n"},
		"the connection drops":       {follow: []step{{"text": "one\ntw", "exit": 255}, {"text": "one\ntwo\nthree\n"}}, code: 0, out: "one\ntwo\nthree\n"},
		"the worker goes away":       {follow: []step{{"text": "one\n", "exit": 255, "terminate": true}}, code: 0, back: true, out: "one\n"},
		"the command ends with 127":  {follow: []step{{"text": "not found\n"}}, code: 127, result: ran, want: 127, out: "not found\n"},
		"the command ends with 125":  {follow: []step{{"text": ""}}, code: 125, result: ran, want: 125},
		"the command ends with 75":   {follow: []step{{"text": ""}}, code: 75, result: ran, want: 75},
		"nothing says what happened": {follow: []step{{"text": ""}}, code: 125, want: 125},
		"the command is not there":   {follow: []step{{"text": ""}}, code: 125, result: neverRan, back: true},
		"it is too large for it":     {follow: []step{{"text": ""}}, code: 2, result: neverRan, back: true},
		"it never got its turn":      {follow: []step{{"text": ""}}, code: 75, result: neverRan, back: true},
		"cancelled by its ID":        {follow: []step{{"text": ""}}, code: 130, result: neverRan, want: 130},
		"cancelled by down":          {follow: []step{{"text": ""}}, code: 130, world: map[string]any{"status": map[string]any{"carries": true, "draining": true}}, back: true},
	} {
		t.Run(name, func(t *testing.T) {
			x := newCrossing(t, map[string]any{"follow": tc.follow, "test_code": tc.code})
			if tc.result != "" {
				writeFiles(t, x.dir, map[string]string{"results/main/result.json": fmt.Sprintf(tc.result, tc.code)})
			}
			sent, err := x.send(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer sent.Close()
			x.set(tc.world)
			var out bytes.Buffer
			code, err := sent.Attend(t.Context(), &out)
			if errors.Is(err, ec2.ErrBack) != tc.back || !tc.back && (err != nil || code != tc.want) {
				t.Errorf("attend = %d, %v, want %d, back %v", code, err, tc.want, tc.back)
			}
			if out.String() != tc.out {
				t.Errorf("output = %q, want %q", out.String(), tc.out)
			}
			records := ec2.Records(x.manager.Global)
			if tc.back && len(records) != 0 {
				t.Errorf("a job that comes back is still listed: %+v", records)
			}
			if !tc.back {
				if saved, _, ok := records[0].Collected(); !ok || saved != tc.want {
					t.Errorf("collected = %d, %v", saved, ok)
				}
			}
		})
	}
}

func TestAttendBringsFilesBack(t *testing.T) {
	x := newCrossing(t, map[string]any{"follow": []step{{"text": "done\n"}}})
	writeFiles(t, x.dir, map[string]string{
		"results/main/changes.json":       `{"Changed":["src/a.txt","src/new.txt","src/web/Agents.md","src/../escaped.txt"],"Deleted":[],"omitted":""}`,
		"results/main/returned/src/a.txt": "two", "results/main/returned/src/new.txt": "new",
		"results/main/returned/src/web/Agents.md": "theirs", "results/main/returned/escaped.txt": "x",
		"results/main/kept/src/CLAUDE.md": "x", "results/main/kept/src/.claude/settings.json": "x", "results/main/kept/src/fake.txt": "x", "results/done.json": "x", "results/CLAUDE.md": "x", "results/main/files/Claude.md": "x",
	})
	sent, err := x.send(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sent.Close()
	if code, err := sent.Attend(t.Context(), &bytes.Buffer{}); code != 0 || err != nil {
		t.Fatalf("attend = %d, %v", code, err)
	}
	for name, want := range map[string]string{"a.txt": "two", "new.txt": "new"} {
		if got, err := os.ReadFile(filepath.Join(x.repo, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
	for _, name := range []string{"web/Agents.md", "../escaped.txt"} {
		if _, err := os.Lstat(filepath.Join(x.repo, name)); !os.IsNotExist(err) {
			t.Errorf("%s came back: %v", name, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(ec2.ResultsDir(), sent.ID(), "main/kept/src/web/Agents.md.held")); err != nil || string(got) != "theirs" {
		t.Errorf("kept = %q, %v", got, err)
	}
	if got := heldNames(t, filepath.Join(ec2.ResultsDir(), sent.ID())); !slices.Equal(got, []string{"done.json", "main/changes.json", "main/files/Claude.md.held", "main/kept/src/web/Agents.md.held", "main/run.log"}) {
		t.Errorf("results = %q", got)
	}
	writeFiles(t, x.dir, map[string]string{"results/main/changes.json": `{"Changed":["src/web/Agents.md","src/gone.txt"],"Deleted":[]}`})
	broken, err := x.send(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer broken.Close()
	if code, err := broken.Attend(t.Context(), &bytes.Buffer{}); code != 0 || err == nil || !strings.Contains(err.Error(), "gone.txt") {
		t.Errorf("attend = %d, %v, want an error about gone.txt", code, err)
	}
	if got := heldNames(t, filepath.Join(ec2.ResultsDir(), broken.ID(), "main/returned")); !slices.Contains(got, "src/web/Agents.md.held") || slices.Contains(got, "src/web/Agents.md") {
		t.Errorf("left %q", got)
	}
	writeFiles(t, x.dir, map[string]string{"results/main/changes.json": `{"Changed":[],"Deleted":[],"omitted":"it changed 6000 files, too many to copy back"}`})
	again, err := x.send(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if code, err := again.Attend(t.Context(), &bytes.Buffer{}); code != 0 || err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("attend = %d, %v, want an error about too many files", code, err)
	}
}

func heldNames(t *testing.T, dir string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(at string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() != ".keep" {
			found = append(found, strings.TrimPrefix(at, dir+"/"))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestRemovalFetchesResults(t *testing.T) {
	x := newCrossing(t, map[string]any{"follow": []step{{"text": "done\n"}}, "test_code": 0})
	writeFiles(t, x.dir, map[string]string{
		"results/main/changes.json":            `{"Changed":["src/a.txt","src/CLAUDE.md"],"Deleted":[],"omitted":""}`,
		"results/main/returned/src/a.txt":      "two",
		"results/main/returned/src/CLAUDE.md":  "theirs",
		"results/main/kept/src/.mcp.json":      "x",
		"results/main/files/report/GEMINI.md":  "x",
		"results/main/files/report/index.html": "page",
	})
	sent, err := x.send(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sent.Close()
	if err := x.manager.Down(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(ec2.ResultsDir(), sent.ID())
	if got := heldNames(t, dir); !slices.Equal(got, []string{"done.json", "main/changes.json", "main/files/report/GEMINI.md.held", "main/files/report/index.html", "main/returned/src/CLAUDE.md.held", "main/returned/src/a.txt", "main/run.log"}) {
		t.Errorf("results = %q", got)
	}
	if code, err := sent.Attend(t.Context(), &bytes.Buffer{}); code != 0 || err != nil {
		t.Errorf("attend = %d, %v", code, err)
	}
	if got, err := os.ReadFile(filepath.Join(x.repo, "a.txt")); err != nil || string(got) != "two" {
		t.Errorf("a.txt = %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "main/kept/src/CLAUDE.md.held")); err != nil || string(got) != "theirs" {
		t.Errorf("kept = %q, %v", got, err)
	}
}

func TestAttendIsInterrupted(t *testing.T) {
	x := newCrossing(t, map[string]any{"follow": []step{{"text": "one\n", "sleep": 20}}})
	sent, err := x.send(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sent.Close()
	ctx, stop := context.WithCancel(t.Context())
	time.AfterFunc(300*time.Millisecond, stop)
	if _, err := sent.Attend(ctx, &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Errorf("attend = %v, want cancelled", err)
	}
	if x.called("ssh withdraw") != 1 {
		t.Errorf("not cancelled on the worker: %q", x.cloud().Log)
	}
}

func TestRemovalDoesNotReportMovedJobs(t *testing.T) {
	x := newCrossing(t, map[string]any{"jobs": map[string]any{}, "test_code": nil})
	sent, err := x.send(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sent.Close()
	if err := x.manager.Down(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if said := x.out.String() + strings.Join(x.notices, "\n"); strings.Contains(said, "lost") {
		t.Errorf("said %q", said)
	}
	if r := ec2.Records(x.manager.Global); len(r) != 1 || !r[0].Lost {
		t.Errorf("records = %+v", r)
	}
}

func TestAttendWhileSignedOut(t *testing.T) {
	for name, tc := range map[string]struct {
		problem, want string
		back          bool
	}{
		"signed out":        {problem: "Your session has expired", want: "To sign in: aws login --profile test", back: true},
		"signed out of SSO": {problem: ssoExpired, want: "To sign in: aws sso login --profile test", back: true},
		"no internet":       {problem: "Could not connect to the endpoint URL"},
	} {
		t.Run(name, func(t *testing.T) {
			x := newCrossing(t, map[string]any{"follow": []step{{"text": "one\n", "exit": 255}}})
			x.worker.Doubt = 200 * time.Millisecond
			sent, err := x.send(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer sent.Close()
			x.set(map[string]any{"fail": map[string]string{"describe-instances": tc.problem}})
			ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			said := capture(t, &os.Stderr, func() { _, err = sent.Attend(ctx, &bytes.Buffer{}) })
			if errors.Is(err, ec2.ErrBack) != tc.back || tc.back && !strings.HasSuffix(err.Error(), tc.want) {
				t.Errorf("attend = %v, want back %v and %q", err, tc.back, tc.want)
			}
			if !strings.Contains(said, "lost the connection") {
				t.Errorf("said %q", said)
			}
		})
	}
}
