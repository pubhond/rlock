package dashboard_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/dashboard"
	"github.com/pubhond/rlock/dashboard/dashtest"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/remote"
)

func server(t *testing.T) http.Handler {
	t.Helper()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	store := history.Store{Dir: t.TempDir(), Now: func() time.Time { return now }}
	for _, r := range []history.Run{
		{Start: now.Add(-time.Hour), Project: "acme", Command: "cd api && go test ./...", Outcome: history.OK, RunMS: 5000},
		{Start: now.AddDate(0, 0, -10), Project: "shop", Command: "make ui-e2e", Outcome: history.Failed, RunMS: 90000},
	} {
		if err := store.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	return dashtest.SignedIn(t, dashboard.Server{Store: store, LockRoot: t.TempDir(), Now: func() time.Time { return now }})
}

func TestRunsEndpoint(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		query     string
		wantCode  int
		wantKinds []string
	}{
		"default is 30 days":   {query: "", wantCode: http.StatusOK, wantKinds: []string{"make ui-e2e", "go test"}},
		"one day":              {query: "?days=1", wantCode: http.StatusOK, wantKinds: []string{"go test"}},
		"bad days is rejected": {query: "?days=-3", wantCode: http.StatusBadRequest},
		"ended just now":       {query: "?ended_within=1h", wantCode: http.StatusOK, wantKinds: []string{"go test"}},
		"ended too long ago":   {query: "?ended_within=59m", wantCode: http.StatusOK},
		"bad ended_within":     {query: "?ended_within=lately", wantCode: http.StatusBadRequest},
		"negative window":      {query: "?ended_within=-1h", wantCode: http.StatusBadRequest},
	}
	h := server(t)
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:7373/api/runs"+tc.query, nil))
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantCode, rec.Body)
			}
			if tc.wantCode != http.StatusOK {
				return
			}
			var runs []dashboard.Run
			if err := json.Unmarshal(rec.Body.Bytes(), &runs); err != nil {
				t.Fatal(err)
			}
			var kinds []string
			for _, r := range runs {
				kinds = append(kinds, r.Kind)
			}
			if strings.Join(kinds, ",") != strings.Join(tc.wantKinds, ",") {
				t.Errorf("kinds = %v, want %v", kinds, tc.wantKinds)
			}
		})
	}
}

func TestRunLog(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "atlas")
	saved := filepath.Join(root, ".rlock-artifacts", "1234", "run.log")
	if err := os.MkdirAll(filepath.Dir(saved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(saved, []byte("FAIL"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	tests := map[string]struct {
		run  history.Run
		want string
	}{
		"a failed PC job":            {run: history.Run{Cwd: root, Host: "pc", JobID: "1234", Outcome: history.Failed}, want: saved},
		"a folder in the project":    {run: history.Run{Cwd: filepath.Join(root, "api", "store"), Host: "pc", JobID: "1234", Outcome: history.Unknown}, want: saved},
		"a passed job saves none":    {run: history.Run{Cwd: root, Host: "pc", JobID: "1234", Outcome: history.OK}},
		"the file is gone":           {run: history.Run{Cwd: root, Host: "pc", JobID: "5678", Outcome: history.Failed}},
		"a job on this machine":      {run: history.Run{Cwd: root, Outcome: history.Failed}},
		"a folder outside a project": {run: history.Run{Cwd: t.TempDir(), Host: "pc", JobID: "1234", Outcome: history.Failed}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.run.Start, tc.run.Project, tc.run.Command = now.Add(-time.Hour), "atlas", "go test ./..."
			store := history.Store{Dir: t.TempDir(), Now: func() time.Time { return now }}
			if err := store.Append(tc.run); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			h := dashtest.SignedIn(t, dashboard.Server{Store: store, LockRoot: t.TempDir(), Now: func() time.Time { return now }})
			h.ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:7373/api/runs", nil))
			var runs []dashboard.Run
			if err := json.Unmarshal(rec.Body.Bytes(), &runs); err != nil {
				t.Fatal(err)
			}
			if len(runs) != 1 || runs[0].Log != tc.want {
				t.Errorf("runs = %+v, want one with log %q", runs, tc.want)
			}
		})
	}
}

func TestWorkerStatus(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *switched-off*) exit 255 ;; esac\necho '[{\"resource\":\"heavy\"}]'\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	tests := map[string]struct {
		host        string
		closed      bool
		wantOffline bool
	}{
		"the PC answers":                       {host: "pc"},
		"the PC does not answer":               {host: "switched-off", wantOffline: true},
		"an earlier page closed while waiting": {host: "pc", closed: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			config := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(filepath.Join(filepath.Dir(config), "remote.json"), []byte(`{"host":"`+tc.host+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
			h := dashtest.SignedIn(t, dashboard.Server{LockRoot: t.TempDir(), GlobalConfig: config, Now: func() time.Time { return now }})
			ask := func(ctx context.Context) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:7373/api/worker", nil))
				return rec
			}
			if tc.closed {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				ask(ctx)
			}
			var got remote.WorkerStatus
			if err := json.Unmarshal(ask(t.Context()).Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Host != tc.host || got.Offline != tc.wantOffline {
				t.Errorf("worker = %+v, want host %q and offline %t", got, tc.host, tc.wantOffline)
			}
		})
	}
}

func TestDatasets(t *testing.T) {
	bin, home := t.TempDir(), t.TempDir()
	script := "#!/bin/sh\n[ -e \"$HOME/off\" ] && exit 255\necho '{\"folder\":\"/d\",\"datasets\":[{\"name\":\"a-set\",\"disk_bytes\":7}]}'\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	config := filepath.Join(home, "config.json")
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.Local)
	h := dashtest.SignedIn(t, dashboard.Server{LockRoot: t.TempDir(), GlobalConfig: config, Now: func() time.Time { return now }})
	ask := func() remote.LibraryReport {
		now = now.Add(2 * time.Minute)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:7373/api/datasets", nil))
		var got remote.LibraryReport
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := ask(); !got.Off || got.Folder != "" || got.Error != "" {
		t.Errorf("with datasets off = %+v, want only that", got)
	}
	if err := os.WriteFile(config, []byte(`{"features":{"datasets":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ask(); got.Off || got.Folder != "" || got.Error != "" {
		t.Errorf("without a PC = %+v, want nothing", got)
	}
	if err := os.WriteFile(filepath.Join(home, "remote.json"), []byte(`{"host":"pc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ask(); got.Host != "pc" || len(got.Datasets) != 1 || got.Datasets[0].DiskBytes != 7 || got.Error != "" {
		t.Errorf("with a library = %+v", got)
	}
	if err := os.WriteFile(filepath.Join(home, "off"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ask(); len(got.Datasets) != 1 || got.Error == "" {
		t.Errorf("after the PC went away = %+v, want the last list and an error", got)
	}
}

func TestHostCheck(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		url  string
		want int
	}{
		"loopback ip":     {url: "http://127.0.0.1:7373/", want: http.StatusOK},
		"localhost":       {url: "http://localhost:7373/api/status", want: http.StatusOK},
		"ipv6 loopback":   {url: "http://[::1]:7373/api/status", want: http.StatusOK},
		"r.lock":          {url: "http://r.lock:7373/", want: http.StatusOK},
		"rebinding host":  {url: "http://evil.example:7373/api/runs", want: http.StatusForbidden},
		"lan address":     {url: "http://192.168.1.5:7373/", want: http.StatusForbidden},
		"unknown path404": {url: "http://127.0.0.1:7373/nope", want: http.StatusNotFound},
	}
	h := server(t)
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", tc.url, nil))
			if rec.Code != tc.want {
				t.Errorf("GET %s = %d, want %d", tc.url, rec.Code, tc.want)
			}
		})
	}
}

func TestAnswersStateTheirLength(t *testing.T) {
	t.Parallel()
	h := server(t)
	for _, path := range []string{"runs?days=30", "status", "worker", "datasets", "advice", "waiting", "hours"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:7373/api/"+path, nil))
			if got, want := rec.Header().Get("Content-Length"), strconv.Itoa(rec.Body.Len()); got != want || rec.Code != http.StatusOK {
				t.Errorf("GET /api/%s = %d with length %q, want 200 with %q", path, rec.Code, got, want)
			}
		})
	}
}

func TestIndexServesPage(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	server(t).ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:7373/", nil))
	if !strings.Contains(rec.Body.String(), "<title>rlock dashboard</title>") {
		t.Errorf("index body does not contain the page title")
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
}

func TestStatusIsEmptyListNotNull(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	server(t).ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:7373/api/status", nil))
	if got := strings.TrimSpace(rec.Body.String()); got != "[]" {
		t.Errorf("status body = %s, want []", got)
	}
}

func TestAdviceEndpoint(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ config, unit string }{
		"usual limits":         {config: `{}`, unit: "light"},
		"limits of the config": {config: `{"fast_lane_limits":{"seconds":2}}`, unit: "heavy"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			global := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(global, []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
			store := history.Store{Dir: t.TempDir(), Now: func() time.Time { return now }}
			for i := range 6 {
				for _, cmd := range []string{"go test ./internal/report/...", "make ui-e2e"} {
					r := history.Run{Start: now.Add(-time.Duration(i+1) * time.Hour), Project: "acme", Cwd: t.TempDir(), Command: cmd, Outcome: history.OK, RunMS: 3000, UserCPUMS: 1500, PeakMemBytes: 200 << 20}
					if err := store.Append(r); err != nil {
						t.Fatal(err)
					}
				}
			}
			h := dashtest.SignedIn(t, dashboard.Server{Store: store, LockRoot: t.TempDir(), GlobalConfig: global, Now: func() time.Time { return now }})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:7373/api/advice", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}
			var got []dashboard.Advice
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"go test ./internal/report/...": tc.unit, "make ui-e2e": "exclusive"}
			if len(got) != len(want) {
				t.Fatalf("advice = %+v, want %d entries", got, len(want))
			}
			for _, a := range got {
				if a.Status != want[a.Command] {
					t.Errorf("%s: status = %s (%s), want %s", a.Command, a.Status, a.Reason, want[a.Command])
				}
			}
		})
	}
}

func TestScriptRunsGroupBySteps(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	store := history.Store{Dir: t.TempDir(), Now: func() time.Time { return now }}
	for _, r := range []history.Run{
		{Start: now.Add(-2 * time.Hour), Project: "acme-app", Command: "bash /tmp/checks2.sh", Script: "/tmp/checks2.sh", Steps: []string{"go test [integration]", "vitest"}, Outcome: history.OK},
		{Start: now.Add(-time.Hour), Project: "acme-app", Command: "bash /tmp/42-checks-red.sh", Script: "/tmp/42-checks-red.sh", Steps: []string{"go test [integration]", "vitest"}, Outcome: history.OK},
		{Start: now.Add(-time.Minute), Project: "acme-app", Command: "cd web && npx vitest run", Outcome: history.OK},
	} {
		if err := store.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	h := dashtest.SignedIn(t, dashboard.Server{Store: store, LockRoot: t.TempDir(), Now: func() time.Time { return now }})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:7373/api/runs", nil))
	var runs []dashboard.Run
	if err := json.Unmarshal(rec.Body.Bytes(), &runs); err != nil {
		t.Fatal(err)
	}
	want := []string{"go test [integration] + vitest", "go test [integration] + vitest", "vitest"}
	for i, r := range runs {
		if r.Kind != want[i] {
			t.Errorf("run %d kind = %q, want %q", i, r.Kind, want[i])
		}
	}
	if len(runs[2].Steps) != 1 || runs[2].Steps[0] != "vitest" {
		t.Errorf("steps of plain command = %q, want [vitest]", runs[2].Steps)
	}
}

func TestComparisonDirectories(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, tc := range map[string]struct{ cwd, worktree, want string }{
		"main checkout":         {"/code/demo/api", "", "api"},
		"linked worktree":       {"/tmp/agent42/api", "agent42", "api"},
		"worktree root":         {"/code/demo/.worktrees/agent42", "agent42", "."},
		"project root":          {"/code/demo", "", "."},
		"other directory":       {"/code/demo/web", "", "web"},
		"unrecognised checkout": {"/private/tmp/unknown/api", "", "/private/tmp/unknown/api"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := history.Store{Dir: t.TempDir(), Now: func() time.Time { return now }}
			r := history.Run{Start: now, Project: "demo", Worktree: tc.worktree, Cwd: tc.cwd, Command: "go test ./...", Outcome: history.OK}
			if err := store.Append(r); err != nil {
				t.Fatal(err)
			}
			h := dashtest.SignedIn(t, dashboard.Server{Store: store, LockRoot: t.TempDir(), Now: func() time.Time { return now }})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:7373/api/runs", nil))
			var runs []dashboard.Run
			if err := json.Unmarshal(w.Body.Bytes(), &runs); err != nil {
				t.Fatal(err)
			}
			if len(runs) != 1 || runs[0].Directory != tc.want {
				t.Errorf("runs=%+v, want directory %q", runs, tc.want)
			}
		})
	}
}

func TestConfiguredHost(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, []byte(`{"dashboard_hosts":["box.lan"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h := dashtest.SignedIn(t, dashboard.Server{LockRoot: t.TempDir(), GlobalConfig: config})
	for host, want := range map[string]int{"box.lan:7373": http.StatusOK, "localhost:7373": http.StatusOK, "other.lan:7373": http.StatusForbidden} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "http://"+host+"/api/status", nil))
		if rec.Code != want {
			t.Errorf("%s = %d, want %d", host, rec.Code, want)
		}
	}
}

func TestEC2History(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "ec2.json")
	if err := os.WriteFile(config, []byte(`{"profile":"test","region":"us-east-1","account":"012345678901","instance":"i-12345678","hourly_usd":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"aws": `#!/bin/sh
case "$*" in
  *get-caller-identity*) echo '{"Account":"012345678901"}' ;;
  *describe-instances*) echo '{"InstanceId":"i-12345678","InstanceLifecycle":"spot","InstanceType":"test","Placement":{"AvailabilityZone":"us-east-1a"},"State":{"Name":"running"},"PublicIpAddress":"192.0.2.1"}' ;;
  *) exit 1 ;;
esac
`,
		"ssh": `#!/bin/sh
cat >/dev/null
echo '{"uptime":1800,"jobs":[
{"batch":"a","part":"one","project":"p","worktree":"tree","queued":1700000000,"started":1700000002,"seconds":3,"code":0},
{"batch":"a","part":"two","project":"p","queued":1700000000,"started":1700000000,"seconds":2,"code":130},
{"batch":"a","part":"three","project":"p","queued":1700000000,"started":0,"ended":1700000005,"code":75},
{"batch":"a","part":"four","project":"p","queued":1700000000,"started":1700000002,"code":null}
]}'
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	now := func() time.Time { return time.Unix(1700000600, 0) }
	store := history.Store{Dir: filepath.Join(dir, "history"), Now: now}
	srv := dashboard.Server{GlobalConfig: filepath.Join(dir, "config.json"), Store: store, Now: now, KeyFile: filepath.Join(dir, dashboard.KeyName)}
	get := func(path string) string {
		rec := httptest.NewRecorder()
		// A new handler each time has not kept the last answer of the worker.
		dashtest.SignedIn(t, srv).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "http://localhost/api/"+path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	for range 2 {
		body := get("ec2")
		if !strings.Contains(body, `"market":"spot"`) || !strings.Contains(body, `"spend":0.5`) || strings.Contains(body, "192.0.2.1") {
			t.Fatalf("status = %s", body)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "aws"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if body := get("ec2"); !strings.Contains(body, `"state":"unavailable"`) {
		t.Fatalf("status = %s", body)
	}
	var runs []dashboard.Run
	if err := json.Unmarshal([]byte(get("runs")), &runs); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 || runs[0].JobID != "a-one" || runs[0].WaitMS != 2000 || runs[1].Outcome != history.Interrupted || runs[2].Outcome != history.GaveUp || runs[2].WaitMS != 5000 {
		t.Fatalf("runs = %+v", runs)
	}
	if runs[0].Worktree != "tree" || runs[1].Worktree != "" {
		t.Errorf("worktrees = %q, %q", runs[0].Worktree, runs[1].Worktree)
	}
	if body := get("waiting?host=EC2"); !strings.Contains(body, `"waited_ms":7000`) {
		t.Errorf("waiting = %s", body)
	}
	if body := get("hours?host=EC2"); !strings.Contains(body, `"wait_ms":7000`) {
		t.Errorf("hours = %s", body)
	}
	moved := history.Run{Host: "EC2", JobID: "a-one", Project: "p", Worktree: "w", Start: time.Unix(1700000000, 0), WaitMS: 9000, RunMS: 4000, Outcome: history.OK}
	if err := store.Append(moved); err != nil {
		t.Fatal(err)
	}
	runs = nil
	if err := json.Unmarshal([]byte(get("runs")), &runs); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 || slices.ContainsFunc(runs, func(r dashboard.Run) bool { return r.JobID == moved.JobID && r.Worktree != moved.Worktree }) {
		t.Errorf("a job that moved from here is not shown once, as recorded here: %+v", runs)
	}
	if local, err := store.Since(time.Time{}); err != nil || len(local) != 1 {
		t.Errorf("local history = %v, %v", local, err)
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(store.Dir); err != nil {
		t.Fatal(err)
	}
	if body := get("runs"); body != "[]" {
		t.Errorf("without configuration = %s", body)
	}
}

func TestEC2StatusOutlastsAFailedCheck(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	works := `#!/bin/sh
case "$*" in
  *get-caller-identity*) echo '{"Account":"012345678901"}' ;;
  *describe-instances*) echo '{"InstanceId":"i-12345678","InstanceLifecycle":"spot","State":{"Name":"running"},"PublicIpAddress":"192.0.2.1"}' ;;
  *) exit 1 ;;
esac
`
	write("ec2.json", `{"profile":"test","region":"us-east-1","account":"012345678901","instance":"i-12345678","hourly_usd":1}`)
	write("aws", works)
	write("ssh", "#!/bin/sh\ncat >/dev/null\necho '{\"running\":1}'\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	now := time.Unix(1700000600, 0)
	h := dashtest.SignedIn(t, dashboard.Server{GlobalConfig: filepath.Join(dir, "config.json"), Now: func() time.Time { return now }})
	expect := func(ctx context.Context, when, want string) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, "GET", "http://localhost/api/ec2", nil))
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: status = %s, want %s", when, rec.Body, want)
		}
	}
	running, unavailable := `"state":"running"`, `"state":"unavailable"`
	closed, closePage := context.WithCancel(t.Context())
	closePage()
	expect(closed, "a page that was closed", running)
	write("ssh", "#!/bin/sh\ncat >/dev/null\necho '{\"running\":2}'\n")
	now = now.Add(4 * time.Second)
	expect(t.Context(), "within five seconds", `"running":1`)
	now = now.Add(time.Second)
	expect(t.Context(), "after five seconds", `"running":2`)
	write("aws", "#!/bin/sh\nexit 1\n")
	now = now.Add(21 * time.Second)
	expect(t.Context(), "one failed check", running)
	now = now.Add(100 * time.Second)
	expect(t.Context(), "failures for two minutes", unavailable)
	write("aws", works)
	now = now.Add(21 * time.Second)
	expect(t.Context(), "it answers again", running)
	if err := os.Remove(filepath.Join(dir, "ec2.json")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(21 * time.Second)
	expect(t.Context(), "the worker was removed", "null")
}

// The page of the core knows no extension: what one shows comes from its own script.
func TestThePageNamesNoExtension(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	server(t).ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:7373/", nil))
	if page := strings.ToLower(rec.Body.String()); strings.Contains(page, "catalog") {
		t.Error("the page mentions the catalog, which is an extension")
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "http://127.0.0.1:7373/api/ext/catalog/entries", nil)
	server(t).ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("a request of an extension that is not there = %d, want %d", rec.Code, http.StatusNotFound)
	}
}
