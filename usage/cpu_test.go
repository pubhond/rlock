package usage_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pubhond/rlock/usage"
)

func TestIdleMeter(t *testing.T) {
	t.Parallel()
	type reading struct {
		after       time.Duration
		idle, total uint64
	}
	for name, tc := range map[string]struct {
		readings []reading
		want     float64
		ready    bool
	}{
		"one reading says nothing":     {readings: []reading{{0, 0, 0}}},
		"too short":                    {readings: []reading{{0, 0, 0}, {9 * time.Second, 72, 72}}},
		"three quarters idle":          {readings: []reading{{0, 100, 1000}, {5 * time.Second, 130, 1040}, {10 * time.Second, 160, 1080}}, want: 0.75, ready: true},
		"only the last ten seconds":    {readings: []reading{{0, 0, 0}, {10 * time.Second, 80, 80}, {20 * time.Second, 80, 160}}, want: 0, ready: true},
		"starts again after a pause":   {readings: []reading{{0, 0, 0}, {10 * time.Second, 80, 80}, {60 * time.Second, 480, 480}}},
		"no time passed on the clocks": {readings: []reading{{0, 5, 5}, {10 * time.Second, 5, 5}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			next := 0
			meter := usage.NewIdleMeter(func() (usage.CPUTimes, error) {
				return usage.CPUTimes{Idle: tc.readings[next].idle, Total: tc.readings[next].total}, nil
			})
			base := time.Now()
			var got float64
			var ready bool
			for i, r := range tc.readings {
				next = i
				got, ready = meter.Share(base.Add(r.after))
			}
			if got != tc.want || ready != tc.ready {
				t.Errorf("Share = %v, %v; want %v, %v", got, ready, tc.want, tc.ready)
			}
		})
	}
}

func TestIdleMeterWithoutReadings(t *testing.T) {
	t.Parallel()
	meter := usage.NewIdleMeter(func() (usage.CPUTimes, error) { return usage.CPUTimes{}, errNoReading })
	base := time.Now()
	for _, after := range []time.Duration{0, 10 * time.Second} {
		if _, ready := meter.Share(base.Add(after)); ready {
			t.Error("Share is ready without a single reading")
		}
	}
}

func TestReadCPU(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		text string
		want usage.CPUTimes
		ok   bool
	}{
		"waiting for the disk is not idle": {text: "cpu  100 5 20 700 30 0 7 0 0 0\ncpu0 1 1 1 1 1 1 1 1 1 1\n", want: usage.CPUTimes{Idle: 700, Total: 862}, ok: true},
		"guest time is not counted twice":  {text: "cpu  100 5 20 700 30 0 7 0 50 5\n", want: usage.CPUTimes{Idle: 700, Total: 862}, ok: true},
		"another format":                   {text: "intr 5 5 5\n"},
		"not a number":                     {text: "cpu  a b c d e f g h\n"},
		"empty":                            {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "stat")
			if err := os.WriteFile(path, []byte(tc.text), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := usage.ReadCPU(path)()
			if got != tc.want || (err == nil) != tc.ok {
				t.Errorf("ReadCPU = %+v, %v; want %+v, ok %v", got, err, tc.want, tc.ok)
			}
		})
	}
	if _, err := usage.ReadCPU(filepath.Join(t.TempDir(), "none"))(); err == nil {
		t.Error("ReadCPU of a missing file gave no error")
	}
}
