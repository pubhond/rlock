package usage_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/usage"
)

var errNoReading = errors.New("no reading")

func TestWatchHeat(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		readings []int
		want     []string
	}{
		"stays cool":                       {[]int{60, 85, 89}, nil},
		"already hot":                      {[]int{90, 95}, []string{"90 hot"}},
		"cools down again":                 {[]int{85, 91, 79}, []string{"91 hot", "79 cool"}},
		"no flipping between the two":      {[]int{91, 85, 89, 80, 90}, []string{"91 hot"}},
		"hot twice":                        {[]int{92, 70, 93}, []string{"92 hot", "70 cool", "93 hot"}},
		"no reading":                       {[]int{0, 0}, nil},
		"stays down when the reading goes": {[]int{94, 0, 0}, []string{"94 hot"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			done := make(chan struct{})
			next := 0
			read := func() (int, error) {
				celsius := tc.readings[min(next, len(tc.readings)-1)]
				if next++; next == len(tc.readings) {
					close(done)
				}
				if celsius == 0 {
					return 0, errNoReading
				}
				return celsius, nil
			}
			var got []string
			usage.WatchHeat(read, time.Millisecond, done, func(celsius int, hot bool) {
				state := "cool"
				if hot {
					state = "hot"
				}
				got = append(got, fmt.Sprintf("%d %s", celsius, state))
			})
			if !slices.Equal(got, tc.want) {
				t.Errorf("changes = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTemperatureFile(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		input string
		age   time.Duration
		want  int
		fails bool
	}{
		"last one counts":          {input: "70\r\n85\r\n", want: 85},
		"nonsense is ignored":      {input: "85\nhello\n-273\n4000\n\n", want: 85},
		"nothing usable":           {input: "hello\n", fails: true},
		"between drive readings":   {input: "free 100\n85\nfree 90\n", want: 85},
		"too old":                  {input: "95\n", age: 2 * time.Minute, fails: true},
		"a little old still works": {input: "95\n", age: 30 * time.Second, want: 95},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			path := usage.TemperatureFile(home)
			if err := usage.SaveReadings(strings.NewReader(tc.input), home); err != nil {
				t.Fatal(err)
			}
			if tc.age > 0 {
				then := time.Now().Add(-tc.age)
				if err := os.Chtimes(path, then, then); err != nil {
					t.Fatal(err)
				}
			}
			got, err := usage.ReadTemperature(path)()
			if got != tc.want || (err != nil) != tc.fails {
				t.Errorf("temperature = %d, %v; want %d, failure %v", got, err, tc.want, tc.fails)
			}
		})
	}
}

func TestPinMovesTheWholeTree(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/proc/self/status"); err != nil {
		t.Skip("needs Linux")
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-c", "sleep 60 & (sleep 60 & wait) & wait")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	w := usage.Watch(usage.Processes, cmd.Process.Pid, 10*time.Millisecond, 10*time.Millisecond)
	defer w.Stop()
	defer w.Terminate(time.Second)
	time.Sleep(300 * time.Millisecond)
	for _, cpus := range []string{"0", "0-1"} {
		if err := w.Pin(cpus); err != nil {
			t.Fatal(err)
		}
		procs, err := usage.Processes()
		if err != nil {
			t.Fatal(err)
		}
		_, members := usage.Tree(procs, cmd.Process.Pid, nil)
		if len(members) < 4 {
			t.Fatalf("%d processes, want at least 4", len(members))
		}
		for _, pid := range members {
			status, err := os.ReadFile(filepath.Join("/proc", fmt.Sprint(pid), "status"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(status), "Cpus_allowed_list:\t"+cpus+"\n") {
				t.Errorf("process %d is not on threads %s", pid, cpus)
			}
		}
	}
	if err := w.Pin("nonsense"); err == nil {
		t.Error("Pin accepted nonsense")
	}
}
