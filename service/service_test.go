package service_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/service"
)

func TestPlist(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		cfg      service.Config
		contains []string
	}{
		"plain": {
			cfg:      service.Config{Binary: "/Users/me/.local/bin/rlock", Addr: "127.0.0.1:7373", LogDir: "/Users/me/.local/state/rlock"},
			contains: []string{"<string>dev.rlock.dashboard</string>", "<string>dashboard</string>", "<string>127.0.0.1:7373</string>", "<key>RunAtLoad</key>", "/Users/me/.local/state/rlock/dashboard.log"},
		},
		"escapes paths and passes env": {
			cfg:      service.Config{Binary: "/tmp/a & b/<rlock>", Addr: "127.0.0.1:1", LogDir: "/tmp", Env: map[string]string{"RLOCK_DIR": "/x&y"}},
			contains: []string{"/tmp/a &amp; b/&lt;rlock&gt;", "<key>RLOCK_DIR</key>", "<string>/x&amp;y</string>"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := string(service.Plist(tc.cfg))
			for _, want := range tc.contains {
				if !strings.Contains(got, want) {
					t.Errorf("plist missing %q:\n%s", want, got)
				}
			}
			lint, err := exec.LookPath("plutil")
			if err != nil {
				return
			}
			path := filepath.Join(t.TempDir(), "x.plist")
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(lint, "-lint", path).CombinedOutput(); err != nil {
				t.Errorf("plutil -lint: %v: %s", err, out)
			}
		})
	}
}

func TestJobPlist(t *testing.T) {
	t.Parallel()
	got := string(service.JobPlist(service.Job{Label: "dev.rlock.test", Args: []string{"/bin/rlock", "ec2", "tidy"}, Interval: time.Minute, Log: "/tmp/a & b.log", Env: map[string]string{"PATH": "/x:/y"}}))
	for _, want := range []string{"<string>dev.rlock.test</string>", "<string>tidy</string>", "<key>StartInterval</key>\n\t<integer>60</integer>", "<key>RunAtLoad</key>", "/tmp/a &amp; b.log", "<string>/x:/y</string>"} {
		if !strings.Contains(got, want) {
			t.Errorf("plist lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "KeepAlive") {
		t.Error("launchd would start it again at once")
	}
	lint, err := exec.LookPath("plutil")
	if err != nil {
		return
	}
	path := filepath.Join(t.TempDir(), "x.plist")
	if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), lint, "-lint", path).CombinedOutput(); err != nil {
		t.Errorf("plutil -lint: %v: %s", err, out)
	}
}
