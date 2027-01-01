package remote

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// The jobs directory may not exist until the first submission.
func jobDiskFree(home string) (uint64, error) {
	dir := filepath.Join(home, ".cache", "rlock", "jobs")
	var disk syscall.Statfs_t
	for {
		err := syscall.Statfs(dir, &disk)
		if err == nil {
			return uint64(disk.Bavail) * uint64(disk.Bsize), nil
		}
		if !errors.Is(err, os.ErrNotExist) || dir == home {
			return 0, err
		}
		dir = filepath.Dir(dir)
	}
}

// The native watermark is independent of the existing WSL drive reading.
func checkJobDisk(home string) error {
	setting := os.Getenv("RLOCK_MIN_FREE_GB")
	if setting == "" {
		// As before, worker start is responsible for reporting config errors.
		settings, _ := workerSettings(home, "")
		setting = settings["RLOCK_MIN_FREE_GB"]
	}
	if setting == "" {
		return nil
	}
	if setting == "auto" {
		setting = "30"
	}
	gb, err := strconv.ParseUint(setting, 10, 34)
	if err != nil || gb == 0 {
		return fmt.Errorf("RLOCK_MIN_FREE_GB must be auto or a positive whole number, got %q", setting)
	}
	free, err := jobDiskFree(home)
	if err != nil {
		return err
	}
	if free < gb<<30 {
		return fmt.Errorf("insufficient disk space for job: %.1f GiB free, need %d GiB", float64(free)/(1<<30), gb)
	}
	return nil
}
