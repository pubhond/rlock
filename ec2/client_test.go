package ec2_test

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/dashboard"
	"github.com/pubhond/rlock/dashboard/dashtest"
	"github.com/pubhond/rlock/ec2"
	"github.com/pubhond/rlock/remote"
)

func TestPersonalConfiguration(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		data, body string
		valid      bool
	}{
		"absent":        {body: "null"},
		"invalid":       {data: "{}", body: `"state":"unavailable"`},
		"unknown field": {data: `{"profile":"work","account":"012345678901","instance":"i-12345678","region":"us-east-1","hourly_usd":1,"secret":"bad"}`, body: `"state":"unavailable"`},
		"enabled":       {data: `{"profile":"work","account":"012345678901","instance":"i-12345678","region":"us-east-1","hourly_usd":1}`, valid: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			config := filepath.Join(dir, "config.json")
			if tc.data != "" {
				if err := os.WriteFile(filepath.Join(dir, "ec2.json"), []byte(tc.data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			c, err := ec2.Load(config)
			if (err == nil) != tc.valid {
				t.Fatalf("load error = %v", err)
			}
			if tc.valid {
				code, err := c.Run(t.Context(), dir, []string{"true"}, ec2.Options{Wait: time.Hour})
				if code != 2 || err == nil {
					t.Errorf("unlisted project returned %d, %v", code, err)
				}
				return
			}
			if tc.data == "" && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			handler := dashtest.SignedIn(t, dashboard.Server{GlobalConfig: config, Now: time.Now})
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "http://localhost/api/ec2", nil))
			if !strings.Contains(w.Body.String(), tc.body) {
				t.Errorf("body = %s", w.Body.String())
			}
		})
	}
}

func TestExplicitInputs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		file     string
		ok, link bool
	}{
		"file":    {file: "part.txt", ok: true},
		"SSH":     {file: "id_ed25519"},
		"key":     {file: "secret.pem"},
		"symlink": {file: "escape", link: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src, dst := t.TempDir(), t.TempDir()
			path := filepath.Join(src, tc.file)
			var err error
			if tc.link {
				err = os.Symlink("../outside", path)
			} else {
				err = os.WriteFile(path, []byte("data"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = remote.CopyInputs(src, dst); (err == nil) != tc.ok {
				t.Fatalf("copy error = %v", err)
			}
			if tc.ok {
				got, err := os.ReadFile(filepath.Join(dst, tc.file))
				if err != nil || string(got) != "data" {
					t.Errorf("got %q, %v", got, err)
				}
			}
		})
	}
}

func TestGremlinsProgress(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for name, script := range map[string]string{
		"aws": `#!/bin/sh
case "$*" in
  *get-caller-identity*) echo '{"Account":"012345678901"}' ;;
  *describe-instances*) echo '{"InstanceId":"i-12345678","InstanceLifecycle":"spot","State":{"Name":"running"},"PublicIpAddress":"192.0.2.1"}' ;;
  *) exit 1 ;;
esac
`,
		"ssh": `#!/bin/sh
sed 's|/usr/local/bin/rlock-worker|fake-worker|;s|/etc/systemd/system/rlock.service|unused.service|' | python3 -
`,
		"fake-worker": "#!/bin/sh\necho '{}'\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	batch := filepath.Join(dir, "queue", "jobs", "b")
	for part, line := range map[string]string{
		"baseline":  "0/10 · 0m00s · killed 0 · lived 0 · timed out 0 · errored 0",
		"testing":   "0/10 · 0m00s · killed 0 · lived 0 · timed out 0 · errored 0 · slowest 0m01s/1m00s file.go:1",
		"restarted": "7/10 · 1h05m20s · killed 6 · lived 1 · timed out 0 · errored 0",
		"other":     "8/10 · 0m00s · killed 7 · lived 1 · timed out 0 · errored 0\nStarting another run",
	} {
		out := filepath.Join(batch, "results", part)
		if err := os.MkdirAll(out, 0700); err != nil {
			t.Fatal(err)
		}
		for file, content := range map[string]string{"started": "", "run.log": line + "\n"} {
			if err := os.WriteFile(filepath.Join(out, file), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		now := time.Now().Add(-time.Minute)
		if err := os.Chtimes(filepath.Join(out, "started"), now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(batch, "job.json"), []byte(`{"queued":1,"parts":["baseline","testing","restarted","other"],"project":"p","cwd":".","args":["test"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	records := filepath.Join(dir, "queue", "checkpoints", "b", "testing", "verdicts", "scope")
	if err := os.MkdirAll(records, 0700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		filepath.Join(dir, "queue", "interruptions.json"):                                               `[{"at":123,"parts":2,"saved":4,"window_seconds":91}]`,
		filepath.Join(records, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.json"): "{}",
		filepath.Join(records, "chunk-123.json"):                                                        "{}",
		filepath.Join(records, "uncommitted.json.tmp"):                                                  "{}",
	} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := ec2.Config{Account: "012345678901", Instance: "i-12345678"}
	s, err := cfg.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Interruptions) != 1 || s.Interruptions[0].WindowSeconds != 91 || len(s.Jobs) != 4 || s.Jobs[1].Saved != 1 || s.Jobs[1].Chunks != 1 {
		t.Fatalf("checkpoint history = %+v", s)
	}
	if len(s.Jobs) != 4 || s.Jobs[0].Progress == nil || s.Jobs[0].Progress.Testing || s.Jobs[1].Progress == nil || !s.Jobs[1].Progress.Testing || s.Jobs[2].Progress != nil || s.Jobs[3].Progress != nil {
		t.Fatalf("progress = %+v", s.Jobs)
	}
}
