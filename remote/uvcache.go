package remote

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"syscall"
)

const (
	uvLimitSetting = "RLOCK_CLEANUP_UV_GB"
	uvDirSetting   = "RLOCK_CLEANUP_UV_DIR"
	uvTrash        = ".rlock-trash"
)

var (
	uvBucket  = regexp.MustCompile(`^[a-z]+(-[a-z]+)*-v[0-9]+$`)
	errUVBusy = errors.New("uv is using it")
)

func (c *Cleanup) configureUV(settings map[string]string) error {
	limit := settings[uvLimitSetting]
	if limit == "" {
		return nil
	}
	gb, err := strconv.ParseFloat(limit, 64)
	if err != nil || !(gb > 0 && gb < 1<<30) {
		return fmt.Errorf("%s must be a number above 0, not %q", uvLimitSetting, limit)
	}
	dir := cmp.Or(settings[uvDirSetting], filepath.Join(c.Home, ".cache/uv"))
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("%s must be an absolute path, not %q", uvDirSetting, dir)
	}
	c.UV, c.UVLimit = dir, int64(gb*(1<<30))
	return nil
}

func (c Cleanup) uv(containers []container) []Leftover {
	if c.UVLimit <= 0 {
		return nil
	}
	dir, err := filepath.EvalSymlinks(c.UV)
	if err != nil {
		return nil
	}
	if _, err := os.Stat(filepath.Join(dir, "CACHEDIR.TAG")); err != nil || inUse(dir, containers) {
		return nil
	}
	entries, _ := os.ReadDir(dir)
	var buckets []string
	total := diskUse(filepath.Join(dir, uvTrash))
	for _, e := range entries {
		if e.IsDir() && uvBucket.MatchString(e.Name()) {
			buckets = append(buckets, e.Name())
			total += diskUse(filepath.Join(dir, e.Name()))
		}
	}
	if total <= c.UVLimit {
		return nil
	}
	return []Leftover{{
		Name:   "uv downloads in " + c.UV,
		Why:    fmt.Sprintf("they hold %s, over the limit of %s", size(total), size(c.UVLimit)),
		Bytes:  total,
		shared: true,
		clear:  func() error { return c.clearUV(dir, buckets) },
	}}
}

func (c Cleanup) clearUV(dir string, buckets []string) error {
	if c.busy() {
		return ErrBusy
	}
	trash := filepath.Join(dir, uvTrash)
	if err := discard(trash); err != nil {
		return err
	}
	if err := setAside(dir, trash, buckets); err != nil {
		return err
	}
	return discard(trash)
}

func setAside(dir, trash string, buckets []string) error {
	lock, err := os.Open(filepath.Join(dir, ".lock"))
	if err == nil {
		defer lock.Close()
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			return errUVBusy
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Mkdir(trash, 0700); err != nil {
		return err
	}
	for _, name := range buckets {
		if err := os.Rename(filepath.Join(dir, name), filepath.Join(trash, name)); err != nil {
			return err
		}
	}
	return nil
}

func inUse(dir string, containers []container) bool {
	return slices.ContainsFunc(containers, func(ct container) bool {
		return !slices.Contains(idleStates, ct.State.Status) && slices.ContainsFunc(ct.Mounts, func(m struct{ Source string }) bool {
			return m.Source != "" && (within(m.Source, dir) || within(dir, filepath.Clean(m.Source)))
		})
	})
}
