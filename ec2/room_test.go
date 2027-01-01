package ec2_test

import (
	"testing"

	"github.com/pubhond/rlock/ec2"
)

func TestRoomFits(t *testing.T) {
	t.Parallel()
	idle := ec2.Room{Carries: true, Slots: 4, Cores: 32, MemoryMB: 65536}
	with := func(change func(*ec2.Room)) ec2.Room { r := idle; change(&r); return r }
	small, half := ec2.Need{Cores: 4, MemoryMB: 8192}, ec2.Need{Cores: 16, MemoryMB: 30000}
	browser := ec2.Need{Cores: 8, MemoryMB: 16384, Ports: true}
	for name, tc := range map[string]struct {
		room  ec2.Room
		ahead []ec2.Need
		me    ec2.Need
		want  bool
	}{
		"idle":                         {room: idle, me: small, want: true},
		"an older worker":              {room: with(func(r *ec2.Room) { r.Carries = false }), me: small},
		"a job there waits for ports":  {room: with(func(r *ec2.Room) { r.Queued, r.Running, r.Resources = 1, 1, []string{"host-ports"} }), me: small, want: true},
		"jobs there wait for cores":    {room: with(func(r *ec2.Room) { r.Queued, r.ReservedCores = 2, 30 }), me: small},
		"no place":                     {room: with(func(r *ec2.Room) { r.Running = 4 }), me: small},
		"no cores":                     {room: with(func(r *ec2.Room) { r.ReservedCores = 30 }), me: small},
		"memory is reserved":           {room: with(func(r *ec2.Room) { r.ReservedMB = 55000 }), me: small},
		"memory is in use":             {room: with(func(r *ec2.Room) { r.UsedMB = 55000 }), me: small},
		"the disk is almost full":      {room: with(func(r *ec2.Room) { r.FreeGB = new(4.9) }), me: small},
		"the disk has room":            {room: with(func(r *ec2.Room) { r.FreeGB = new(5.0) }), me: small, want: true},
		"some memory stays free":       {room: idle, me: ec2.Need{Cores: 1, MemoryMB: 61441}},
		"ports are free":               {room: idle, me: browser, want: true},
		"ports are taken":              {room: with(func(r *ec2.Room) { r.Resources = []string{"host-ports"} }), me: browser},
		"others go beside the ports":   {room: with(func(r *ec2.Room) { r.Resources = []string{"host-ports"} }), me: small, want: true},
		"the ones ahead take it":       {room: idle, ahead: []ec2.Need{half, half}, me: small},
		"one ahead leaves room":        {room: idle, ahead: []ec2.Need{half}, me: half, want: true},
		"one ahead that does not fit":  {room: idle, ahead: []ec2.Need{{Cores: 64, MemoryMB: 1000}}, me: small, want: true},
		"one ahead takes the ports":    {room: idle, ahead: []ec2.Need{browser}, me: browser},
		"the ones ahead fill the rest": {room: with(func(r *ec2.Room) { r.Running = 3 }), ahead: []ec2.Need{small}, me: small},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := tc.room.Fits(tc.ahead, tc.me); got != tc.want {
				t.Errorf("Fits = %v, want %v", got, tc.want)
			}
		})
	}
}
