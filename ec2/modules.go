package ec2

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pubhond/rlock/remote"
)

func uploaded(id string) string { return "/home/rlock/queue/jobs/" + id + "/root" }

func (c Config) modulesFile() string { return filepath.Join(c.dir, c.Instance+".modules") }

func (c Config) noteModules(names []string) error {
	if len(names) == 0 || c.Adhoc == nil {
		return nil
	}
	f, err := os.OpenFile(c.modulesFile(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(strings.Join(names, "\n") + "\n")
	return errors.Join(err, f.Close())
}

func (c Config) forgetModules(ctx context.Context, conn connection) error {
	data, err := os.ReadFile(c.modulesFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	names := strings.Fields(string(data))
	slices.Sort(names)
	var script strings.Builder
	script.WriteString("set -e\ncd go/pkg/mod 2>/dev/null || exit 0\n")
	for _, name := range slices.Compact(names) {
		module, version, _ := strings.Cut(remote.EscapeModule(name), "@")
		if strings.Contains(name, "'") || !filepath.IsLocal(module) || version == "" {
			return fmt.Errorf("unexpected module %q", name)
		}
		for _, dir := range []string{module + "@" + version, "cache/download/" + module + "/@v"} {
			fmt.Fprintf(&script, "if [ -e '%[1]s' ]; then chmod -R u+w '%[1]s'; rm -rf '%[1]s'; fi\n", dir)
		}
	}
	cmd := exec.CommandContext(ctx, "ssh", slices.Concat(conn.options, []string{conn.host, "sh"})...)
	cmd.Stdin = strings.NewReader(script.String())
	return said(cmd)
}
