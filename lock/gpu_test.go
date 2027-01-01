package lock_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pubhond/rlock/lock"
)

type fakeGPUs struct {
	t   *testing.T
	dir string
}

func newFakeGPUs(t *testing.T, usedPct ...int) fakeGPUs {
	t.Helper()
	bin, err := filepath.Abs("../remote/testdata/gpu")
	if err != nil {
		t.Fatal(err)
	}
	f := fakeGPUs{t: t, dir: t.TempDir()}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_GPU_DIR", f.dir)
	t.Setenv("RLOCK_JOBS", "")
	f.use(usedPct...)
	return f
}

func (f fakeGPUs) use(usedPct ...int) {
	f.t.Helper()
	var rows strings.Builder
	for i, pct := range usedPct {
		fmt.Fprintf(&rows, "%d, GPU-%d, Fake, 1000, %d, %d, 0, 40, 10\n", i, i, pct*10, 1000-pct*10)
	}
	f.write("gpus", rows.String())
}

func (f fakeGPUs) write(name, content string) {
	f.t.Helper()
	tmp := filepath.Join(f.dir, ".new")
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(f.dir, name)); err != nil {
		f.t.Fatal(err)
	}
}

type gpuJob struct {
	t       *testing.T
	id      string
	reasons chan string
	done    chan struct{}
	lease   *lock.GPULease
	err     error
}

func startGPU(t *testing.T, root, id string, count int) *gpuJob {
	t.Helper()
	j := &gpuJob{t: t, id: id, reasons: make(chan string, 1000), done: make(chan struct{})}
	go func() {
		defer close(j.done)
		j.lease, j.err = lock.AcquireGPU(t.Context(), root, id, count, func(reason string) { j.reasons <- reason })
	}()
	return j
}

func (j *gpuJob) blocked(want string) {
	j.t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case reason := <-j.reasons:
			if strings.Contains(reason, want) {
				return
			}
		case <-j.done:
			j.t.Fatalf("%s did not wait for %q: %v, %v", j.id, want, j.lease, j.err)
		case <-deadline:
			j.t.Fatalf("%s never waited for %q", j.id, want)
		}
	}
}

func (j *gpuJob) got(want ...int) *lock.GPULease {
	j.t.Helper()
	select {
	case <-j.done:
	case <-time.After(10 * time.Second):
		j.t.Fatalf("%s got no GPU", j.id)
	}
	if j.err != nil {
		j.t.Fatalf("%s: %v", j.id, j.err)
	}
	if !slices.Equal(j.lease.Indices, want) {
		j.t.Fatalf("%s got %v, want %v", j.id, j.lease.Indices, want)
	}
	return j.lease
}

func (j *gpuJob) waits() {
	j.t.Helper()
	select {
	case <-j.done:
		j.t.Fatalf("%s did not wait: %v, %v", j.id, j.lease, j.err)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestGPUTakesFreeIndices(t *testing.T) {
	newFakeGPUs(t, 0, 0, 0)
	root := t.TempDir()
	a := startGPU(t, root, "a", 1).got(0)
	b := startGPU(t, root, "b", 2).got(1, 2)
	c := startGPU(t, root, "c", 1)
	c.blocked("needs 1 GPU(s), 0 free, running: a, b")
	b.Release()
	b.Release()
	c.got(1).Release()
	a.Release()
	startGPU(t, root, "d", lock.AllGPUs).got(0, 1, 2).Release()
}

func TestGPUQueueIsFIFOForAll(t *testing.T) {
	newFakeGPUs(t, 0, 0)
	root := t.TempDir()
	first := startGPU(t, root, "first", 1).got(0)
	all := startGPU(t, root, "all", lock.AllGPUs)
	all.blocked("needs 2 GPU(s), 1 free")
	small := startGPU(t, root, "small", 1)
	small.blocked("waiting behind 1 other")
	small.waits()
	first.Release()
	lease := all.got(0, 1)
	small.blocked("needs 1 GPU(s), 0 free, running: all")
	small.waits()
	lease.Release()
	small.got(0).Release()
}

func TestGPUWaitsForOutsideMemory(t *testing.T) {
	gpus := newFakeGPUs(t, 45, 10)
	gpus.write("apps", "GPU-0, 999999991, 450\nGPU-1, 999999992, 100\n")
	root := t.TempDir()
	one := startGPU(t, root, "one", 1).got(1)
	next := startGPU(t, root, "next", 1)
	next.blocked("GPU 0 has 45% of its memory in use outside rlock (pid 999999991)")
	next.waits()

	report, err := lock.GPUStatus(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if g := report.GPUs[0]; g.JobID != "" || g.BlockedReason != "external_gpu_usage" || len(g.External) != 1 {
		t.Errorf("GPU 0 = %+v, want it blocked by one external process", g)
	}
	if g := report.GPUs[1]; g.JobID != "one" || g.BlockedReason != "" || len(g.External) != 1 || g.External[0].PID != 999999992 {
		t.Errorf("GPU 1 = %+v, want job one beside the process that was there before", g)
	}
	gpus.write("apps", "GPU-0, 999999991, 450\nGPU-1, 999999992, 100\nGPU-1, 999999993, 700\n")
	if report, err = lock.GPUStatus(t.Context(), root); err != nil || len(report.GPUs[1].Processes) != 2 || len(report.GPUs[1].External) != 1 {
		t.Errorf("GPU 1 = %+v, %v; want the job's own process not to be external", report.GPUs[1], err)
	}

	gpus.use(3, 80)
	next.got(0).Release()
	one.Release()
}

func TestGPUJobLimit(t *testing.T) {
	newFakeGPUs(t, 0, 0, 0)
	t.Setenv("RLOCK_JOBS", "2")
	root := t.TempDir()
	a := startGPU(t, root, "a", 1).got(0)
	b := startGPU(t, root, "b", 1).got(1)
	c := startGPU(t, root, "c", 1)
	c.blocked("RLOCK_JOBS allows 2 GPU job(s) at once, running: a, b")
	c.waits()
	a.Release()
	c.got(0).Release()
	b.Release()
}

func TestGPURefusesImpossibleJobs(t *testing.T) {
	gpus := newFakeGPUs(t, 0, 0)
	root := t.TempDir()
	defer startGPU(t, root, "taken", 1).got(0).Release()
	for name, tc := range map[string]struct {
		id, jobs string
		count    int
		want     string
	}{
		"no ID":         {count: 1, want: "needs an ID"},
		"none":          {id: "x", want: "invalid number"},
		"negative":      {id: "x", count: -2, want: "invalid number"},
		"too many":      {id: "x", count: 3, want: "needs 3 GPUs and this machine has 2"},
		"same ID":       {id: "taken", count: 1, want: "already has or waits"},
		"bad job limit": {id: "x", count: 1, jobs: "0", want: "RLOCK_JOBS must be"},
	} {
		t.Setenv("RLOCK_JOBS", tc.jobs)
		if _, err := lock.AcquireGPU(t.Context(), root, tc.id, tc.count, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to contain %q", name, err, tc.want)
		}
	}
	t.Setenv("RLOCK_JOBS", "")
	gpus.use()
	if _, err := lock.AcquireGPU(t.Context(), root, "x", lock.AllGPUs, nil); err == nil || !strings.Contains(err.Error(), "no GPUs") {
		t.Errorf("without GPUs: err = %v", err)
	}
	gpus.write("fail", "driver mismatch")
	if _, err := lock.AcquireGPU(t.Context(), root, "x", 1, nil); err == nil || !strings.Contains(err.Error(), "driver mismatch") {
		t.Errorf("without a driver: err = %v", err)
	}
	report, err := lock.GPUStatus(t.Context(), root)
	if err == nil || report.QueueDepth != 0 || len(report.Holders) != 1 || !slices.Equal(report.Holders["taken"].Indices, []int{0}) {
		t.Errorf("GPUStatus without a driver = %+v, %v; want the holder and an error", report, err)
	}
}

func TestGPUDriverFailureWhileWaiting(t *testing.T) {
	gpus := newFakeGPUs(t, 50)
	root := t.TempDir()
	short := startGPU(t, root, "short", 1)
	short.blocked("GPU 0")
	gpus.write("fail", "driver mismatch")
	short.blocked("cannot read the GPUs")
	gpus.use(0)
	if err := os.Remove(filepath.Join(gpus.dir, "fail")); err != nil {
		t.Fatal(err)
	}
	short.got(0).Release()

	gpus.use(50)
	lasting := startGPU(t, root, "lasting", 1)
	lasting.blocked("GPU 0")
	gpus.write("fail", "driver mismatch")
	<-lasting.done
	if lasting.err == nil || !strings.Contains(lasting.err.Error(), "driver mismatch") {
		t.Fatalf("err = %v, want the driver failure", lasting.err)
	}
}

func TestGPUCancelledJobLeavesTheQueue(t *testing.T) {
	newFakeGPUs(t, 0)
	root := t.TempDir()
	first := startGPU(t, root, "first", 1).got(0)
	ctx, cancel := context.WithCancel(t.Context())
	waiting, failed := make(chan struct{}), make(chan error, 1)
	var once sync.Once
	go func() {
		_, err := lock.AcquireGPU(ctx, root, "second", 1, func(string) { once.Do(func() { close(waiting) }) })
		failed <- err
	}()
	<-waiting
	third := startGPU(t, root, "third", 1)
	third.blocked("waiting behind 1 other")
	if report, err := lock.GPUStatus(t.Context(), root); err != nil || report.QueueDepth != 2 {
		t.Errorf("QueueDepth = %d, %v; want 2", report.QueueDepth, err)
	}
	cancel()
	if err := <-failed; !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	first.Release()
	third.got(0).Release()
}

func TestGPUIsNeverSharedBetweenJobs(t *testing.T) {
	newFakeGPUs(t, 0, 0, 0)
	root := t.TempDir()
	var mu sync.Mutex
	owner := map[int]string{}
	var wg sync.WaitGroup
	for i, count := range []int{1, 2, lock.AllGPUs, 1, 1, 3, 2, 1, lock.AllGPUs, 2, 1, 1} {
		id := fmt.Sprintf("job-%d", i)
		wg.Go(func() {
			lease, err := lock.AcquireGPU(t.Context(), root, id, count, nil)
			if err != nil {
				t.Errorf("%s: %v", id, err)
				return
			}
			mu.Lock()
			for _, index := range lease.Indices {
				if owner[index] != "" {
					t.Errorf("GPU %d given to %s and %s", index, owner[index], id)
				}
				owner[index] = id
			}
			mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			mu.Lock()
			for _, index := range lease.Indices {
				owner[index] = ""
			}
			mu.Unlock()
			lease.Release()
		})
	}
	wg.Wait()
	if report, err := lock.GPUStatus(t.Context(), root); err != nil || len(report.Holders) != 0 || report.QueueDepth != 0 {
		t.Errorf("after all jobs: %+v, %v", report, err)
	}
}

func TestGPUReleasedWhenHolderIsKilled(t *testing.T) {
	newFakeGPUs(t, 0, 0)
	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldGPU$")
	cmd.Env = append(os.Environ(), "RLOCK_TEST_HOLD_GPU="+root)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(stdout, make([]byte, len("holding"))); err != nil {
		t.Fatalf("helper did not report holding: %v", err)
	}
	next := startGPU(t, root, "next", 1)
	next.blocked("running: helper")
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	next.got(0).Release()
}

func TestHelperHoldGPU(t *testing.T) {
	root := os.Getenv("RLOCK_TEST_HOLD_GPU")
	if root == "" {
		t.Skip("helper process only")
	}
	lease, err := lock.AcquireGPU(t.Context(), root, "helper", lock.AllGPUs, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	os.Stdout.WriteString("holding")
	time.Sleep(time.Minute)
}

func TestGPUPoolLeavesOtherLocksAlone(t *testing.T) {
	newFakeGPUs(t, 0)
	root := t.TempDir()
	if _, err := lock.GPUStatus(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("GPUStatus created %v", entries)
	}
	defer startGPU(t, root, "job", 1).got(0).Release()
	if states, err := lock.List(root); err != nil || len(states) != 0 {
		t.Errorf("List = %+v, %v; want the GPU pool left out", states, err)
	}
	for _, name := range []string{"heavy", "gpu"} {
		lease, err := open(t, root, name).Acquire(t.Context(), info("acme"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
	}
	if states, err := lock.List(root); err != nil || len(states) != 2 {
		t.Errorf("List = %+v, %v; want heavy and gpu", states, err)
	}
}

func TestGPUReportJSON(t *testing.T) {
	newFakeGPUs(t, 0)
	root := t.TempDir()
	defer startGPU(t, root, "job", 1).got(0).Release()
	report, err := lock.GPUStatus(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`{"gpus":[{"index":0,"uuid":"GPU-0","name":"Fake","vram_total_mb":1000,"vram_used_mb":0,"vram_free_mb":1000,"util_pct":0,"temp_c":40,"power_w":10,"job_id":"job"}]`,
		`"holders":{"job":{"indices":[0],"pid":`,
		`"queue_depth":0}`,
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("JSON = %s, want it to contain %s", data, want)
		}
	}
}

func TestGPUFirstReadFailure(t *testing.T) {
	gpus := newFakeGPUs(t, 0)
	gpus.write("fail", "try again")
	root := t.TempDir()
	job := startGPU(t, root, "job", 1)
	job.blocked("cannot read the GPUs")
	if err := os.Remove(filepath.Join(gpus.dir, "fail")); err != nil {
		t.Fatal(err)
	}
	job.got(0).Release()

	t.Setenv("PATH", t.TempDir())
	_, err := lock.AcquireGPU(t.Context(), root, "job", 1, func(reason string) { t.Errorf("waited for %q", reason) })
	if !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("err = %v, want exec.ErrNotFound", err)
	}
}
