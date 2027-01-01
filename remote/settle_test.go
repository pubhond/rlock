package remote

import (
	"testing"

	"github.com/pubhond/rlock/history"
)

func TestSettle(t *testing.T) {
	for name, tc := range map[string]struct {
		rec       history.Run
		cancelled bool
		want      string
	}{
		"finished":                             {history.Run{Outcome: history.OK}, false, stateSucceeded},
		"finished before the cancellation":     {history.Run{Outcome: history.OK}, true, stateSucceeded},
		"failed":                               {history.Run{Outcome: history.Failed, ExitCode: 1}, false, stateFailed},
		"failed on its own while cancelling":   {history.Run{Outcome: history.Failed, ExitCode: 1}, true, stateFailed},
		"stopped by the worker":                {history.Run{Outcome: history.Interrupted, ExitCode: 130}, true, stateCancelled},
		"ended before the worker saw a signal": {history.Run{Outcome: history.Failed, ExitCode: 130}, true, stateCancelled},
		"exit 130 that nobody asked for":       {history.Run{Outcome: history.Failed, ExitCode: 130}, false, stateFailed},
		"timed out":                            {history.Run{Outcome: history.Interrupted, ExitCode: 124, TimedOut: true}, false, stateTimedOut},
		"out of memory":                        {history.Run{Outcome: history.Failed, ExitCode: 137, OOMKilled: true}, false, stateFailed},
	} {
		var s JobStatus
		if s.settle(tc.rec, tc.cancelled); s.Status != tc.want {
			t.Errorf("%s: got %s, want %s", name, s.Status, tc.want)
		}
	}
}
