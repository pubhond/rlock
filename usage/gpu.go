package usage

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	gpuQuery     = "--query-gpu=index,uuid,name,memory.total,memory.used,memory.free,utilization.gpu,temperature.gpu,power.draw"
	gpuAppsQuery = "--query-compute-apps=gpu_uuid,pid,used_memory"
	gpuFormat    = "--format=csv,noheader,nounits"
	gpuTimeout   = 15 * time.Second
)

// GPU is one card as nvidia-smi reports it. Memory is in MiB, 0 when the driver
// does not report it; the pointers are nil when it does not report them.
type GPU struct {
	Index       int          `json:"index"`
	UUID        string       `json:"uuid"`
	Name        string       `json:"name"`
	VRAMTotalMB int64        `json:"vram_total_mb"`
	VRAMUsedMB  int64        `json:"vram_used_mb"`
	VRAMFreeMB  int64        `json:"vram_free_mb"`
	UtilPct     *float64     `json:"util_pct,omitempty"`
	TempC       *float64     `json:"temp_c,omitempty"`
	PowerW      *float64     `json:"power_w,omitempty"`
	Processes   []GPUProcess `json:"processes,omitempty"`
}

type GPUProcess struct {
	PID    int    `json:"pid"`
	Name   string `json:"name,omitempty"`
	VRAMMB int64  `json:"vram_mb,omitempty"`
}

func (p GPUProcess) String() string {
	if p.Name == "" {
		return fmt.Sprintf("pid %d", p.PID)
	}
	return fmt.Sprintf("%s, pid %d", p.Name, p.PID)
}

// Busy reports whether more than a tenth of the memory is in use. The total also
// counts graphics processes and those of other PID namespaces, which are not in
// Processes. Without usable totals any compute process makes the card busy.
func (g GPU) Busy() bool {
	if g.VRAMTotalMB <= 0 || g.VRAMUsedMB <= 0 {
		return len(g.Processes) > 0
	}
	return g.VRAMUsedMB*10 > g.VRAMTotalMB
}

func GPUs(ctx context.Context) ([]GPU, error) {
	ctx, cancel := context.WithTimeout(ctx, gpuTimeout)
	defer cancel()
	out, err := nvidiaSMI(ctx, gpuQuery)
	if err != nil {
		return nil, err
	}
	gpus, err := parseGPUs(out)
	if err != nil {
		return nil, err
	}
	if out, err = nvidiaSMI(ctx, gpuAppsQuery); err != nil {
		return nil, err
	}
	if err := addGPUProcesses(gpus, out); err != nil {
		return nil, err
	}
	return gpus, nil
}

func nvidiaSMI(ctx context.Context, query string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "nvidia-smi", query, gpuFormat)
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("nvidia-smi: %w", ctx.Err())
	}
	if said := strings.Join(strings.Fields(stderr.String()+" "+stdout.String()), " "); said != "" && errors.As(err, new(*exec.ExitError)) {
		return nil, fmt.Errorf("nvidia-smi: %w: %.300s", err, said)
	}
	return nil, fmt.Errorf("nvidia-smi: %w", err)
}

func parseGPUs(out []byte) ([]GPU, error) {
	rows, err := gpuRows(out, 9)
	if err != nil {
		return nil, err
	}
	gpus := []GPU{}
	for _, f := range rows {
		index, err := strconv.Atoi(f[0])
		if err != nil || index < 0 {
			return nil, fmt.Errorf("nvidia-smi: unexpected GPU index %q", f[0])
		}
		gpus = append(gpus, GPU{
			Index: index, UUID: f[1], Name: f[2],
			VRAMTotalMB: gpuMB(f[3]), VRAMUsedMB: gpuMB(f[4]), VRAMFreeMB: gpuMB(f[5]),
			UtilPct: gpuReading(f[6]), TempC: gpuReading(f[7]), PowerW: gpuReading(f[8]),
		})
	}
	return gpus, nil
}

func addGPUProcesses(gpus []GPU, out []byte) error {
	rows, err := gpuRows(out, 3)
	if err != nil {
		return err
	}
	for _, f := range rows {
		pid, err := strconv.Atoi(f[1])
		if err != nil {
			return fmt.Errorf("nvidia-smi: unexpected process ID %q", f[1])
		}
		for i := range gpus {
			if gpus[i].UUID == f[0] {
				gpus[i].Processes = append(gpus[i].Processes, GPUProcess{PID: pid, Name: processName(pid), VRAMMB: gpuMB(f[2])})
			}
		}
	}
	return nil
}

func gpuRows(out []byte, fields int) ([][]string, error) {
	r := csv.NewReader(bytes.NewReader(out))
	r.FieldsPerRecord, r.TrimLeadingSpace, r.LazyQuotes = -1, true, true
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("nvidia-smi: %w", err)
	}
	for _, row := range rows {
		if len(row) != fields {
			return nil, fmt.Errorf("nvidia-smi: unexpected output %.200q", strings.Join(row, ", "))
		}
		for i := range row {
			row[i] = strings.TrimSpace(row[i])
		}
	}
	return rows, nil
}

func gpuReading(field string) *float64 {
	n, err := strconv.ParseFloat(field, 64)
	if err != nil {
		return nil
	}
	return &n
}

func gpuMB(field string) int64 {
	n, _ := strconv.ParseInt(field, 10, 64)
	return max(n, 0)
}

func processName(pid int) string {
	comm, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	return strings.TrimSpace(string(comm))
}
