package usage

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ThreadDir is where a container finds the limit of its own processes and threads.
const ThreadDir = "/sys/fs/cgroup"

const minThreadsLeft = 256

// Threads is how many processes and threads a container has and may have. The kernel counts both alike.
type Threads struct {
	Used    int64
	Max     int64
	Refused int64 // how often something could not start
}

// ReadThreads is false where there is no limit.
func ReadThreads(dir string) (Threads, bool) {
	number := func(name string) int64 {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return 0
		}
		n, _ := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		return n
	}
	t := Threads{Used: number("pids.current"), Max: number("pids.max")}
	if t.Used <= 0 || t.Max <= 0 {
		return Threads{}, false
	}
	events, _ := os.ReadFile(filepath.Join(dir, "pids.events"))
	for line := range strings.Lines(string(events)) {
		if text, ok := strings.CutPrefix(line, "max "); ok {
			t.Refused, _ = strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		}
	}
	return t, true
}

// Spare is how many should stay free when another job starts.
func (t Threads) Spare() int64 {
	return min(max(t.Max/8, minThreadsLeft), t.Max/2)
}

func (t Threads) Tight() bool {
	return t.Max-t.Used < t.Spare()
}
