package remote

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
)

// Enabled says which optional parts of rlock are on.
type Enabled struct {
	Downloads  bool `json:"downloads"`
	Datasets   bool `json:"datasets"`
	Containers bool `json:"containers"`
	GPU        bool `json:"gpu"`
	Detach     bool `json:"detach"`
	Catalog    bool `json:"catalog"`
}

// Features reads "features" from the global config. A machine with a worker.json
// runs jobs for others, so what that file sets up stays on there unless the
// config says otherwise. Without this, requests sent over SSH would be refused.
func Features(cfg match.Config) Enabled {
	// Without a home folder there is no worker.json, so only the config counts.
	home, _ := os.UserHomeDir()
	return features(home, cfg)
}

func features(home string, cfg match.Config) Enabled {
	var jobs, datasets bool
	if home != "" {
		// A broken worker.json is reported by the command that needs it.
		settings, _ := workerSettings(home, "")
		jobs = settings != nil
		datasets = jobs && cmp.Or(settings[datasetsSetting], cfg.DatasetsDir) != ""
	}
	on := func(set *bool, served bool) bool { return *cmp.Or(set, &served) }
	f := cfg.Features
	return Enabled{
		Downloads:  on(f.Downloads, false),
		Datasets:   on(f.Datasets, datasets),
		Containers: on(f.Containers, jobs),
		GPU:        on(f.GPU, jobs),
		Detach:     on(f.Detach, jobs),
		Catalog:    cfg.ExtensionOn("catalog"),
	}
}

// machineConfig is the global config of the account that has this home folder.
func machineConfig(home string) (match.Config, error) {
	path := cmp.Or(os.Getenv("RLOCK_CONFIG"), filepath.Join(home, ".config", "rlock", "config.json"))
	return match.Load(path, "")
}

// Folder reads a folder setting. The folder has to exist: one inside a drive
// that is not mounted is then not made on the disk below it.
func Folder(home, setting, value string) (string, error) {
	dir := value
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		dir = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%s needs a full path or one that starts with ~/, not %q", setting, value)
	}
	if !isDir(dir) {
		return "", fmt.Errorf("the folder %s from %s is not there", dir, setting)
	}
	return dir, nil
}

// IsWorker tells whether this machine has a worker.json, so it runs jobs for others.
func IsWorker(home string) bool {
	settings, _ := workerSettings(home, "")
	return settings != nil
}

// DownloadQueue is the resource that downloads take turns on.
const DownloadQueue = "downloads"

// Shown leaves out the download queue when downloads are off and nothing is in it.
func (e Enabled) Shown(states []lock.State) []lock.State {
	return slices.DeleteFunc(states, func(s lock.State) bool {
		return s.Resource == DownloadQueue && !e.Downloads && s.Holder == nil && len(s.Queue) == 0
	})
}
