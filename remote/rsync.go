package remote

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
)

const (
	distroRsync     = "/usr/bin/rsync"
	distroChangelog = "/usr/share/doc/rsync/changelog.Debian.gz"
)

var (
	sambaRsync  = regexp.MustCompile(`^rsync +version v?((\d+)\.(\d+)\S*)`)
	rsyncChecks sync.Map
)

func CheckRsync() error {
	at, err := exec.LookPath("rsync")
	if err != nil {
		return nil
	}
	check, _ := rsyncChecks.LoadOrStore(at, sync.OnceValue(func() error {
		out, err := exec.Command(at, "--version").Output()
		if err != nil {
			return nil
		}
		return judgeRsync(string(out), at, distroChangelog)
	}))
	return check.(func() error)()
}

func judgeRsync(answer, at, changelog string) error {
	found := sambaRsync.FindStringSubmatch(answer)
	if found == nil {
		return nil
	}
	major, _ := strconv.Atoi(found[2])
	minor, _ := strconv.Atoi(found[3])
	if major > 3 || major == 3 && minor >= 4 || fixedByDistro(at, changelog) {
		return nil
	}
	return fmt.Errorf("rsync %s on this machine has known flaws that a worker could use against it. Install rsync 3.4.0 or later", found[1])
}

func fixedByDistro(at, changelog string) bool {
	if real, err := filepath.EvalSymlinks(at); err != nil || real != distroRsync {
		return false
	}
	f, err := os.Open(changelog)
	if err != nil {
		return false
	}
	defer f.Close()
	unzipped, err := gzip.NewReader(f)
	if err != nil {
		return false
	}
	text, err := io.ReadAll(unzipped)
	return err == nil && bytes.Contains(text, []byte("CVE-2024-12087"))
}
