package match_test

import (
	"io/fs"
	"os"
	"syscall"
	"testing"

	"github.com/pubhond/rlock/match"
)

type ownedFile struct {
	fs.FileInfo
	uid uint32
}

func (f ownedFile) Sys() any { return &syscall.Stat_t{Uid: f.uid} }

func TestProjectFileOwner(t *testing.T) {
	t.Parallel()
	me := uint32(os.Geteuid())
	for name, tc := range map[string]struct {
		uid  uint32
		want bool
	}{
		"this user":    {me, true},
		"root":         {0, true},
		"another user": {me + 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.Trusted(ownedFile{uid: tc.uid}); got != tc.want {
				t.Errorf("owner %d = %v, want %v", tc.uid, got, tc.want)
			}
		})
	}
}
