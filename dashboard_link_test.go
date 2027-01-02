package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/dashboard"
)

func TestDashboardLink(t *testing.T) {
	config := extensionsConfig(t, `{}`)
	file := filepath.Join(config, dashboard.KeyName)
	link := func(args ...string) string {
		t.Helper()
		code, out, errOut := capture(t, func() int { return dispatch("dashboard", append([]string{"link"}, args...)) })
		if code != 0 || !strings.Contains(errOut, "It is a key") {
			t.Fatalf("rlock dashboard link %v = %d %q", args, code, errOut)
		}
		return strings.TrimSpace(out)
	}
	first := link()
	at, key, found := strings.Cut(first, "/login#key=")
	if !found || !strings.HasPrefix(at, "http://") || !strings.HasSuffix(at, ":7373") || len(key) < 40 {
		t.Fatalf("link = %q", first)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the key file: %v", err)
	}
	if saved, _ := dashboard.ReadKey(file); saved != key {
		t.Errorf("the file holds %q, and the link %q", saved, key)
	}
	if again := link(); again != first {
		t.Errorf("the link changed by itself: %q", again)
	}
	if other := link("-addr", "127.0.0.1:9000"); !strings.HasSuffix(other, ":9000/login#key="+key) {
		t.Errorf("-addr: %q", other)
	}
	fresh := link("-new")
	if fresh == first || !strings.Contains(fresh, "/login#key=") {
		t.Errorf("-new gave %q", fresh)
	}
	if again := link(); again != fresh {
		t.Errorf("after -new: %q, want %q", again, fresh)
	}

	// A key that others can read is not handed out.
	os.Chmod(file, 0o640)
	if code, out, errOut := capture(t, func() int { return dispatch("dashboard", []string{"link"}) }); code != 1 || out != "" || !strings.Contains(errOut, "can be read by others") {
		t.Errorf("an open key file: %d %q %q", code, out, errOut)
	}
}

func TestDashboardLinkWithoutLogin(t *testing.T) {
	extensionsConfig(t, `{"dashboard_login": false}`)
	code, out, errOut := capture(t, func() int { return dispatch("dashboard", []string{"link"}) })
	if code != 1 || out != "" || !strings.Contains(errOut, "switched off") {
		t.Errorf("rlock dashboard link = %d %q %q", code, out, errOut)
	}
}

// A project cannot switch the login off.
func TestProjectCannotSwitchTheLoginOff(t *testing.T) {
	extensionsConfig(t, `{}`)
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, ".rlock.json"), []byte(`{"dashboard_login": false, "dashboard_hosts": ["other.example"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	if !loginOn() {
		t.Error("the project switched the login off")
	}
	if code, out, _ := capture(t, func() int { return dispatch("dashboard", []string{"link"}) }); code != 0 || !strings.Contains(out, "#key=") {
		t.Errorf("rlock dashboard link = %d %q", code, out)
	}
}
