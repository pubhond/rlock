package remote_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/remote"
)

func TestCacheOf(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	for _, dir := range []string{".config/rlock", "disk/real", "plain", "outside"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{"linked": "disk/real", "disk/real/planted": "outside", "other": "plain"} {
		if err := os.Symlink(filepath.Join(home, to), filepath.Join(home, link)); err != nil {
			t.Fatal(err)
		}
	}
	settings := `{"*": {"RLOCK_CACHE_a": "~/linked"}, "p": {"RLOCK_CACHE_b": "~/plain", "RLOCK_CACHE_gone": "~/gone"}}`
	if err := os.WriteFile(filepath.Join(home, ".config/rlock/worker.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ dir, want string }{
		"as it is set":              {"linked/new", "linked"},
		"the folder behind a link":  {"disk/real/new", "disk/real"},
		"a link to the cache":       {"other/new/deep", "other"},
		"a planted link":            {"disk/real/planted/x", "disk/real"},
		"the cache of one project":  {"plain", "plain"},
		"a cache that is not there": {"gone/x", "gone"},
		"next to the caches":        {"outside/x", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := tc.want
			if want != "" {
				want = filepath.Join(home, want)
			}
			if got, err := remote.CacheOf(home, filepath.Join(home, tc.dir)); err != nil || got != want {
				t.Errorf("CacheOf = %q, %v, want %q", got, err, want)
			}
		})
	}
}
