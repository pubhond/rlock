package usage

import (
	"bufio"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

const cpuSeconds = "30"

type cpuStream struct {
	mu      sync.Mutex
	sum     CPUTimes
	running bool
}

func SystemCPU() CPUReader {
	return new(cpuStream).read
}

func (s *cpuStream) read() (CPUTimes, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return s.sum, nil
	}
	cmd := exec.Command("/usr/sbin/iostat", "-n", "0", "-w", "1", "-c", cpuSeconds)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return CPUTimes{}, err
	}
	if err := cmd.Start(); err != nil {
		return CPUTimes{}, err
	}
	s.running = true
	go s.follow(cmd, out)
	return s.sum, nil
}

func (s *cpuStream) follow(cmd *exec.Cmd, out io.Reader) {
	eachIdle(out, func(idle uint64) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.sum.Idle += idle
		s.sum.Total += 100
	})
	_ = cmd.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false
}

func eachIdle(out io.Reader, add func(idle uint64)) {
	sinceBoot := true
	for lines := bufio.NewScanner(out); lines.Scan(); {
		fields := strings.Fields(lines.Text())
		if len(fields) < 3 {
			continue
		}
		idle, err := strconv.ParseUint(fields[2], 10, 64)
		if err != nil || idle > 100 {
			continue
		}
		if !sinceBoot {
			add(idle)
		}
		sinceBoot = false
	}
}
