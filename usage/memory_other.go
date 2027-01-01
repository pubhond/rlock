//go:build !darwin

package usage

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

func ReadMemory() (Memory, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return Memory{}, err
	}
	defer f.Close()
	fields := map[string]int64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if ws := strings.Fields(sc.Text()); len(ws) >= 2 {
			kb, _ := strconv.ParseInt(ws[1], 10, 64)
			fields[ws[0]] = kb << 10
		}
	}
	return Memory{
		Total:     fields["MemTotal:"],
		Available: fields["MemAvailable:"],
		SwapUsed:  fields["SwapTotal:"] - fields["SwapFree:"],
	}, sc.Err()
}
