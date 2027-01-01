package ec2_test

import (
	"strings"
	"testing"

	"github.com/pubhond/rlock/ec2"
)

func TestRoomFull(t *testing.T) {
	t.Parallel()
	idle := ec2.Room{Carries: true, Slots: 4, Cores: 32, MemoryMB: 65536}
	with := func(change func(*ec2.Room)) ec2.Room { r := idle; change(&r); return r }
	small, half := ec2.Need{Cores: 4, MemoryMB: 8192}, ec2.Need{Cores: 16, MemoryMB: 30000}
	browser := ec2.Need{Cores: 8, MemoryMB: 16384, Ports: true}
	for name, tc := range map[string]struct {
		room  ec2.Room
		ahead []ec2.Need
		me    ec2.Need
		want  string
	}{
		"idle":                         {room: idle, me: small},
		"an older worker":              {room: with(func(r *ec2.Room) { r.Carries = false }), me: small, want: "older rlock"},
		"a job there waits for ports":  {room: with(func(r *ec2.Room) { r.Queued, r.Running, r.Resources = 1, 1, []string{"host-ports"} }), me: small},
		"jobs there wait for cores":    {room: with(func(r *ec2.Room) { r.Queued, r.ReservedCores = 2, 30 }), me: small, want: "needs 4 cores, and the EC2 worker has 2"},
		"no place":                     {room: with(func(r *ec2.Room) { r.Running = 4 }), me: small, want: "job slots"},
		"no cores":                     {room: with(func(r *ec2.Room) { r.ReservedCores = 30 }), me: small, want: "needs 4 cores, and the EC2 worker has 2"},
		"memory is reserved":           {room: with(func(r *ec2.Room) { r.ReservedMB = 55000 }), me: small, want: "needs 8.0 GB of memory, and the EC2 worker has 6.3 GB"},
		"memory is in use":             {room: with(func(r *ec2.Room) { r.UsedMB = 55000 }), me: small, want: "8.0 GB of memory"},
		"the disk is almost full":      {room: with(func(r *ec2.Room) { r.FreeGB = new(4.9) }), me: small, want: "disk"},
		"the disk has room":            {room: with(func(r *ec2.Room) { r.FreeGB = new(5.0) }), me: small},
		"some memory stays free":       {room: idle, me: ec2.Need{Cores: 1, MemoryMB: 61441}, want: "60.0 GB of memory"},
		"ports are free":               {room: idle, me: browser},
		"it is being removed":          {room: with(func(r *ec2.Room) { r.Draining = true }), me: small, want: "being removed"},
		"ports are taken":              {room: with(func(r *ec2.Room) { r.Resources = []string{"host-ports"} }), me: browser, want: "ports=none"},
		"others go beside the ports":   {room: with(func(r *ec2.Room) { r.Resources = []string{"host-ports"} }), me: small},
		"the ones ahead take it":       {room: idle, ahead: []ec2.Need{half, half}, me: small, want: "needs 4 cores, and the EC2 worker has 0"},
		"one ahead leaves room":        {room: idle, ahead: []ec2.Need{half}, me: half},
		"one ahead that does not fit":  {room: idle, ahead: []ec2.Need{{Cores: 64, MemoryMB: 1000}}, me: small},
		"one ahead takes the ports":    {room: idle, ahead: []ec2.Need{browser}, me: browser, want: "ports=none"},
		"the ones ahead fill the rest": {room: with(func(r *ec2.Room) { r.Running = 3 }), ahead: []ec2.Need{small}, me: small, want: "job slots"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := tc.room.Full(tc.ahead, tc.me); !strings.Contains(got, tc.want) || (got == "") != (tc.want == "") {
				t.Errorf("Full = %q, want %q", got, tc.want)
			}
		})
	}
}
