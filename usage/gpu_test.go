package usage_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/usage"
)

func fakeGPUs(t *testing.T, files map[string]string) {
	t.Helper()
	bin, err := filepath.Abs("../remote/testdata/gpu")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_GPU_DIR", dir)
}

func TestGPUs(t *testing.T) {
	fakeGPUs(t, map[string]string{
		"gpus": "0, GPU-a, NVIDIA GeForce RTX 4090, 24564, 1200, 23364, 35, 61, 120.50\n" +
			"1, GPU-b, NVIDIA T4, 16384, 0, 16384, [N/A], 40, [Not Supported]\n",
		"apps": "GPU-a, 999999991, 800\nGPU-a, 999999992, [N/A]\nGPU-other, 999999993, 10\n",
	})
	gpus, err := usage.GPUs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(gpus) != 2 {
		t.Fatalf("len(gpus) = %d, want 2", len(gpus))
	}
	a, b := gpus[0], gpus[1]
	if a.Index != 0 || a.UUID != "GPU-a" || a.Name != "NVIDIA GeForce RTX 4090" || a.VRAMTotalMB != 24564 || a.VRAMUsedMB != 1200 || a.VRAMFreeMB != 23364 {
		t.Errorf("first GPU = %+v", a)
	}
	if a.UtilPct == nil || *a.UtilPct != 35 || a.TempC == nil || *a.TempC != 61 || a.PowerW == nil || *a.PowerW != 120.5 {
		t.Errorf("first GPU readings = %v, %v, %v", a.UtilPct, a.TempC, a.PowerW)
	}
	want := []usage.GPUProcess{{PID: 999999991, VRAMMB: 800}, {PID: 999999992}}
	if len(a.Processes) != 2 || a.Processes[0] != want[0] || a.Processes[1] != want[1] {
		t.Errorf("first GPU processes = %+v, want %+v", a.Processes, want)
	}
	if b.Index != 1 || b.UtilPct != nil || b.PowerW != nil || len(b.Processes) != 0 {
		t.Errorf("second GPU = %+v", b)
	}
}

func TestGPUsErrors(t *testing.T) {
	const gpu = "0, GPU-a, T4, 100, 0, 100, 0, 40, 10\n"
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"driver down":      {map[string]string{"fail": "couldn't communicate with the\nNVIDIA driver"}, "couldn't communicate with the NVIDIA driver"},
		"message in rows":  {map[string]string{"gpus": gpu + "Unable to determine the device handle\n"}, "Unable to determine"},
		"index not number": {map[string]string{"gpus": strings.Replace(gpu, "0", "x", 1)}, "GPU index"},
		"bad process row":  {map[string]string{"gpus": gpu, "apps": "GPU-a, 12\n"}, "unexpected output"},
	} {
		t.Run(name, func(t *testing.T) {
			fakeGPUs(t, tc.files)
			if _, err := usage.GPUs(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	t.Run("not installed", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if _, err := usage.GPUs(t.Context()); !errors.Is(err, exec.ErrNotFound) {
			t.Errorf("err = %v, want exec.ErrNotFound", err)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		fakeGPUs(t, map[string]string{"gpus": gpu})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := usage.GPUs(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
}

func TestGPUBusy(t *testing.T) {
	t.Parallel()
	process := []usage.GPUProcess{{PID: 1}}
	for name, tc := range map[string]struct {
		gpu  usage.GPU
		want bool
	}{
		"empty":                     {usage.GPU{VRAMTotalMB: 1000}, false},
		"exactly a tenth":           {usage.GPU{VRAMTotalMB: 1000, VRAMUsedMB: 100, Processes: process}, false},
		"over a tenth":              {usage.GPU{VRAMTotalMB: 1000, VRAMUsedMB: 101}, true},
		"unknown total, no process": {usage.GPU{}, false},
		"unknown total, a process":  {usage.GPU{Processes: process}, true},
		"unknown use, a process":    {usage.GPU{VRAMTotalMB: 1000, Processes: process}, true},
	} {
		if got := tc.gpu.Busy(); got != tc.want {
			t.Errorf("%s: Busy() = %v, want %v", name, got, tc.want)
		}
	}
}
