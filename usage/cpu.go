package usage

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	CPUFile    = "/proc/stat"
	IdleWindow = 10 * time.Second
	cpuFields  = 8
	idleField  = 3
)

type CPUTimes struct {
	Idle  uint64
	Total uint64
}

type CPUReader func() (CPUTimes, error)

type IdleMeter struct {
	read    CPUReader
	samples []cpuSample
}

type cpuSample struct {
	at    time.Time
	times CPUTimes
}

func ReadCPU(path string) CPUReader {
	return func() (CPUTimes, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return CPUTimes{}, err
		}
		line, _, _ := strings.Cut(string(data), "\n")
		fields := strings.Fields(line)
		if len(fields) <= cpuFields || fields[0] != "cpu" {
			return CPUTimes{}, errors.New("no processor times in " + path)
		}
		var times CPUTimes
		for i, field := range fields[1 : cpuFields+1] {
			n, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				return CPUTimes{}, err
			}
			times.Total += n
			if i == idleField {
				times.Idle = n
			}
		}
		return times, nil
	}
}

func NewIdleMeter(read CPUReader) *IdleMeter {
	return &IdleMeter{read: read}
}

func (m *IdleMeter) Share(now time.Time) (float64, bool) {
	times, err := m.read()
	if err != nil {
		return 0, false
	}
	if n := len(m.samples); n > 0 && now.Sub(m.samples[n-1].at) > IdleWindow {
		m.samples = nil
	}
	m.samples = append(m.samples, cpuSample{now, times})
	for len(m.samples) > 1 && now.Sub(m.samples[1].at) >= IdleWindow {
		m.samples = m.samples[1:]
	}
	first := m.samples[0]
	if now.Sub(first.at) < IdleWindow || times.Total <= first.times.Total {
		return 0, false
	}
	return float64(times.Idle-first.times.Idle) / float64(times.Total-first.times.Total), true
}
