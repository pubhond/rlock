package hook_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/hook"
)

func BenchmarkHandle(b *testing.B) {
	dir := b.TempDir()
	config := filepath.Join(dir, "config.json")
	if err := os.WriteFile(config, []byte(`{"jobs": 2, "match": ["make (check|integration)(\\s|$)"], "isolated": ["(\\S*/)?scripts/with-db\\.sh"]}`), 0o600); err != nil {
		b.Fatal(err)
	}
	h := hook.Handler{GlobalConfig: config, LockRoot: filepath.Join(dir, "locks")}
	for name, command := range map[string]string{
		"Harmless": "git status && ls -la",
		"Blocked":  "cd api && go test ./...",
	} {
		b.Run(name, func(b *testing.B) {
			in, err := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": dir, "tool_input": map[string]string{"command": command}})
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := h.Handle(strings.NewReader(string(in)), io.Discard); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
