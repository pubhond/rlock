package remote

import (
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/paths"
)

// PathsReport is what rlock paths shows of one machine.
type PathsReport struct {
	Host  string        `json:"host,omitempty"`
	Paths []paths.Entry `json:"paths"`
	// Problems are about the parts of "paths" that nothing uses yet.
	Problems []string `json:"problems,omitempty"`
}

// Paths lists the named folders of this machine, from config.json and worker.json.
func Paths(home string) (PathsReport, error) {
	m, _, err := machine(home)
	if err != nil {
		return PathsReport{}, err
	}
	r := PathsReport{Paths: m.Entries(), Problems: m.Check()}
	if r.Paths == nil {
		r.Paths = []paths.Entry{}
	}
	return r, nil
}

func machine(home string) (paths.Machine, match.Config, error) {
	cfg, err := machineConfig(home)
	if err != nil {
		return paths.Machine{}, cfg, err
	}
	worker, err := readSettings(home)
	return paths.Of(home, cfg, worker), cfg, err
}

// DownloadsFolder is where downloads without -to go. It is empty when no setting names one.
func DownloadsFolder(home string) (string, error) {
	m, _, err := machine(home)
	if err != nil {
		return "", err
	}
	e, found := paths.Find(m.Entries(), paths.Downloads)
	if !found {
		return "", nil
	}
	return e.Folder, e.Err()
}
