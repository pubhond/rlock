package catalog

import (
	"context"
	"flag"
	"fmt"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/match"
)

// host is what the core gives this extension.
var host ext.Host

func parse(fs *flag.FlagSet, args []string, most int) (code int, ok bool) {
	return host.Parse(fs, args, most)
}

func misused(name, format string, args ...any) int { return host.Misused(name, format, args...) }

func isHelpFlag(arg string) bool { return arg == "-h" || arg == "-help" || arg == "--help" }

func hasRemote() bool { return match.HasPC(match.GlobalPath()) }

func remoteConfig() string {
	return filepath.Join(filepath.Dir(match.GlobalPath()), "remote.json")
}

func identify(cwd string, cfg match.Config) match.Identity {
	return match.IdentifyRun(cwd, cfg, match.SessionDir, match.TempDirs()...)
}

func interruptible() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
}

// offError says how to turn the catalog on.
func offError() error {
	return fmt.Errorf(`the catalog is off on this machine. To turn it on, add "extensions": {"catalog": true} to %s`, match.GlobalPath())
}
