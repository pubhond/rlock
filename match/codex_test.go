package match_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestCodexSessionDir(t *testing.T) {
	t.Parallel()
	const (
		thread = "01900000-0000-7000-8000-000000000001"
		broken = "01900000-0000-7000-8000-000000000002"
	)
	home := t.TempDir()
	day := filepath.Join(home, "sessions", "2026", "12", "20")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, body := range map[string]string{
		thread: `{"type":"session_meta","payload":{"id":"` + thread + `","cwd":"/code/acme-app"}}` + "\n" + `{"type":"event_msg","payload":{"cwd":"/elsewhere"}}` + "\n",
		broken: "{nope\n",
	} {
		if err := os.WriteFile(filepath.Join(day, "rollout-2026-12-20T13-03-28-"+id+".jsonl"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tests := map[string]struct {
		thread string
		want   string
	}{
		"known session":  {thread: thread, want: "/code/acme-app"},
		"unknown":        {thread: "01900000-0000-7000-8000-ffffffffffff", want: ""},
		"broken file":    {thread: broken, want: ""},
		"not in Codex":   {thread: "", want: ""},
		"not a plain id": {thread: "*", want: ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.CodexSessionDir(home, tc.thread); got != tc.want {
				t.Errorf("CodexSessionDir(%q) = %q, want %q", tc.thread, got, tc.want)
			}
		})
	}
}
