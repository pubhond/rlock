package usage

import "strings"

func SumCPU(text string) CPUTimes {
	var sum CPUTimes
	eachIdle(strings.NewReader(text), func(idle uint64) {
		sum.Idle += idle
		sum.Total += 100
	})
	return sum
}
