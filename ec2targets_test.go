package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestTargetsWithoutAWorker(t *testing.T) {
	bin, home := buildRLock(t), t.TempDir()
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	writeConfig(t, home, "ec2-adhoc.json", `{}`)
	state := func() (match.Place, string) {
		var places []match.Place
		if err := json.Unmarshal([]byte(runCLI(t, bin, env, "targets", "-json")), &places); err != nil {
			t.Fatal(err)
		}
		for _, p := range places {
			if p.Name == "ec2" {
				return p, runCLI(t, bin, env, "targets")
			}
		}
		t.Fatal("ec2 is not listed")
		return match.Place{}, ""
	}
	p, text := state()
	if !p.Configured || p.Up || !strings.Contains(text, "no worker up") || !strings.Contains(text, "only the user starts one, with rlock ec2 up") {
		t.Errorf("without a worker: %+v\n%s", p, text)
	}
	t.Setenv("RLOCK_CONFIG", filepath.Join(home, ".config", "rlock", "config.json"))
	if usage := usageText(); !strings.Contains(usage, "rlock ec2 up [-hours 6]|down [-force]") {
		t.Errorf("usage lacks up and down:\n%s", usage)
	}
	writeConfig(t, home, "ec2.json", `{}`)
	if p, text := state(); !p.Up || strings.Contains(text, "no worker up") {
		t.Errorf("with a worker: %+v\n%s", p, text)
	}
}
