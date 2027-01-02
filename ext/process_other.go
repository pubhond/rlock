//go:build !linux

package ext

import "syscall"

func endWithParent(*syscall.SysProcAttr) {}
