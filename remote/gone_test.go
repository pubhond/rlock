package remote

import (
	"strings"
	"testing"
	"time"
)

func TestGoneMessage(t *testing.T) {
	t.Parallel()
	for lost, want := range map[time.Duration]string{
		0:                "wait that long before you resubmit",
		90 * time.Second: "wait that long before you resubmit",
		4 * time.Minute:  "gone for 4 minutes, and a job without -detach is stopped and removed after about 2 minutes",
	} {
		if got := goneMessage("abc", "pc", lost, true); !strings.Contains(got, want) {
			t.Errorf("goneMessage after %s = %q, want it to contain %q", lost, got, want)
		}
	}
}
