package main

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/paths"
	"github.com/pubhond/rlock/remote"
)

// setup is what of rlock this machine uses, so that help only names that.
type setup struct {
	on      remote.Enabled
	remote  bool // remote.json names a machine to send jobs to
	ec2     bool // ec2.json names a worker for batches
	adhoc   bool
	runpod  bool // runpod.json names a pod for batches
	worker  bool // worker.json: this machine runs jobs for others
	several bool // more than one run may go at once here

	downloadsDir bool // downloads may leave out -to here
	mac          bool
}

func currentSetup() setup {
	cwd, _ := os.Getwd()
	// A broken config is reported by the command that reads it.
	cfg, _ := match.Load(match.GlobalPath(), cwd)
	home, _ := os.UserHomeDir()
	return setup{
		on:      remote.Features(cfg),
		remote:  hasRemote(),
		ec2:     hasEC2(),
		adhoc:   hasAdhoc(),
		runpod:  hasRunPod(),
		worker:  remote.IsWorker(home),
		several: cfg.Jobs > 1,
		mac:     runtime.GOOS == "darwin",

		downloadsDir: cmp.Or(cfg.DownloadsDir, cfg.Paths.Data[paths.Downloads].Dir) != "",
	}
}

func hasRemote() bool { return match.HasPC(match.GlobalPath()) }

func hasEC2() bool { return hasConfig("ec2.json") || hasAdhoc() }

func hasAdhoc() bool { return hasConfig("ec2-adhoc.json") }

func hasRunPod() bool { return hasConfig("runpod.json") }

func hasConfig(name string) bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(match.GlobalPath()), name))
	return err == nil
}

// offError says how to turn on a part of rlock that is off.
func offError(what, feature string) error {
	return fmt.Errorf("%s off on this machine. To turn it on, add \"features\": {%q: true} to %s", what, feature, match.GlobalPath())
}

func when(ok bool, text string) string {
	if ok {
		return text
	}
	return ""
}
