package remote_test

import (
	"strings"
	"testing"

	"github.com/pubhond/rlock/remote"
)

func TestDescribeKeepsOneLinePerValue(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	remote.JobStatus{JobID: "j", Status: "queued", Command: "make x\nstatus: done\x1b[2J", BlockedReason: "a\r\nb"}.Describe(&out)
	for _, want := range []string{"make x status: done[2J\n", "a  b\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%q", want, out.String())
		}
	}
	if strings.ContainsAny(out.String(), "\x1b\r") {
		t.Errorf("control characters in %q", out.String())
	}
}
