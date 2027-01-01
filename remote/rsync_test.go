package remote

import (
	"bytes"
	"compress/gzip"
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
		"before the fixes":       {rsync: oldRsync, refused: true},
		"just before the fixes":  {rsync: `echo 'rsync  version v3.3.0  protocol version 31'`, refused: true},
		"macOS before openrsync": {rsync: `echo 'rsync  version 2.6.9  protocol version 29'`, refused: true},
		"with the fixes":         {rsync: `echo 'rsync  version 3.4.0  protocol version 32'`},
		"newer":                  {rsync: `echo 'rsync  version 3.4.1  protocol version 32'`},
		"next major version":     {rsync: `echo 'rsync  version 4.0.0  protocol version 33'`},
		"openrsync":              {rsync: `printf 'openrsync: protocol version 29\nrsync version 2.6.9 compatible\n'`},
		"no answer":              {rsync: `exit 1`},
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
			if tc.refused && err != nil && !strings.Contains(err.Error(), "3.4.0") {
				t.Errorf("err = %v, want it to name the version that is needed", err)
			}
		})
	}
}

func TestRsyncIsAskedOnce(t *testing.T) {
	t.Setenv("RLOCK_DIR", t.TempDir())
	asked := filepath.Join(t.TempDir(), "asked")
	t.Setenv("ASKED", asked)
	stub(t, map[string]string{"rsync": `echo x >> "$ASKED"; ` + oldRsync})
	for range 3 {
		if err := Receive("job", t.TempDir(), func(string) error { return nil }, func(name string) string { return name }); err == nil {
			t.Error("accepted")
		}
	}
	if data, err := os.ReadFile(asked); err != nil || string(data) != "x\n" {
		t.Errorf("asked %q, err = %v, want once", data, err)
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

func TestDistributionRsyncWithTheFixes(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat(distroRsync); err != nil {
		t.Skip(err)
	}
	other := filepath.Join(t.TempDir(), "rsync")
	write(t, map[string]string{other: "x"})
	for name, tc := range map[string]struct {
		at, changelog string
		refused       bool
	}{
		"fixed in the package":  {at: distroRsync, changelog: "rsync (3.2.7-1) * SECURITY UPDATE - CVE-2024-12087"},
		"not fixed":             {at: distroRsync, changelog: "rsync (3.2.7-1) * CVE-2022-29154", refused: true},
		"no changelog":          {at: distroRsync, refused: true},
		"another rsync in PATH": {at: other, changelog: "CVE-2024-12087", refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "changelog.gz")
			if tc.changelog != "" {
				var packed bytes.Buffer
				zip := gzip.NewWriter(&packed)
				if _, err := zip.Write([]byte(tc.changelog)); err != nil {
					t.Fatal(err)
				}
				if err := zip.Close(); err != nil {
					t.Fatal(err)
				}
				write(t, map[string]string{file: packed.String()})
			}
			err := judgeRsync("rsync  version 3.2.7  protocol version 31\n", tc.at, file)
			if (err != nil) != tc.refused {
				t.Errorf("err = %v, want it refused: %v", err, tc.refused)
			}
		})
	}
}
