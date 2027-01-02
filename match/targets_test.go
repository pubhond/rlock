package match_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestHasPC(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		file string
		want bool
	}{
		"no file":               {"", false},
		"a PC":                  {`{"host":"my-pc","projects":{}}`, true},
		"a list of hosts":       {`{"hosts":["my-pc"],"projects":{}}`, true},
		"only projects":         {`{"projects":{"/code/app":{}}}`, false},
		"a file to be repaired": {`{"host":`, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			global := filepath.Join(t.TempDir(), "config.json")
			if tc.file != "" {
				if err := os.WriteFile(filepath.Join(filepath.Dir(global), "remote.json"), []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := match.HasPC(global); got != tc.want {
				t.Errorf("HasPC = %t, want %t", got, tc.want)
			}
			for _, p := range (match.Config{}).Places(global) {
				if p.Name == "pc" && (p.Configured != tc.want || p.Up != tc.want) {
					t.Errorf("place = %+v, want it set up: %t", p, tc.want)
				}
			}
		})
	}
}
