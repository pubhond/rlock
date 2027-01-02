package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/download/queue"
	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/remote"
)

// The core is not there in these tests, so flags are read without its help pages.
func init() {
	host = ext.Host{
		Parse: func(fs *flag.FlagSet, args []string, most int) (int, bool) {
			err := fs.Parse(args)
			if errors.Is(err, flag.ErrHelp) {
				return 0, false
			}
			if err != nil || most >= 0 && fs.NArg() > most {
				return 2, false
			}
			return 0, true
		},
		Misused: func(name, format string, args ...any) int {
			fmt.Fprintf(os.Stderr, "[rlock] "+format+"\n", args...)
			return 2
		},
	}
}

// syncEnv points rlock at a temp home with the catalog and datasets on and a
// datasets_dir, and returns the library folder.
func syncEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	libDir := filepath.Join(home, "datasets")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, "config.json")
	if err := os.WriteFile(config, []byte(`{"extensions":{"catalog":true},"features":{"datasets":true},"datasets_dir":"`+libDir+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLOCK_CONFIG", config)
	return libDir
}

func TestInterruptedSyncIsIncomplete(t *testing.T) {
	lib := syncEnv(t)
	stuck := make(chan struct{})
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-stuck
	}))
	defer srv.Close()
	defer close(stuck)
	ctx, stop := context.WithCancel(context.Background())
	go func() { <-started; stop() }()
	o := catalogSyncOrder{Entry: Entry{Name: "set", Description: "a", Licence: "mit"}, Order: queue.Order{Parallel: 1, Items: []download.Item{{URL: srv.URL + "/f", Name: "f"}}}}
	if err := syncInto(ctx, remote.Library{Dir: lib}, o, func(queue.Event) {}); err == nil {
		t.Error("want an error")
	}
	// Read the file itself: a library reader hides a stale state.
	var d remote.Dataset
	data, _ := os.ReadFile(filepath.Join(lib, "set", "dataset.json"))
	if json.Unmarshal(data, &d); d.State != remote.DatasetIncomplete {
		t.Errorf("state = %q", d.State)
	}
}
