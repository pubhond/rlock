package remote_test

import (
	"context"
	"testing"
	"time"

	"github.com/pubhond/rlock/remote"
)

func TestReconnectAwait(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		upAfter  int
		cancel   bool
		patience time.Duration
		want     bool
		tries    int
	}{
		"back at once":               {upAfter: 1, patience: time.Minute, want: true, tries: 1},
		"back after a while":         {upAfter: 4, patience: time.Minute, want: true, tries: 4},
		"stays away":                 {upAfter: 1 << 30, patience: 100 * time.Millisecond},
		"cancelled while it is away": {upAfter: 1 << 30, cancel: true, patience: time.Minute, tries: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tries := 0
			got := remote.Reconnect{Every: 5 * time.Millisecond, Patience: tc.patience}.Await(ctx, func(context.Context) bool {
				tries++
				if tc.cancel {
					cancel()
				}
				return tries >= tc.upAfter
			})
			if got != tc.want {
				t.Errorf("Await = %v, want %v", got, tc.want)
			}
			if tc.tries > 0 && tries != tc.tries {
				t.Errorf("tried %d times, want %d", tries, tc.tries)
			}
			if tc.tries == 0 && tries < 3 {
				t.Errorf("gave up after %d tries, want at least 3", tries)
			}
		})
	}
}
