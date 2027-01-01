package joblog

import (
	"os"
	"strconv"
)

func pathOf(f *os.File) (string, error) {
	raw, err := f.SyscallConn()
	if err != nil {
		return "", err
	}
	var path string
	var linkErr error
	if err := raw.Control(func(fd uintptr) {
		path, linkErr = os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(fd), 10))
	}); err != nil {
		return "", err
	}
	return path, linkErr
}
