package dashboard_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pubhond/rlock/dashboard"
	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/ext/exttest"
	"github.com/pubhond/rlock/match"
)

// failing is an extension that is compiled in and whose background work fails at once.
type failing struct {
	ext.Extension
	started *atomic.Int32
}

func (f failing) Background(context.Context) error {
	f.started.Add(1)
	panic("broken on purpose")
}

// The dashboard keeps the background work of an extension running, ends it
// when it ends itself, and one that fails does not take the others with it.
func TestBackgroundOfExtensions(t *testing.T) {
	globalConfig, folder := exttest.Install(t, "../examples/extensions/hello", `{"extensions":{"hello":true,"failing":true}}`)
	manifest := filepath.Join(folder, "extension.json")
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	// It notes the time every second here, so that the test sees soon that it stopped.
	if err := os.WriteFile(manifest, bytes.Replace(data, []byte(`"args": ["5"]`), []byte(`"args": ["1"]`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	var started atomic.Int32
	bad := ext.Bundled{
		Manifest: []byte(`{"name":"failing","api":1,"background":{}}`),
		New:      func(ext.Host, map[string]json.RawMessage) ext.Extension { return failing{started: &started} },
	}
	srv := dashboard.Server{LockRoot: t.TempDir(), GlobalConfig: globalConfig, Extensions: func(h ext.Host) *ext.Set {
		cfg, _ := match.Load(globalConfig, "")
		return ext.Load(cfg, globalConfig, []ext.Bundled{bad}, h, ext.Taken{})
	}}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { srv.Background(ctx); close(done) }()

	alive := filepath.Join(ext.StateDir("hello"), "alive")
	wait(t, "the program to start", func() bool { _, err := os.Stat(alive); return err == nil })
	wait(t, "the failing one to be tried", func() bool { return started.Load() == 1 })

	stop()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the background work did not end with the dashboard")
	}
	// The program is gone: it no longer notes the time.
	os.Remove(alive)
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(alive); err == nil {
		t.Error("the program still runs after the dashboard ended")
	}
	if n := started.Load(); n != 1 {
		t.Errorf("the failing one was started %d times within seconds", n)
	}
}

func wait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

// greeter is compiled in and notes with which greeting its background work was started.
type greeter struct {
	ext.Extension
	greeting string
	started  chan<- string
}

func (g greeter) Background(ctx context.Context) error {
	g.started <- g.greeting
	<-ctx.Done()
	g.started <- "stopped " + g.greeting
	return nil
}

// Background work is started anew when its settings change, and stopped when it is switched off.
func TestBackgroundFollowsTheConfig(t *testing.T) {
	dashboard.LookEvery(t, 20*time.Millisecond)
	globalConfig := filepath.Join(t.TempDir(), "config.json")
	write := func(config string) {
		t.Helper()
		if err := os.WriteFile(globalConfig+".new", []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(globalConfig+".new", globalConfig); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"extensions":{"greeter":{"on":true,"greeting":"one"}}}`)
	started := make(chan string, 10)
	one := ext.Bundled{
		Manifest: []byte(`{"name":"greeter","api":1,"settings":[{"name":"greeting","about":"a word"}],"background":{}}`),
		New: func(_ ext.Host, settings map[string]json.RawMessage) ext.Extension {
			var greeting string
			json.Unmarshal(settings["greeting"], &greeting)
			return greeter{greeting: greeting, started: started}
		},
	}
	srv := dashboard.Server{LockRoot: t.TempDir(), GlobalConfig: globalConfig, Extensions: func(h ext.Host) *ext.Set {
		cfg, _ := match.Load(globalConfig, "")
		return ext.Load(cfg, globalConfig, []ext.Bundled{one}, h, ext.Taken{})
	}}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { srv.Background(ctx); close(done) }()
	next := func(want string) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("waited in vain for %q", want)
		}
	}
	next("one")
	write(`{"extensions":{"greeter":{"on":true,"greeting":"two"}}}`)
	next("stopped one")
	next("two")
	write(`{"extensions":{"greeter":false}}`)
	next("stopped two")
	write(`{"extensions":{"greeter":{"on":true,"greeting":"three"}}}`)
	next("three")
	stop()
	next("stopped three")
	<-done
	select {
	case got := <-started:
		t.Errorf("unchanged settings started it again: %q", got)
	default:
	}
}
