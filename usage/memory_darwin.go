package usage

import (
	"encoding/binary"
	"syscall"
)

const (
	pressureCritical = 4
	swapUsedAt       = 16
	swapUsageBytes   = 32
)

func ReadMemory() (Memory, error) {
	m := Memory{Total: TotalMemory()}
	page := int64(syscall.Getpagesize())
	for _, name := range []string{"vm.page_free_count", "vm.page_pageable_external_count", "vm.page_purgeable_count"} {
		pages, err := counter(name)
		if err != nil {
			return m, err
		}
		m.Available += pages * page
	}
	level, err := counter("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return m, err
	}
	m.Critical = level >= pressureCritical
	swap, err := syscall.Sysctl("vm.swapusage")
	if err != nil {
		return m, err
	}
	var b [swapUsageBytes]byte
	copy(b[:], swap)
	m.SwapUsed = int64(binary.LittleEndian.Uint64(b[swapUsedAt:]))
	return m, nil
}

func counter(name string) (int64, error) {
	raw, err := syscall.Sysctl(name)
	if err != nil {
		return 0, err
	}
	var b [8]byte
	copy(b[:], raw)
	return int64(binary.LittleEndian.Uint64(b[:])), nil
}
