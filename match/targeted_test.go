package match_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestTargeted(t *testing.T) {
	t.Parallel()
	m, err := match.New(match.Builtin())
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		command string
		want    string
	}{
		"vitest file":                    {command: "npx vitest run src/lib/a.test.ts", want: "vitest"},
		"vitest project and filter":      {command: `npx vitest run --project browser src/lib/a.test.ts -t "adds a row"`, want: "vitest [browser]"},
		"vitest file prefix":             {command: "npx vitest run src/lib/signup/SignupPanel --reporter=dot", want: "vitest"},
		"vitest feature folder":          {command: "cd web && npx vitest run src/lib/welcome 2>&1 | tail -20", want: "vitest"},
		"vitest quoted route":            {command: "npx vitest run 'src/routes/(account)/orders/[[id]]/View.test.ts'", want: "vitest"},
		"pnpm exec vitest":               {command: "pnpm exec vitest run src/lib/a.test.ts", want: "vitest"},
		"output to a log":                {command: "npx vitest run src/lib/a.test.ts > /tmp/out.log 2>&1; echo exit=$?", want: "vitest"},
		"inside bash -c":                 {command: "bash -c 'npx vitest run src/lib/a.test.ts'", want: "vitest"},
		"go package":                     {command: "go test -race ./internal/store", want: "go test"},
		"go named test":                  {command: "go test -race -run 'TestA|TestB' -count=1 ./internal/store", want: "go test"},
		"whole vitest suite":             {command: "npx vitest run"},
		"vitest suite logged to a file":  {command: "npx vitest run > /tmp/a/b/out.log"},
		"vitest project only":            {command: "npx vitest run --project browser"},
		"vitest config is not a test":    {command: "npx vitest run --config web/config/vitest/a.test.ts"},
		"vitest source root":             {command: "npx vitest run src/lib"},
		"vitest glob":                    {command: "npx vitest run src/lib/**/*.test.ts"},
		"vitest bench":                   {command: "npx vitest bench src/lib/a.test.ts"},
		"whole go suite":                 {command: "go test ./..."},
		"go named test in every package": {command: "go test -run TestA ./..."},
		"go benchmark":                   {command: "go test -bench=. ./internal/store"},
		"go fuzz":                        {command: "go test -fuzz FuzzA ./internal/store"},
		"file plus a full check":         {command: "npx vitest run src/lib/a.test.ts && npm run check"},
		"file plus a full suite":         {command: "go test ./internal/store && go test ./..."},
		"loop":                           {command: "for i in 1 2 3; do npx vitest run src/lib/a.test.ts; done"},
		"wrapper script":                 {command: "../scripts/with-db.sh go test -run TestA ./internal/store"},
		"script":                         {command: "bash /tmp/gate.sh"},
		"make":                           {command: "make test"},
		"no test at all":                 {command: "git status"},
		"eslint on files":                {command: "cd web && npx eslint src/lib/dates.test.ts 'src/routes/(account)/orders/[[id]]/View.svelte' 2>&1 | tail -20", want: "eslint"},
		"eslint on a folder":             {command: "npx eslint src/lib/welcome --max-warnings 0", want: "eslint"},
		"eslint on a file at the top":    {command: "npx eslint vite.config.ts", want: "eslint"},
		"eslint with its own settings":   {command: "npx eslint --config eslint.config.js src/lib/a.ts", want: "eslint"},
		"eslint, then a test file":       {command: "npx eslint src/lib/a.ts && npx vitest run src/lib/a.test.ts", want: "eslint + vitest"},
		"eslint on everything":           {command: "npx eslint ."},
		"eslint on the source root":      {command: "npx eslint src"},
		"eslint without files":           {command: "npx eslint"},
		"eslint settings are not a file": {command: "npx eslint --config eslint.config.js"},
		"eslint on a pattern":            {command: "npx eslint 'src/lib/**/*.ts'"},
		"eslint that changes files":      {command: "npx eslint --fix src/lib/a.ts"},
		"eslint with a shared cache":     {command: "npx eslint --cache src/lib/a.ts"},
		"eslint writing a report":        {command: "npx eslint -o report.json src/lib/a.ts"},
		"eslint on files from a list":    {command: "xargs -0 npx eslint < /tmp/files"},
		"eslint on files in a variable":  {command: "npx eslint $FILES"},
		"prettier check on files":        {command: "npx prettier --check src/lib/a.ts src/lib/b.svelte", want: "prettier"},
		"prettier short check":           {command: "npx prettier -c src/lib/a.ts", want: "prettier"},
		"prettier on everything":         {command: "npx prettier --check ."},
		"prettier that changes files":    {command: "npx prettier --write src/lib/a.ts"},
		"golangci-lint on a package":     {command: "golangci-lint run ./internal/store", want: "golangci-lint"},
		"golangci-lint below a folder":   {command: "cd api && golangci-lint run --build-tags=integration ./internal/review/... ./internal/store/... > /tmp/x/lint.log 2>&1; echo lint=$?", want: "golangci-lint"},
		"golangci-lint, tags apart":      {command: "golangci-lint run --build-tags integration ./internal/store", want: "golangci-lint"},
		"golangci-lint on everything":    {command: "golangci-lint run ./..."},
		"golangci-lint without packages": {command: "golangci-lint run --build-tags=integration"},
		"golangci-lint that fixes":       {command: "golangci-lint run --fix ./internal/store"},
		"golangci-lint, another command": {command: "golangci-lint fmt ./internal/store"},
		"golangci-lint, one wide run":    {command: "golangci-lint run ./internal/store && golangci-lint run ./..."},
		"go vet on a package":            {command: "go vet -tags=integration ./internal/store", want: "go vet [integration]"},
		"go vet on everything":           {command: "go vet ./..."},
		"go vet without packages":        {command: "go vet"},
		"go vet with another program":    {command: "go vet -vettool=/tmp/tool ./internal/store"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := m.Targeted(tc.command)
			if got != tc.want || ok != (tc.want != "") {
				t.Errorf("Targeted(%q) = %q, %v; want %q", tc.command, got, ok, tc.want)
			}
		})
	}
}

func TestExclusive(t *testing.T) {
	t.Parallel()
	m, err := match.New(match.Builtin())
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		command string
		want    bool
	}{
		"dev null":                       {command: "go test ./internal/store 2>/dev/null", want: false},
		"dev script":                     {command: "npm run dev", want: true},
		"lint with a build tag":          {command: "golangci-lint run --build-tags=integration ./internal/store", want: false},
		"vet with a build tag":           {command: "cd api && go vet -tags=integration ./internal/store 2>&1 | tail -5", want: false},
		"lint of a browser test":         {command: "npx eslint e2e/flows/checkout.spec.ts", want: false},
		"lint of everything with a tag":  {command: "golangci-lint run --build-tags=integration ./...", want: true},
		"lint, then the test itself":     {command: "npx eslint e2e/a.spec.ts && npx playwright test e2e/a.spec.ts", want: true},
		"lint, then an integration test": {command: "go vet -tags=integration ./internal/store && go test -tags=integration ./internal/store", want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if hit, got := m.Exclusive(tc.command); got != tc.want {
				t.Errorf("Exclusive(%q) = %q, %v; want %v", tc.command, hit, got, tc.want)
			}
		})
	}
}

func TestJoin(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		args []string
		want string
	}{
		"plain":      {args: []string{"go", "test", "./..."}, want: "go test ./..."},
		"route path": {args: []string{"vitest", "src/(admin)/a.test.ts"}, want: "vitest 'src/(admin)/a.test.ts'"},
		"apostrophe": {args: []string{"vitest", "-t", "the row's cell"}, want: `vitest -t 'the row'\''s cell'`},
		"empty":      {args: []string{"echo", ""}, want: "echo ''"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.Join(tc.args); got != tc.want {
				t.Errorf("Join(%q) = %s, want %s", tc.args, got, tc.want)
			}
		})
	}
}

func TestTestPaths(t *testing.T) {
	t.Parallel()
	cfg := match.Builtin()
	cfg.Isolated = []string{`(\S*/)?with-db\.sh`}
	m, err := match.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		command string
		want    []string
	}{
		"go package":               {command: "go test ./internal/store -count=1 -timeout 30m", want: []string{"go internal/store"}},
		"go packages after cd":     {command: "cd api && GOFLAGS=-trimpath go test -race ./a/b ./c/ > /tmp/x/y.log 2>&1", want: []string{"go a/b", "go c"}},
		"a pattern is not a path":  {command: "go test -run 'TestA/case' ./internal/store", want: []string{"go internal/store"}},
		"behind a wrapper":         {command: "../scripts/with-db.sh go test -tags=integration -run TestX ./internal/store", want: []string{"go internal/store"}},
		"vitest file":              {command: "npx vitest run ./src/lib/a.test.ts --reporter=dot", want: []string{"vitest src/lib/a.test.ts"}},
		"vitest folder and filter": {command: "npx vitest run --project browser 'src/lib/welcome' -t 'a/b/c'", want: []string{"vitest src/lib/welcome"}},
		"two steps, each once":     {command: "go test ./a -run A && go test ./a -run B", want: []string{"go a"}},
		"whole suite":              {command: "go test ./..."},
		"something else":           {command: "make check"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := m.TestPaths(tc.command); !slices.Equal(got, tc.want) {
				t.Errorf("TestPaths(%q) = %q, want %q", tc.command, got, tc.want)
			}
		})
	}
}

func TestGoPackages(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		command string
		want    []string
	}{
		"packages and patterns": {command: "go test -race ./internal/store/ ./internal/catalog/...", want: []string{"internal/store", "internal/catalog/..."}},
		"whole suite":           {command: "go test ./...", want: []string{"..."}},
		"steps in a shell":      {command: "bash -c '\ngo test ./a/... ; echo \"exit=$?\"\n../scripts/with-db.sh go test ./b'", want: []string{"a/...", "b"}},
		"no packages":           {command: "npx vitest run ./src/lib/a.test.ts"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.GoPackages(tc.command); !slices.Equal(got, tc.want) {
				t.Errorf("GoPackages(%q) = %q, want %q", tc.command, got, tc.want)
			}
		})
	}
}

func TestOnlyGoWork(t *testing.T) {
	t.Parallel()
	cfg := match.Builtin()
	cfg.Isolated = []string{`(\S*/)?scripts/with-db\.sh`}
	m, err := match.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	const path = "PATH=$HOME/.local/share/rlock/bin:$PATH "
	tests := map[string]struct {
		command string
		want    bool
	}{
		"tests":                              {"go test -tags=integration ./internal/service/jobs/ -run 'TestA|TestB$'", true},
		"tests behind the wrapper":           {"scripts/with-db.sh go test ./internal/store", true},
		"lint":                               {"golangci-lint run ./internal/store/...", true},
		"lint with build tags":               {"golangci-lint run --build-tags=integration ./...", true},
		"vet":                                {"go vet ./...", true},
		"lint, then tests":                   {"golangci-lint run ./... && go test ./...", true},
		"the tools' folder for one command":  {path + "golangci-lint run ./...", true},
		"the tools' folder for all":          {"export " + path + "; go vet ./...", true},
		"the tools' folder in quotes":        {`export PATH="$HOME/bin:/usr/local/bin:$PATH"; go vet ./...`, true},
		"on lines of their own":              {"set -o pipefail\ngo test ./internal/store 2>&1 | tail -5\ngo vet ./...", true},
		"inside bash -c":                     {"bash -c 'cd api && golangci-lint run ./...'", true},
		"results kept and shown":             {`rc=0; go vet ./...; a=$?; echo "vet $a"; [ $a = 0 ] || rc=1; exit $rc`, true},
		"the result of a pipe":               {`go test ./... 2>&1 | grep -E "^(ok|FAIL)"; one=${PIPESTATUS[0]}; uptime; [ $one = 0 ]`, true},
		"a file's fingerprint":               {"go vet ./... && sha256sum internal/calendar/late*.go", true},
		"functions, loops and files":         {"show() { grep -E '^(ok|FAIL)' \"$1\" | cut -c1-200; }\nfor p in store service; do\n  if go test ./internal/$p > $p.log 2>&1; then echo ok; else show $p.log; fi\ndone", true},
		"a time limit":                       {"timeout -k 5 600 go test ./...", true},
		"a comment with a quote":             {"# the project's tests; docker is not needed\ngo test ./...", true},
		"clean-up afterwards":                {`T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; go vet ./... > $T/log`, true},
		"a fixed name written to a file":     {"cat > a_test.go <<'E'\npackage a\nE\ngo test ./a", true},
		"arithmetic":                         {"n=$((1+2)); go test -count=$n ./a", true},
		"a line edited first":                {"perl -0pi -e 's/a/b/' a.go && go test ./a; git diff --stat", true},
		"a function that runs a check":       {"s() { n=$1; shift; \"$@\" > $n.log 2>&1; }\ns store scripts/with-db.sh go test ./internal/store\ns lint golangci-lint run ./...", true},
		"the wrapper around a shell":         {"scripts/with-db.sh sh -c \"go test ./a && go vet ./a\"", true},
		"a function that runs docker":        {"s() { shift; \"$@\"; }\ns one go vet ./...\ns two docker ps", false},
		"a function that runs anything":      {"s() { \"$@\"; }\ns $TOOL ps\ngo vet ./...", false},
		"docker behind the wrapper":          {"scripts/with-db.sh sh -c \"go test ./a; docker ps\"", false},
		"nothing":                            {"", false},
		"docker during clean-up":             {"trap 'docker rm -f db' EXIT; go vet ./...", false},
		"docker in a loop":                   {"for i in 1 2; do docker ps; done; go vet ./...", false},
		"docker in a message":                {`go vet ./...; echo "now $(docker ps)"`, false},
		"docker for the input":               {"grep x <(docker ps); go vet ./...", false},
		"docker in a live heredoc":           {"cat <<E\n$(docker ps)\nE\ngo vet ./...", false},
		"a network address":                  {"go vet ./...; echo x > /dev/tcp/localhost/5432", false},
		"a file in the home folder":          {"go vet ./... > ~/vet.log", false},
		"the home folder in a variable":      {"rm -rf $HOME/.cache/go-build; go vet ./...", false},
		"emptying Go's build results":        {"go clean -cache; go test ./...", false},
		"changing Go's settings":             {"go env -w GOFLAGS=-count=1; go test ./...", false},
		"installing a program":               {"go install ./cmd/a && go test ./...", false},
		"a program of the project":           {"./bin/seed && go test ./...", false},
		"stopping programs":                  {"pkill -f server; go test ./...", false},
		"a program that starts another":      {"find . -name a -exec docker ps \\;; go vet ./...", false},
		"another program in perl":            {"perl -e 'system(1)'; go vet ./...", false},
		"a quote that never ends":            {"echo 'a; docker ps; go vet ./...", false},
		"a quote that hides nothing":         {`echo "it's"; docker ps; go vet ./...`, false},
		"only results":                       {"echo $HOME; exit 0", false},
		"another go command":                 {"go generate ./... && go vet ./...", false},
		"another lint command":               {"golangci-lint cache clean", false},
		"lint without a command":             {"golangci-lint", false},
		"a script":                           {"go vet ./... && bash rest.sh", false},
		"make":                               {path + "make lint-go", false},
		"web checks":                         {"go vet ./... && npm run lint", false},
		"docker":                             {"docker run -d postgres; go test ./...", false},
		"docker inside parentheses":          {"(docker compose up -d) && go test ./...", false},
		"another shell inside":               {"go vet ./... && bash -c 'docker compose up -d'", false},
		"another program checks":             {"go vet -vettool=./tool ./...", false},
		"another program runs the tests":     {"go test -exec sudo ./...", false},
		"a benchmark":                        {"go test -bench=. ./...", false},
		"another variable":                   {"export E2E_PORT=28181; go test ./...", false},
		"a variable of a program":            {"DB_PORT=5432; go test ./...", false},
		"another variable for one command":   {"DATABASE_URL=postgres://localhost:5432/a go test ./...", false},
		"other programs in front":            {"export PATH=$PWD/fake:$PATH; go test ./...", false},
		"only other programs":                {"PATH=/opt/bin go test ./...", false},
		"a variable in a check":              {"go test $PACKAGES", true},
		"a variable as the program":          {"$TOOL run ./... && go vet ./...", false},
		"a folder in a variable":             {"cd $DIR && go test ./...", true},
		"a command inside":                   {"go test $(go list ./...)", true},
		"a command inside a message":         {`go vet ./...; echo "$(docker ps)"`, false},
		"a command inside, old style":        {"go vet ./...; echo `docker ps`", false},
		"a log outside the project":          {"golangci-lint run ./... > /tmp/lint.log", true},
		"a report in a shared folder":        {"golangci-lint run --output.json.path=/tmp/lint.json ./...", false},
		"a file above the project":           {"go vet ../../other/...", false},
		"something in the background":        {"go run ./cmd/server & go test ./...", false},
		"a heredoc":                          {"cat <<E\nx\nE\ngo vet ./...", false},
		"a function":                         {"go() { docker ps; }; go vet ./...", false},
		"a loop":                             {"for p in a b; do go vet ./...; done", true},
		"looking for a tool":                 {"which typst; command -v golangci-lint; go test ./...", true},
		"a tool without its short name":      {"command grep -n x a.go; go test ./...", true},
		"docker without its short name":      {"command docker ps; go test ./...", false},
		"nothing after command":              {"command; go test ./...", true},
		"a packed file":                      {"echo H4sI | base64 -d | gunzip > a_test.go; go test ./a", true},
		"a packed script":                    {"echo H4sI | base64 -d | sh; go test ./a", false},
		"a patch taken out":                  {"patch -R -p1 -s < my.patch && go test ./a", true},
		"a copy of the project":              {"tar --exclude=.git -cf - . | tar -xf - -C $T/clean; go test ./a", true},
		"a packed folder, old style":         {"base64 -d < a.txt | tar xz -C $t; go test ./a", true},
		"tar that starts a program":          {"tar -cf - --to-command='docker ps' .; go test ./a", false},
		"tar with another packer":            {"tar -I ./pack -cf a.tar .; go test ./a", false},
		"tar with another packer, old style": {"tar cIf ./pack a.tar .; go test ./a", false},
		"tests that are only built":          {"go test -race -c -o /dev/null ./internal/service/", true},
		"tests built into another folder":    {"go test -c -o /usr/local/bin/a ./internal/service/", false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := m.OnlyGoWork(tc.command, t.TempDir()); got != tc.want {
				t.Errorf("OnlyGoWork(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}

func TestOnlyGoWorkInScripts(t *testing.T) {
	t.Parallel()
	cfg := match.Builtin()
	cfg.Isolated = []string{`(\S*/)?scripts/with-db\.sh`}
	m, err := match.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		files   map[string]string
		command string
		want    bool
	}{
		"tests with a log":       {files: map[string]string{"a.sh": "#!/bin/bash\ncd api || exit 1\n../scripts/with-db.sh go test -tags=integration ./internal/store > /tmp/a.log 2>&1; echo \"exit=$?\"\n"}, command: "bash a.sh", want: true},
		"started by its path":    {files: map[string]string{"a.sh": "go vet ./...\n"}, command: "./a.sh fast", want: true},
		"a script in a script":   {files: map[string]string{"a.sh": "bash b.sh\n", "b.sh": "go vet ./...\n"}, command: "sh a.sh", want: true},
		"in the folder it is in": {files: map[string]string{"sub/a.sh": "go vet ./...\n"}, command: "cd sub && bash a.sh", want: true},
		"no checks in it":        {files: map[string]string{"a.sh": "echo done\n"}, command: "bash a.sh"},
		"docker in it":           {files: map[string]string{"a.sh": "docker compose up -d\ngo test ./...\n"}, command: "bash a.sh"},
		"docker one script down": {files: map[string]string{"a.sh": "go vet ./...\nbash b.sh\n", "b.sh": "docker ps\n"}, command: "bash a.sh"},
		"a port in it":           {files: map[string]string{"a.sh": "export E2E_DB_PORT=5432\ngo test ./...\n"}, command: "bash a.sh"},
		"what it is told to run": {files: map[string]string{"a.sh": "go vet ./...\n\"$@\"\n"}, command: "bash a.sh docker ps"},
		"calls itself":           {files: map[string]string{"a.sh": "go vet ./...\nbash a.sh\n"}, command: "bash a.sh"},
		"missing":                {command: "bash a.sh; go vet ./..."},
		"another language in it": {files: map[string]string{"a.sh": "python3 - <<'E'\nprint(1)\nE\ngo vet ./...\n"}, command: "bash a.sh"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for file, text := range tc.files {
				p := filepath.Join(dir, file)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if got := m.OnlyGoWork(tc.command, dir); got != tc.want {
				t.Errorf("OnlyGoWork = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOnlyGoTests(t *testing.T) {
	t.Parallel()
	cfg := match.Builtin()
	cfg.Isolated = []string{`(\S*/)?scripts/with-db\.sh`}
	m, err := match.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		command string
		want    bool
	}{
		"a package":                       {"go test ./internal/store", true},
		"every package":                   {"go test -race -count=1 ./...", true},
		"with a database of its own":      {"../scripts/with-db.sh go test -tags=integration -count=1 -timeout 30m ./internal/service", true},
		"in a folder":                     {"cd api && go test ./internal/store", true},
		"inside bash -c":                  {"bash -c 'cd api && ../scripts/with-db.sh go test ./internal/store 2>&1 | tail -20'", true},
		"inside bash -lc":                 {`bash -lc "go test ./internal/store"`, true},
		"two test runs":                   {"go test ./internal/store && go test ./internal/service", true},
		"with its result shown":           {"go test ./internal/store 2>&1 | tail -5; echo exit=$?", true},
		"output thrown away":              {"go test ./internal/store >/dev/null 2>&1", true},
		"a pattern with a bar":            {"go test -run 'TestA|TestB' ./internal/store", true},
		"a pattern with an end mark":      {"go test -run '^TestA$' ./internal/store", true},
		"a pattern with two end marks":    {"go test -run '^(TestA$|TestB$)' ./internal/store", true},
		"nothing":                         {"", false},
		"no test":                         {"cd api && echo hello", false},
		"a script":                        {"bash rest.sh", false},
		"a script by its path":            {"./api/checks.sh", false},
		"make":                            {"make integration", false},
		"a script behind the wrapper":     {"../scripts/with-db.sh ./checks.sh", false},
		"a shell behind the wrapper":      {"../scripts/with-db.sh sh -c 'go test ./...'", false},
		"an unknown wrapper":              {"../scripts/other.sh go test ./internal/store", false},
		"lint after the tests":            {"go test ./internal/store && golangci-lint run ./...", false},
		"another go command":              {"go vet ./... && go test ./...", false},
		"web tests":                       {"npx vitest run src/lib/a.test.ts", false},
		"a benchmark":                     {"go test -bench=. ./internal/store", false},
		"a benchmark, two dashes":         {"go test --bench . ./internal/store", false},
		"a benchmark, long name":          {"go test -test.bench=. ./internal/store", false},
		"fuzzing":                         {"go test -fuzz FuzzA ./internal/store", false},
		"another program runs the tests":  {"go test -exec sudo ./internal/store", false},
		"arguments for the test itself":   {"go test ./internal/store -args -port 8080", false},
		"a variable before it":            {"DATABASE_URL=postgres://localhost:5432/acme go test ./internal/store", false},
		"a variable set by env":           {"env DB_PORT=5432 go test ./internal/store", false},
		"an exported variable":            {"export DB_PORT=5432; go test ./internal/store", false},
		"a variable used":                 {"go test $PACKAGES", false},
		"a command inside":                {"go test $(go list ./...)", false},
		"a command inside, old style":     {"go test `go list ./...`", false},
		"a log in a shared folder":        {"go test ./internal/store > /tmp/out.log 2>&1", false},
		"a log in the shell's short form": {"go test ./internal/store &> /tmp/out.log", false},
		"a log through tee":               {"go test ./internal/store | tee /tmp/out.log", false},
		"a profile in a shared folder":    {"go test -coverprofile=/tmp/c.out ./internal/store", false},
		"a binary in a shared folder":     {"go test -c -o /tmp/store.test ./internal/store", false},
		"a file above the project":        {"go test -coverprofile ../../c.out ./internal/store", false},
		"input from a file":               {"go test ./internal/store < /tmp/in", false},
		"something in the background":     {"make api & go test ./internal/store", false},
		"a loop":                          {"for i in 1 2 3; do go test ./internal/store; done", false},
		"a heredoc":                       {"bash <<'E'\ngo test ./internal/store\nE", false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := m.OnlyGoTests(tc.command); got != tc.want {
				t.Errorf("OnlyGoTests(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}
