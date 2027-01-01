package ec2

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	hostPorts   = "host-ports"
	answerLimit = 20 * time.Second
	leastDisk   = 5
)

type Need struct {
	Cores    int  `json:"cores"`
	MemoryMB int  `json:"memory_mb"`
	Ports    bool `json:"ports,omitempty"`
}

type Room struct {
	Carries       bool     `json:"carries"`
	Draining      bool     `json:"draining"`
	Slots         int      `json:"slots"`
	Running       int      `json:"running"`
	Queued        int      `json:"queued"`
	Cores         int      `json:"cores"`
	ReservedCores int      `json:"reserved_cores"`
	MemoryMB      int      `json:"memory_mb"`
	ReservedMB    int      `json:"reserved_mb"`
	UsedMB        int      `json:"used_mb"`
	Resources     []string `json:"resources"`
	FreeGB        *float64 `json:"free_gb"`
}

func (r Room) Fits(ahead []Need, me Need) bool {
	if !r.Carries || r.Draining || r.FreeGB != nil && *r.FreeGB < leastDisk {
		return false
	}
	places, cores := r.Slots-r.Running, r.Cores-r.ReservedCores
	memory := r.MemoryMB - max(r.ReservedMB, r.UsedMB) - max(1024, r.MemoryMB/16)
	ports := !slices.Contains(r.Resources, hostPorts)
	fits := func(n Need) bool {
		return places > 0 && n.Cores <= cores && n.MemoryMB <= memory && (ports || !n.Ports)
	}
	for _, n := range ahead {
		if fits(n) {
			places--
			cores -= n.Cores
			memory -= n.MemoryMB
			ports = ports && !n.Ports
		}
	}
	return fits(me)
}

func (w *Worker) Room(ctx context.Context) (Room, error) {
	ctx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	var r Room
	data, err := w.conn.ssh(ctx, "status").Output()
	if err != nil {
		return r, fmt.Errorf("the EC2 worker does not answer: %w", err)
	}
	return r, json.Unmarshal(data, &r)
}

func (w *Worker) Lacks(ctx context.Context, names []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, answerLimit)
	defer cancel()
	data, err := w.conn.ask(ctx, "tools")
	if err != nil {
		return nil, err
	}
	has := strings.Fields(string(data))
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return slices.Contains(has, name) }), nil
}
