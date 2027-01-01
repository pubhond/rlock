package main

import (
	"flag"
	"fmt"
	"slices"
	"time"

	"github.com/pubhond/rlock/ec2"
	"github.com/pubhond/rlock/remote"
)

// ec2Run holds the flags that only a run with -target ec2 has.
type ec2Run struct {
	ec2.Options
}

var (
	ec2Only = []string{"worker", "cores", "memory-mb", "parts", "inputs"}
	// ec2Shared are the flags of other runs that a batch understands too.
	ec2Shared = []string{"target", "resource", "wait", "detach"}
)

func (e *ec2Run) register(fs *flag.FlagSet) {
	fs.StringVar(&e.Worker, "worker", "", "the EC2 worker to run on, when there are several")
	fs.IntVar(&e.Cores, "cores", 0, "processor threads that each part needs (default 2)")
	fs.IntVar(&e.MemoryMB, "memory-mb", 0, "MiB of memory that each part needs (default 3072)")
	fs.StringVar(&e.Parts, "parts", "", "run the command once for each of these names, separated by commas. Each run finds its name in RLOCK_PART")
	fs.StringVar(&e.Inputs, "inputs", "", "a folder with more files for the command, which finds them in RLOCK_INPUT")
}

// settle refuses flags that do not go with the target, so that none is ignored in silence.
func (e *ec2Run) settle(fs *flag.FlagSet, target string, wait *time.Duration) (err error) {
	fs.Visit(func(f *flag.Flag) {
		only := slices.Contains(ec2Only, f.Name)
		switch {
		case err != nil:
		case !isBatchTarget(target) && only:
			err = fmt.Errorf("-%s requires -target ec2 or runpod", f.Name)
		case isBatchTarget(target) && !only && !slices.Contains(ec2Shared, f.Name):
			err = fmt.Errorf("-%s does not work with -target %s", f.Name, target)
		}
	})
	if err != nil || !isBatchTarget(target) {
		return err
	}
	var detach, waits bool
	fs.Visit(func(f *flag.Flag) {
		detach = detach || f.Name == "detach" && f.Value.String() == "true"
		waits = waits || f.Name == "wait"
	})
	switch {
	case !detach:
	case !waits:
		*wait = detachedWait
	case *wait > remote.LongestWait:
		return fmt.Errorf("-wait of a detached batch must be at most %s", remote.LongestWait)
	}
	return nil
}

// isBatchTarget tells the targets that take batches of parts.
func isBatchTarget(target string) bool { return target == "ec2" || target == "runpod" }
