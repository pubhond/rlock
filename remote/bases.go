package remote

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	// ownBase starts the name of a copy that belongs to one worktree.
	ownBase    = "w"
	oldBaseAge = 30 * 24 * time.Hour
)

// baseName is the copy on the PC that this checkout is compared with. With
// ml_sync every worktree has its own, so that they do not undo each other's.
func (p Plan) baseName(ctx context.Context) string {
	if p.bundle.cfg.MLSync {
		return fmt.Sprintf("%s%x", ownBase, sha256.Sum256([]byte(canonical(p.Root))))[:17]
	}
	return baseName(ctx, p.Root)
}

// dropOldBases removes the copies of worktrees that sent nothing for a month.
func dropOldBases(home, used string) error {
	dir := filepath.Join(home, baseCache)
	now := time.Now()
	if err := os.Chtimes(filepath.Join(dir, used+".lock"), now, now); err != nil {
		return err
	}
	locks, err := filepath.Glob(filepath.Join(dir, ownBase+"*.lock"))
	for _, lock := range locks {
		name := strings.TrimSuffix(filepath.Base(lock), ".lock")
		info, e := os.Stat(lock)
		if e != nil || !validBase.MatchString(name) || now.Sub(info.ModTime()) < oldBaseAge {
			continue
		}
		// The lock file stays, so that nobody can lock another file under the same name.
		err = errors.Join(err, exec.Command("flock", "-n", "-E", "0", lock, "rm", "-rf", filepath.Join(dir, name)).Run())
	}
	return err
}
