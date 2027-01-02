package match

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/pubhond/rlock/lock"
)

const (
	DefaultResource = "heavy"
	ProjectFile     = ".rlock.json"
)

var builtinMatch = []string{
	`go test\b`,
	`cargo (test|nextest)\b`,
	`pytest\b`,
	`(npx |bunx |pnpm exec )?playwright test\b`,
	`(npx |bunx |pnpm exec )?vitest\b`,
	`(npm|pnpm|yarn|bun) (run )?(test|e2e)\b`,
	`docker build\b`,
	`docker[ -]compose (build|run)\b`,
	`docker[ -]compose .*\bup\b.*(-d|--detach)\b`,
	`(npm|pnpm|yarn|bun) (run )?check\b`,
	`(npx |bunx |pnpm exec )?svelte-check\b`,
}

var builtinExclusive = []string{
	`e2e`,
	`playwright`,
	`cypress`,
	`docker`,
	`compose`,
	`integration`,
	`\bup\b`,
	`\bdev\b`,
	`\bserve\b`,
}

var builtinIgnore = []string{
	`--watch\b`,
	`\bwatch\b`,
	`--ui\b`,
}

var (
	assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	wrappers = map[string]bool{"env": true, "time": true, "command": true, "rtk": true, "nice": true, "nohup": true, "exec": true}
)

type Config struct {
	Project   string   `json:"project,omitempty"`
	Resource  string   `json:"resource,omitempty"`
	Match     []string `json:"match,omitempty"`
	Ignore    []string `json:"ignore,omitempty"`
	Exclusive []string `json:"exclusive,omitempty"`
	Isolated  []string `json:"isolated,omitempty"`
	FastLane  *bool    `json:"fast_lane,omitempty"`

	FastLaneLimits FastLaneLimits `json:"fast_lane_limits,omitzero"`
	// Off by default. Jobs is how many runs may go at once on this machine.
	Jobs           int      `json:"jobs,omitempty"`
	ShareWorktrees []string `json:"share_worktrees,omitempty"`
	Ports          []string `json:"ports,omitempty"`
	Quick          []string `json:"quick,omitempty"`
	QuickRuns      int      `json:"quick_runs,omitempty"`
	DownloadRate   string   `json:"download_rate,omitempty"`
	Fair           bool     `json:"fair,omitempty"`
	// HoldMemory is the share of the memory that running jobs asked for and do not use that is kept for them.
	HoldMemory float64 `json:"hold_memory,omitempty"`
	// FillGaps is on unless it is set to false.
	FillGaps *bool `json:"fill_gaps,omitempty"`
	// MustFinishExtra is kept free on top of what a run with -must-finish needs, such as 2g.
	MustFinishExtra string `json:"must_finish_extra,omitempty"`
	Disabled        bool   `json:"disabled,omitempty"`
	// What follows describes this machine, so only the global config sets it.
	Features Features `json:"features,omitzero"`
	// Extensions switches extensions on by name: true, false, or their settings with "on".
	Extensions     map[string]json.RawMessage `json:"extensions,omitempty"`
	DashboardHosts []string                   `json:"dashboard_hosts,omitempty"`
	// DashboardLogin false switches the login of the dashboard off. Only the global config may.
	DashboardLogin *bool  `json:"dashboard_login,omitempty"`
	DownloadsDir   string `json:"downloads_dir,omitempty"` // for downloads without -to
	DatasetsDir    string `json:"datasets_dir,omitempty"`  // the dataset library
	Paths          Paths  `json:"paths,omitzero"`          // named folders, see paths.go
	// How the catalog queue of this machine works.
	CatalogParallel    int      `json:"catalog_parallel,omitempty"`     // downloads at once, 2 when not set
	CatalogBudget      string   `json:"catalog_budget,omitempty"`       // size the library may reach, such as 100g
	CatalogApproveOver string   `json:"catalog_approve_over,omitempty"` // requests above this size wait for approval
	CatalogCopyFrom    []string `json:"catalog_copy_from,omitempty"`    // SSH aliases to copy from before the internet
	// Targets turns targets of rlock run off, and says what each is for.
	Targets map[string]Target `json:"targets,omitempty"`
	Draw    DrawPatterns      `json:"draw,omitzero"`
	Refused string
}

type DrawPatterns struct {
	Browser []string `json:"browser,omitempty"`
	Tests   []string `json:"tests,omitempty"`
	Checks  []string `json:"checks,omitempty"`
}

type FastLaneLimits struct {
	Seconds  float64 `json:"seconds,omitempty"`
	Cores    float64 `json:"cores,omitempty"`
	MemoryGB float64 `json:"memory_gb,omitempty"`
}

// Features switches the optional parts of rlock on or off. One that is not
// named is off, unless worker.json of this machine sets it up for others.
type Features struct {
	Downloads  *bool `json:"downloads,omitempty"`
	Datasets   *bool `json:"datasets,omitempty"`
	Containers *bool `json:"containers,omitempty"`
	GPU        *bool `json:"gpu,omitempty"`
	Detach     *bool `json:"detach,omitempty"`
	Catalog    *bool `json:"catalog,omitempty"`
}

type Matcher struct {
	match     []*regexp.Regexp
	ignore    []*regexp.Regexp
	exclusive []*regexp.Regexp
	isolated  []*regexp.Regexp
	ports     []*regexp.Regexp
	quick     []*regexp.Regexp
}

func Builtin() Config {
	return Config{
		Resource:  DefaultResource,
		Match:     slices.Clone(builtinMatch),
		Ignore:    slices.Clone(builtinIgnore),
		Exclusive: slices.Clone(builtinExclusive),
	}
}

func (c Config) FastLaneEnabled() bool {
	return c.FastLane == nil || *c.FastLane
}

func GlobalPath() string {
	if p := os.Getenv("RLOCK_CONFIG"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "rlock", "config.json")
}

func Load(globalPath, cwd string) (Config, error) {
	cfg := Builtin()
	projectPath, skipped := nearestProject(cwd)
	if skipped != "" {
		cfg.Refused = fmt.Sprintf("%q is not used, because it must be a regular file that belongs to you or root and that not everyone can write", skipped)
	}
	for _, p := range []string{globalPath, projectPath} {
		if p == "" {
			continue
		}
		data, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return cfg, err
		}
		var layer Config
		if err := json.Unmarshal(data, &layer); err != nil {
			return cfg, fmt.Errorf("%s: %w", p, err)
		}
		if p == globalPath {
			cfg.Features, cfg.DashboardHosts = layer.Features, layer.DashboardHosts
			cfg.DashboardLogin = layer.DashboardLogin
			cfg.Extensions = layer.Extensions
			cfg.DownloadsDir, cfg.DatasetsDir = layer.DownloadsDir, layer.DatasetsDir
			cfg.Paths = layer.Paths
			cfg.Targets, cfg.Draw = layer.Targets, layer.Draw
			cfg.CatalogParallel, cfg.CatalogBudget = layer.CatalogParallel, layer.CatalogBudget
			cfg.CatalogApproveOver, cfg.CatalogCopyFrom = layer.CatalogApproveOver, layer.CatalogCopyFrom
		}
		cfg.Match = append(cfg.Match, layer.Match...)
		cfg.Ignore = append(cfg.Ignore, layer.Ignore...)
		cfg.Exclusive = append(cfg.Exclusive, layer.Exclusive...)
		cfg.Isolated = append(cfg.Isolated, layer.Isolated...)
		if layer.FastLane != nil {
			cfg.FastLane = layer.FastLane
		}
		cfg.FastLaneLimits = FastLaneLimits{
			Seconds:  cmp.Or(layer.FastLaneLimits.Seconds, cfg.FastLaneLimits.Seconds),
			Cores:    cmp.Or(layer.FastLaneLimits.Cores, cfg.FastLaneLimits.Cores),
			MemoryGB: cmp.Or(layer.FastLaneLimits.MemoryGB, cfg.FastLaneLimits.MemoryGB),
		}
		cfg.Ports = append(cfg.Ports, layer.Ports...)
		cfg.Quick = append(cfg.Quick, layer.Quick...)
		cfg.Jobs = cmp.Or(layer.Jobs, cfg.Jobs)
		cfg.QuickRuns = cmp.Or(layer.QuickRuns, cfg.QuickRuns)
		cfg.DownloadRate = cmp.Or(layer.DownloadRate, cfg.DownloadRate)
		cfg.Fair = cfg.Fair || layer.Fair
		cfg.HoldMemory = cmp.Or(layer.HoldMemory, cfg.HoldMemory)
		cfg.MustFinishExtra = cmp.Or(layer.MustFinishExtra, cfg.MustFinishExtra)
		cfg.FillGaps = cmp.Or(layer.FillGaps, cfg.FillGaps)
		cfg.ShareWorktrees = append(cfg.ShareWorktrees, layer.ShareWorktrees...)
		switch {
		case layer.Resource == "":
		case lock.ValidName(layer.Resource):
			cfg.Resource = layer.Resource
		default:
			cfg.Refused = fmt.Sprintf("%s: resource %q is not a valid lock name, so it is not used", p, layer.Resource)
		}
		if p == projectPath && layer.Project != "" {
			cfg.Project = layer.Project
		}
		if layer.Disabled {
			cfg.Disabled = true
		}
	}
	return cfg, nil
}

func FindUp(dir, name string) string {
	for dir != "" {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func findProject(dir string) string {
	found, _ := nearestProject(dir)
	return found
}

func nearestProject(dir string) (found, skipped string) {
	for dir != "" {
		p := filepath.Join(dir, ProjectFile)
		if trustedFile(p) {
			return p, skipped
		}
		if _, err := os.Lstat(p); err == nil && skipped == "" {
			skipped = p
		}
		parent := filepath.Dir(dir)
		if parent == dir || repositoryTop(dir) {
			break
		}
		dir = parent
	}
	return "", skipped
}

func trustedFile(p string) bool {
	named, err := os.Lstat(p)
	if err != nil || !trustedOwner(named) {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o002 == 0 && trustedOwner(info)
}

func trustedOwner(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (stat.Uid == 0 || int(stat.Uid) == os.Geteuid())
}

func repositoryTop(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
		return false
	}
	main, linked := mainWorktree(dir)
	return !linked || !strictlyWithin(dir, main)
}

func strictlyWithin(dir, parent string) bool {
	dir, dirErr := filepath.EvalSymlinks(dir)
	parent, parentErr := filepath.EvalSymlinks(parent)
	return dirErr == nil && parentErr == nil && dir != parent && inside(dir, parent)
}

type Identity struct {
	Project  string
	Worktree string
}

func Identify(cwd string, cfg Config) Identity {
	var id Identity
	if p := FindUp(cwd, ".git"); p != "" {
		root := filepath.Dir(p)
		main := mainFolder(root)
		dir, name := source(main)
		id.Project = cmp.Or(name, filepath.Base(dir))
		if root != main || filepath.Base(root) != id.Project {
			id.Worktree = filepath.Base(root)
		}
	} else if p := findProject(cwd); p != "" {
		id.Project = filepath.Base(filepath.Dir(p))
	} else {
		id.Project = filepath.Base(cwd)
	}
	if cfg.Project != "" {
		id.Project = cfg.Project
	}
	return id
}

func mainFolder(root string) string {
	if main, ok := mainWorktree(root); ok {
		return main
	}
	return root
}

func mainWorktree(root string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(root, ".git"))
	if err != nil {
		return "", false
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		return "", false
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(root, gitdir)
	}
	common, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return "", false
	}
	dir := strings.TrimSpace(string(common))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(gitdir, dir)
	}
	dir = filepath.Clean(dir)
	if filepath.Base(dir) != ".git" {
		return "", false
	}
	return filepath.Dir(dir), true
}

func New(cfg Config) (*Matcher, error) {
	m := &Matcher{}
	for _, p := range cfg.Match {
		re, err := regexp.Compile(`^(?:` + p + `)`)
		if err != nil {
			return nil, fmt.Errorf("match %q: %w", p, err)
		}
		m.match = append(m.match, re)
	}
	for _, p := range cfg.Ignore {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("ignore %q: %w", p, err)
		}
		m.ignore = append(m.ignore, re)
	}
	for _, p := range cfg.Exclusive {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("exclusive %q: %w", p, err)
		}
		m.exclusive = append(m.exclusive, re)
	}
	for _, p := range cfg.Isolated {
		re, err := regexp.Compile(`^(?:` + p + `)\s+`)
		if err != nil {
			return nil, fmt.Errorf("isolated %q: %w", p, err)
		}
		m.isolated = append(m.isolated, re)
	}
	for _, p := range cfg.Ports {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("ports %q: %w", p, err)
		}
		m.ports = append(m.ports, re)
	}
	for _, p := range cfg.Quick {
		re, err := regexp.Compile(`^(?:` + p + `)$`)
		if err != nil {
			return nil, fmt.Errorf("quick %q: %w", p, err)
		}
		m.quick = append(m.quick, re)
	}
	return m, nil
}

func (m *Matcher) Exclusive(command string) (string, bool) {
	if m.sharesNothing(command) {
		return "", false
	}
	command = devFile.ReplaceAllString(command, "")
	for _, re := range slices.Concat(m.exclusive, m.ports) {
		if hit := re.FindString(command); hit != "" {
			return hit, true
		}
	}
	return "", false
}

func (m *Matcher) Heavy(command string) (string, bool) {
	for _, st := range Steps(command, "") {
		if m.Matches(st.Text) {
			return st.Raw, true
		}
	}
	return "", false
}

func (m *Matcher) Matches(text string) bool {
	if slices.ContainsFunc(m.ignore, func(re *regexp.Regexp) bool { return re.MatchString(text) }) {
		return false
	}
	return slices.ContainsFunc(m.match, func(re *regexp.Regexp) bool { return re.MatchString(text) })
}

type Hit struct {
	Segment  string
	Resource string
	Dir      string
}

type Resolver struct {
	Global string
}

type resolved struct {
	cfg Config
	m   *Matcher
}

func (r Resolver) Heavy(command, cwd string) (Hit, bool, error) {
	cache := map[string]resolved{}
	load := func(dir string) (resolved, error) {
		if got, ok := cache[dir]; ok {
			return got, nil
		}
		cfg, err := Load(r.Global, dir)
		if err != nil {
			return resolved{}, err
		}
		m, err := New(cfg)
		if err != nil {
			return resolved{}, err
		}
		cache[dir] = resolved{cfg: cfg, m: m}
		return cache[dir], nil
	}
	for _, st := range Steps(command, cwd) {
		dirs := []string{cwd}
		if st.Dir != cwd {
			dirs = append(dirs, st.Dir)
		}
		for _, dir := range dirs {
			got, err := load(dir)
			if err != nil {
				return Hit{}, false, err
			}
			if !got.cfg.Disabled && got.m.Matches(st.Text) {
				return Hit{Segment: st.Raw, Resource: got.cfg.Resource, Dir: dir}, true, nil
			}
		}
	}
	return Hit{}, false, nil
}

type Step struct {
	Dir  string
	Text string
	Raw  string
}

const maxShellDepth = 4

func Steps(command, cwd string) []Step {
	return steps(command, cwd, 0)
}

func Segments(command string) []string {
	return nonEmpty(splitUnquoted(command, commandSep))
}

func words(segment string) []string {
	ws := nonEmpty(splitUnquoted(segment, wordSep))
	for len(ws) > 0 && (wrappers[ws[0]] || strings.Contains(ws[0], "=") && assignRe.MatchString(ws[0])) {
		ws = ws[1:]
	}
	return ws
}

func nonEmpty(parts []string) []string {
	out := parts[:0]
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, strings.TrimSpace(p))
		}
	}
	return out
}

func commandSep(rest string) int {
	switch rest[0] {
	case '&', '|':
		if len(rest) > 1 && rest[1] == rest[0] {
			return 2
		}
		return 1
	case ';', '\n', '(', ')':
		return 1
	}
	return 0
}

func wordSep(rest string) int {
	if rest[0] == ' ' || rest[0] == '\t' {
		return 1
	}
	return 0
}

func splitUnquoted(s string, sep func(rest string) int) []string {
	var parts []string
	var quote byte
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
			i++
		case c == '\\' && i+1 < len(s):
			i += 2
		case quote == '"':
			if c == '"' {
				quote = 0
			}
			i++
		case c == '\'' || c == '"':
			quote = c
			i++
		default:
			if n := sep(s[i:]); n > 0 {
				parts = append(parts, s[start:i])
				i += n
				start = i
				continue
			}
			i++
		}
	}
	return append(parts, s[start:])
}

func steps(command, dir string, depth int) []Step {
	var out []Step
	for _, seg := range Segments(stripHeredocs(command)) {
		ws := words(seg)
		if len(ws) == 0 {
			continue
		}
		switch name := path.Base(ws[0]); {
		case name == "cd":
			dir = chdir(dir, ws[1:])
		case name == "rlock":
		case isShellC(ws):
			if depth < maxShellDepth {
				out = append(out, steps(unquote(ws[2]), dir, depth+1)...)
			}
		case name == "eval" && len(ws) > 1:
			if depth < maxShellDepth {
				out = append(out, steps(unquote(strings.Join(ws[1:], " ")), dir, depth+1)...)
			}
		case name == "make" || name == "gmake":
			segDir, args := makeArgs(dir, ws)
			out = append(out, Step{Dir: segDir, Text: strings.Join(args, " "), Raw: strings.TrimSpace(seg)})
		default:
			out = append(out, Step{Dir: dir, Text: strings.Join(ws, " "), Raw: strings.TrimSpace(seg)})
		}
	}
	return out
}

var shellCFlag = regexp.MustCompile(`^-[a-zA-Z]*c[a-zA-Z]*$`)

func isShellC(ws []string) bool {
	switch path.Base(ws[0]) {
	case "bash", "sh", "zsh", "dash":
		return len(ws) >= 3 && shellCFlag.MatchString(ws[1])
	}
	return false
}

func chdir(dir string, args []string) string {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		return resolveDir(dir, unquote(a))
	}
	return dir
}

func resolveDir(dir, target string) string {
	if strings.ContainsAny(target, "$`") {
		return dir
	}
	if target == "~" || strings.HasPrefix(target, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return dir
		}
		target = filepath.Join(home, target[1:])
	}
	if filepath.IsAbs(target) {
		return filepath.Clean(target)
	}
	return filepath.Join(dir, target)
}

func makeArgs(dir string, ws []string) (string, []string) {
	out := []string{"make"}
	for i := 1; i < len(ws); i++ {
		a := ws[i]
		switch {
		case (a == "-C" || a == "--directory") && i+1 < len(ws):
			i++
			dir = resolveDir(dir, unquote(ws[i]))
		case strings.HasPrefix(a, "--directory="):
			dir = resolveDir(dir, unquote(strings.TrimPrefix(a, "--directory=")))
		case strings.HasPrefix(a, "-C") && len(a) > 2:
			dir = resolveDir(dir, unquote(a[2:]))
		case (a == "-f" || a == "--file") && i+1 < len(ws):
			i++
		case a == "-j" && i+1 < len(ws) && isDigits(ws[i+1]):
			i++
		case strings.HasPrefix(a, "-"):
		default:
			out = append(out, a)
		}
	}
	return dir, out
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func unquote(s string) string {
	if !strings.ContainsAny(s, "'\"\\") {
		return s
	}
	var b strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
				continue
			}
			b.WriteByte(c)
		case quote == '"':
			switch {
			case c == '"':
				quote = 0
			case c == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`", s[i+1]) >= 0:
				i++
				b.WriteByte(s[i])
			default:
				b.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func stripHeredocs(command string) string {
	if !strings.Contains(command, "<<") {
		return command
	}
	r, _ := readShell(command)
	var kept strings.Builder
	from := 0
	for _, body := range r.bodies {
		kept.WriteString(command[from:body[0]])
		from = body[1]
	}
	kept.WriteString(command[from:])
	return strings.TrimSuffix(kept.String(), "\n")
}
