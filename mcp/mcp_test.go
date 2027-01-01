package mcp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pubhond/rlock/mcp"
	"github.com/pubhond/rlock/remote"
)

const (
	fakeDir = "RLOCK_MCP_FAKE"
	jobID   = "0123456789abcdef0123456789abcdef"
	sent    = `{"job_id":"` + jobID + `","host":"gpubox","status":"queued"}`
)

type fakeCall struct {
	Args  []string
	Dir   string
	Stdin string
	Env   string
}

type fakeReply struct {
	Stdout, Stderr string
	Exit           int
	Hang           bool
}

func TestMain(m *testing.M) {
	if dir := os.Getenv(fakeDir); dir != "" {
		os.Exit(fake(dir))
	}
	os.Exit(m.Run())
}

func fake(dir string) int {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	args := os.Args[1:]
	name := args[0]
	if name == "job" || name == "gpu" {
		name += "-" + args[1]
	}
	cwd, _ := os.Getwd()
	stdin, _ := io.ReadAll(os.Stdin)
	data, _ := json.Marshal(fakeCall{args, cwd, string(stdin), os.Getenv("JOB_ONLY")})
	f, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		panic(err)
	}
	f.Write(append(data, '\n'))
	f.Close()
	path := filepath.Join(dir, name)
	next := path + ".next"
	if os.Rename(next, path+".used") == nil {
		path += ".used"
	}
	data, err = os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "no reply for", name)
		return 1
	}
	var r fakeReply
	if err := json.Unmarshal(data, &r); err != nil {
		panic(err)
	}
	if r.Hang {
		<-stop
	}
	io.WriteString(os.Stdout, r.Stdout)
	io.WriteString(os.Stderr, r.Stderr)
	return r.Exit
}

type session struct {
	t     *testing.T
	dir   string
	in    *io.PipeWriter
	lines *bufio.Reader
	done  chan error
	stop  context.CancelFunc
	next  atomic.Int64
}

type result struct {
	ID     any
	Result struct {
		Content    []struct{ Type, Text string }
		Structured map[string]any `json:"structuredContent"`
		IsError    bool
	}
	Error *struct {
		Code    int
		Message string
	}
}

func (r result) text() string {
	if len(r.Result.Content) == 0 {
		return ""
	}
	return r.Result.Content[0].Text
}

func start(t *testing.T) *session {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(fakeDir, dir)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("RLOCK_DIR", filepath.Join(dir, "state"))
	return connect(t, dir)
}

func connect(t *testing.T, dir string) *session {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, stop := context.WithCancel(t.Context())
	s := &session{t: t, dir: dir, in: inW, lines: bufio.NewReader(outR), done: make(chan error, 1), stop: stop}
	go func() {
		s.done <- mcp.Serve(ctx, inR, outW, mcp.Options{GPU: true})
		outW.Close()
	}()
	t.Cleanup(func() {
		stop()
		inW.Close()
		go io.Copy(io.Discard, outR)
	})
	return s
}

func (s *session) reply(name string, r fakeReply) {
	s.t.Helper()
	path := filepath.Join(s.dir, name)
	data, err := json.Marshal(r)
	if err == nil {
		err = os.WriteFile(path+".tmp", data, 0600)
	}
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		s.t.Fatal(err)
	}
}

func (s *session) calls() []fakeCall {
	s.t.Helper()
	data, err := os.ReadFile(filepath.Join(s.dir, "calls"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.t.Fatal(err)
	}
	var calls []fakeCall
	for line := range strings.Lines(string(data)) {
		var c fakeCall
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			s.t.Fatal(err)
		}
		calls = append(calls, c)
	}
	return calls
}

func (s *session) count(prefix ...string) int {
	n := 0
	for _, c := range s.calls() {
		if len(c.Args) >= len(prefix) && slices.Equal(c.Args[:len(prefix)], prefix) {
			n++
		}
	}
	return n
}

func (s *session) waitFor(prefix ...string) {
	s.t.Helper()
	for range 500 {
		if s.count(prefix...) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatalf("rlock %v was not called", prefix)
}

func (s *session) send(line string) {
	s.t.Helper()
	if _, err := io.WriteString(s.in, line+"\n"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *session) receive(into any) string {
	s.t.Helper()
	line, err := s.lines.ReadString('\n')
	if err != nil {
		s.t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(line), into); err != nil {
		s.t.Fatalf("%v in %q", err, line)
	}
	return line
}

func (s *session) begin(tool, args string) int64 {
	s.t.Helper()
	id := s.next.Add(1)
	s.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, tool, args))
	return id
}

func (s *session) call(tool, args string) result {
	s.t.Helper()
	id := s.begin(tool, args)
	var r result
	s.receive(&r)
	if r.ID != float64(id) {
		s.t.Fatalf("answer to %v, want %d", r.ID, id)
	}
	return r
}

func TestProtocol(t *testing.T) {
	s := start(t)
	for _, tc := range []struct{ send, want string }{
		{`{"jsonrpc":"2.0","id":"a","method":"ping"}`, `{"jsonrpc":"2.0","id":"a","result":{}}`},
		{`{"jsonrpc":"2.0","id":1,"method":"nope"}`, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"method not found"}}`},
		{`{`, `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"invalid JSON"}}`},
		{`{"id":1,"method":"ping"}`, `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"invalid request"}}`},
		{`{"jsonrpc":"2.0","id":null,"method":"ping"}`, `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"the request id must be a string or a number"}}`},
		{`[]`, `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"invalid batch"}}`},
		{`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"rm"}}`, `{"jsonrpc":"2.0","id":2,"error":{"code":-32602,"message":"unknown tool"}}`},
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n\n" + `[{"jsonrpc":"2.0","method":"x"},{"jsonrpc":"2.0","id":3,"method":"ping"}]`, `[{"jsonrpc":"2.0","id":3,"result":{}}]`},
		{strings.Repeat("x", 2<<20), `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"message is over 1048576 bytes"}}`},
	} {
		s.send(tc.send)
		var v any
		if got := strings.TrimSpace(s.receive(&v)); got != tc.want {
			t.Errorf("%.80s\n got %s\nwant %s", tc.send, got, tc.want)
		}
	}
	for asked, want := range map[string]string{"2024-11-05": "2024-11-05", "2025-06-18": "2025-06-18", "1999-01-01": "2025-11-25"} {
		s.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q}}`, asked))
		var got struct {
			Result struct{ ProtocolVersion string }
		}
		if s.receive(&got); got.Result.ProtocolVersion != want {
			t.Errorf("version for %s = %s", asked, got.Result.ProtocolVersion)
		}
	}
	s.in.Close()
	if err := <-s.done; err != nil {
		t.Errorf("Serve = %v", err)
	}
	if calls := s.calls(); len(calls) != 0 {
		t.Errorf("ran %v", calls)
	}
}

func TestToolList(t *testing.T) {
	s := start(t)
	s.send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var got struct {
		Result struct {
			Tools []struct {
				Name, Description string
				InputSchema       struct {
					Type       string
					Properties map[string]any
					Required   []string
				}
			}
		}
	}
	s.receive(&got)
	want := map[string][]string{
		"submit_job":       {"command", "cwd", "detach", "env", "gpu_count", "idempotency_key", "image", "project", "shm_size", "tags", "timeout_sec", "wait_sec"},
		"get_job_status":   {"job_id"},
		"get_job_logs":     {"byte_offset", "job_id", "max_bytes", "stream", "tail_lines"},
		"cancel_job":       {"force", "grace_sec", "job_id"},
		"edit_job":         {"job_id", "timeout_sec", "wait_sec"},
		"list_jobs":        {"limit", "status"},
		"gpu_status":       {},
		"list_base_images": {},
	}
	if len(got.Result.Tools) != len(want) {
		t.Errorf("%d tools", len(got.Result.Tools))
	}
	for _, tool := range got.Result.Tools {
		var names []string
		for name := range tool.InputSchema.Properties {
			names = append(names, name)
		}
		slices.Sort(names)
		if !slices.Equal(names, want[tool.Name]) || tool.InputSchema.Type != "object" || tool.Description == "" {
			t.Errorf("%s takes %v", tool.Name, names)
		}
		for _, name := range tool.InputSchema.Required {
			if tool.InputSchema.Properties[name] == nil {
				t.Errorf("%s requires unknown %s", tool.Name, name)
			}
		}
	}
}

func TestSubmitArguments(t *testing.T) {
	s := start(t)
	s.reply("run", fakeReply{Stdout: sent, Stderr: "[rlock] syncing\n"})
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, "api"), 0700); err != nil {
		t.Fatal(err)
	}
	r := s.call("submit_job", fmt.Sprintf(`{"image":"ml-base","command":["sh","-c","echo $HOME; rm x","-gpu","a b"],"project":%q,"cwd":"api","gpu_count":2,"shm_size":"16g","timeout_sec":60,"env":{"B":"x y","A":"$(id)","JOB_ONLY":"1"},"tags":["one","-two"]}`, project))
	if r.Result.IsError || r.Result.Structured["job_id"] != jobID || r.Result.Structured["host"] != "gpubox" || r.Result.Structured["status"] != "queued" {
		t.Fatalf("result = %+v", r)
	}
	s.call("submit_job", `{"image":"a/b:c","command":["true"]}`)
	calls := s.calls()
	want := []string{"run", "-target", "pc", "-image", "ml-base", "-gpu", "2", "-shm-size", "16g", "-timeout", "60s", "-env", "A=$(id)", "-env", "B=x y", "-env", "JOB_ONLY=1", "-tag", "one", "-tag", "-two", "-detach", "--", "sh", "-c", "echo $HOME; rm x", "-gpu", "a b"}
	if !slices.Equal(calls[0].Args, want) {
		t.Errorf("args = %q", calls[0].Args)
	}
	dir, _ := filepath.EvalSymlinks(filepath.Join(project, "api"))
	if ran, _ := filepath.EvalSymlinks(calls[0].Dir); ran == "" || ran != dir {
		t.Errorf("ran in %s", calls[0].Dir)
	}
	if calls[0].Env != "" || calls[0].Stdin != "" {
		t.Errorf("rlock got env %q, stdin %q", calls[0].Env, calls[0].Stdin)
	}
	if want := []string{"run", "-target", "pc", "-image", "a/b:c", "-timeout", "3600s", "-detach", "--", "true"}; !slices.Equal(calls[1].Args, want) {
		t.Errorf("default args = %q", calls[1].Args)
	}
}

func TestRejectedArguments(t *testing.T) {
	s := start(t)
	project, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(project, "link")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ tool, args string }{
		{"submit_job", `{"command":["true"]}`},
		{"submit_job", `{"image":"","command":["true"]}`},
		{"submit_job", `{"image":"-privileged","command":["true"]}`},
		{"submit_job", `{"image":"a b","command":["true"]}`},
		{"submit_job", `{"image":"a"}`},
		{"submit_job", `{"image":"a","command":[]}`},
		{"submit_job", `{"image":"a","command":"true"}`},
		{"submit_job", `{"image":"a","command":["a\u0000b"]}`},
		{"submit_job", `{"image":"a","command":["true"],"gpu_count":-1}`},
		{"submit_job", `{"image":"a","command":["true"],"timeout_sec":0}`},
		{"submit_job", `{"image":"a","command":["true"],"timeout_sec":86401}`},
		{"submit_job", `{"image":"a","command":["true"],"shm_size":"8g --privileged"}`},
		{"submit_job", `{"image":"a","command":["true"],"env":{"A=B":"c"}}`},
		{"submit_job", `{"image":"a","command":["true"],"env":{"A":"\u0000"}}`},
		{"submit_job", `{"image":"a","command":["true"],"tags":["a\nb"]}`},
		{"submit_job", `{"image":"a","command":["true"],"project":"relative"}`},
		{"submit_job", `{"image":"a","command":["true"],"cwd":"/does/not/exist"}`},
		{"submit_job", fmt.Sprintf(`{"image":"a","command":["true"],"project":%q,"cwd":".."}`, project)},
		{"submit_job", fmt.Sprintf(`{"image":"a","command":["true"],"project":%q,"cwd":"link"}`, project)},
		{"submit_job", `{"image":"a","command":["true"],"mounts":["/:/host"]}`},
		{"get_job_status", `{}`},
		{"get_job_status", `{"job_id":"-json"}`},
		{"get_job_status", `{"job_id":"a/../b"}`},
		{"get_job_logs", `{"job_id":"a","stream":"both"}`},
		{"get_job_logs", `{"job_id":"a","max_bytes":65537}`},
		{"get_job_logs", `{"job_id":"a","tail_lines":0}`},
		{"get_job_logs", `{"job_id":"a","byte_offset":-1}`},
		{"cancel_job", `{"job_id":"a","grace_sec":301}`},
		{"list_jobs", `{"limit":101}`},
		{"list_jobs", `{"status":"-json"}`},
		{"gpu_status", `{"host":"x"}`},
	} {
		if r := s.call(tc.tool, tc.args); !r.Result.IsError || r.text() == "" {
			t.Errorf("%s %s was accepted: %+v", tc.tool, tc.args, r)
		}
	}
	if calls := s.calls(); len(calls) != 0 {
		t.Errorf("ran %v", calls)
	}
}

func TestQueries(t *testing.T) {
	s := start(t)
	for _, name := range []string{"job-status", "job-logs", "job-cancel", "gpu-status"} {
		s.reply(name, fakeReply{Stdout: `{"size":9007199254740993,"text":"<a>"}`})
	}
	s.reply("job-list", fakeReply{Stdout: `[{"job_id":"a"}]`})
	s.reply("images", fakeReply{Stdout: `null`})
	for _, tc := range []struct{ tool, args, want, text string }{
		{"get_job_status", `{"job_id":"abc"}`, "job status abc -json", `{"size":9007199254740993,"text":"<a>"}`},
		{"get_job_logs", `{"job_id":"abc"}`, "job logs abc -stream combined -tail 100 -max-bytes 32768 -json", ""},
		{"get_job_logs", `{"job_id":"abc","stream":"stderr","byte_offset":0,"max_bytes":10}`, "job logs abc -stream stderr -offset 0 -max-bytes 10 -json", ""},
		{"get_job_logs", `{"job_id":"abc","tail_lines":5,"byte_offset":7}`, "job logs abc -stream combined -tail 5 -offset 7 -max-bytes 32768 -json", ""},
		{"cancel_job", `{"job_id":"abc"}`, "job cancel abc -json", ""},
		{"cancel_job", `{"job_id":"abc","force":true,"grace_sec":0}`, "job cancel abc -grace 0s -force -json", ""},
		{"list_jobs", `{}`, "job list -no-batches -limit 20 -json", `{"jobs":[{"job_id":"a"}]}`},
		{"list_jobs", `{"status":"timed_out","limit":3}`, "job list -no-batches -limit 3 -status timed_out -json", ""},
		{"gpu_status", `null`, "gpu status -pc -json", ""},
		{"list_base_images", `{}`, "images -pc -json", `{"images":[]}`},
	} {
		r := s.call(tc.tool, tc.args)
		calls := s.calls()
		if got := strings.Join(calls[len(calls)-1].Args, " "); got != tc.want || r.Result.IsError {
			t.Errorf("%s %s ran %q: %+v", tc.tool, tc.args, got, r)
		}
		if tc.text != "" && r.text() != tc.text {
			t.Errorf("%s answered %s", tc.tool, r.text())
		}
	}
}

func TestBoundedOutput(t *testing.T) {
	s := start(t)
	files := make([]string, 20000)
	for i := range files {
		files[i] = fmt.Sprintf("artifacts/checkpoint-%d", i)
	}
	data, err := json.Marshal(map[string]any{"job_id": "a", "status": "succeeded", "artifacts": files})
	if err != nil {
		t.Fatal(err)
	}
	s.reply("job-status", fakeReply{Stdout: string(data)})
	r := s.call("get_job_status", `{"job_id":"a"}`)
	if r.Result.IsError || len(r.text()) > 64<<10 || r.Result.Structured["mcp_truncated"] != true || r.Result.Structured["status"] != "succeeded" {
		t.Errorf("long status: %d bytes, %.200s", len(r.text()), r.text())
	}
	log, err := json.Marshal(map[string]any{"text": strings.Repeat("\x01", 64<<10), "next_offset": 65536})
	if err != nil {
		t.Fatal(err)
	}
	s.reply("job-logs", fakeReply{Stdout: string(log)})
	r = s.call("get_job_logs", `{"job_id":"a","max_bytes":65536}`)
	if got, _ := r.Result.Structured["text"].(string); len(got) != 64<<10 || r.Result.Structured["mcp_truncated"] != nil {
		t.Errorf("a full page of log was cut to %d bytes", len(got))
	}
	for name, reply := range map[string]fakeReply{
		"too much":   {Stdout: `"` + strings.Repeat("x", 3<<20) + `"`},
		"no JSON":    {Stdout: "hello"},
		"two values": {Stdout: "{}{}"},
		"scalar":     {Stdout: "1"},
		"failure":    {Exit: 1, Stderr: strings.Repeat("x", 1<<20) + "the reason"},
	} {
		s.reply("gpu-status", reply)
		if r := s.call("gpu_status", `{}`); !r.Result.IsError || len(r.text()) > 5<<10 || name == "failure" && !strings.HasSuffix(r.text(), "the reason") {
			t.Errorf("%s: %.200s", name, r.text())
		}
	}
}

func TestIdempotency(t *testing.T) {
	s := start(t)
	s.reply("run", fakeReply{Stdout: sent})
	s.reply("job-status", fakeReply{Stdout: `{"job_id":"` + jobID + `","status":"running"}`})
	const args = `{"image":"a","command":["true"],"env":{"A":"1","B":"2"},"idempotency_key":"k/1"}`
	first := s.begin("submit_job", args)
	second := s.begin("submit_job", args)
	fresh := 0
	for range 2 {
		var r result
		s.receive(&r)
		if r.Result.Structured["job_id"] != jobID || r.Result.Structured["host"] != "gpubox" {
			t.Fatalf("result = %+v", r)
		}
		if r.Result.Structured["deduplicated"] == nil {
			fresh++
		} else if r.Result.Structured["status"] != "running" {
			t.Errorf("status = %v", r.Result.Structured["status"])
		}
	}
	if n := s.count("run"); n != 1 || fresh != 1 {
		t.Fatalf("requests %d and %d ran %d jobs, %d fresh", first, second, n, fresh)
	}
	again := connect(t, s.dir)
	if r := again.call("submit_job", args); r.Result.Structured["deduplicated"] != true {
		t.Errorf("after a restart: %+v", r)
	}
	if r := again.call("submit_job", `{"image":"b","command":["true"],"idempotency_key":"k/1"}`); !r.Result.IsError {
		t.Errorf("other arguments: %+v", r)
	}
	if n := s.count("run"); n != 1 {
		t.Errorf("%d jobs", n)
	}
	s.call("submit_job", `{"image":"a","command":["true"],"idempotency_key":"k/2"}`)
	s.call("submit_job", `{"image":"a","command":["true"]}`)
	s.call("submit_job", `{"image":"a","command":["true"]}`)
	if n := s.count("run"); n != 4 {
		t.Errorf("%d jobs", n)
	}
	keys, err := filepath.Glob(filepath.Join(s.dir, "state", ".mcp-keys", "*"))
	if err != nil || len(keys) != 2 {
		t.Fatalf("keys = %v, %v", keys, err)
	}
	for _, key := range keys {
		old := time.Now().Add(-8 * 24 * time.Hour)
		if err := os.Chtimes(key, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if r := s.call("submit_job", args); r.Result.Structured["deduplicated"] != nil || s.count("run") != 5 {
		t.Errorf("after a week: %+v", r)
	}
}

func TestIdempotencyAfterFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		reply fakeReply
		retry bool
	}{
		"bad flag":     {fakeReply{Exit: 2, Stderr: "flag provided but not defined"}, true},
		"unreachable":  {fakeReply{Exit: 125, Stderr: "[rlock] gpubox: " + remote.ErrUnavailable.Error()}, true},
		"not sent":     {fakeReply{Exit: 125, Stderr: "[rlock] " + remote.ErrNotSent.Error() + ": sync"}, true},
		"unknown":      {fakeReply{Exit: 125, Stderr: "[rlock] lost the connection"}, false},
		"no id":        {fakeReply{Stdout: `{"host":"gpubox"}`}, false},
		"unclear text": {fakeReply{Stdout: "queued"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := start(t)
			s.reply("run", tc.reply)
			const args = `{"image":"a","command":["true"],"idempotency_key":"k"}`
			if r := s.call("submit_job", args); !r.Result.IsError {
				t.Fatalf("result = %+v", r)
			}
			s.reply("run", fakeReply{Stdout: sent})
			r := s.call("submit_job", args)
			if r.Result.IsError == tc.retry || (s.count("run") == 2) != tc.retry {
				t.Errorf("retry = %+v", r)
			}
			if !tc.retry && !strings.Contains(r.text(), "list_jobs") {
				t.Errorf("message = %s", r.text())
			}
		})
	}
}

func TestWait(t *testing.T) {
	const args = `{"image":"a","command":["true"],"detach":false}`
	status := func(state string) fakeReply {
		return fakeReply{Stdout: fmt.Sprintf(`{"job_id":%q,"status":%q,"exit_code":3}`, jobID, state)}
	}
	t.Run("finished", func(t *testing.T) {
		for _, state := range []string{"succeeded", "failed", "cancelled", "timed_out"} {
			s := start(t)
			s.reply("run", fakeReply{Stdout: sent})
			s.reply("job-status", status("running"))
			s.reply("job-status.next", fakeReply{Exit: 1})
			id := s.begin("submit_job", args)
			s.waitFor("job", "status")
			s.reply("job-status", status(state))
			var r result
			s.receive(&r)
			if r.ID != float64(id) || r.Result.IsError || r.Result.Structured["status"] != state || r.Result.Structured["host"] != "gpubox" || r.Result.Structured["exit_code"] != 3.0 {
				t.Errorf("result = %+v", r)
			}
			if !slices.Contains(s.calls()[0].Args, "-detach") || s.count("job", "cancel") != 0 {
				t.Errorf("calls = %v", s.calls())
			}
		}
	})
	t.Run("lost", func(t *testing.T) {
		s := start(t)
		s.reply("run", fakeReply{Stdout: sent})
		s.reply("job-status", fakeReply{Exit: 1, Stderr: "no route"})
		r := s.call("submit_job", args)
		if !r.Result.IsError || !strings.Contains(r.text(), jobID) || !strings.Contains(r.text(), "no route") || s.count("job", "cancel") != 0 {
			t.Errorf("result = %+v", r)
		}
	})
	for name, end := range map[string]func(*session, int64){
		"cancelled by the client": func(s *session, id int64) {
			s.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":%d}}`, id))
		},
		"server stopped": func(s *session, _ int64) { s.stop() },
	} {
		t.Run(name, func(t *testing.T) {
			s := start(t)
			s.reply("run", fakeReply{Stdout: sent})
			s.reply("job-status", status("running"))
			s.reply("job-cancel", status("cancelled"))
			id := s.begin("submit_job", args)
			s.waitFor("job", "status")
			end(s, id)
			if name == "server stopped" {
				go io.Copy(io.Discard, s.lines)
				if err := <-s.done; !errors.Is(err, context.Canceled) {
					t.Errorf("Serve = %v", err)
				}
			} else {
				s.waitFor("job", "cancel", jobID, "-json")
				s.send(`{"jsonrpc":"2.0","id":"after","method":"ping"}`)
				var r result
				if s.receive(&r); r.ID != "after" {
					t.Errorf("answered a cancelled request: %+v", r)
				}
			}
			if s.count("job", "cancel", jobID, "-json") != 1 {
				t.Errorf("calls = %v", s.calls())
			}
		})
	}
}

func TestCancelledSubmission(t *testing.T) {
	s := start(t)
	s.reply("run", fakeReply{Hang: true, Stdout: sent})
	s.reply("job-cancel", fakeReply{Stdout: "{}"})
	id := s.begin("submit_job", `{"image":"a","command":["true"]}`)
	s.waitFor("run")
	s.reply("job-list", fakeReply{Stdout: "[]"})
	if r := s.call("list_jobs", `{}`); r.Result.IsError {
		t.Errorf("a slow submission blocks other tools: %+v", r)
	}
	s.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":%d}}`, id))
	s.waitFor("job", "cancel", jobID)
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestBrokenOutput(t *testing.T) {
	in, w := io.Pipe()
	defer w.Close()
	go io.WriteString(w, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	if err := mcp.Serve(t.Context(), in, brokenPipe{}, mcp.Options{GPU: true}); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("Serve = %v", err)
	}
}
