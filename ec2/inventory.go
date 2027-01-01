package ec2

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

const removalLimit = 10 * time.Minute

type tagList []struct{ Key, Value string }

func (l tagList) get(key string) string {
	for _, t := range l {
		if t.Key == key {
			return t.Value
		}
	}
	return ""
}

type item struct {
	kind, id, state string
	made, arch      string
	bytes           int64
	ours            bool
}

func (i item) String() string {
	if i.state == "" {
		return i.kind + " " + i.id
	}
	return i.kind + " " + i.id + " (" + i.state + ")"
}

type inventory []item

func (all inventory) of(kind string, ours bool, states ...string) []item {
	var found []item
	for _, i := range all {
		if i.kind == kind && i.ours == ours && (len(states) == 0 || slices.Contains(states, i.state)) {
			found = append(found, i)
		}
	}
	return found
}

func (all inventory) billing() []item {
	return slices.DeleteFunc(slices.Clone(all), func(i item) bool { return !i.ours || i.kind == "snapshot" })
}

func (all inventory) others() []item {
	return slices.DeleteFunc(slices.Clone(all), func(i item) bool { return i.ours || i.kind == "snapshot" })
}

func (c Config) inventory(ctx context.Context) (inventory, error) {
	var answer struct {
		Reservations []struct {
			Instances []struct {
				InstanceId string
				State      struct{ Name string }
				Tags       tagList
			}
		}
		Volumes []struct {
			VolumeId, State string
			Tags            tagList
		}
		SecurityGroups []struct {
			GroupId string
			Tags    tagList
		}
		SpotInstanceRequests []struct {
			SpotInstanceRequestId, State string
			Tags                         tagList
		}
		Snapshots []struct {
			SnapshotId, State, StartTime string
			FullSnapshotSizeInBytes      int64
			Tags                         tagList
		}
	}
	calls := [][]string{
		{"describe-instances", "--filters", "Name=tag:ManagedBy,Values=rlock"},
		{"describe-volumes", "--filters", "Name=tag:ManagedBy,Values=rlock"},
		{"describe-security-groups", "--filters", "Name=tag:ManagedBy,Values=rlock"},
		{"describe-spot-instance-requests", "--filters", "Name=tag:ManagedBy,Values=rlock"},
		{"describe-snapshots", "--owner-ids", "self", "--filters", "Name=tag:ManagedBy,Values=rlock"},
	}
	said, failed := make([][]byte, len(calls)), make([]error, len(calls))
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Go(func() { said[i], failed[i] = c.aws(ctx, append([]string{"ec2"}, call...)...) })
	}
	wg.Wait()
	if err := errors.Join(failed...); err != nil {
		return nil, err
	}
	for _, data := range said {
		if err := json.Unmarshal(data, &answer); err != nil {
			return nil, fmt.Errorf("AWS gave an invalid answer: %w", err)
		}
	}
	var all inventory
	add := func(kind, id, state string, tags tagList) *item {
		all = append(all, item{kind: kind, id: id, state: state, ours: tags.get(adhocTag) == "yes"})
		return &all[len(all)-1]
	}
	for _, r := range answer.Reservations {
		for _, vm := range r.Instances {
			if vm.State.Name != "terminated" {
				add("instance", vm.InstanceId, vm.State.Name, vm.Tags)
			}
		}
	}
	for _, v := range answer.Volumes {
		add("disk", v.VolumeId, v.State, v.Tags)
	}
	for _, g := range answer.SecurityGroups {
		add("security group", g.GroupId, "", g.Tags)
	}
	for _, r := range answer.SpotInstanceRequests {
		if r.State == "active" || r.State == "open" || r.State == "disabled" {
			add("Spot request", r.SpotInstanceRequestId, r.State, r.Tags)
		}
	}
	for _, s := range answer.Snapshots {
		i := add("snapshot", s.SnapshotId, s.State, s.Tags)
		i.made, i.bytes, i.arch = s.StartTime, s.FullSnapshotSizeInBytes, cmp.Or(s.Tags.get(archTag), archX86)
	}
	return all, nil
}

func (c Config) refuseUnknown(ctx context.Context) error {
	all, err := c.inventory(ctx)
	if err != nil {
		return err
	}
	if found := all.of("instance", true, "pending", "running", "stopping", "stopped"); len(found) > 0 {
		return fmt.Errorf("AWS has a worker that this machine has no record of, and it may have results: %v. To delete it without them: rlock ec2 down -force", found)
	}
	return nil
}

func (all inventory) snapshots(arch string) []item {
	found := slices.DeleteFunc(all.of("snapshot", true, "completed"), func(i item) bool { return i.arch != arch })
	slices.SortFunc(found, func(a, b item) int { return cmp.Compare(b.made, a.made) })
	return found
}

func (m Manager) sweep(ctx context.Context, c Config) (left []item, err error) {
	deadline := time.Now().Add(removalLimit)
	asked := map[string]bool{}
	for {
		all, err := c.inventory(ctx)
		if err != nil {
			return nil, err
		}
		var failed error
		remove := func(items []item, args ...string) {
			for _, i := range items {
				if asked[i.id] {
					continue
				}
				if _, err := c.aws(ctx, append(append([]string{"ec2"}, args...), i.id)...); err != nil {
					failed = errors.Join(failed, fmt.Errorf("%s: %w", i, err))
					continue
				}
				asked[i.id] = true
			}
		}
		remove(all.of("Spot request", true), "cancel-spot-instance-requests", "--spot-instance-request-ids")
		remove(all.of("instance", true), "terminate-instances", "--instance-ids")
		remove(all.of("disk", true, "available", "error"), "delete-volume", "--volume-id")
		if len(all.of("instance", true)) == 0 {
			remove(all.of("security group", true), "delete-security-group", "--group-id")
		}
		remove(all.of("snapshot", true, "error"), "delete-snapshot", "--snapshot-id")
		if left = all.billing(); len(left) == 0 {
			return nil, nil
		}
		if time.Now().After(deadline) {
			return left, failed
		}
		if err := m.pause(ctx); err != nil {
			return left, errors.Join(err, failed)
		}
	}
}
