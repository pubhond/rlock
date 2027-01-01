package remote_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pubhond/rlock/remote"
)

const (
	jobID      = "0123456789abcdef0123456789abcdef"
	otherJobID = "fedcba9876543210fedcba9876543210"
	day        = 24 * time.Hour
	fakeDocker = `#!/bin/sh
d=$(dirname "$0")
echo "$@" >> "$d/calls"
case "$1 $2 $3" in
"ps "* | "volume ls "*) [ -e "$d/broken" ] && { echo "daemon is down" >&2; exit 1; }; echo one ;;
"network ls "*) echo one ;;
"images "*) echo one ;;
"inspect --type "*) cat "$d/$3.json" ;;
esac
`
)

type stand struct {
	cleanup remote.Cleanup
	docker  string
}

func newStand(t *testing.T, now time.Time) stand {
	t.Helper()
	s := stand{docker: t.TempDir()}
	s.cleanup = remote.Cleanup{Home: t.TempDir(), Docker: filepath.Join(s.docker, "docker"), Now: now, Used: 1, Limit: 2}
	syscall.ForkLock.RLock()
	err := os.WriteFile(s.cleanup.Docker, []byte(fakeDocker), 0700)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"container", "network", "image", "volume"} {
		s.answer(t, kind, []any{})
	}
	return s
}

func (s stand) answer(t *testing.T, kind string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.docker, kind+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func (s stand) write(t *testing.T, name, content string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(s.cleanup.Home, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	at := s.cleanup.Now.Add(-age)
	for _, p := range []string{path, filepath.Dir(path)} {
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func (s stand) calls(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.docker, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func gone(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

func TestCleanupJobFolders(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id, file, content string
		age               time.Duration
		mounted, occupied bool
		want, busy        bool
	}{
		"finished long ago":       {id: jobID, file: "result", age: 4 * day, want: true},
		"finished yesterday":      {id: jobID, file: "result", age: day},
		"lost in a crash":         {id: jobID, file: "pid", content: "999999", age: 4 * day, want: true},
		"still running":           {id: jobID, file: "pid", content: strconv.Itoa(os.Getpid()), age: 4 * day, busy: true},
		"being uploaded":          {id: jobID, file: "src", age: time.Minute, busy: true},
		"upload that broke off":   {id: jobID, file: "src", age: 4 * day, want: true},
		"needed by a container":   {id: jobID, file: "result", age: 4 * day, mounted: true},
		"a program works in it":   {id: jobID, file: "result", age: 4 * day, occupied: true},
		"folder that is not ours": {id: "notes", file: "result", age: 4 * day},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStand(t, time.Now())
			dir := filepath.Dir(s.write(t, filepath.Join(".cache/rlock/jobs", tc.id, tc.file), tc.content, tc.age))
			if tc.mounted {
				s.answer(t, "container", []any{map[string]any{"State": map[string]any{"Status": "running"}, "Mounts": []any{map[string]any{"Source": dir + "/src/init.sql"}}}})
			}
			if tc.occupied {
				if runtime.GOOS != "linux" {
					t.Skip("needs /proc")
				}
				cmd := exec.CommandContext(t.Context(), "sleep", "60")
				cmd.Dir = dir
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { cmd.Wait() })
			}
			found, err := s.cleanup.Find(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := len(found) == 1; got != tc.want {
				t.Errorf("found %v, want it listed: %v", found, tc.want)
			}
			if gone(dir) {
				t.Error("listing removed the folder")
			}
			if err := s.cleanup.Apply(t.Context(), func(string) {}); errors.Is(err, remote.ErrBusy) != tc.busy || err != nil && !tc.busy {
				t.Errorf("Apply = %v, want busy: %v", err, tc.busy)
			}
			if got := gone(dir); got != tc.want {
				t.Errorf("folder removed: %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCleanupDocker(t *testing.T) {
	t.Parallel()
	now := time.Now()
	old, recent := now.Add(-2*day), now.Add(-time.Hour)
	container := func(name, status, policy, network string, finished time.Time) map[string]any {
		return map[string]any{
			"Id": "id-" + name, "Name": "/" + name, "Image": "base", "Created": old,
			"State":           map[string]any{"Status": status, "FinishedAt": finished},
			"HostConfig":      map[string]any{"RestartPolicy": map[string]any{"Name": policy}},
			"NetworkSettings": map[string]any{"Networks": map[string]any{network: map[string]any{}}},
		}
	}
	calls := map[string]string{
		"container test": "\nrm id-test\n",
		"network net":    "\nnetwork rm id-net\n",
		"image base":     "\nrmi base\n",
		"image layer":    "\nrmi layer\n",
	}
	all := []string{"container test", "network net", "image base", "image layer"}
	for name, tc := range map[string]struct {
		container map[string]any
		want      []string
	}{
		"stopped test database": {container("test", "exited", "no", "net", old), all},
		"retrying container":    {container("test", "exited", "on-failure", "net", old), all},
		"never started":         {container("test", "created", "", "net", time.Time{}), all},
		"stopped just now":      {container("test", "exited", "no", "net", recent), []string{"image layer"}},
		"running":               {container("test", "running", "no", "net", old), []string{"image layer"}},
		"restarts by itself":    {container("test", "exited", "unless-stopped", "net", old), []string{"image layer"}},
		"kept by name":          {container("database", "exited", "no", "net", old), []string{"image layer"}},
		"on another network":    {container("test", "running", "no", "other", old), []string{"network net", "image layer"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStand(t, now)
			s.cleanup.Keep = []string{"database"}
			s.answer(t, "container", []any{tc.container})
			s.answer(t, "network", []any{map[string]any{"Id": "id-net", "Name": "net", "Created": old}, map[string]any{"Id": "id-new", "Name": "new", "Created": recent}})
			s.answer(t, "image", []any{map[string]any{"Id": "base", "Size": 5}, map[string]any{"Id": "layer", "Size": 7}})
			found, err := s.cleanup.Find(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, l := range found {
				got = append(got, l.Name)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("found %q, want %q", got, tc.want)
			}
			if made := s.calls(t); strings.Contains(made, "rm") {
				t.Errorf("listing removed something: %s", made)
			}
			if err := s.cleanup.Apply(t.Context(), func(string) {}); err != nil {
				t.Fatal(err)
			}
			made := s.calls(t)
			for what, call := range calls {
				if got, want := strings.Contains(made, call), slices.Contains(tc.want, what); got != want {
					t.Errorf("%s removed: %v, want %v", what, got, want)
				}
			}
			if strings.Contains(made, "volume rm") || strings.Contains(made, " -f ") {
				t.Errorf("volumes removed or force used: %s", made)
			}
		})
	}
}

func TestCleanupDownloads(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		used int64
		want bool
	}{
		"enough room":  {99, false},
		"at the limit": {100, false},
		"over it":      {101, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStand(t, time.Now())
			s.cleanup.Used, s.cleanup.Limit = tc.used, 100
			module := s.write(t, "go/pkg/mod/example.org/a/go.mod", "module a\n", 0)
			npm := s.write(t, ".npm/_cacache/index", "x", 0)
			build := s.write(t, ".cache/go-build/00/x", "x", 0)
			browser := s.write(t, ".cache/ms-playwright/chromium/chrome", "x", 0)
			if err := os.Chmod(filepath.Dir(module), 0500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(filepath.Dir(module), 0700) })
			if err := s.cleanup.Apply(t.Context(), func(string) {}); err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string]bool{module: tc.want, npm: tc.want, build: false, browser: false} {
				if got := gone(path); got != want {
					t.Errorf("%s removed: %v, want %v", path, got, want)
				}
			}
			if left, _ := filepath.Glob(filepath.Join(s.cleanup.Home, ".cache/rlock/trash/*")); len(left) > 0 {
				t.Errorf("trash still holds %v", left)
			}
		})
	}
}

func TestCleanupBuildResults(t *testing.T) {
	t.Parallel()
	const dir, block = ".cache/go-build/", 8192
	for name, tc := range map[string]struct {
		files map[string]time.Duration
		limit int64
		busy  bool
		want  []string
	}{
		"within the limit":             {files: map[string]time.Duration{"aa/1-d": 3 * day, "bb/2-d": 2 * day}, limit: 2 * block},
		"oldest go first":              {files: map[string]time.Duration{"aa/1-d": 3 * day, "bb/2-a": 2 * day, "cc/3-d": day}, limit: 2 * block, want: []string{"aa/1-d"}},
		"while a job runs":             {files: map[string]time.Duration{"aa/1-d": 3 * day, "bb/2-d": day}, limit: block, busy: true, want: []string{"aa/1-d"}},
		"used a moment ago":            {files: map[string]time.Duration{"aa/1-d": 2 * time.Hour, "bb/2-d": time.Hour}, limit: block},
		"program kept in a folder":     {files: map[string]time.Duration{"aa/1-d/tool": 3 * day, "bb/2-d": day}, limit: block, want: []string{"aa/1-d/tool"}},
		"files Go keeps for itself":    {files: map[string]time.Duration{"trim.txt": 9 * day, "aa/1-d": day, "bb/2-d": day}, limit: 2 * block},
		"fuzz inputs are not results":  {files: map[string]time.Duration{"fuzz/app/FuzzX/1-d": 9 * day, "aa/1-d": day}, limit: block},
		"everything old when far over": {files: map[string]time.Duration{"aa/1-d": 3 * day, "bb/2-d": 2 * day, "cc/3-d": time.Hour}, limit: 1, want: []string{"aa/1-d", "bb/2-d"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStand(t, time.Now())
			s.cleanup.Builds = tc.limit
			s.write(t, ".cache/rlock/cleanup", "", 0)
			for file, age := range tc.files {
				s.write(t, dir+file, strings.Repeat("x", block), age)
			}
			if tc.busy {
				s.write(t, ".cache/rlock/jobs/"+jobID+"/pid", strconv.Itoa(os.Getpid()), time.Minute)
			}
			found, err := s.cleanup.Find(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := len(found) == 1; got != (tc.want != nil) {
				t.Errorf("found %v, want results listed: %v", found, tc.want != nil)
			}
			if err := s.cleanup.Daily(t.Context(), func(string) {}); err != nil {
				t.Fatal(err)
			}
			for file := range tc.files {
				if got, want := gone(filepath.Join(s.cleanup.Home, dir+file)), slices.Contains(tc.want, file); got != want {
					t.Errorf("%s removed: %v, want %v", file, got, want)
				}
			}
		})
	}
}

func TestCleanupWhileBusyLeavesWhatJobsShare(t *testing.T) {
	t.Parallel()
	for name, busy := range map[string]bool{"quiet": false, "busy": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStand(t, time.Now())
			s.cleanup.Used, s.cleanup.Limit = 101, 100
			s.answer(t, "image", []any{map[string]any{"Id": "sha256:old", "Size": 5}})
			s.write(t, ".cache/rlock/cleanup", "", 0)
			folder := filepath.Dir(s.write(t, ".cache/rlock/jobs/"+jobID+"/result", "{}", 4*day))
			module := s.write(t, "go/pkg/mod/example.org/a/go.mod", "module a\n", 0)
			if busy {
				s.write(t, ".cache/rlock/jobs/"+otherJobID+"/pid", strconv.Itoa(os.Getpid()), 0)
			}
			if err := s.cleanup.Daily(t.Context(), func(string) {}); err != nil {
				t.Fatal(err)
			}
			if !gone(folder) {
				t.Error("the old job folder is still there")
			}
			if got := gone(module); got == busy {
				t.Errorf("downloads removed: %v while busy: %v", got, busy)
			}
			if got := strings.Contains(s.calls(t), "rmi sha256:old"); got == busy {
				t.Errorf("image removed: %v while busy: %v", got, busy)
			}
		})
	}
}

func TestCleanupVolumes(t *testing.T) {
	t.Parallel()
	now := time.Now()
	unnamed := map[string]string{"com.docker.volume.anonymous": ""}
	for name, tc := range map[string]struct {
		labels map[string]string
		age    time.Duration
		want   bool
	}{
		"unnamed for 2 days":  {unnamed, 2 * day, true},
		"unnamed for an hour": {unnamed, time.Hour, false},
		"named":               {nil, 30 * day, false},
		"of a stack":          {map[string]string{"com.docker.compose.volume": "data"}, 30 * day, false},
	} {
		for state, busy := range map[string]bool{"quiet": false, "busy": true} {
			t.Run(name+", "+state, func(t *testing.T) {
				t.Parallel()
				s := newStand(t, now)
				s.write(t, ".cache/rlock/cleanup", now.Format(time.RFC3339), 0)
				s.answer(t, "volume", []any{map[string]any{"Name": "data", "CreatedAt": now.Add(-tc.age), "Labels": tc.labels}})
				if busy {
					s.write(t, ".cache/rlock/jobs/"+otherJobID+"/pid", strconv.Itoa(os.Getpid()), 0)
				}
				found, err := s.cleanup.Find(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if got := len(found) == 1 && found[0].Name == "volume data"; got != tc.want {
					t.Errorf("found %v, want the volume: %v", found, tc.want)
				}
				if err := s.cleanup.Daily(t.Context(), func(string) {}); err != nil {
					t.Fatal(err)
				}
				made := s.calls(t)
				if got := strings.Contains(made, "\nvolume rm data\n"); got != tc.want {
					t.Errorf("removed: %v, want %v", got, tc.want)
				}
				if !strings.Contains(made, "volume ls -q --filter dangling=true") {
					t.Errorf("volumes that containers use were not left out: %s", made)
				}
			})
		}
	}
}

func TestCleanupDockerEveryHour(t *testing.T) {
	t.Parallel()
	now := time.Now()
	s := newStand(t, now)
	s.write(t, ".cache/rlock/cleanup", now.Format(time.RFC3339), 0)
	s.answer(t, "container", []any{map[string]any{"Id": "id-test", "Name": "/test", "Created": now.Add(-2 * day), "State": map[string]any{"Status": "exited", "FinishedAt": now.Add(-2 * day)}}})
	s.answer(t, "network", []any{map[string]any{"Id": "id-net", "Name": "net", "Created": now.Add(-2 * day)}})
	s.answer(t, "image", []any{map[string]any{"Id": "layer", "Size": 7}})
	removals := []string{"\nrm id-test\n", "\nnetwork rm id-net\n", "\nrmi layer\n"}
	want := 0
	for i, tc := range []struct {
		later time.Duration
		busy  bool
		runs  bool
	}{{0, true, false}, {time.Minute, false, true}, {30 * time.Minute, false, false}, {62 * time.Minute, true, false}, {63 * time.Minute, false, true}} {
		s.cleanup.Now = now.Add(tc.later)
		job := filepath.Join(s.cleanup.Home, ".cache/rlock/jobs", otherJobID)
		if tc.busy {
			s.write(t, ".cache/rlock/jobs/"+otherJobID+"/pid", strconv.Itoa(os.Getpid()), 0)
		} else if err := os.RemoveAll(job); err != nil {
			t.Fatal(err)
		}
		if tc.runs {
			want++
		}
		if err := s.cleanup.Daily(t.Context(), func(string) {}); err != nil {
			t.Fatal(err)
		}
		made := s.calls(t)
		for _, call := range removals {
			if got := strings.Count(made, call); got != want {
				t.Errorf("run %d: %q was called %d times, want %d", i, call, got, want)
			}
		}
	}
}

func TestCleanupBuildResultsWithoutDocker(t *testing.T) {
	t.Parallel()
	s := newStand(t, time.Now())
	s.cleanup.Builds = 1
	s.write(t, ".cache/rlock/cleanup", "", 0)
	path := s.write(t, ".cache/go-build/aa/1-d", "x", day)
	if err := os.WriteFile(filepath.Join(s.docker, "broken"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.cleanup.Daily(t.Context(), func(string) {}); err == nil {
		t.Error("a Docker that does not answer was not reported")
	}
	if !gone(path) {
		t.Error("the old build result is still there")
	}
}

func TestCleanupBuildResultsEveryHour(t *testing.T) {
	t.Parallel()
	now := time.Now()
	s := newStand(t, now)
	s.cleanup.Builds = 1
	s.write(t, ".cache/rlock/cleanup", "", 0)
	for i, tc := range []struct {
		later time.Duration
		want  bool
	}{{0, true}, {30 * time.Minute, false}, {61 * time.Minute, true}} {
		s.cleanup.Now = now.Add(tc.later)
		path := s.write(t, ".cache/go-build/aa/1-d", "x", day)
		if err := s.cleanup.Daily(t.Context(), func(string) {}); err != nil {
			t.Fatal(err)
		}
		if got := gone(path); got != tc.want {
			t.Errorf("run %d: removed = %v, want %v", i, got, tc.want)
		}
	}
}

func TestCleanupDaily(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, tc := range map[string]struct {
		last         string
		busy, broken bool
		want, done   bool
	}{
		"first time":             {want: true, done: true},
		"this morning":           {last: now.Add(-5 * time.Hour).Format(time.RFC3339), done: true},
		"yesterday":              {last: now.Add(-25 * time.Hour).Format(time.RFC3339), want: true, done: true},
		"unreadable":             {last: "soon", want: true, done: true},
		"busy since yesterday":   {last: now.Add(-25 * time.Hour).Format(time.RFC3339), busy: true},
		"busy for almost 2 days": {last: now.Add(-37 * time.Hour).Format(time.RFC3339), busy: true, want: true, done: true},
		"busy and never cleaned": {busy: true, want: true, done: true},
		"Docker is down":         {broken: true, done: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStand(t, now)
			marker := s.write(t, ".cache/rlock/cleanup", tc.last, 0)
			dir := filepath.Dir(s.write(t, ".cache/rlock/jobs/"+jobID+"/result", "{}", 4*day))
			if tc.busy {
				s.write(t, ".cache/rlock/jobs/"+otherJobID+"/pid", strconv.Itoa(os.Getpid()), 0)
			}
			if tc.broken {
				if err := os.WriteFile(filepath.Join(s.docker, "broken"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.cleanup.Daily(t.Context(), func(string) {}); (err != nil) != tc.broken {
				t.Errorf("Daily = %v, want failure: %v", err, tc.broken)
			}
			if got := gone(dir); got != tc.want {
				t.Errorf("old folder removed: %v, want %v", got, tc.want)
			}
			data, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			last, err := time.Parse(time.RFC3339, string(data))
			if got := err == nil && now.Sub(last) < day; got != tc.done {
				t.Errorf("marker = %q, counts as done today: %v, want %v", data, got, tc.done)
			}
		})
	}
}
