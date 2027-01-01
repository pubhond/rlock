package remote

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	engineSetting = "RLOCK_CONTAINER_ENGINE"
	podman        = "podman"
	managedBy     = "managed-by"
)

var (
	keepLabel      = "rlock.keep" // worker.json can name more in RLOCK_CLEANUP_KEEP_LABELS
	podmanNetworks = []string{"podman", "podman-default-kube-network"}
	podmanIdle     = []string{"configured", "stopped"}
)

func (c *Cleanup) configure(settings map[string]string) error {
	c.KeepLabels = []string{keepLabel}
	for name := range strings.SplitSeq(settings["RLOCK_CLEANUP_KEEP_LABELS"], ",") {
		if name = strings.TrimSpace(name); name != "" {
			c.KeepLabels = append(c.KeepLabels, name)
		}
	}
	for name, limit := range map[string]*int64{"RLOCK_CLEANUP_DISK_GB": &c.Limit, "RLOCK_CLEANUP_GO_BUILD_GB": &c.Builds} {
		if err := gigabytes(settings, name, limit); err != nil {
			return err
		}
	}
	switch engine := cmp.Or(os.Getenv(engineSetting), settings[engineSetting]); engine {
	case "":
	case podman, "docker":
		path, err := exec.LookPath(engine)
		if err != nil {
			path = engine
		}
		c.Engine, c.Docker = engine, path
	default:
		return fmt.Errorf("%s must be podman or docker, not %q", engineSetting, engine)
	}
	return c.configureUV(settings)
}

func (c Cleanup) customNetworks() []string {
	list := []string{"network", "ls", "-q", "--no-trunc"}
	if c.Engine == podman {
		return list
	}
	return append(list, "--filter", "type=custom")
}

func (c Cleanup) adapt(item any) bool {
	switch v := item.(type) {
	case *container:
		v.spared = c.labelled(v.Config.Labels) && v.Config.Labels[managedBy] != "rlock"
		if c.Engine == podman {
			v.spared = v.spared || v.IsInfra
			v.Image = strings.TrimPrefix(v.Image, "sha256:")
			if slices.Contains(podmanIdle, v.State.Status) {
				v.State.Status = "exited"
			}
		}
	case *network:
		return !c.labelled(v.Labels) && (c.Engine != podman || !slices.Contains(podmanNetworks, v.Name))
	case *image:
		if c.Engine == podman {
			v.ID = strings.TrimPrefix(v.ID, "sha256:")
			if created, err := time.Parse(time.RFC3339, v.Created); err == nil && c.Now.Sub(created) < keepContainers {
				return false
			}
		}
		return !c.labelled(v.Config.Labels)
	case *volume:
		if c.labelled(v.Labels) {
			return false
		}
		if c.Engine == podman && v.Anonymous {
			v.Labels = map[string]string{unnamedVolume: ""}
		}
	}
	return true
}

func (c Cleanup) labelled(labels map[string]string) bool {
	return slices.ContainsFunc(c.KeepLabels, func(name string) bool {
		keep, _ := strconv.ParseBool(labels[name])
		return keep
	})
}

func withoutEngine(env []string) []string {
	return slices.DeleteFunc(env, func(v string) bool { return strings.HasPrefix(v, engineSetting+"=") })
}

// gigabytes reads a size from worker.json and leaves the limit alone without one.
func gigabytes(settings map[string]string, name string, limit *int64) error {
	value := settings[name]
	if value == "" {
		return nil
	}
	gb, err := strconv.ParseFloat(value, 64)
	if err != nil || !(gb > 0 && gb < 1<<30) {
		return fmt.Errorf("%s must be a number above 0, not %q", name, value)
	}
	*limit = int64(gb * (1 << 30))
	return nil
}
