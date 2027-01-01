package hook_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/hook"
	"github.com/pubhond/rlock/lock"
)

func run(t *testing.T, h hook.Handler, payload string) string {
	t.Helper()
	var out bytes.Buffer
	if err := h.Handle(strings.NewReader(payload), &out); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	return out.String()
}

func payload(tool, command string) string {
	b, _ := json.Marshal(map[string]any{
		"tool_name":  tool,
		"tool_input": map[string]string{"command": command},
		"cwd":        "/nonexistent",
	})
	return string(b)
}

func TestHandle(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		tool, command string
		wantDeny      bool
		wantContains  []string
	}{
		"heavy is denied with wrapped command": {
			tool: "Bash", command: "go test ./...", wantDeny: true,
			wantContains: []string{"rlock run -- go test ./...", "WHY", "released automatically", "CURRENT STATE: free"},
		},
		"compound command wrapped in bash -c": {
			tool: "Bash", command: "cd api && go test ./...", wantDeny: true,
			wantContains: []string{`rlock run -- bash -c 'cd api && go test ./...'`},
		},
		"quotes are escaped": {
			tool: "Bash", command: `go test -run 'TestA' ./...`, wantDeny: true,
			wantContains: []string{`rlock run -- bash -c 'go test -run '\''TestA'\'' ./...'`},
		},
		"light command passes":   {tool: "Bash", command: "git status"},
		"already wrapped passes": {tool: "Bash", command: "rlock run -- go test ./..."},
		"other tool passes":      {tool: "Read", command: "go test ./..."},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := hook.Handler{GlobalConfig: "", LockRoot: t.TempDir()}
			got := run(t, h, payload(tc.tool, tc.command))
			if !tc.wantDeny {
				if got != "" {
					t.Fatalf("output = %q, want none", got)
				}
				return
			}
			var parsed struct {
				HookSpecificOutput struct {
					HookEventName            string `json:"hookEventName"`
					PermissionDecision       string `json:"permissionDecision"`
					PermissionDecisionReason string `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal([]byte(got), &parsed); err != nil {
				t.Fatalf("output is not JSON: %v\n%s", err, got)
			}
			out := parsed.HookSpecificOutput
			if out.HookEventName != "PreToolUse" || out.PermissionDecision != "deny" {
				t.Errorf("event/decision = %q/%q, want PreToolUse/deny", out.HookEventName, out.PermissionDecision)
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(out.PermissionDecisionReason, want) {
					t.Errorf("reason missing %q:\n%s", want, out.PermissionDecisionReason)
				}
			}
		})
	}
}

func TestHandleReportsHolder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	r, err := lock.Open(root, "heavy")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := r.Acquire(t.Context(), lock.Info{Project: "shop-app", Command: "make ui-e2e", PID: 4242}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()

	got := run(t, hook.Handler{LockRoot: root}, payload("Bash", "go test ./..."))
	for _, want := range []string{"held by shop-app", "make ui-e2e", "pid 4242"} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q:\n%s", want, got)
		}
	}
}

func TestHandleCrossProject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for dir, body := range map[string]string{
		"acme": `{"match":["make check-web(\\s|$)"]}`,
		"shop": `{"resource":"gpu","match":["make stack-e2e(\\s|$)"]}`,
	} {
		p := filepath.Join(root, dir)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, ".rlock.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	acme := filepath.Join(root, "acme")
	cases := map[string]struct {
		command      string
		wantDeny     bool
		wantContains []string
	}{
		"other project target uses its resource": {
			command: "cd ../shop && make stack-e2e", wantDeny: true,
			wantContains: []string{"rlock run -resource gpu -- bash -c 'cd ../shop && make stack-e2e'", "CURRENT STATE: free"},
		},
		"make -C other project": {
			command: "make -C ../shop stack-e2e", wantDeny: true,
			wantContains: []string{"rlock run -resource gpu -- make -C ../shop stack-e2e"},
		},
		"own project keeps default resource": {
			command: "make check-web", wantDeny: true,
			wantContains: []string{"rlock run -- make check-web"},
		},
		"bash -c body": {
			command: "bash -c 'make check-web'", wantDeny: true,
			wantContains: []string{"make check-web"},
		},
		"unrelated passes": {command: "cd ../shop && make db-up"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, err := json.Marshal(map[string]any{
				"tool_name":  "Bash",
				"tool_input": map[string]string{"command": tc.command},
				"cwd":        acme,
			})
			if err != nil {
				t.Fatal(err)
			}
			got := run(t, hook.Handler{LockRoot: t.TempDir()}, string(b))
			if !tc.wantDeny {
				if got != "" {
					t.Fatalf("output = %q, want none", got)
				}
				return
			}
			var parsed struct {
				HookSpecificOutput struct {
					PermissionDecision       string `json:"permissionDecision"`
					PermissionDecisionReason string `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal([]byte(got), &parsed); err != nil {
				t.Fatalf("output is not JSON: %v\n%s", err, got)
			}
			if parsed.HookSpecificOutput.PermissionDecision != "deny" {
				t.Errorf("decision = %q, want deny", parsed.HookSpecificOutput.PermissionDecision)
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(parsed.HookSpecificOutput.PermissionDecisionReason, want) {
					t.Errorf("reason missing %q:\n%s", want, parsed.HookSpecificOutput.PermissionDecisionReason)
				}
			}
		})
	}
}

func TestHandleMalformedInput(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	err := hook.Handler{LockRoot: t.TempDir()}.Handle(strings.NewReader("not json"), &out)
	if err == nil {
		t.Error("Handle(malformed) = nil error, want error")
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want none (fail open)", out.String())
	}
}

func TestWrap(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ in, want string }{
		"plain":    {"make integration", "rlock run -- make integration"},
		"and":      {"a && b", "rlock run -- bash -c 'a && b'"},
		"env var":  {"X=1 go test", "rlock run -- bash -c 'X=1 go test'"},
		"flag eq":  {"go test -run=Foo ./...", "rlock run -- go test -run=Foo ./..."},
		"dollar":   {"go test $PKG", "rlock run -- bash -c 'go test $PKG'"},
		"newlines": {"a\nb", "rlock run -- bash -c 'a\nb'"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := hook.Wrap(tc.in); got != tc.want {
				t.Errorf("Wrap(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestHandleAsksBeforeUp(t *testing.T) {
	t.Parallel()
	for command, asks := range map[string]bool{
		"rlock ec2 up":                                      true,
		"~/.local/bin/rlock ec2 up -hours 2":                true,
		"cd x && rlock ec2 up":                              true,
		"RLOCK_DIR=/x nohup rlock ec2 up":                   true,
		"bash -c 'rlock ec2 up'":                            true,
		"rlock ec2 up; go test ./...":                       true,
		"rlock ec2 start a":                                 true,
		"rlock ec2 down":                                    false,
		"rlock ec2 status":                                  false,
		"echo rlock ec2 up":                                 false,
		"git commit -m 'rlock ec2 up starts it'":            false,
		"cat > x <<'EOF'\nrlock ec2 up\nEOF":                false,
		"rlock run -target ec2 -- echo rlock ec2 up":        false,
		"rlock run -- rlock ec2 up":                         true,
		"rlock run -wait 2h -- bash -c 'rlock ec2 start a'": true,
	} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			got := run(t, hook.Handler{LockRoot: t.TempDir()}, payload("Bash", command))
			if !asks {
				if got != "" {
					t.Fatalf("output = %q, want none", got)
				}
				return
			}
			for _, want := range []string{`"permissionDecision":"ask"`, "costs money", "Only the user"} {
				if !strings.Contains(got, want) {
					t.Errorf("output lacks %q:\n%s", want, got)
				}
			}
		})
	}
}

func TestPlacesWithoutAWorker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ec2-adhoc.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := hook.Handler{GlobalConfig: filepath.Join(dir, "config.json"), LockRoot: t.TempDir()}
	got := run(t, h, payload("Bash", "go test ./..."))
	if !strings.Contains(got, "no EC2 worker is up, and only the user starts one, with rlock ec2 up") || strings.Contains(got, "rlock run -target ec2") {
		t.Errorf("output:\n%s", got)
	}
}

func TestHandleBlocksUpInCodex(t *testing.T) {
	t.Parallel()
	in := `{"hook_event_name":"PreToolUse","turn_id":"t1","tool_name":"Bash","tool_input":{"command":"rlock ec2 up"},"cwd":"/nonexistent"}`
	got := run(t, hook.Handler{LockRoot: t.TempDir()}, in)
	for _, want := range []string{`"permissionDecision":"deny"`, "costs money", "run it themselves"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
}

func TestHandleAdvisesSessions(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		event       string
		files       map[string]string
		want, never []string
	}{
		"session, nothing set up": {event: "SessionStart", want: []string{"rlock run --", "75", "125"}, never: []string{"EC2", "PC", "-target"}},
		"subagent":                {event: "SubagentStart", want: []string{"rlock run --"}},
		"with a PC":               {event: "SessionStart", files: map[string]string{"remote.json": `{"host":"pc"}`}, want: []string{"the PC"}, never: []string{"EC2", "-target here"}},
		"projects without a PC":   {event: "SessionStart", files: map[string]string{"remote.json": `{"projects":{"/code/app":{}}}`}, want: []string{"rlock run --"}, never: []string{"PC"}},
		"with EC2":                {event: "SessionStart", files: map[string]string{"ec2-adhoc.json": "{}"}, want: []string{"-target here", "by themselves", "rlock ec2 up"}, never: []string{"the PC", "-target mac"}},
		"EC2 switched off":        {event: "SessionStart", files: map[string]string{"ec2-adhoc.json": "{}", "config.json": `{"targets":{"ec2":{"allow":false}}}`}, never: []string{"EC2"}},
		"another event":           {event: "Stop", never: []string{"rlock"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for file, text := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			h := hook.Handler{GlobalConfig: filepath.Join(dir, "config.json"), LockRoot: t.TempDir()}
			got := run(t, h, `{"hook_event_name":"`+tc.event+`","source":"startup","cwd":"/nonexistent"}`)
			var out struct {
				HookSpecificOutput map[string]string `json:"hookSpecificOutput"`
			}
			if got != "" {
				if err := json.Unmarshal([]byte(got), &out); err != nil {
					t.Fatal(err)
				}
				if len(out.HookSpecificOutput) != 2 || out.HookSpecificOutput["hookEventName"] != tc.event {
					t.Errorf("output = %s", got)
				}
			}
			advice := out.HookSpecificOutput["additionalContext"]
			for _, want := range tc.want {
				if !strings.Contains(advice, want) {
					t.Errorf("advice lacks %q:\n%s", want, advice)
				}
			}
			for _, never := range tc.never {
				if strings.Contains(advice, never) {
					t.Errorf("advice has %q:\n%s", never, advice)
				}
			}
		})
	}
}
