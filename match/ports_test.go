package match_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestUsesPorts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	server := write("server.sh", "cd frontend\ntests/with-server.sh mock 5020 node tests/x.mjs\n")
	browser := write("browser.sh", "node tests/e2e.mjs\n")
	backend := write("backend.sh", "# not the browser tests\ncd backend && uv run pytest tests/test_a.py\n")
	m, err := match.New(match.Config{Ports: []string{`with-server\.sh`}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		command string
		want    bool
	}{
		"plain tests":                    {"uv run pytest tests/test_a.py", false},
		"a browser on the command line":  {"node tests/login.e2e.mjs", true},
		"a pattern on the command line":  {"tests/with-server.sh mock 5020 node x.mjs", true},
		"a pattern inside the script":    {"bash " + server, true},
		"a browser inside the script":    {browser, true},
		"only a comment mentions it":     {"bash " + backend, false},
		"a script behind another folder": {"cd " + dir + " && ./server.sh", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := m.UsesPorts(tc.command, match.Scripts(tc.command, dir)); got != tc.want {
				t.Errorf("UsesPorts(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
	if !m.UsesPorts("run", []string{filepath.Join(dir, "gone.sh")}) {
		t.Error("a script that cannot be read must count as using ports")
	}
	if _, ok := m.Exclusive("tests/with-server.sh mock 5020 node x.mjs"); !ok {
		t.Error("a command that matches a ports pattern must not skip the queue")
	}
}

func TestQuick(t *testing.T) {
	t.Parallel()
	m, err := match.New(match.Config{Quick: []string{`node --test( \S+\.test\.mjs)+`, `pnpm run check`}})
	if err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]string{
		"node --test tests/date-picker.test.mjs":                     "node --test",
		"cd frontend && pnpm run check 2>&1 | tail -5":               "pnpm check",
		"pnpm run check && node --test tests/a.test.mjs":             "pnpm check + node --test",
		"node --test tests/a.test.mjs && pnpm run build":             "",
		"node --test tests/a.test.mjs --watch":                       "",
		"for i in 1 2 3; do node --test tests/a.test.mjs; done":      "",
		"tests/with-server.sh dev 5020 node --test tests/a.test.mjs": "",
	} {
		got, ok := m.Targeted(command)
		if got != want || ok != (want != "") {
			t.Errorf("Targeted(%q) = %q, %v, want %q", command, got, ok, want)
		}
	}
	plain, _ := match.New(match.Config{})
	if _, ok := plain.Targeted("pnpm run check"); ok {
		t.Error("without the setting nothing may change")
	}
	if _, err := match.New(match.Config{Quick: []string{"("}}); err == nil {
		t.Error("a broken pattern must be reported")
	}
}
