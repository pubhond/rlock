//go:build !darwin && !linux

package joblog

import (
	"errors"
	"os"
)

func pathOf(*os.File) (string, error) {
	return "", errors.ErrUnsupported
}
