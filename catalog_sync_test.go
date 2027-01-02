package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/catalog"
	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/download/queue"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/remote"
)

// fakeHub answers like the Hub for one model, Org/Tiny-Model, whose weights are
// said to be said and are really sent.
func fakeHub(t *testing.T, said, sent string) {
	t.Helper()
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(said)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/Org/Tiny-Model/revision/main":
			fmt.Fprintf(w, `{"cardData":{"license":"mit","description":null},"siblings":[{"rfilename":"config.json","size":2},{"rfilename":"sub/model.bin","size":%d,"lfs":{"sha256":"%s","size":%d}}]}`, len(said), sum, len(said))
		case "/api/models/Org/Tiny-Model/tree/main":
			fmt.Fprintf(w, `[{"type":"directory","path":"sub"},{"type":"file","path":"config.json","size":2,"oid":"aa"},{"type":"file","path":"sub/model.bin","size":%d,"oid":"bb","lfs":{"oid":"%s","size":%d,"pointerSize":134}}]`, len(said), sum, len(said))
		case "/Org/Tiny-Model/resolve/main/config.json":
			io.WriteString(w, "{}")
		case "/Org/Tiny-Model/resolve/main/sub/model.bin":
			io.WriteString(w, sent)
		default:
			http.NotFound(w, r)
		}
	}))
	old, _ := catalog.Get("huggingface")
	catalog.Register(catalog.HuggingFaceProvider{API: srv.URL, Client: srv.Client()})
	t.Cleanup(func() { catalog.Register(old); srv.Close() })
}

func run(t *testing.T, args ...string) (int, string) {
	t.Helper()
	code, out, errOut := capture(t, func() int { return catalogCmd(args) })
	return code, out + errOut
}

func stateOf(t *testing.T, lib, name string) string {
	t.Helper()
	d, err := remote.Library{Dir: lib}.Dataset(name)
	if err != nil {
		t.Fatal(err)
	}
	return d.State
}

func TestAddThenSyncThenRemove(t *testing.T) {
	lib := syncEnv(t)
	fakeHub(t, "weights", "weights")
	if code, said := run(t, "add", "Org/Tiny-Model"); code != 0 {
		t.Fatal(said)
	}
	if code, said := run(t, "sync", "tiny-model"); code != 0 {
		t.Fatal(said)
	}
	weights := filepath.Join(lib, "tiny-model", "sub", "model.bin")
	if data, _ := os.ReadFile(weights); string(data) != "weights" || stateOf(t, lib, "tiny-model") != remote.DatasetReady {
		t.Errorf("weights = %q", data)
	}
	if code, said := run(t, "rm", "tiny-model", "-files"); code != 0 || !strings.Contains(said, "deleted its 2 files") {
		t.Errorf("rm = %d, %s", code, said)
	}
	if _, err := os.Stat(filepath.Join(lib, "tiny-model")); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
}

func TestSyncRefusesWrongWeights(t *testing.T) {
	lib := syncEnv(t)
	fakeHub(t, "weights", "poisons")
	run(t, "add", "Org/Tiny-Model")
	code, said := run(t, "sync", "tiny-model")
	if code == 0 || !strings.Contains(said, "checksum was wrong") {
		t.Errorf("sync = %d, %s", code, said)
	}
	if got := stateOf(t, lib, "tiny-model"); got != remote.DatasetIncomplete {
		t.Errorf("state = %s", got)
	}
	if _, err := os.Stat(filepath.Join(lib, "tiny-model", "sub", "model.bin")); !os.IsNotExist(err) {
		t.Error("the wrong weights were kept")
	}
}

func TestCatalogRemoveKeepsOtherData(t *testing.T) {
	lib := syncEnv(t)
	fakeHub(t, "weights", "weights")
	mine := filepath.Join(lib, "tiny-model", "mine.txt")
	os.MkdirAll(filepath.Dir(mine), 0o755)
	os.WriteFile(mine, []byte("mine"), 0o644)
	run(t, "add", "Org/Tiny-Model")
	if code, said := run(t, "sync", "tiny-model"); code == 0 || !strings.Contains(said, "another name") {
		t.Errorf("sync = %d, %s", code, said)
	}
	if code, said := run(t, "rm", "-files", "tiny-model"); code == 0 || !strings.Contains(said, "nothing was deleted") {
		t.Errorf("rm -files = %d, %s", code, said)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Fatal("unrelated data was deleted:", err)
	}
	if code, said := run(t, "rm", "tiny-model"); code != 0 {
		t.Error(said)
	}
	if code, _ := run(t, "rm", "tiny-model"); code != 1 {
		t.Errorf("removing what is not there = %d, want 1", code)
	}
}

func TestSyncTakesItsTurn(t *testing.T) {
	syncEnv(t)
	t.Setenv("RLOCK_DIR", t.TempDir())
	fakeHub(t, "weights", "weights")
	run(t, "add", "Org/Tiny-Model")
	line, err := lock.Open(lock.DefaultRoot(), queue.Resource)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := line.Acquire(context.Background(), lock.Info{Project: "other", PID: os.Getpid()}, func(lock.Wait) {})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int)
	go func() { done <- catalogCmd([]string{"sync", "tiny-model"}) }()
	for start := time.Now(); len(line.State().Queue) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("sync did not wait for the download that runs")
		}
	}
	lease.Release()
	if code := <-done; code != 0 {
		t.Errorf("sync = %d", code)
	}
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
	o := catalogSyncOrder{Entry: catalog.Entry{Name: "set", Description: "a", Licence: "mit"}, Order: queue.Order{Parallel: 1, Items: []download.Item{{URL: srv.URL + "/f", Name: "f"}}}}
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

// TestActAsPC is no test: the fake ssh below runs it as rlock on the PC.
func TestActAsPC(t *testing.T) {
	if os.Getenv("ACT_AS_PC") == "" {
		t.Skip("only used by TestSyncToThePC")
	}
	os.Exit(catalogCmd(strings.Fields(os.Getenv("ACT_AS_PC"))))
}

func TestSyncToThePC(t *testing.T) {
	pcLib := syncEnv(t) // becomes the PC
	pcHome, pcConfig := os.Getenv("HOME"), os.Getenv("RLOCK_CONFIG")
	here := syncEnv(t)
	fakeHub(t, "weights", "weights")
	if err := os.WriteFile(filepath.Join(filepath.Dir(os.Getenv("RLOCK_CONFIG")), "remote.json"), []byte(`{"host":"pc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// ssh [options] pc rlock catalog sync -serve. The first connection drops.
	bin := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in *"catalog sync -serve") ;; *) exit 0 ;; esac
if [ ! -e %[1]s/tried ]; then touch %[1]s/tried; exit 255; fi
HOME=%[2]s RLOCK_CONFIG=%[3]s ACT_AS_PC="catalog-args sync -serve" exec %[4]s -test.run='^TestActAsPC$'
`, bin, pcHome, pcConfig, os.Args[0])
	script = strings.Replace(script, "catalog-args ", "", 1)
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	run(t, "add", "Org/Tiny-Model")
	code, said := run(t, "sync", "-pc", "tiny-model")
	if code != 0 || !strings.Contains(said, "saved: pc:/datasets/tiny-model/sub/model.bin") || !strings.Contains(said, "trying to reconnect") {
		t.Fatalf("sync -pc = %d, %s", code, said)
	}
	if data, _ := os.ReadFile(filepath.Join(pcLib, "tiny-model", "sub", "model.bin")); string(data) != "weights" {
		t.Errorf("on the PC: %q", data)
	}
	if _, err := os.Stat(filepath.Join(here, "tiny-model")); !os.IsNotExist(err) {
		t.Error("the files came here too")
	}
	if got := stateOf(t, pcLib, "tiny-model"); got != remote.DatasetReady {
		t.Errorf("state = %s", got)
	}
}
