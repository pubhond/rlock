package remote

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const oldRsync = `echo 'rsync  version 3.2.7  protocol version 31'`

func TestReceiveRefusesAnOldRsync(t *testing.T) {
	for name, tc := range map[string]struct {
		rsync   string
		refused bool
	}{
		"before the fixes":        {rsync: oldRsync, refused: true},
		"with some of the fixes":  {rsync: `echo 'rsync  version 3.4.4  protocol version 32'`, refused: true},
		"macOS before openrsync":  {rsync: `echo 'rsync  version 2.6.9  protocol version 29'`, refused: true},
		"letter in the version":   {rsync: `echo 'rsync  version v3.3.0  protocol version 31'`, refused: true},
		"line before the version": {rsync: "echo; " + oldRsync, refused: true},
		"with the fixes":          {rsync: `echo 'rsync  version 3.5.0  protocol version 32'`},
		"Ubuntu with the fixes":   {rsync: `echo 'rsync  version 3.2.8  protocol version 31'`},
		"newer":                   {rsync: `echo 'rsync  version 3.10.1  protocol version 32'`},
		"next major version":      {rsync: `echo 'rsync  version 4.0.0  protocol version 33'`},
		"openrsync":               {rsync: `printf 'openrsync: protocol version 29\nrsync version 2.6.9 compatible\n'`},
		"no answer":               {rsync: `exit 1`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("RLOCK_DIR", t.TempDir())
			stub(t, map[string]string{"rsync": tc.rsync})
			pulled := false
			err := Receive("job", t.TempDir(), func(string) error {
				pulled = true
				return nil
			}, func(name string) string { return name })
			if pulled == tc.refused || (err != nil) != tc.refused {
				t.Errorf("pulled = %v, err = %v, want it refused: %v", pulled, err, tc.refused)
			}
			if tc.refused && err != nil && !strings.Contains(err.Error(), "3.5.0") {
				t.Errorf("err = %v, want it to name the version that is needed", err)
			}
		})
	}
}

func TestNothingIsSentWithAnOldRsync(t *testing.T) {
	called := filepath.Join(t.TempDir(), "called")
	t.Setenv("CALLED", called)
	stub(t, map[string]string{"rsync": oldRsync, "ssh": `touch "$CALLED"; exit 255`})
	_, err := Plan{Host: "pc"}.Run(t.Context(), Job{})
	if !errors.Is(err, ErrNotSent) || !strings.Contains(err.Error(), "rsync") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(called); !os.IsNotExist(err) {
		t.Errorf("the PC was asked: %v", err)
	}
}
