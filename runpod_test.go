package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunPod answers the part of the RunPod API that rlock uses, for one pod.
type fakeRunPod struct {
	mu      sync.Mutex
	status  string
	created []map[string]any
	calls   []string
	cost    float64
	name    any
	stopAt  time.Time
	hostKey string
}

const podKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeHostKeyForThisTestOnly root@pod"

func (f *fakeRunPod) pod() map[string]any {
	answer := map[string]any{
		"id": "pod1", "name": f.name, "status": f.status, "cost": f.cost, "startedAt": "2026-01-01T00:00:00Z",
		"ssh": map[string]any{"direct": map[string]any{"host": "192.0.2.1", "port": 22022, "username": "root"}},
		"gpu": map[string]any{"vcpuCount": 8, "memory": 64},
	}
	if !f.stopAt.IsZero() {
		answer["stopAt"] = f.stopAt.UTC().Format(time.RFC3339)
	}
	return answer
}

func (f *fakeRunPod) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer test-key" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	call := r.Method + " " + r.URL.Path
	if action, ok := body["action"]; ok {
		call += " " + action.(string)
	}
	if r.Method != http.MethodGet {
		f.calls = append(f.calls, call)
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/pods":
		f.created = append(f.created, body)
		f.name = body["name"]
		f.status = "RUNNING"
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodGet && r.URL.Path == "/pods":
		pods := []any{}
		if f.status != "" {
			pods = append(pods, f.pod())
		}
		json.NewEncoder(w).Encode(map[string]any{"pods": pods, "pagination": map[string]any{"hasNextPage": false, "nextCursor": nil}})
		return
	case f.status == "":
		w.WriteHeader(http.StatusNotFound)
		return
	case strings.HasSuffix(r.URL.Path, "/exec"):
		json.NewEncoder(w).Encode(map[string]any{"stdout": f.hostKey + "\n", "stderr": "", "exitCode": 0})
		return
	case r.Method == http.MethodDelete:
		f.status = ""
		w.WriteHeader(http.StatusNoContent)
		return
	case body["action"] == "stop":
		f.status = "EXITED"
	case body["action"] == "start":
		f.status = "RUNNING"
	}
	json.NewEncoder(w).Encode(f.pod())
}

func (f *fakeRunPod) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

type podMachine struct {
	bin, home, repo, box string
	env                  []string
	api                  *fakeRunPod
}

func newPodMachine(t *testing.T) podMachine {
	t.Helper()
	for _, tool := range []string{"python3", "rsync", "ssh-keygen", "flock", "git", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("needs " + tool)
		}
	}
	bin, home := buildRLock(t), t.TempDir()
	repo, tools, box := filepath.Join(home, "app"), filepath.Join(home, "tools"), t.TempDir()
	for _, dir := range []string{repo, tools, filepath.Join(box, "root"), filepath.Join(box, "usr/local/bin")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	// Runs what would run on the pod here, with its folders inside box.
	moved := fmt.Sprintf("sed -u -e 's|/usr/local/|%[1]s/usr/local/|g' -e 's|/workspace|%[1]s/workspace|g' -e 's|/tmp/rlock-work|%[1]s/work|g'", box)
	ssh := fmt.Sprintf(`#!/bin/sh
echo "$*" >> %[1]s/ssh.log
while [ $# -gt 0 ]; do
  case "$1" in
    -F|-i|-p) shift 2 ;;
    -l) shift 2 ;;
    -*) shift ;;
    *) break ;;
  esac
done
shift
export HOME=%[1]s/root
cd "$HOME"
command=$(printf '%%s' "$*" | %[2]s)
case "$*" in
  'bash -s'|'python3 '*-*) %[2]s | sh -c "$command" ;;
  *) exec sh -c "$command" ;;
esac
`, box, moved)
	if err := os.WriteFile(filepath.Join(tools, "ssh"), []byte(ssh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Only the worker that this test started has this path.
		exec.Command("pkill", "-f", box+"/usr/local/lib/rlock/worker.py").Run()
	})

	api := &fakeRunPod{cost: 0.5, hostKey: podKey}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	writeConfig(t, home, "config.json", `{"targets":{"runpod":{"use_for":"training that needs a large GPU"}}}`)
	settings, err := json.Marshal(map[string]any{"image": "image", "gpu": "GPU", "projects": []string{repo}})
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, home, "runpod.json", string(settings))

	env := []string{"HOME=" + home, "PATH=" + tools + string(os.PathListSeparator) + os.Getenv("PATH"), "RUNPOD_API_KEY=test-key", "RLOCK_RUNPOD_API=" + server.URL}
	return podMachine{bin: bin, home: home, repo: repo, box: box, env: env, api: api}
}

// The whole way of a batch to a pod and back, with the real worker script, rsync
// and commands. Only RunPod and the network between are fake.
func TestRunPodBatch(t *testing.T) {
	m := newPodMachine(t)
	bin, home, repo, box, env, api := m.bin, m.home, m.repo, m.box, m.env, m.api
	run := func(args ...string) (string, string, int) {
		cmd := exec.Command(bin, args...)
		var out, errs strings.Builder
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = repo, env, &out, &errs
		_ = cmd.Run()
		return out.String(), errs.String(), cmd.ProcessState.ExitCode()
	}
	must := func(args ...string) (string, string) {
		t.Helper()
		out, errs, code := run(args...)
		if code != 0 {
			t.Fatalf("rlock %v = %d\n%s\n%s", args, code, out, errs)
		}
		return out, errs
	}
	status := func(id string) (s struct {
		Status  string            `json:"status"`
		Limit   float64           `json:"wait_limit_sec"`
		Parts   map[string]string `json:"parts"`
		Blocked string            `json:"blocked_reason"`
	}) {
		t.Helper()
		out, _ := must("job", "status", id, "-json")
		if err := json.Unmarshal([]byte(out), &s); err != nil {
			t.Fatal(err, out)
		}
		return s
	}
	await := func(id, want string) {
		t.Helper()
		for deadline := time.Now().Add(40 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			got := status(id)
			if got.Status == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("batch %s is %+v, not %s", id, got, want)
			}
		}
	}
	send := func(command string, flags ...string) string {
		t.Helper()
		args := append(append([]string{"run", "-target", "runpod", "-detach"}, flags...), "--", "sh", "-c", command)
		out, errs := must(args...)
		if !strings.Contains(errs, "training that needs a large GPU") {
			t.Errorf("the rule of the target is not said: %q", errs)
		}
		return strings.TrimSpace(out)
	}

	first := send(`echo "hi $RLOCK_PART"; echo made > "$RLOCK_OUTPUT/file"`, "-parts", "a,b")
	await(first, "succeeded")
	if len(api.created) != 1 || api.created[0]["stopAt"] == nil || api.created[0]["env"].(map[string]any)["PUBLIC_KEY"] == "" {
		t.Errorf("created %v", api.created)
	}
	if calls := strings.Join(api.seen(), ", "); calls != "POST /pods, POST /pods/pod1/exec, PATCH /pods/pod1" {
		t.Errorf("calls %q", calls)
	}
	sshLog := func() string {
		data, err := os.ReadFile(filepath.Join(box, "ssh.log"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if log := sshLog(); !strings.Contains(log, "StrictHostKeyChecking=yes") || strings.Contains(log, "accept-new") {
		t.Errorf("the host key of the pod is not checked: %s", log)
	}
	hosts, _ := filepath.Glob(filepath.Join(home, ".config/rlock/runpod/hosts/pod1-*"))
	if len(hosts) != 1 {
		t.Fatalf("known hosts files %v", hosts)
	}
	if known, _ := os.ReadFile(hosts[0]); string(known) != "pod1 "+strings.TrimSuffix(podKey, " root@pod")+"\n" {
		t.Errorf("known hosts %q", known)
	}
	if err := os.Remove(hosts[0]); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	api.hostKey = "@cert-authority * nothing"
	api.mu.Unlock()
	dialled := sshLog()
	if _, errs, code := run("job", "logs", first); code == 0 || !strings.Contains(errs, "host key") {
		t.Errorf("logs of a pod without a known host key = %d: %s", code, errs)
	}
	if after := sshLog(); after != dialled {
		t.Errorf("it connected all the same: %s", after[len(dialled):])
	}
	api.mu.Lock()
	api.hostKey = podKey
	api.mu.Unlock()
	if out, _ := must("job", "logs", first); !strings.Contains(out, "hi a") || !strings.Contains(out, "hi b") {
		t.Errorf("logs %q", out)
	}
	must("job", "collect", first)
	for _, part := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join(repo, ".rlock-artifacts", first, part, "files", "file")); err != nil {
			t.Error(err)
		}
	}

	// A pod whose ID was lost is found again by its name, not rented a second time.
	if err := os.Remove(filepath.Join(home, ".config/rlock/runpod/pod.json")); err != nil {
		t.Fatal(err)
	}

	// One part runs at a time, so the second batch waits and can be changed.
	long := send("sleep 120")
	await(long, "running")
	waiting := send("echo later")
	if got := status(waiting); got.Status != "queued" || got.Limit != 86400 {
		t.Errorf("waiting batch %+v", got)
	}
	must("job", "edit", waiting, "-wait", "48h")
	if got := status(waiting); got.Limit != 48*3600 {
		t.Errorf("after the edit %+v", got)
	}
	if _, errs, code := run("job", "edit", waiting, "-wait", "100h"); code == 0 {
		t.Errorf("a wait of 100h was accepted: %q", errs)
	}
	if _, errs, code := run("runpod", "stop"); code == 0 || !strings.Contains(errs, "unfinished") {
		t.Errorf("stop with work left = %d %q", code, errs)
	}
	if out, _ := must("job", "cancel", long); !strings.Contains(out, "cancelled") {
		t.Errorf("cancel %q", out)
	}
	await(long, "cancelled")
	await(waiting, "succeeded")

	out, _ := must("job", "list", "-json")
	for _, id := range []string{first, long, waiting} {
		if !strings.Contains(out, id) {
			t.Errorf("list lacks %s: %s", id, out)
		}
	}

	// The worker records a batch as done a moment after its last part ends.
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(time.Second) {
		_, errs, code := run("runpod", "stop")
		if code == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stop = %d %q", code, errs)
		}
	}
	before := len(api.seen())
	if got := status(waiting); got.Status != "unknown" || !strings.Contains(got.Blocked, "stopped") {
		t.Errorf("on a stopped pod %+v", got)
	}
	if after := api.seen(); len(after) != before {
		t.Errorf("looking at a batch changed the pod: %v", after[before:])
	}
	// A stop ends the worker, and the next start brings up another on the same queue.
	exec.Command("pkill", "-f", box+"/usr/local/lib/rlock/worker.py").Run()
	time.Sleep(time.Second)
	must("runpod", "start")
	await(waiting, "succeeded")
	if _, errs, code := run("runpod", "delete"); code == 0 || !strings.Contains(errs, "-force") {
		t.Errorf("delete without -force = %d %q", code, errs)
	}
	must("runpod", "delete", "-force")
	// A deleted pod cannot hold the batch, so nothing new is rented to look.
	if _, errs, code := run("job", "cancel", waiting); code == 0 || !strings.Contains(errs, "no longer exists") {
		t.Errorf("cancel after delete = %d %q", code, errs)
	}
	if len(api.created) != 1 {
		t.Errorf("%d pods were rented", len(api.created))
	}
}

// A new pod that may not be used is deleted again, so that nothing of it is paid for.
func TestRunPodTooCostly(t *testing.T) {
	for _, tool := range []string{"ssh-keygen", "git", "rsync"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("needs " + tool)
		}
	}
	bin := buildRLock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(home, "app")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	api := &fakeRunPod{cost: 3}
	server := httptest.NewServer(api)
	defer server.Close()
	settings, err := json.Marshal(map[string]any{"image": "image", "gpu": "GPU", "projects": []string{repo}, "max_hourly_usd": 1})
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, home, "runpod.json", string(settings))
	cmd := exec.Command(bin, "run", "-target", "runpod", "-detach", "--", "true")
	cmd.Dir, cmd.Env = repo, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "RUNPOD_API_KEY=test-key", "RLOCK_RUNPOD_API=" + server.URL}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "max_hourly_usd") || !strings.Contains(string(out), "deleted") {
		t.Errorf("run = %v %s", err, out)
	}
	if calls := strings.Join(api.seen(), ", "); calls != "POST /pods, DELETE /pods/pod1" {
		t.Errorf("calls %q", calls)
	}
	if len(api.created) != 1 || fmt.Sprint(api.created[0]["restarts"]) != "map[policy:NEVER]" {
		t.Errorf("created %v", api.created)
	}
	if _, err := os.Stat(filepath.Join(home, ".config/rlock/runpod/pod.json")); err == nil {
		t.Error("the deleted pod is still recorded")
	}
}

func TestRunPodWakesOnlyWhenStarted(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"ssh-keygen", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("needs " + tool)
		}
	}
	bin := buildRLock(t)
	id := strings.Repeat("a", 24)
	for name, tc := range map[string]struct {
		status  string
		args    []string
		refused bool
		calls   string
	}{
		"job cancel":         {"EXITED", []string{"job", "cancel", id}, true, ""},
		"job collect":        {"EXITED", []string{"job", "collect", id}, true, ""},
		"job edit":           {"EXITED", []string{"job", "edit", id, "-wait", "1h"}, true, ""},
		"runpod cancel":      {"EXITED", []string{"runpod", "cancel", id}, true, ""},
		"runpod collect":     {"EXITED", []string{"runpod", "collect", id}, true, ""},
		"after an error":     {"ERROR", []string{"runpod", "cancel", id}, true, ""},
		"runpod start":       {"EXITED", []string{"runpod", "start"}, false, "POST /pods/pod1/action start, POST /pods/pod1/exec, PATCH /pods/pod1"},
		"cancel on a pod up": {"RUNNING", []string{"job", "cancel", id}, false, "POST /pods/pod1/exec"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			tools := filepath.Join(home, "tools")
			for _, dir := range []string{tools, filepath.Join(home, ".config/rlock/runpod"), filepath.Join(home, ".config/rlock/batches")} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(tools, "ssh"), []byte("#!/bin/sh\necho '{\"done\":true}'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			api := &fakeRunPod{cost: 0.5, hostKey: podKey, status: tc.status, stopAt: time.Now().Add(10 * time.Minute)}
			server := httptest.NewServer(api)
			t.Cleanup(server.Close)
			settings, err := json.Marshal(map[string]any{"image": "image", "gpu": "GPU", "projects": []string{home}})
			if err != nil {
				t.Fatal(err)
			}
			writeConfig(t, home, "runpod.json", string(settings))
			writeConfig(t, home, "runpod/pod.json", `{"id":"pod1","ready":true}`)
			record, err := json.Marshal(map[string]any{"id": id, "target": "runpod", "root": home, "parts": []string{"main"}})
			if err != nil {
				t.Fatal(err)
			}
			writeConfig(t, home, "batches/"+id+".json", string(record))
			cmd := exec.Command(bin, tc.args...)
			cmd.Dir, cmd.Env = home, []string{"HOME=" + home, "PATH=" + tools + string(os.PathListSeparator) + os.Getenv("PATH"), "RUNPOD_API_KEY=test-key", "RLOCK_RUNPOD_API=" + server.URL}
			out, err := cmd.CombinedOutput()
			if tc.refused && (err == nil || !strings.Contains(string(out), "only rlock runpod start")) {
				t.Errorf("rlock %v = %v %s", tc.args, err, out)
			}
			if !tc.refused && err != nil {
				t.Errorf("rlock %v = %v %s", tc.args, err, out)
			}
			if calls := strings.Join(api.seen(), ", "); calls != tc.calls {
				t.Errorf("calls %q, want %q", calls, tc.calls)
			}
		})
	}
}

func TestRunPodVolumeSharedBefore(t *testing.T) {
	m := newPodMachine(t)
	run := func(args ...string) (string, error) {
		cmd := exec.Command(m.bin, args...)
		var errs strings.Builder
		cmd.Dir, cmd.Env, cmd.Stderr = m.repo, m.env, &errs
		out, err := cmd.Output()
		if err != nil {
			err = fmt.Errorf("rlock %v: %w: %s", args, err, errs.String())
		}
		return strings.TrimSpace(string(out)), err
	}
	id, err := run("run", "-target", "runpod", "-detach", "--", "sleep", "600")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(m.box, "workspace/rlock/rlock-0a0a0a0a/queue"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := run("run", "-target", "runpod", "-detach", "--", "true"); err == nil || !strings.Contains(err.Error(), "another machine") {
		t.Errorf("new work = %v", err)
	}
	for _, args := range [][]string{{"runpod", "start"}, {"job", "cancel", id}, {"runpod", "collect", id}} {
		if _, err := run(args...); err != nil && (strings.Contains(err.Error(), "another machine") || args[1] != "collect") {
			t.Error(err)
		}
	}
}

func TestRunPodSharedVolume(t *testing.T) {
	m := newPodMachine(t)
	other := filepath.Join(m.box, "workspace/rlock/rlock-0a0a0a0a/queue")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(m.bin, "run", "-target", "runpod", "-detach", "--", "true")
	var errs strings.Builder
	cmd.Dir, cmd.Env, cmd.Stderr = m.repo, m.env, &errs
	if err := cmd.Run(); err == nil || !strings.Contains(errs.String(), "another machine") {
		t.Errorf("a volume with the queue of another machine: %v: %s", err, errs.String())
	}
	if queues, _ := filepath.Glob(filepath.Join(m.box, "workspace/rlock/*/queue")); len(queues) != 1 {
		t.Errorf("queues %v", queues)
	}
	if calls := strings.Join(m.api.seen(), ", "); !strings.HasSuffix(calls, "DELETE /pods/pod1") {
		t.Errorf("calls %q", calls)
	}
}
