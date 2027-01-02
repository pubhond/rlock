package match

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// Target says whether runs may go to a place other than this machine, and what
// kind of run belongs there. Only the global config sets it.
type Target struct {
	Allow  *bool  `json:"allow,omitempty"`
	UseFor string `json:"use_for,omitempty"`
}

// Place is a target of rlock run and how it is set up on this machine.
type Place struct {
	Name       string `json:"target"`
	Configured bool   `json:"configured"`
	Up         bool   `json:"up"`
	Allowed    bool   `json:"allowed"`
	Billed     bool   `json:"billed"`
	UseFor     string `json:"use_for,omitempty"`
}

var places = []struct {
	name, file string
	billed     bool
}{{"local", "", false}, {"pc", "remote.json", false}, {"ec2", "ec2.json", true}, {"runpod", "runpod.json", true}}

// Allows says whether runs may be sent to the target. They may unless the config says no.
func (c Config) Allows(target string) bool {
	allow := c.Targets[target].Allow
	return target == "local" || allow == nil || *allow
}

// Places lists the targets. A remote one is configured when its file is beside the global config.
func (c Config) Places(globalPath string) []Place {
	var all []Place
	for _, p := range places {
		beside := func(name string) bool {
			_, err := os.Stat(filepath.Join(filepath.Dir(globalPath), name))
			return globalPath != "" && err == nil
		}
		up := p.file == "" || beside(p.file)
		if p.name == "pc" {
			up = HasPC(globalPath)
		}
		configured := up || p.name == "ec2" && beside("ec2-adhoc.json")
		all = append(all, Place{Name: p.name, Configured: configured, Up: up, Allowed: c.Allows(p.name), Billed: p.billed, UseFor: c.Targets[p.name].UseFor})
	}
	return all
}

func HasPC(globalPath string) bool {
	if globalPath == "" {
		return false
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(globalPath), "remote.json"))
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	var cfg struct {
		Host  string   `json:"host"`
		Hosts []string `json:"hosts"`
	}
	return json.Unmarshal(data, &cfg) != nil || cfg.Host != "" || len(cfg.Hosts) > 0
}

// Rule says when a run belongs on the place.
func (p Place) Rule() string {
	switch {
	case p.Name == "ec2" && p.Configured && !p.Up:
		return "only the user starts one, with rlock ec2 up"
	case p.UseFor != "":
		return p.UseFor
	case p.Billed:
		return "nothing unless the user asks for it, because it costs money"
	case p.Name == "pc":
		return "what rlock sends there by itself, and runs that need the PC"
	}
	return "everything that needs no other machine"
}
