package match_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestHeavy(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		command string
		want    bool
	}{
		"go test":                {"go test ./... -race", true},
		"cd then go test":        {"cd api && go test ./...", true},
		"env prefix":             {"CGO_ENABLED=0 go test ./...", true},
		"quoted env prefix":      {`FOO="a b" go test ./...`, true},
		"rtk rewritten":          {"rtk go test ./...", true},
		"piped":                  {"go test ./... 2>&1 | tail -20", true},
		"subshell":               {"(cd web && npx playwright test)", true},
		"npm test":               {"npm run test:unit", true},
		"docker build":           {"docker build -t x .", true},
		"git status":             {"git status", false},
		"go vet":                 {"go vet ./...", false},
		"echo mentioning go":     {`echo "go test ./..."`, false},
		"commit message":         {`git commit -m "fix go test flake"`, false},
		"already wrapped":        {"rlock run -- go test ./...", false},
		"wrapped with bash -c":   {`rlock run -- bash -c 'cd api && go test ./...'`, false},
		"wrapped then unwrapped": {"rlock run -- make a && go test ./...", true},
		"watch ignored":          {"npx vitest --watch", false},
		"playwright ui ignored":  {"npx playwright test --ui", false},
		"npm run check":          {"npm run check", true},
		"pnpm check":             {"pnpm check", true},
		"svelte-check":           {"npx svelte-check --tsconfig ./tsconfig.json", true},
		"compose up detached":    {"docker compose up -d", true},
		"compose up detach long": {"docker-compose up --build --detach", true},
		"compose up foreground":  {"docker compose up", false},
		"compose down":           {"docker compose down", false},
		"bash -c body":           {`bash -c 'cd api && go test ./...'`, true},
		"absolute shell":         {`/bin/bash -lc "npm run check"`, true},
		"nested shells":          {`sh -c "bash -c 'go test ./...'"`, true},
		"eval body":              {`eval 'go test ./...'`, true},
		"escaped quote in body":  {`bash -c 'echo '\''x'\'' && go test ./...'`, true},
		"light bash -c":          {`bash -c 'echo go test'`, false},
		"bash script file":       {`bash ./scripts/run.sh`, false},
		"wrapped bash -c":        {`rlock run -- bash -c "go test ./..."`, false},
		"heredoc body":           {"python3 - <<'EOF'\ngo test ./...\nEOF", false},
		"heredoc then command":   {"cat <<EOF\ngo test ./...\nEOF\ngo test ./...", true},
		"heredoc dash tabs":      {"cat <<-EOF\n\tgo test ./...\n\tEOF", false},
		"here-string is not one": {"cat <<< 'x'\ngo test ./...", true},
	}
	m, err := match.New(match.Builtin())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, got := m.Heavy(tc.command)
			if got != tc.want {
				t.Errorf("Heavy(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}

func TestHeavyProjectPatterns(t *testing.T) {
	t.Parallel()
	cfg := match.Builtin()
	cfg.Match = append(cfg.Match, `make (ui-e2e|integration)(\s|$)`)
	m, err := match.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cases := map[string]struct {
		command string
		want    bool
	}{
		"make integration":  {"make integration", true},
		"make ui-e2e":       {"make ui-e2e", true},
		"make ui-e2e-up":    {"make ui-e2e-up", false},
		"make with var":     {"make ui-e2e ARGS=foo", true},
		"make unrelated":    {"make db-up", false},
		"after api-stop":    {"make api-stop && make integration", true},
		"background suffix": {"make integration &", true},
		"make -C":           {"make -C web integration", true},
		"make -Cdir":        {"make -Cweb integration", true},
		"make --directory":  {"make --directory=web integration", true},
		"make -j N":         {"make -j 4 integration", true},
		"make -f":           {"make -f ci.mk integration", true},
		"make -C unrelated": {"make -C web db-up", false},
		"gmake":             {"gmake integration", true},
		"make in bash -c":   {`bash -c 'make integration'`, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, got := m.Heavy(tc.command)
			if got != tc.want {
				t.Errorf("Heavy(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}

func TestLoadMergesProjectFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	proj := `{"resource":"gpu","match":["make slow"],"ignore":["--quick"]}`
	if err := os.WriteFile(filepath.Join(root, match.ProjectFile), []byte(proj), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := match.Load(filepath.Join(root, "missing-global.json"), sub)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Resource != "gpu" {
		t.Errorf("Resource = %q, want gpu", cfg.Resource)
	}
	if got, want := len(cfg.Match), len(match.Builtin().Match)+1; got != want {
		t.Errorf("len(Match) = %d, want %d", got, want)
	}
	if got := match.Identify(sub, cfg).Project; got != filepath.Base(root) {
		t.Errorf("Identify().Project = %q, want %q", got, filepath.Base(root))
	}
}

func TestResolverFollowsDirectories(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(dir, body string) string {
		p := filepath.Join(root, dir)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, match.ProjectFile), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	alpha := write("alpha", `{"match":["make alpha-e2e(\\s|$)"]}`)
	beta := write("beta", `{"resource":"gpu","match":["make beta-e2e(\\s|$)"]}`)
	off := write("off", `{"disabled":true}`)
	cases := map[string]struct {
		cwd, command string
		wantHeavy    bool
		wantResource string
		wantDir      string
	}{
		"own target":             {alpha, "make alpha-e2e", true, "heavy", alpha},
		"other target unseen":    {alpha, "make beta-e2e", false, "", ""},
		"cd absolute":            {alpha, "cd " + beta + " && make beta-e2e", true, "gpu", beta},
		"cd relative":            {alpha, "cd ../beta && make beta-e2e", true, "gpu", beta},
		"cd quoted":              {alpha, `cd "` + beta + `" && make beta-e2e`, true, "gpu", beta},
		"make -C relative":       {alpha, "make -C ../beta beta-e2e", true, "gpu", beta},
		"cd inside bash -c":      {alpha, "bash -c 'cd ../beta && make beta-e2e'", true, "gpu", beta},
		"cd then own":            {alpha, "cd ../beta && make alpha-e2e", true, "heavy", alpha},
		"cd unknown var":         {alpha, "cd $DIR && make alpha-e2e", true, "heavy", alpha},
		"disabled project":       {off, "go test ./...", false, "", ""},
		"cd into disabled":       {alpha, "cd ../off && make zzz", false, "", ""},
		"cd does not leak shell": {alpha, "bash -c 'cd ../beta' && make beta-e2e", false, "", ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hit, heavy, err := match.Resolver{}.Heavy(tc.command, tc.cwd)
			if err != nil {
				t.Fatalf("Heavy: %v", err)
			}
			if heavy != tc.wantHeavy {
				t.Fatalf("Heavy(%q) = %v, want %v", tc.command, heavy, tc.wantHeavy)
			}
			if !heavy {
				return
			}
			if hit.Resource != tc.wantResource {
				t.Errorf("Resource = %q, want %q", hit.Resource, tc.wantResource)
			}
			if hit.Dir != tc.wantDir {
				t.Errorf("Dir = %q, want %q", hit.Dir, tc.wantDir)
			}
		})
	}
}

func TestLoadRejectsBadJSON(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, match.ProjectFile), []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := match.Load("", root); err == nil {
		t.Error("Load with malformed project file: want error, got nil")
	}
}

func TestFastLaneConfigLayers(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		global, project string
		wantOn          bool
		wantExclusive   string
		wantIsolated    []string
	}{
		"default on":             {wantOn: true},
		"global off":             {global: `{"fast_lane": false}`, wantOn: false},
		"project turns back on":  {global: `{"fast_lane": false}`, project: `{"fast_lane": true}`, wantOn: true},
		"project adds exclusive": {project: `{"exclusive": ["smoke"]}`, wantOn: true, wantExclusive: "make smoke"},
		"layers add isolated":    {global: `{"isolated": ["with-db\\.sh"]}`, project: `{"isolated": ["own-ports\\.sh"]}`, wantOn: true, wantIsolated: []string{"with-db.sh go test -run TestA ./integration", "own-ports.sh go test -run TestA ./integration"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			global := filepath.Join(dir, "global.json")
			if tc.global != "" {
				os.WriteFile(global, []byte(tc.global), 0o644)
			}
			if tc.project != "" {
				os.WriteFile(filepath.Join(dir, match.ProjectFile), []byte(tc.project), 0o644)
			}
			cfg, err := match.Load(global, dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.FastLaneEnabled(); got != tc.wantOn {
				t.Errorf("FastLaneEnabled = %v, want %v", got, tc.wantOn)
			}
			m, err := match.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := m.Exclusive("make e2e"); !ok {
				t.Error("built-in exclusive e2e lost after layering")
			}
			for _, command := range tc.wantIsolated {
				if hit, ok := m.Exclusive(command); ok {
					t.Errorf("Exclusive(%q) = %q, want none", command, hit)
				}
			}
			if tc.wantExclusive != "" {
				if _, ok := m.Exclusive(tc.wantExclusive); !ok {
					t.Errorf("Exclusive(%q) = false, want true", tc.wantExclusive)
				}
			}
		})
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestIdentify(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := t.TempDir()
	repo := filepath.Join(base, "acme-app")
	git(t, base, "init", "-q", repo)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "init")
	tree := filepath.Join(repo, ".claude", ".worktrees", "login-form")
	git(t, repo, "worktree", "add", "-q", tree)
	clone := func(name, origin string) string {
		dir := filepath.Join(base, "copies", name)
		git(t, base, "init", "-q", dir)
		git(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
		git(t, dir, "remote", "add", "origin", origin)
		return dir
	}
	web := clone("second-copy", "https://github.com/acme/shop-app.git")
	ssh := clone("review", "git@github.com:acme/shop-app.git")
	short := clone("short", "host:shop-app")
	local := clone("survivors", repo)
	ofTree := clone("of-tree", tree)
	second := clone("second", web)
	gone := clone("gone", filepath.Join(base, "deleted"))
	same := clone("shop-app", "https://github.com/acme/shop-app")
	looped := clone("looped", filepath.Join(base, "copies", "looped"))
	cloneTree := filepath.Join(base, "clone-tree")
	git(t, web, "worktree", "add", "-q", cloneTree)
	plain := filepath.Join(base, "scratch")
	pinned := filepath.Join(base, "pinned")
	for _, d := range []string{filepath.Join(repo, "web"), filepath.Join(tree, "web"), plain, pinned} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pinned, match.ProjectFile), []byte(`{"project": "Pinned Name"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(base, "global.json")
	if err := os.WriteFile(global, []byte(`{"project": "ignored-in-global"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		cwd  string
		want match.Identity
	}{
		"repo root":             {cwd: repo, want: match.Identity{Project: "acme-app"}},
		"repo subdir":           {cwd: filepath.Join(repo, "web"), want: match.Identity{Project: "acme-app"}},
		"worktree":              {cwd: tree, want: match.Identity{Project: "acme-app", Worktree: "login-form"}},
		"worktree subdir":       {cwd: filepath.Join(tree, "web"), want: match.Identity{Project: "acme-app", Worktree: "login-form"}},
		"clone over https":      {cwd: web, want: match.Identity{Project: "shop-app", Worktree: "second-copy"}},
		"clone over ssh":        {cwd: ssh, want: match.Identity{Project: "shop-app", Worktree: "review"}},
		"short ssh address":     {cwd: short, want: match.Identity{Project: "shop-app", Worktree: "short"}},
		"clone of a folder":     {cwd: local, want: match.Identity{Project: "acme-app", Worktree: "survivors"}},
		"clone of a worktree":   {cwd: ofTree, want: match.Identity{Project: "acme-app", Worktree: "of-tree"}},
		"clone of a clone":      {cwd: second, want: match.Identity{Project: "shop-app", Worktree: "second"}},
		"source is gone":        {cwd: gone, want: match.Identity{Project: "gone"}},
		"named as its remote":   {cwd: same, want: match.Identity{Project: "shop-app"}},
		"clone of itself":       {cwd: looped, want: match.Identity{Project: "looped"}},
		"worktree of a clone":   {cwd: cloneTree, want: match.Identity{Project: "shop-app", Worktree: "clone-tree"}},
		"no repo":               {cwd: plain, want: match.Identity{Project: "scratch"}},
		"pinned in .rlock.json": {cwd: pinned, want: match.Identity{Project: "Pinned Name"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := match.Load(global, tc.cwd)
			if err != nil {
				t.Fatal(err)
			}
			if got := match.Identify(tc.cwd, cfg); got != tc.want {
				t.Errorf("Identify(%s) = %+v, want %+v", tc.cwd, got, tc.want)
			}
		})
	}
}
