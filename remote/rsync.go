package remote

import (
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
)

var sambaRsync = regexp.MustCompile(`(?m)^rsync  version v?((\d+)\.(\d+)\.(\d+)\S*)`)

func CheckRsync() error {
	out, _ := exec.Command("rsync", "--version").Output()
	found := sambaRsync.FindStringSubmatch(string(out))
	if found == nil {
		return nil
	}
	major, _ := strconv.Atoi(found[2])
	minor, _ := strconv.Atoi(found[3])
	patch, _ := strconv.Atoi(found[4])
	if major > 3 || major == 3 && (minor >= 5 || minor == 2 && patch >= 8) {
		return nil
	}
	return fmt.Errorf("rsync %s on this machine has known flaws that a worker could use against it. Install rsync 3.5.0 or later, or the newest package of your distribution", found[1])
}
