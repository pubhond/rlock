package ec2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
)

const resultsKept = 14 * 24 * time.Hour

func ResultsDir() string { return filepath.Join(lock.DefaultRoot(), "ec2-results") }

func Saved(global, id string) (code int, ok bool, err error) {
	r, err := LoadRecord(global, id)
	if err != nil {
		return 0, false, nil
	}
	if r.Lost {
		return 125, true, r.LostError()
	}
	code, _, ok = r.Collected()
	if !ok || r.Results == "" {
		return 0, false, nil
	}
	fmt.Fprintln(os.Stderr, "[rlock] results in", r.Dir())
	return code, true, nil
}

func received(name string) string {
	parts := strings.SplitN(name, "/", 3)
	if len(parts) == 2 && slices.Contains([]string{"run.log", "result.json", "started", "changes.json"}, parts[1]) || len(parts) == 3 && (parts[1] == "files" || parts[1] == "returned") {
		return name
	}
	return ""
}

func (c connection) results(ctx context.Context, key, id, dst string) error {
	return remote.Receive(key, dst, func(dir string) error {
		return c.sync(ctx, dir, "jobs/"+id+"/results", false)
	}, received)
}

func (r Record) Dir() string {
	if r.Results != "" {
		return r.Results
	}
	return filepath.Join(r.Root, ".rlock-artifacts", r.ID)
}

func (r Record) LostError() error {
	return fmt.Errorf("batch %s was lost with the EC2 worker. Send it again: %s", r.ID, r.Again)
}

func (c Config) global() string { return filepath.Join(filepath.Dir(c.dir), "config.json") }

func (c Config) markLost(r Record) error {
	r.Lost = true
	return c.saveRecord(r)
}

func (c Config) gone(ctx context.Context) bool {
	if c.Adhoc == nil {
		return false
	}
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(3 * time.Second):
			}
		}
		vm, err := c.instance(ctx)
		if err == nil && vm.isGone() {
			return true
		}
	}
	return false
}

func again(target, cwd string, args []string, opt Options) string {
	words := []string{"rlock", "run", "-target", target}
	add := func(flag, value string) {
		if value != "" && value != "0" {
			words = append(words, flag, value)
		}
	}
	add("-worker", opt.Worker)
	add("-resource", opt.Resource)
	add("-cores", strconv.Itoa(opt.Cores))
	add("-memory-mb", strconv.Itoa(opt.MemoryMB))
	add("-parts", opt.Parts)
	add("-inputs", opt.Inputs)
	usual := 30 * time.Minute
	if opt.Detach {
		words, usual = append(words, "-detach"), 24*time.Hour
	}
	if opt.Wait != usual {
		add("-wait", opt.Wait.String())
	}
	return "cd " + match.Quote(cwd) + " && " + match.Join(append(append(words, "--"), args...))
}

func sweepResults(dir string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failed error
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !e.IsDir() || !IsBatch(e.Name()) || now.Sub(info.ModTime()) < resultsKept {
			continue
		}
		failed = errors.Join(failed, os.RemoveAll(filepath.Join(dir, e.Name())))
	}
	return failed
}

type instance struct {
	StateReason                                                  struct{ Code string }
	InstanceId, PublicIpAddress, InstanceType, InstanceLifecycle string
	Placement                                                    struct{ AvailabilityZone string }
	State                                                        struct{ Name string }
	BlockDeviceMappings                                          []struct {
		DeviceName string
		Ebs        struct{ VolumeId string }
	}
}

func (vm instance) isGone() bool {
	return vm.InstanceId == "" || vm.State.Name == "terminated" || vm.State.Name == "shutting-down"
}

func (vm instance) disk(name string) string {
	for _, d := range vm.BlockDeviceMappings {
		if d.DeviceName == name {
			return d.Ebs.VolumeId
		}
	}
	return ""
}

func (c Config) instance(ctx context.Context) (instance, error) {
	var vm instance
	raw, err := c.aws(ctx, "ec2", "describe-instances", "--filters", "Name=instance-id,Values="+c.Instance, "Name=tag:ManagedBy,Values=rlock", "--query", "Reservations[0].Instances[0]")
	if err != nil {
		return vm, err
	}
	return vm, json.Unmarshal(raw, &vm)
}
