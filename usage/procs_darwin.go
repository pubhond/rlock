package usage

import (
	"encoding/binary"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

const (
	callListPIDs  = 1
	callPIDInfo   = 2
	callPIDRusage = 9

	allPIDs      = 1
	shortBSDInfo = 13
	rusageV1     = 1

	shortBSDInfoBytes = 64
	rusageV1Bytes     = 144
	spareBytes        = 256

	ppidAt      = 4
	userAt      = 16
	sysAt       = 24
	residentAt  = 64
	childUserAt = 96
	childSysAt  = 104
)

func Processes() ([]Proc, error) {
	pids, err := everyPID()
	if err != nil {
		return nil, err
	}
	procs := make([]Proc, 0, len(pids))
	for _, pid := range pids {
		var info [shortBSDInfoBytes]byte
		if n, err := procInfo(callPIDInfo, pid, shortBSDInfo, info[:]); err != nil || n < len(info) {
			continue
		}
		p := Proc{PID: pid, PPID: int(binary.LittleEndian.Uint32(info[ppidAt:]))}
		var ru [rusageV1Bytes]byte
		if _, err := procInfo(callPIDRusage, pid, rusageV1, ru[:]); err == nil {
			at := func(offset int) uint64 { return binary.LittleEndian.Uint64(ru[offset:]) }
			p.RSSBytes = int64(at(residentAt))
			p.User = ticks(at(userAt) + at(childUserAt))
			p.Sys = ticks(at(sysAt) + at(childSysAt))
		}
		procs = append(procs, p)
	}
	return procs, nil
}

func everyPID() ([]int, error) {
	size, err := procInfo(callListPIDs, allPIDs, 0, nil)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, size+spareBytes)
	n, err := procInfo(callListPIDs, allPIDs, 0, buf)
	if err != nil {
		return nil, err
	}
	var pids []int
	for i := 0; i+4 <= n; i += 4 {
		if pid := int(binary.LittleEndian.Uint32(buf[i:])); pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func procInfo(call, pid, flavor int, buf []byte) (int, error) {
	var p unsafe.Pointer
	if len(buf) > 0 {
		p = unsafe.Pointer(&buf[0])
	}
	n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, uintptr(call), uintptr(pid), uintptr(flavor), 0, uintptr(p), uintptr(len(buf)))
	if errno != 0 {
		return 0, errno
	}
	return int(n), nil
}

func ticks(n uint64) time.Duration {
	if runtime.GOARCH == "arm64" {
		return time.Duration(n * 125 / 3)
	}
	return time.Duration(n)
}
