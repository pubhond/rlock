package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/download/queue"
)

func writeConfig(t *testing.T, home, name, content string) {
	t.Helper()
	dir := filepath.Join(home, ".config", "rlock")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFeatureSwitches(t *testing.T) {
	bin := buildRLock(t)
	optional := []string{"-detach", "-image", "-gpu", "rlock job", "rlock images", "rlock mcp", "rlock download", "rlock datasets", "-pc", "-target", "-alone", "rlock cleanup", "rlock ec2"}
	tests := map[string]struct {
		config, remote, worker, ec2 string
		shown                       []string
		refused                     [][]string
		allowed                     [][]string
	}{
		"nothing configured": {
			refused: [][]string{
				{"run", "-detach", "--", "true"},
				{"run", "-tag", "a", "--", "true"},
				{"run", "-image", "x", "--", "true"},
				{"run", "-gpu", "1", "--", "true"},
				{"download", "-to", "d", "https://example.org/a"},
				{"datasets"},
				{"gpu", "status"},
				{"images"},
				{"mcp"},
			},
			allowed: [][]string{{"run", "--", "true"}, {"run", "-timeout", "1m", "--", "true"}, {"job", "list", "-local"}},
		},
		"downloads only": {
			config:  `{"features":{"downloads":true}}`,
			shown:   []string{"rlock download"},
			refused: [][]string{{"download", "-dataset", "a-set", "https://example.org/a"}, {"datasets"}},
		},
		"containers, gpu and detach without another machine": {
			config: `{"jobs":2,"features":{"containers":true,"gpu":true,"detach":true}}`,
			shown:  []string{"-detach", "-image", "-gpu", "rlock job", "rlock images", "-alone"},
		},
		"all of it with another machine": {
			config: `{"features":{"downloads":true,"datasets":true,"containers":true,"gpu":true,"detach":true}}`,
			remote: `{"host":"box","projects":{}}`,
			shown:  []string{"-detach", "-image", "-gpu", "rlock job", "rlock images", "rlock mcp", "rlock download", "rlock datasets", "-pc", "-target"},
		},
		"an EC2 worker": {
			ec2:     `{}`,
			shown:   []string{"-target", "-detach", "rlock ec2", "rlock job"},
			refused: [][]string{{"run", "-detach", "--", "true"}},
		},
		"an EC2 worker without a PC": {
			remote: `{"projects":{"/code/app":{}}}`,
			ec2:    `{}`,
			shown:  []string{"-target", "-detach", "rlock ec2", "rlock job"},
		},
		"a worker serves what worker.json sets up": {
			worker: `{"*":{}}`,
			shown:  []string{"-detach", "-image", "-gpu", "rlock job", "rlock images", "rlock cleanup"},
		},
		"a worker with a feature switched off": {
			config:  `{"features":{"gpu":false}}`,
			worker:  `{"*":{}}`,
			shown:   []string{"-detach", "-image", "rlock job", "rlock images", "rlock cleanup"},
			refused: [][]string{{"run", "-gpu", "1", "--", "true"}},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			env := detachEnv(t)
			home := strings.TrimPrefix(env[1], "HOME=")
			for file, content := range map[string]string{"config.json": tc.config, "remote.json": tc.remote, "worker.json": tc.worker, "ec2.json": tc.ec2} {
				if content == "" {
					content = "{}"
					if file != "config.json" {
						os.Remove(filepath.Join(home, ".config", "rlock", file))
						continue
					}
				}
				writeConfig(t, home, file, content)
			}
			run := func(args []string) (string, int) {
				cmd := exec.Command(bin, args...)
				cmd.Env, cmd.Dir = env, home
				out, _ := cmd.CombinedOutput()
				return string(out), cmd.ProcessState.ExitCode()
			}
			help, _ := run(nil)
			for _, part := range optional {
				want := false
				for _, s := range tc.shown {
					want = want || s == part
				}
				if got := strings.Contains(help, part); got != want {
					t.Errorf("help names %q = %t, want %t:\n%s", part, got, want, help)
				}
			}
			for _, args := range tc.refused {
				if out, code := run(args); code == 0 || !strings.Contains(out, "features") {
					t.Errorf("rlock %v = %d %q, want it refused with the switch to set", args, code, out)
				}
			}
			for _, args := range tc.allowed {
				if out, code := run(args); code != 0 {
					t.Errorf("rlock %v = %d %q, want it to run", args, code, out)
				}
			}
		})
	}
}

func TestDownloadFolders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("data of " + r.URL.Path))
	}))
	defer server.Close()
	bin, home := buildRLock(t), t.TempDir()
	project := filepath.Join(home, "my-app")
	for _, dir := range []string{project, filepath.Join(home, "dl"), filepath.Join(home, "sets")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(config string, args ...string) (string, error) {
		writeConfig(t, home, "config.json", config)
		cmd := exec.Command(bin, args...)
		cmd.Dir = project
		// Without the agent variables the project is the folder, not the one of this session.
		cmd.Env = append(os.Environ(), "HOME="+home, "RLOCK_CONFIG=", "RLOCK_DIR="+filepath.Join(home, "locks"), "CLAUDE_PID=", "CODEX_THREAD_ID=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	const on = `"features": {"downloads": true, "datasets": true}`
	const folders = "{" + on + `, "downloads_dir": "~/dl", "datasets_dir": "~/sets"}`

	for config, want := range map[string]string{
		"{" + on + "}": "set downloads_dir",
		"{" + on + `, "downloads_dir": "~/gone"}`: "is not there",
		"{" + on + `, "downloads_dir": "dl"}`:     "full path",
	} {
		if out, err := run(config, "download", server.URL+"/a.bin"); err == nil || !strings.Contains(out, want) {
			t.Errorf("%s gave %v: %s", config, err, out)
		}
	}
	if out, err := run("{"+on+"}", "download", "-dataset", "toy", server.URL+"/b.bin"); err == nil || !strings.Contains(out, "datasets_dir") {
		t.Errorf("a dataset without a library gave %v: %s", err, out)
	}

	if out, err := run(folders, "download", server.URL+"/a.bin"); err != nil {
		t.Fatal(err, out)
	}
	if data, err := os.ReadFile(filepath.Join(home, "dl", "my-app", "a.bin")); err != nil || string(data) != "data of /a.bin" {
		t.Errorf("without -to: %q %v", data, err)
	}
	if out, err := run(folders, "download", "-dataset", "toy", "-about", "a toy", "-licence", "CC0", server.URL+"/b.bin"); err != nil {
		t.Fatal(err, out)
	}
	if _, err := os.Stat(filepath.Join(home, "sets", "toy", "b.bin")); err != nil {
		t.Error(err)
	}
	out, err := run(folders, "datasets", "toy")
	if file := filepath.Join(home, "sets", "toy", "b.bin"); err != nil || !strings.Contains(out, "(ready)") || !strings.Contains(out, file) {
		t.Errorf("without containers the files have their real path: %v %s", err, out)
	}
}

// What the PC does with an order that leaves out -to.
func TestReceiveWithoutFolder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("data")) }))
	defer server.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RLOCK_CONFIG", "")
	order := queue.Order{Parallel: 1, Project: "..", Items: []download.Item{{URL: server.URL + "/a.bin", Name: "a.bin"}}}
	receiveIt := func() error { return receive(context.Background(), home, order, func(queue.Event) {}) }
	if err := receiveIt(); err == nil || !strings.Contains(err.Error(), "downloads_dir") {
		t.Errorf("nothing configured: %v", err)
	}
	if err := os.Mkdir(filepath.Join(home, "dl"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, home, "config.json", `{"downloads_dir": "~/dl"}`)
	if err := receiveIt(); err != nil {
		t.Fatal(err)
	}
	// A project called ".." stays inside the folder.
	if _, err := os.Stat(filepath.Join(home, "dl", "a.bin")); err != nil {
		t.Error(err)
	}
}
