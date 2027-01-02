package ext_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/ext/exttest"
	"github.com/pubhond/rlock/match"
)

const hello = "../examples/extensions/hello"

// installed is the example extension, switched on, with this program in the place of its own.
func installed(t *testing.T, config, program string) *ext.Loaded {
	t.Helper()
	globalConfig, folder := exttest.Install(t, hello, config)
	if program != "" {
		if err := os.WriteFile(filepath.Join(folder, "hello.sh"), []byte("#!/bin/sh\n"+program+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := match.Load(globalConfig, "")
	if err != nil {
		t.Fatal(err)
	}
	set := ext.Load(cfg, globalConfig, nil, ext.Host{}, ext.Taken{})
	l, ok := set.Find("hello")
	if !ok {
		t.Fatalf("hello is not on: %+v", set.Problems)
	}
	return l
}

func TestExampleAnswersEveryCall(t *testing.T) {
	l := installed(t, `{"extensions":{"hello":{"on":true,"greeting":"Good morning"}}}`, "")
	ctx := t.Context()
	got, err := l.Ext().Tool(ctx, "hello_say", json.RawMessage(`{"name":"Ada"}`))
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := json.Marshal(got); string(text) != `{"greeting":"Good morning, Ada!"}` {
		t.Errorf("tool = %s", text)
	}
	if got := l.Ext().Serve(ctx, ext.Request{Method: "GET", Path: "last"}); got.Status != 200 || string(got.Body) != `{"last":"Ada","greeting":"Good morning"}` {
		t.Errorf("GET last = %+v", got)
	}
	if got := l.Ext().Serve(ctx, ext.Request{Method: "POST", Path: "greet", Body: []byte(`{"name":"Grace"}`)}); got.Status != 200 || !strings.Contains(string(got.Body), "Good morning, Grace!") {
		t.Errorf("POST greet = %+v", got)
	}
	if got := l.Ext().Serve(ctx, ext.Request{Method: "POST", Path: "greet", Body: []byte(`{"name":"<b>"}`)}); got.Status != 400 || got.Error == "" {
		t.Errorf("POST greet with a bad name = %+v", got)
	}
	if got := l.Ext().Serve(ctx, ext.Request{Method: "GET", Path: "nothing"}); got.Status != 404 {
		t.Errorf("GET nothing = %+v", got)
	}
	if got := l.Ext().Serve(ctx, ext.Request{Method: "POST", Path: "greet", Body: []byte(`not json`)}); got.Status != http.StatusBadRequest {
		t.Errorf("a body that is not JSON = %+v", got)
	}
	// What it keeps is in its own folder under the state folder of rlock.
	kept, err := os.ReadFile(filepath.Join(ext.StateDir("hello"), "last"))
	if err != nil || string(kept) != "Grace" {
		t.Errorf("state = %q, %v", kept, err)
	}
	if info, err := os.Stat(ext.StateDir("hello")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("state folder = %v, %v, want mode 0700", info.Mode(), err)
	}
}

func TestBrokenProgramIsOneFailedCall(t *testing.T) {
	tests := map[string]struct {
		program string
		limit   time.Duration
		want    string
	}{
		"ends with an error":   {`echo "no luck" >&2; exit 3`, time.Minute, "no luck"},
		"prints no JSON":       {`echo hello`, time.Minute, "did not print"},
		"prints too much":      {`while :; do echo 0123456789012345678901234567890123456789; done`, time.Minute, "more than"},
		"hangs":                {`sleep 60`, 300 * time.Millisecond, "in time"},
		"hangs with a child":   {`sleep 60 & wait`, 300 * time.Millisecond, "in time"},
		"ignores the end":      {`trap "" TERM INT; while :; do sleep 1; done`, 300 * time.Millisecond, "in time"},
		"is not a program":     {"", time.Minute, ""},
		"reads nothing of it":  {`exec >/dev/null; exit 0`, time.Minute, "did not print"},
		"prints and then dies": {`echo '{"status":200}'; kill -9 $$`, time.Minute, "failed"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			l := installed(t, `{"extensions":{"hello":true}}`, tc.program)
			if tc.program == "" {
				// Not a script at all: the system cannot start it.
				if err := os.WriteFile(filepath.Join(l.Dir, "hello.sh"), []byte{0x7f, 'x'}, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			ctx, stop := context.WithTimeout(t.Context(), tc.limit)
			defer stop()
			began := time.Now()
			_, err := l.Ext().Tool(ctx, "hello_say", nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("tool = %v, want %q", err, tc.want)
			}
			if got := l.Ext().Serve(ctx, ext.Request{Method: "GET", Path: "last"}); got.Status != http.StatusBadGateway || !strings.Contains(got.Error, tc.want) {
				t.Errorf("request = %+v, want %d and %q", got, http.StatusBadGateway, tc.want)
			}
			if took := time.Since(began); took > 20*time.Second {
				t.Errorf("it took %s to give up", took)
			}
		})
	}
}

// Standard output has a limit that fails the call. Standard error has none
// that does: a program may say as much as it likes there.
func TestLimitsOfWhatAProgramPrints(t *testing.T) {
	big := `i=0; while [ $i -lt 400 ]; do printf '%s\n' "0123456789012345678901234567890123456789012345678901234567890123456789"; i=$((i+1)); done`
	tests := map[string]struct{ program, want string }{
		"an answer above the limit": {`head -c 1048575 /dev/zero | tr '\0' ' '; echo '{"a":1}'`, "more than"},
		"an answer just within it":  {`head -c 1000000 /dev/zero | tr '\0' ' '; echo '{"a":1}'`, ""},
		"a chatty tool":             {big + ` >&2; echo '{"a":1}'`, ""},
		"a chatty tool that fails":  {`echo "the reason" >&2; ` + big + ` >&2; exit 1`, "the reason"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			l := installed(t, `{"extensions":{"hello":true}}`, tc.program)
			got, err := l.Ext().Tool(t.Context(), "hello_say", nil)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("tool = %v, want an answer", err)
			case tc.want == "":
				if text, _ := json.Marshal(got); !strings.Contains(string(text), `{"a":1}`) {
					t.Errorf("tool = %.80s", text)
				}
			case err == nil || !strings.Contains(err.Error(), tc.want):
				t.Errorf("tool = %v, want %q", err, tc.want)
			case len(err.Error()) > 4096:
				t.Errorf("the error has %d bytes", len(err.Error()))
			}
		})
	}
}

// A background program that says a lot on standard error keeps running.
func TestChattyBackgroundKeepsRunning(t *testing.T) {
	l := installed(t, `{"extensions":{"hello":true}}`, `n=0; while :; do echo "line $n of a program that talks a lot on standard error" >&2; n=$((n+1)); echo $n > "$RLOCK_EXT_STATE/lines"; [ $n -lt 300 ] || sleep 0.02; done`)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- l.Ext().Background(ctx) }()
	lines := filepath.Join(ext.StateDir("hello"), "lines")
	for began := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		// 300 lines are well over what is kept of standard error.
		text, _ := os.ReadFile(lines)
		if n, _ := strconv.Atoi(strings.TrimSpace(string(text))); n >= 300 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("it ended: %v", err)
		default:
		}
		if time.Since(began) > 20*time.Second {
			t.Fatal("it did not get past what is kept of standard error")
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Errorf("stopped = %v", err)
	}
}

// What a hanging program started is stopped with it.
func TestHangingProgramLeavesNothingBehind(t *testing.T) {
	l := installed(t, `{"extensions":{"hello":true}}`, `(trap "" TERM; while :; do date > "$RLOCK_EXT_STATE/child"; sleep 0.05; done) & wait`)
	ctx, stop := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer stop()
	if _, err := l.Ext().Tool(ctx, "hello_say", nil); err == nil {
		t.Fatal("want an error")
	}
	mark := filepath.Join(ext.StateDir("hello"), "child")
	time.Sleep(200 * time.Millisecond)
	before, _ := os.ReadFile(mark)
	os.Remove(mark)
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Errorf("the child still writes after the call ended (had %q)", before)
	}
}

func TestBackgroundRunsUntilItIsStopped(t *testing.T) {
	l := installed(t, `{"extensions":{"hello":true}}`, "")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- l.Ext().Background(ctx) }()
	alive := filepath.Join(ext.StateDir("hello"), "alive")
	for began := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(alive); err == nil {
			break
		}
		if time.Since(began) > 10*time.Second {
			t.Fatal("the background work did not start")
		}
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("stopped = %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the background work did not stop")
	}
}

// One that ends by itself is an error, so that it is started again later and not at once.
func TestBackgroundThatEnds(t *testing.T) {
	l := installed(t, `{"extensions":{"hello":true}}`, `echo "nothing to do" >&2; exit 1`)
	if err := l.Ext().Background(t.Context()); err == nil || !strings.Contains(err.Error(), "nothing to do") {
		t.Errorf("Background = %v", err)
	}
}

// gone tells whether the loop that writes mark has ended.
func gone(mark string) bool {
	time.Sleep(200 * time.Millisecond)
	os.Remove(mark)
	time.Sleep(300 * time.Millisecond)
	_, err := os.Stat(mark)
	return err != nil
}

const stubborn = `(trap "" TERM; while :; do date > "$RLOCK_EXT_STATE/child"; sleep 0.05; done) &`

// A program that answers and leaves something running: the answer counts, it
// comes at once, and what was left is stopped.
func TestAnswerWithSomethingLeftRunning(t *testing.T) {
	l := installed(t, `{"extensions":{"hello":true}}`, stubborn+` echo '{"ok":true}'`)
	began := time.Now()
	got, err := l.Ext().Tool(t.Context(), "hello_say", nil)
	if err != nil || string(got.(json.RawMessage)) != "{\"ok\":true}\n" {
		t.Fatalf("Tool = %s, %v", got, err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the answer took %s", took)
	}
	if !gone(filepath.Join(ext.StateDir("hello"), "child")) {
		t.Error("what the program started still runs")
	}
}

// Background work that started something that does not listen is stopped all the same.
func TestBackgroundLeavesNothingBehind(t *testing.T) {
	l := installed(t, `{"extensions":{"hello":true}}`, stubborn+` wait`)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- l.Ext().Background(ctx) }()
	mark := filepath.Join(ext.StateDir("hello"), "child")
	for began := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(mark); err == nil {
			break
		}
		if time.Since(began) > 10*time.Second {
			t.Fatal("the background work did not start")
		}
	}
	stop()
	<-done
	if !gone(mark) {
		t.Error("what the program started still runs")
	}
}

// Whoever stops rlock stops the command of an extension: the signal is passed on.
func TestCommandGetsTheSignalOfRlock(t *testing.T) {
	l := installed(t, `{"extensions":{"hello":true}}`, `sleep 20 & trap 'kill $!; exit 7' TERM; kill -TERM $PPID; wait`)
	began := time.Now()
	if code := l.Ext().Command(t.Context(), []string{"hello"}); code != 7 {
		t.Errorf("exit code = %d", code)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("it took %s", took)
	}
}
