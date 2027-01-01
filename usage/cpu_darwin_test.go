package usage_test

import (
	"testing"
	"time"

	"github.com/pubhond/rlock/usage"
)

func TestSystemCPU(t *testing.T) {
	t.Parallel()
	read := usage.SystemCPU()
	if _, err := read(); err != nil {
		t.Fatalf("first reading: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		got, err := read()
		if err != nil {
			t.Fatal(err)
		}
		if got.Total >= 200 {
			if got.Idle > got.Total {
				t.Errorf("idle %d of %d", got.Idle, got.Total)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Error("the counters did not advance")
}

func TestAddCPU(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		text string
		want usage.CPUTimes
	}{
		"the first line is the average since the start": {text: "      cpu    load average\n us sy id   1m   5m   15m\n 37 16 46  12.90 8.15 10.52\n"},
		"every later line counts":                       {text: "      cpu    load average\n us sy id   1m   5m   15m\n 37 16 46  12.90 8.15 10.52\n 69 31  0  15.63 8.80 10.73\n 10  9 81  15.63 8.80 10.73\n", want: usage.CPUTimes{Idle: 81, Total: 200}},
		"a repeated header":                             {text: " 37 16 46  1.0 1.0 1.0\n      cpu    load average\n us sy id   1m   5m   15m\n 20 20 60  1.0 1.0 1.0\n", want: usage.CPUTimes{Idle: 60, Total: 100}},
		"a decimal comma":                               {text: " 37 16 46  12,90 8,15 10,52\n 50 25 25  15,63 8,80 10,73\n", want: usage.CPUTimes{Idle: 25, Total: 100}},
		"nothing":                                       {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := usage.SumCPU(tc.text); got != tc.want {
				t.Errorf("SumCPU = %+v, want %+v", got, tc.want)
			}
		})
	}
}
