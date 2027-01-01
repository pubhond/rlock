package usage_test

import (
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/pubhond/rlock/usage"
)

func sampleUntil(t *testing.T, pid int, enough func(usage.Peak) bool) usage.Peak {
	t.Helper()
	var got usage.Peak
	for range 100 {
		procs, err := usage.Processes()
		if err != nil {
			t.Fatalf("Processes: %v", err)
		}
		if got, _ = usage.Tree(procs, pid, map[int]bool{}); enough(got) {
			return got
		}
		time.Sleep(50 * time.Millisecond)
	}
	return got
}

func TestProcessesMeasuresATree(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		script string
		enough func(usage.Peak) bool
	}{
		"memory of every process": {
			script: "sleep 20 & sleep 20",
			enough: func(p usage.Peak) bool { return p.Procs == 3 && p.MemBytes > 0 },
		},
		"CPU of a running process": {
			script: "while :; do :; done",
			enough: func(p usage.Peak) bool { return p.CPU() > 300*time.Millisecond },
		},
		"CPU of a child that has finished": {
			script: "(i=0; while [ $i -lt 200000 ]; do i=$((i+1)); done); sleep 20",
			enough: func(p usage.Peak) bool { return p.Procs == 2 && p.CPU() > 100*time.Millisecond },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command("bash", "-c", tc.script+"; true")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			t.Cleanup(func() {
				exec.Command("pkill", "-P", strconv.Itoa(cmd.Process.Pid)).Run()
				cmd.Process.Kill()
				cmd.Wait()
			})
			got := sampleUntil(t, cmd.Process.Pid, tc.enough)
			if !tc.enough(got) {
				t.Fatalf("sample = %+v", got)
			}
			if limit := 2 * time.Since(started); got.CPU() > limit {
				t.Errorf("CPU = %s, more than %s: wrong unit", got.CPU(), limit)
			}
		})
	}
}

func TestProcessesWorksInsideASandbox(t *testing.T) {
	t.Parallel()
	sandbox, err := exec.LookPath("sandbox-exec")
	if err != nil {
		t.Skip("no sandbox-exec on this system")
	}
	if os.Getenv("CODEX_SANDBOX") != "" {
		t.Skip("sandboxes do not nest")
	}
	out, err := exec.Command(sandbox, "-p", "(version 1)(allow default)", os.Args[0], "-test.run=^TestProcessesMeasuresATree$", "-test.count=1").CombinedOutput()
	if err != nil {
		t.Errorf("inside a sandbox: %v\n%s", err, out)
	}
}
