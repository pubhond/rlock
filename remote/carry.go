package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	insideContainer = regexp.MustCompile(`\bdocker (?:container )?(?:attach|cp|exec|inspect|kill|logs|port|restart|start|stop|top)\b`)
	callsGit        = regexp.MustCompile(`\bgit(?:\s+(?:-[Cc]\s+\S+|--?[a-zA-Z][\w-]*(?:=\S+)?))*\s+(add|am|apply|archive|bisect|blame|branch|bundle|cat-file|checkout|cherry-pick|clean|commit|commit-tree|describe|diff|diff-files|diff-index|diff-tree|fetch|for-each-ref|format-patch|fsck|gc|grep|log|ls-files|ls-tree|merge|merge-base|mv|name-rev|notes|pull|push|rebase|reflog|remote|reset|restore|rev-list|rev-parse|revert|rm|shortlog|show|show-ref|stash|status|submodule|switch|symbolic-ref|tag|update-index|worktree|write-tree)(?:[^\w-][^\n;|&)]*|$|\n)`)
	asksFolder      = regexp.MustCompile(`\srev-parse(?:\s+--(?:show-toplevel|show-prefix|show-cdup|is-inside-work-tree|git-dir))+\W*$`)
	loadsModules    = regexp.MustCompile(`(?m)(?:^|[\s;&|("'])(?:go|golangci-lint|gremlins)\s`)
	startsContainer = regexp.MustCompile(`\bdocker (?:container )?run\b|\b(?:docker compose|docker-compose)\b[^\n]*\b(?:up|run|start)\b|(?m:^|[;&|({])[ \t]*compose[ \t][^\n]*\b(?:up|run|start)\b|\b(?:supabase|testcontainers)\b`)
)

var AgentFolders = []string{".claude", ".codex", ".agents"}

type Carry struct {
	plan Plan
	args []string
	text string
	sh   string
}

type Load struct {
	Args []string
	Cwd  string
	Env  map[string]string
}

type Output interface {
	io.Writer
	Flush()
}

type Return struct {
	Files, Sent, Home, Keep string
	Changes                 Changes
}

func NewCarry(config, cwd string, args []string, approved func(root string) bool) (*Carry, string, error) {
	if os.Getenv("GIT_DIR") != "" {
		return nil, "it runs inside a Git hook, and uploads to EC2 carry no Git history", nil
	}
	cfg, err := readConfig(config)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "there is no " + config + " that says what may be uploaded", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", config, err)
	}
	b := cfg.pack(cwd, args, "EC2", true, func(root string) (Project, string) {
		if !approved(root) {
			return Project{}, root + " is not approved for EC2"
		}
		project, ok := cfg.entry(root)
		if !ok {
			return project, config + " has no entry for " + root
		}
		project.Exclude = slices.Concat(AgentFolders, project.Exclude)
		return project, ""
	})
	if b.reason == "" && len(b.trees) == 0 {
		b.reason = "it does not run in a Git checkout"
	}
	if b.reason == "" {
		if b.reason, err = cfg.stays(b); err != nil {
			return nil, "", err
		}
	}
	if b.reason != "" {
		return nil, b.reason, nil
	}
	text := b.text.String() + "\n" + b.projectText(cwd)
	for _, hit := range callsGit.FindAllString(text, -1) {
		if hit = strings.TrimSpace(hit); asksFolder.MatchString(hit) {
			continue
		}
		return nil, "it runs " + strconv.Quote(hit) + ", and uploads to EC2 carry no Git history", nil
	}
	if hit := insideContainer.FindString(text); hit != "" && !startsContainer.MatchString(text) {
		return nil, "it runs " + strconv.Quote(hit) + ", which needs a container on this machine", nil
	}
	if loadsModules.MatchString(text) {
		if name := b.privateModule(); name != "" {
			return nil, "it needs the private Go module " + name + ", which the EC2 worker cannot download", nil
		}
	}
	plan, err := cfg.plan(b, cwd, args)
	if err != nil {
		return nil, "", err
	}
	plan.Host = "EC2"
	return &Carry{plan: plan, args: args, text: text, sh: b.shell.String()}, "", nil
}

func (b *bundle) privateModule() string {
	out, err := exec.Command("go", "env", "GOPRIVATE").Output()
	patterns := strings.FieldsFunc(strings.TrimSpace(string(out)), func(r rune) bool { return r == ',' })
	if err != nil || len(patterns) == 0 {
		return ""
	}
	for _, t := range b.trees {
		cmd := exec.Command("git", "ls-files", "-co", "--exclude-standard", "-z", "--", "go.mod", "**/go.mod")
		cmd.Dir = t.root
		files, err := cmd.Output()
		if err != nil {
			continue
		}
		for name := range strings.SplitSeq(strings.TrimRight(string(files), "\x00"), "\x00") {
			if name == "" {
				continue
			}
			file := filepath.Join(t.root, name)
			if _, err := os.Stat(filepath.Join(filepath.Dir(file), "vendor", "modules.txt")); err == nil {
				continue
			}
			if needed := privateRequirement(file, patterns); needed != "" {
				return needed
			}
		}
	}
	return ""
}

func privateRequirement(file string, patterns []string) string {
	var mod struct {
		Require []struct{ Path string }
		Replace []struct {
			Old, New struct{ Path, Version string }
		}
	}
	out, err := exec.Command("go", "mod", "edit", "-json", file).Output()
	if err != nil || json.Unmarshal(out, &mod) != nil {
		return ""
	}
	local := map[string]bool{}
	for _, r := range mod.Replace {
		local[r.Old.Path] = r.New.Version == ""
	}
	for _, r := range mod.Require {
		if !local[r.Path] && slices.ContainsFunc(patterns, func(p string) bool { return coversModule(p, r.Path) }) {
			return r.Path
		}
	}
	return ""
}

func coversModule(pattern, module string) bool {
	parts := strings.Split(module, "/")
	n := strings.Count(pattern, "/") + 1
	if n > len(parts) {
		return false
	}
	ok, err := path.Match(pattern, strings.Join(parts[:n], "/"))
	return ok && err == nil
}

func (c *Carry) Root() string { return c.plan.Root }

func (c *Carry) Text() string { return c.text }

func (c *Carry) Shell() string { return c.sh }

func (c *Carry) Load(ctx context.Context, dst, home string) (Load, error) {
	job := Job{Args: c.args}
	if err := c.plan.pack(ctx, &job, dst, home); err != nil {
		return Load{}, err
	}
	if at := slices.Index(job.Args, prepareDependencies); at >= 0 {
		job.Args[at] = strings.Replace(prepareDependencies, ") >&2\n", ") >&2 || exit 125\n", 1)
	}
	return Load{Args: job.Args, Cwd: job.Cwd, Env: job.Env}, nil
}

func (c *Carry) Output(to io.Writer, home string) Output {
	return &lineWriter{to: to, fix: func(line string) string { return c.plan.bundle.restore(line, home) }}
}

func (c *Carry) Return(ctx context.Context, r Return) error {
	names, wanted, err := c.plan.returning(ctx, r.Changes)
	if err != nil {
		return err
	}
	return c.plan.putBack(names, wanted, r.Files, r.Sent, r.Home, func() (string, error) { return r.Keep, nil })
}
