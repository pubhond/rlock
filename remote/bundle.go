package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	sourceDir      = "src"
	outsideDir     = "root"
	maxScriptBytes = 1 << 20
	maxExtraBytes  = 100 << 20
	maxExtraFiles  = 2000
)

var (
	localPath   = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.$}/-])((?:/private)?/(?:tmp|run/rlock-work|var/folders|Users|opt/homebrew|Applications|Library|System|Volumes)(?:/[A-Za-z0-9_.@+%,-]+)*/?)`)
	machineOnly = regexp.MustCompile(`^/(opt/homebrew|Applications|Library|System|Volumes)(/|$)`)
	usesNode    = regexp.MustCompile(`\b(npm (run|test|exec|t)|npx|vitest|svelte-check|svelte-kit|eslint|prettier|playwright|tsc)\b`)
	readsGit    = regexp.MustCompile(`\bgit (?:-C \S+ )?(?:blame|cat-file|describe|diff|grep|log|ls-files|merge-base|rev-list|show|status)\b`)
	changesGit  = regexp.MustCompile(`\bgit (?:-C \S+ )?(?:add|am|apply|checkout|cherry-pick|clean|commit|fetch|merge|mv|pull|push|rebase|reset|restore|rm|stash|switch|tag|worktree)(?:\s|$)`)
	callsGitHub = regexp.MustCompile(`(?:^|[\s;&|(])gh (?:api|auth|issue|pr|release|repo|run|workflow)\b`)
	scriptExt   = map[string]bool{".sh": true, ".bash": true, ".zsh": true, ".py": true, ".js": true, ".mjs": true, ".cjs": true, ".ts": true}
)

type tree struct {
	root    string
	at      string
	project Project
}

type bundle struct {
	cfg    Config
	trees  []tree
	extras map[string]os.FileInfo
	shared []string
	seen   map[string]bool
	text   strings.Builder
	shell  strings.Builder
	bytes  int64
	reason string
	git    bool
	find   func(root string) (Project, string)
	to     string
	strict bool
}

func (c Config) bundle(cwd string, args []string) *bundle {
	return c.pack(cwd, args, "the PC", false, func(root string) (Project, string) {
		project, ok := c.lookup(root)
		if !ok {
			return project, root + " is not enabled in remote.json"
		}
		return project, ""
	})
}

func (c Config) pack(cwd string, args []string, to string, strict bool, find func(root string) (Project, string)) *bundle {
	b := &bundle{cfg: c, extras: map[string]os.FileInfo{}, seen: map[string]bool{}, find: find, to: to}
	b.strict = strict
	b.scan(strings.Join(args, " "), true)
	b.add(cwd)
	for word := range strings.FieldsSeq(strings.Join(args, " ")) {
		word = strings.Trim(word, `"';`)
		if _, inside := b.treeOf(cwd); !inside && word != "" && !filepath.IsAbs(word) && filepath.IsLocal(word) {
			if p := filepath.Join(cwd, word); isScript(p) {
				b.add(p)
			}
		}
	}
	if b.reason == "" {
		if p := b.containerPath(args); p != "" {
			b.reason = "it uses " + p + " inside a container, and rlock would change that path for " + b.to
		}
	}
	return b
}

func (b *bundle) scan(text string, shell bool) {
	if shell {
		b.shell.WriteString(comment.ReplaceAllString(text, "") + "\n")
	}
	b.text.WriteString(text)
	b.text.WriteByte('\n')
	b.git = b.git || readsGit.MatchString(text)
	for re, why := range map[*regexp.Regexp]string{
		changesGit:  "which has to happen in the real repository",
		callsGitHub: "which needs the GitHub login on this machine",
	} {
		if hit := strings.TrimSpace(re.FindString(text)); hit != "" && b.reason == "" {
			b.reason = "it runs " + strconv.Quote(hit) + ", " + why
		}
	}
	for _, m := range b.mentions(text, b.mayBeHere) {
		b.add(text[m[2]:m[3]])
	}
}

func (b *bundle) add(p string) {
	p = canonical(p)
	if b.reason != "" || b.seen[p] {
		return
	}
	b.seen[p] = true
	if b.addLinux(p) {
		return
	}
	if machineOnly.MatchString(p) {
		if base := path.Base(p); base != "bin" && base != "sbin" {
			b.reason = "it uses " + p + ", which only exists on this machine"
		}
		return
	}
	if b.broad(p) {
		b.shared = append(b.shared, p)
		return
	}
	if root := gitRoot(p); root != "" {
		b.addTree(p, root)
		return
	}
	info, err := os.Stat(p)
	real, _ := filepath.EvalSymlinks(p)
	switch {
	case err != nil:
		b.shared = append(b.shared, p)
	case excluded(strings.TrimPrefix(p, "/"), nil) || secret(real) || b.private(p) || b.private(canonical(real)):
		b.reason = "it uses " + p + ", which may hold credentials"
	case info.IsDir():
		b.shared = append(b.shared, p)
		b.addDir(p)
	case info.Mode().IsRegular():
		b.addFile(p, info)
		if isScript(p) {
			if data, err := os.ReadFile(p); err == nil {
				b.scan(string(data), isShell(p, data))
			}
		} else if nativeBinary(p) {
			b.reason = "it uses " + p + ", a program built for this machine"
		}
	}
}

func (b *bundle) addTree(p, root string) {
	known := slices.IndexFunc(b.trees, func(t tree) bool { return t.root == root })
	var project Project
	if known >= 0 {
		project = b.trees[known].project
	} else {
		var why string
		if project, why = b.find(root); why != "" {
			b.reason = why
			return
		}
	}
	rel, err := filepath.Rel(canonical(root), p)
	if err != nil {
		b.reason = err.Error()
		return
	}
	if _, err := os.Lstat(p); err == nil && rel != "." && !strings.Contains(rel, "node_modules") && excluded(rel, project.Exclude) && (secret(rel) || !slices.Contains(project.Include, rel)) {
		b.reason = "it uses " + p + ", which is not copied to " + b.to
		return
	}
	if why := b.refuses(p, rel, project); why != "" {
		b.reason = why
		return
	}
	if known >= 0 {
		return
	}
	at := sourceDir
	if len(b.trees) > 0 {
		at = outsideDir + canonical(root)
	}
	b.trees = append(b.trees, tree{root: root, at: at, project: project})
}

func (b *bundle) addDir(dir string) {
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p != dir && (excluded(d.Name(), nil) || b.omits(p)) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() && p != dir {
			if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
				return fs.SkipDir
			}
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			b.addFile(p, info)
		}
		if b.reason != "" {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil && b.reason == "" {
		b.reason = err.Error()
	}
}

func (b *bundle) addFile(p string, info os.FileInfo) {
	if _, ok := b.extras[p]; ok {
		return
	}
	b.extras[p] = info
	b.bytes += info.Size()
	if b.bytes > maxExtraBytes || len(b.extras) > maxExtraFiles {
		b.reason = fmt.Sprintf("the files it uses outside the project are over %d MB or %d files", maxExtraBytes>>20, maxExtraFiles)
	}
}

func (b *bundle) broad(p string) bool {
	home, _ := os.UserHomeDir()
	for _, dir := range append([]string{home, os.TempDir(), "/tmp/x", "/var/folders/x"}, configuredRoots(b.cfg)...) {
		dir = canonical(dir)
		if p == dir && !slices.Contains(configuredRoots(b.cfg), p) || strings.HasPrefix(dir, p+"/") {
			return true
		}
	}
	return false
}

func (b *bundle) treeOf(p string) (tree, bool) {
	p = canonical(p)
	var best tree
	for _, t := range b.trees {
		root := canonical(t.root)
		if (p == root || strings.HasPrefix(p, root+"/")) && len(root) > len(canonical(best.root)) {
			best = t
		}
	}
	return best, best.root != ""
}

func (b *bundle) place(p string) string {
	p = canonical(p)
	if t, ok := b.treeOf(p); ok {
		return path.Join(t.at, strings.TrimPrefix(p, canonical(t.root)))
	}
	return path.Join(outsideDir, p)
}

func (b *bundle) rewrite(text, job string) string {
	var out strings.Builder
	last := 0
	for _, m := range b.mentions(text, b.sent) {
		p := text[m[2]:m[3]]
		if machineOnly.MatchString(canonical(p)) {
			continue
		}
		out.WriteString(text[last:m[2]])
		out.WriteString(job + "/" + b.place(p))
		if strings.HasSuffix(p, "/") {
			out.WriteByte('/')
		}
		last = m[3]
	}
	out.WriteString(text[last:])
	return out.String()
}

func (b *bundle) restore(text, job string) string {
	if len(b.trees) > 0 {
		text = strings.ReplaceAll(text, job+"/"+sourceDir, b.trees[0].root)
	}
	return strings.ReplaceAll(text, job+"/"+outsideDir+"/", "/")
}

func (b *bundle) stage(ctx context.Context, dst, job, cwd string) error {
	for _, t := range b.trees {
		at := filepath.Join(dst, t.at)
		skip := func(name string) bool { return b.skips(t.project, name) }
		if err := errors.Join(os.MkdirAll(at, 0700), t.project.snapshot(ctx, t.root, at, skip)); err != nil {
			return err
		}
	}
	for p := range b.extras {
		out := filepath.Join(dst, b.place(p))
		if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
			return err
		}
		if err := copyFile(p, out); err != nil {
			return err
		}
		if isScript(p) {
			data, err := os.ReadFile(out)
			if err != nil {
				return err
			}
			if err := os.WriteFile(out, []byte(b.rewrite(string(data), job)), 0700); err != nil {
				return err
			}
		}
	}
	for _, p := range b.shared {
		dir := p
		if info, err := os.Stat(p); err != nil || !info.IsDir() {
			dir = filepath.Dir(p)
		}
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			if err := os.MkdirAll(filepath.Join(dst, b.place(dir)), 0700); err != nil {
				return err
			}
		}
	}
	return os.MkdirAll(filepath.Join(dst, b.place(cwd)), 0700)
}

func (b *bundle) installs(ctx context.Context, cwd string) []string {
	text := b.text.String()
	if !usesNode.MatchString(text) {
		text = b.projectText(cwd)
	}
	if !usesNode.MatchString(text) {
		return nil
	}
	var dirs []string
	for _, t := range b.trees {
		cmd := exec.CommandContext(ctx, "git", "ls-files", "-z", "--", "package-lock.json", "**/package-lock.json")
		cmd.Dir = t.root
		out, err := cmd.Output()
		if err != nil {
			continue
		}
		var found []string
		for raw := range bytes.SplitSeq(out, []byte{0}) {
			if len(raw) == 0 {
				continue
			}
			dir := path.Dir(string(raw))
			nested := slices.ContainsFunc(found, func(parent string) bool { return parent == "." || strings.HasPrefix(dir, parent+"/") })
			if nested && !strings.Contains(text, dir) {
				continue
			}
			if info, err := os.Stat(filepath.Join(t.root, dir, "node_modules")); err != nil || !info.IsDir() {
				continue
			}
			found = append(found, dir)
			dirs = append(dirs, path.Join(t.at, dir))
		}
	}
	return dirs
}

func canonical(p string) string {
	if rest, ok := strings.CutPrefix(p, "/private"); ok && (strings.HasPrefix(rest, "/tmp") || strings.HasPrefix(rest, "/var/")) {
		p = rest
	}
	return path.Clean(p)
}

func configuredRoots(c Config) []string {
	var roots []string
	for root := range c.Projects {
		roots = append(roots, canonical(root))
	}
	return roots
}

func isScript(p string) bool {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxScriptBytes {
		return false
	}
	if scriptExt[filepath.Ext(p)] {
		return true
	}
	head := fileHead(p)
	return bytes.HasPrefix(head, []byte("#!"))
}

func isShell(p string, data []byte) bool {
	switch filepath.Ext(p) {
	case ".sh", ".bash", ".zsh":
		return true
	case "":
		return shellLine.Match(data)
	}
	return false
}

func nativeBinary(p string) bool {
	head := fileHead(p)
	for _, magic := range []string{"\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe"} {
		if bytes.HasPrefix(head, []byte(magic)) {
			return true
		}
	}
	return false
}

func fileHead(p string) []byte {
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	head := make([]byte, 4)
	n, _ := f.Read(head)
	return head[:n]
}

func copyFile(from, to string) error {
	info, err := os.Stat(from)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file: " + from)
	}
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.WriteFile(to, data, info.Mode().Perm()|0600); err != nil {
		return err
	}
	return os.Chtimes(to, info.ModTime(), info.ModTime())
}
