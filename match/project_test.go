package match_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pubhond/rlock/match"
)

func TestLoadTrustsOnlySafeProjectFiles(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, path string, mode fs.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"resource":"gpu"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		make func(t *testing.T, root, file string)
		want string
	}{
		"own file":           {func(t *testing.T, _, file string) { write(t, file, 0o644) }, "gpu"},
		"group can write":    {func(t *testing.T, _, file string) { write(t, file, 0o664) }, "gpu"},
		"everyone can write": {func(t *testing.T, _, file string) { write(t, file, 0o646) }, "heavy"},
		"a folder":           {func(t *testing.T, _, file string) { os.Mkdir(file, 0o755) }, "heavy"},
		"a named pipe":       {func(t *testing.T, _, file string) { syscall.Mkfifo(file, 0o644) }, "heavy"},
		"link to an own file": {func(t *testing.T, root, file string) {
			write(t, filepath.Join(root, "real"), 0o644)
			os.Symlink("real", file)
		}, "gpu"},
		"link to a device": {func(t *testing.T, _, file string) { os.Symlink("/dev/null", file) }, "heavy"},
	} {
		for where, sub := range map[string]string{"here": ".", "above": "a/b"} {
			t.Run(name+" "+where, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				cwd := filepath.Join(root, sub)
				if err := os.MkdirAll(cwd, 0o755); err != nil {
					t.Fatal(err)
				}
				tc.make(t, root, filepath.Join(root, match.ProjectFile))
				loaded := make(chan match.Config, 1)
				go func() {
					cfg, err := match.Load("", cwd)
					if err != nil {
						t.Error(err)
					}
					loaded <- cfg
				}()
				select {
				case cfg := <-loaded:
					if cfg.Resource != tc.want {
						t.Errorf("Resource = %q, want %q", cfg.Resource, tc.want)
					}
					if said := strings.Contains(cfg.Refused, match.ProjectFile); said != (tc.want == "heavy") {
						t.Errorf("Refused = %q", cfg.Refused)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("Load does not return")
				}
			})
		}
	}
}

func TestLoadStopsAtTheRepository(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	outer := filepath.Join(base, "outer")
	git(t, base, "init", "-q", outer)
	git(t, outer, "commit", "-q", "--allow-empty", "-m", "init")
	nested := filepath.Join(outer, "nested")
	git(t, base, "init", "-q", nested)
	inside := filepath.Join(outer, ".claude", "worktrees", "inside")
	git(t, outer, "worktree", "add", "-q", inside)
	beside := filepath.Join(base, "beside")
	git(t, outer, "worktree", "add", "-q", beside)
	plain := filepath.Join(base, "plain")
	for _, dir := range []string{filepath.Join(outer, "sub", "deeper"), filepath.Join(nested, "sub"), filepath.Join(inside, "sub"), filepath.Join(beside, "sub"), plain} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for file, resource := range map[string]string{filepath.Join(base, match.ProjectFile): "above", filepath.Join(outer, match.ProjectFile): "root"} {
		if err := os.WriteFile(file, []byte(`{"resource":"`+resource+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct{ dir, want string }{
		"repository root":          {outer, "root"},
		"subfolder":                {filepath.Join(outer, "sub", "deeper"), "root"},
		"nested repository":        {filepath.Join(nested, "sub"), "heavy"},
		"worktree in the checkout": {filepath.Join(inside, "sub"), "root"},
		"worktree beside":          {filepath.Join(beside, "sub"), "heavy"},
		"outside every repository": {plain, "above"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := match.Load("", tc.dir)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Resource != tc.want {
				t.Errorf("Resource = %q, want %q", cfg.Resource, tc.want)
			}
		})
	}
}

func TestLoadRefusesResourceNames(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		global, project, want string
		refused               bool
	}{
		"valid":                  {project: `{"resource":"gpu-1.a_b"}`, want: "gpu-1.a_b"},
		"shell text":             {project: `{"resource":"x; y"}`, want: "heavy", refused: true},
		"a path":                 {project: `{"resource":"../x"}`, want: "heavy", refused: true},
		"reserved":               {project: `{"resource":"incoming"}`, want: "heavy", refused: true},
		"global keeps its place": {global: `{"resource":"gpu"}`, project: `{"resource":"a b"}`, want: "gpu", refused: true},
		"from the global config": {global: `{"resource":"a b"}`, want: "heavy", refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			global := filepath.Join(dir, "global.json")
			for file, text := range map[string]string{global: tc.global, filepath.Join(dir, match.ProjectFile): tc.project} {
				if text == "" {
					continue
				}
				if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := match.Load(global, dir)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Resource != tc.want || (cfg.Refused != "") != tc.refused {
				t.Errorf("Resource = %q, Refused = %q, want %q and refused %v", cfg.Resource, cfg.Refused, tc.want, tc.refused)
			}
		})
	}
}
