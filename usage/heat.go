package usage

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	HotAt     = 90
	CoolAt    = 80
	pinRounds = 5
)

type Thermometer func() (int, error)

func TemperatureFile(home string) string {
	return filepath.Join(home, ".cache", "rlock", "temperature")
}

func ReadTemperature(path string) Thermometer {
	return func() (int, error) {
		reading, err := fresh(path)
		if err != nil {
			return 0, err
		}
		return parseCelsius(reading)
	}
}

func WatchHeat(read Thermometer, every time.Duration, done <-chan struct{}, changed func(celsius int, hot bool)) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for hot := false; ; {
		if celsius, err := read(); err == nil && (!hot && celsius >= HotAt || hot && celsius < CoolAt) {
			hot = !hot
			changed(celsius, hot)
		}
		select {
		case <-done:
			return
		case <-tick.C:
		}
	}
}

func (w *Watcher) Pin(cpus string) error {
	pinned := map[int]bool{}
	var failed error
	for range pinRounds {
		found := false
		for _, pid := range w.members() {
			if pinned[pid] {
				continue
			}
			pinned[pid], found = true, true
			out, err := exec.Command("taskset", "-a", "-cp", cpus, strconv.Itoa(pid)).CombinedOutput()
			if err != nil && syscall.Kill(pid, 0) == nil {
				failed = fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
			}
		}
		if !found {
			break
		}
	}
	return failed
}

func parseCelsius(s string) (int, error) {
	celsius, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, err
	}
	if celsius < 1 || celsius > 150 {
		return 0, fmt.Errorf("%d °C is not a processor temperature", celsius)
	}
	return celsius, nil
}
