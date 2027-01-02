package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/remote"
)

func TestPathsCommand(t *testing.T) {
	t.Parallel()
	bin := buildRLock(t)
	home, env := helpEnv(t, map[string]string{
		"config.json": `{"datasets_dir":"~/sets","paths":{"project_roots":["~/work"],"data":{"datasets":{"dir":"~/sets"},"weights":{"dir":"~/gone"},"uv":{"dir":"~/sets","write":"shared"},"runs":{"dir":"~/sets","write":"job","projects":["app"]}}}}`,
		"worker.json": `{"*":{"RLOCK_CACHE_uv":"~/other"}}`,
	})
	if err := os.Mkdir(filepath.Join(home, "sets"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, errs, code := ask(t, bin, home, env, "paths")
	if code != 0 || errs != "" {
		t.Fatalf("rlock paths = %d, stderr %q:\n%s", code, errs, out)
	}
	sets := filepath.Join(home, "sets")
	for _, want := range []string{
		"NAME  FOLDER  WHO WRITES  PROJECTS  SET IN  STATE",
		"datasets " + sets + " no job all paths.data.datasets, datasets_dir ok",
		"runs " + sets + " each job, in its own folder app paths.data.runs ok",
		"uv " + sets + " every job all paths.data.uv wrong, see below",
		"weights " + filepath.Join(home, "gone") + " no job all paths.data.weights missing",
		"[rlock] uv: paths.data.uv says " + sets + " and RLOCK_CACHE_uv says " + filepath.Join(home, "other"),
		`[rlock] paths.project_roots: "~/work" needs a *`,
	} {
		if !strings.Contains(strings.Join(strings.Fields(out), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	out, errs, code = ask(t, bin, home, env, "paths", "-json")
	var report remote.PathsReport
	if err := json.Unmarshal([]byte(out), &report); err != nil || code != 0 || errs != "" {
		t.Fatalf("rlock paths -json = %d, %v, stderr %q:\n%s", code, err, errs, out)
	}
	if len(report.Paths) != 4 || len(report.Problems) != 1 || report.Paths[1].Name != "runs" || report.Paths[1].Write != "job" || report.Paths[3].State != "missing" {
		t.Errorf("report = %+v", report)
	}
	if _, err := os.Stat(filepath.Join(home, "gone")); err == nil {
		t.Error("rlock paths made a folder")
	}
}

func TestPathsOfNothing(t *testing.T) {
	t.Parallel()
	bin := buildRLock(t)
	home, env := helpEnv(t, nil)
	if out, errs, code := ask(t, bin, home, env, "paths"); code != 0 || errs != "" || !strings.HasPrefix(out, "No folder has a name on this machine.") {
		t.Errorf("rlock paths = %d, stderr %q:\n%s", code, errs, out)
	}
	if out, _, code := ask(t, bin, home, env, "paths", "-json"); code != 0 || strings.TrimSpace(out) != `{"paths":[]}` {
		t.Errorf("rlock paths -json = %d:\n%s", code, out)
	}
	if _, errs, code := ask(t, bin, home, env, "paths", "-pc"); code != 1 || !strings.Contains(errs, "remote.json") {
		t.Errorf("rlock paths -pc without a PC = %d, stderr %q", code, errs)
	}
	if _, _, code := ask(t, bin, home, env, "paths", "more"); code != exitUsage {
		t.Errorf("rlock paths more = %d, want %d", code, exitUsage)
	}
}

// The fake ssh runs this same rlock with the home folder of the PC.
func TestPathsOfThePC(t *testing.T) {
	t.Parallel()
	bin := buildRLock(t)
	pc, _ := helpEnv(t, map[string]string{"worker.json": `{"*":{"RLOCK_DATASETS":"~/.config"}}`})
	home, env := helpEnv(t, map[string]string{"remote.json": `{"host":"pc"}`, "config.json": `{"downloads_dir":"~"}`})
	tools := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *\" pc rlock paths -json\") HOME=%s exec %s paths -json ;; esac\nexit 255\n", pc, bin)
	if err := os.WriteFile(filepath.Join(tools, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env = append(env[:1:1], "PATH="+tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, errs, code := ask(t, bin, home, env, "paths", "-pc")
	if want := "datasets " + filepath.Join(pc, ".config") + " no job all RLOCK_DATASETS ok"; code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), want) || strings.Contains(out, "downloads") {
		t.Errorf("rlock paths -pc = %d, stderr %q, want %q in:\n%s", code, errs, want, out)
	}
	out, _, code = ask(t, bin, home, env, "paths", "-pc", "-json")
	if code != 0 || !strings.Contains(out, `"host":"pc"`) || !strings.Contains(out, `"source":"RLOCK_DATASETS"`) {
		t.Errorf("rlock paths -pc -json = %d:\n%s", code, out)
	}
}
