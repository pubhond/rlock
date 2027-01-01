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

func (r Room) Full(ahead []Need, me Need) string {
	switch {
	case !r.Carries:
		return "the EC2 worker was started by an older rlock, which cannot take waiting jobs"
	case r.Draining:
		return "the EC2 worker is being removed"
	case r.FreeGB != nil && *r.FreeGB < leastDisk:
		return "the disk of the EC2 worker is almost full"
	}
	places, cores := r.Slots-r.Running, r.Cores-r.ReservedCores
	memory := r.MemoryMB - max(r.ReservedMB, r.UsedMB) - max(1024, r.MemoryMB/16)
	ports := !slices.Contains(r.Resources, hostPorts)
	lacks := func(n Need) string {
		switch {
		case places <= 0:
			return "all job slots of the EC2 worker are taken"
		case n.Cores > cores:
			return fmt.Sprintf("it needs %d cores, and the EC2 worker has %d for it now", n.Cores, max(0, cores))
		case n.MemoryMB > memory:
			return fmt.Sprintf("it needs %.1f GB of memory, and the EC2 worker has %.1f GB for it now", float64(n.MemoryMB)/1024, float64(max(0, memory))/1024)
		case n.Ports && !ports:
			return "it may use fixed ports, as Docker and browser runs do, and another such run goes first on the EC2 worker. If it uses none, start it with -needs ports=none"
		}
		return ""
	}
	for _, n := range ahead {
		if lacks(n) == "" {
			places--
			cores -= n.Cores
			memory -= n.MemoryMB
			ports = ports && !n.Ports
		}
	}
	return lacks(me)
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
