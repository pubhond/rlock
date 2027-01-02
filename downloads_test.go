package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/download/queue"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/remote"
)

func TestDownloadsTakeTurns(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var mu sync.Mutex
	var order []string
	run := func(name string, files int, turn time.Duration) int {
		res, err := lock.Open(root, queue.Resource)
		if err != nil {
			t.Error(err)
			return -1
		}
		res.Poll = 5 * time.Millisecond
		via := func(ctx context.Context, o queue.Order, tell func(queue.Event)) error {
			for _, it := range o.Items {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(60 * time.Millisecond):
				}
				mu.Lock()
				order = append(order, name)
				mu.Unlock()
				tell(queue.Event{Result: &download.Result{Name: it.Name}})
			}
			return nil
		}
		items := make([]download.Item, files)
		for i := range items {
			items[i].Name = fmt.Sprint(i)
		}
		return queue.Turns{Res: res, Me: lock.Info{Project: "p", PID: os.Getpid()}, Turn: turn, Via: via}.Run(t.Context(), queue.Order{Items: items})
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if code := run("long", 8, 100*time.Millisecond); code != 0 {
			t.Errorf("the long download ended with %d", code)
		}
	})
	time.Sleep(30 * time.Millisecond)
	if code := run("short", 1, time.Minute); code != 0 {
		t.Errorf("the short download ended with %d", code)
	}
	wg.Wait()
	at := slices.Index(order, "short")
	if len(order) != 9 || at < 1 || at > 5 {
		t.Errorf("the order was %s, want 8 long files with the short one let in between", strings.Join(order, " "))
	}
}

func TestDownloadsReportFailures(t *testing.T) {
	t.Parallel()
	res, err := lock.Open(t.TempDir(), queue.Resource)
	if err != nil {
		t.Fatal(err)
	}
	via := func(_ context.Context, o queue.Order, tell func(queue.Event)) error {
		tell(queue.Event{Result: &download.Result{Name: "a", Error: "404"}})
		tell(queue.Event{Result: &download.Result{Name: "b"}})
		return nil
	}
	code := queue.Turns{Res: res, Me: lock.Info{Project: "p", PID: os.Getpid()}, Turn: time.Minute, Via: via}.Run(t.Context(), queue.Order{Items: []download.Item{{Name: "a"}, {Name: "b"}}})
	if code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
}

// droppedDownload loses its connection after the first of three files. away runs while the machine does not answer.
func droppedDownload(t *testing.T, root string, log func(string), away func(context.Context, *lock.Resource) bool) int {
	res := openDownloads(t, root)
	dropped := false
	via := func(ctx context.Context, o queue.Order, tell func(queue.Event)) error {
		for _, it := range o.Items {
			if it.Name == "1" && !dropped {
				dropped = true
				return exec.Command("sh", "-c", "exit 255").Run()
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log("dropped " + it.Name)
			tell(queue.Event{Result: &download.Result{Name: it.Name}})
		}
		return nil
	}
	await := func(ctx context.Context) bool { return away(ctx, res) }
	items := []download.Item{{Name: "0"}, {Name: "1"}, {Name: "2"}}
	return queue.Turns{Res: res, Me: lock.Info{Project: "p", PID: os.Getpid()}, Turn: time.Minute, Via: via, Host: "pc", Await: await}.Run(t.Context(), queue.Order{Items: items})
}

func otherDownload(t *testing.T, root string, log func(string)) int {
	via := func(_ context.Context, _ queue.Order, tell func(queue.Event)) error {
		log("other")
		tell(queue.Event{Result: &download.Result{Name: "a"}})
		return nil
	}
	return queue.Turns{Res: openDownloads(t, root), Me: lock.Info{Project: "p", PID: os.Getpid()}, Turn: time.Minute, Via: via}.Run(t.Context(), queue.Order{Items: []download.Item{{Name: "a"}}})
}

func openDownloads(t *testing.T, root string) *lock.Resource {
	res, err := lock.Open(root, queue.Resource)
	if err != nil {
		t.Fatal(err)
	}
	res.Poll = 5 * time.Millisecond
	return res
}

func TestLostDownloadLetsAWaitingOneGo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var order []string // written only by the download whose turn it is
	log := func(s string) { order = append(order, s) }
	lost, up := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	wg.Go(func() {
		code := droppedDownload(t, root, log, func(ctx context.Context, _ *lock.Resource) bool {
			once.Do(func() { close(lost) })
			select {
			case <-ctx.Done():
				return false
			case <-up:
				return true
			}
		})
		if code != 0 {
			t.Errorf("the download that lost its connection ended with %d", code)
		}
	})
	<-lost
	if code := otherDownload(t, root, log); code != 0 {
		t.Errorf("the waiting download ended with %d", code)
	}
	if s := openDownloads(t, root).State(); s.Holder != nil || len(s.Queue) > 0 {
		t.Errorf("a download without a connection is in the queue: %+v", s)
	}
	close(up)
	wg.Wait()
	if got, want := strings.Join(order, ", "), "dropped 0, other, dropped 1, dropped 2"; got != want {
		t.Errorf("the order was %s, want %s", got, want)
	}
}

func TestLostDownloadKeepsItsTurnWhenNobodyWaits(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var order []string
	awaited := 0
	code := droppedDownload(t, root, func(s string) { order = append(order, s) }, func(ctx context.Context, res *lock.Resource) bool {
		awaited++
		select {
		case <-ctx.Done():
			t.Error("it gave its turn away")
			return false
		case <-time.After(100 * time.Millisecond):
		}
		if res.State().Holder == nil {
			t.Error("it does not hold the turn while it waits for the machine")
		}
		return true
	})
	if got := strings.Join(order, ", "); code != 0 || awaited != 1 || got != "dropped 0, dropped 1, dropped 2" {
		t.Errorf("exit code %d after waiting for the machine %d times, order %s", code, awaited, got)
	}
}

func TestLostDownloadGivesUp(t *testing.T) {
	t.Parallel()
	code := droppedDownload(t, t.TempDir(), func(string) {}, func(context.Context, *lock.Resource) bool { return false })
	if code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
}

func TestLibraryHitNeedsTheFileAskedFor(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RLOCK_CONFIG", "")
	writeConfig(t, home, "config.json", `{"features": {"downloads": true, "datasets": true}, "datasets_dir": "~/sets"}`)
	set := filepath.Join(home, "sets", "first")
	if err := os.MkdirAll(set, 0o700); err != nil {
		t.Fatal(err)
	}
	have, old := strings.Repeat("a", 64), strings.Repeat("b", 64)
	record := old + "  4  x.bin  https://a.example/x.bin\n" + have + "  4  x.bin  https://a.example/x.bin\n"
	for name, content := range map[string]string{"x.bin": "data", ".rlock-downloads.txt": record, "dataset.json": `{"about":"a","licence":"CC0"}`} {
		if err := os.WriteFile(filepath.Join(set, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		query, sum string
		size       int64
		had        bool
	}{
		"the same address":                 {had: true},
		"the checksum of the record":       {sum: have, had: true},
		"checksum and size":                {sum: have, size: 4, had: true},
		"another checksum":                 {sum: strings.Repeat("c", 64)},
		"the checksum of an earlier file":  {sum: old},
		"another size":                     {size: 5},
		"another size, right checksum":     {sum: have, size: 5},
		"a query, which is not recorded":   {query: "?file=other"},
		"a query with the right checksum":  {query: "?key=secret", sum: have, had: true},
		"a query with another checksum":    {query: "?key=secret", sum: old},
		"a query with only the right size": {query: "?file=other", size: 4},
	} {
		t.Run(name, func(t *testing.T) {
			item := download.Item{URL: "https://a.example/x.bin" + tc.query, Name: "x.bin", SHA256: tc.sum, Size: tc.size}
			order := queue.Order{Dataset: &remote.Dataset{Name: "second", About: "a", Licence: "CC0"}, Items: []download.Item{item}}
			_, placed, there, err := placeDownloads(home, order)
			if err != nil {
				t.Fatal(err)
			}
			if had := len(there) == 1 && len(placed.Items) == 0; had != tc.had {
				t.Errorf("in the library = %v, want %v: %+v", had, tc.had, there)
			}
		})
	}
}

func TestReceiveStaysInTheCache(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("data")) }))
	defer server.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RLOCK_CONFIG", "")
	for _, dir := range []string{".config/rlock", "cache", "outside"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(t, home, "worker.json", `{"*": {"RLOCK_CACHE_data": "~/cache"}}`)
	if err := os.Symlink(filepath.Join(home, "outside"), filepath.Join(home, "cache", "set")); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		to   string
		fail bool
	}{
		"a folder of the cache":   {to: "data/other"},
		"the cache itself":        {to: "data"},
		"a link out of the cache": {to: "data/set", fail: true},
		"a folder below the link": {to: "data/set/more", fail: true},
	} {
		t.Run(name, func(t *testing.T) {
			order := queue.Order{To: tc.to, Parallel: 1, Project: "p", Items: []download.Item{{URL: server.URL + "/a.bin", Name: "a.bin"}}}
			err := receive(t.Context(), home, order, func(queue.Event) {})
			if (err != nil) != tc.fail {
				t.Errorf("receive = %v, want an error: %v", err, tc.fail)
			}
			if entries, _ := os.ReadDir(filepath.Join(home, "outside")); len(entries) != 0 {
				t.Errorf("%d files are outside the cache", len(entries))
			}
		})
	}
}
