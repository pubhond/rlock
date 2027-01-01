package usage

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

var clockTick = sync.OnceValues(func() (time.Duration, error) {
	b, err := exec.Command("getconf", "CLK_TCK").Output()
	if err != nil {
		return 0, err
	}
	hz, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || hz < 1 {
		return 0, errors.New("invalid CLK_TCK")
	}
	return time.Second / time.Duration(hz), nil
})

func Processes() ([]Proc, error) {
	tick, err := clockTick()
	if err != nil {
		return PS()
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return PS()
	}
	var procs []Proc
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(data)
		end := strings.LastIndexByte(s, ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(s[end+1:])
		if len(fields) < 22 {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		number := func(index int) int64 {
			n, _ := strconv.ParseInt(fields[index], 10, 64)
			return n
		}
		procs = append(procs, Proc{PID: pid, PPID: ppid, RSSBytes: number(21) * int64(os.Getpagesize()), User: time.Duration(number(11)+number(13)) * tick, Sys: time.Duration(number(12)+number(14)) * tick})
	}
	return procs, nil
}
