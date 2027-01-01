package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/lock"
)

func TestDownloadsTakeTurns(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var mu sync.Mutex
	var order []string
	run := func(name string, files int, turn time.Duration) int {
		res, err := lock.Open(root, downloadResource)
		if err != nil {
			t.Error(err)
			return -1
		}
		res.Poll = 5 * time.Millisecond
		via := func(ctx context.Context, o downloadOrder, tell func(downloadEvent)) error {
			for _, it := range o.Items {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(60 * time.Millisecond):
				}
				mu.Lock()
				order = append(order, name)
				mu.Unlock()
				tell(downloadEvent{Result: &download.Result{Name: it.Name}})
			}
			return nil
		}
		items := make([]download.Item, files)
		for i := range items {
			items[i].Name = fmt.Sprint(i)
		}
		return turns{res: res, me: lock.Info{Project: "p", PID: os.Getpid()}, turn: turn, via: via}.run(t.Context(), downloadOrder{Items: items})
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
	res, err := lock.Open(t.TempDir(), downloadResource)
	if err != nil {
		t.Fatal(err)
	}
	via := func(_ context.Context, o downloadOrder, tell func(downloadEvent)) error {
		tell(downloadEvent{Result: &download.Result{Name: "a", Error: "404"}})
		tell(downloadEvent{Result: &download.Result{Name: "b"}})
		return nil
	}
	code := turns{res: res, me: lock.Info{Project: "p", PID: os.Getpid()}, turn: time.Minute, via: via}.run(t.Context(), downloadOrder{Items: []download.Item{{Name: "a"}, {Name: "b"}}})
	if code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
}

// droppedDownload loses its connection after the first of three files. away runs while the machine does not answer.
func droppedDownload(t *testing.T, root string, log func(string), away func(context.Context, *lock.Resource) bool) int {
	res := openDownloads(t, root)
	dropped := false
	via := func(ctx context.Context, o downloadOrder, tell func(downloadEvent)) error {
		for _, it := range o.Items {
			if it.Name == "1" && !dropped {
				dropped = true
				return exec.Command("sh", "-c", "exit 255").Run()
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log("dropped " + it.Name)
			tell(downloadEvent{Result: &download.Result{Name: it.Name}})
		}
		return nil
	}
	await := func(ctx context.Context) bool { return away(ctx, res) }
	items := []download.Item{{Name: "0"}, {Name: "1"}, {Name: "2"}}
	return turns{res: res, me: lock.Info{Project: "p", PID: os.Getpid()}, turn: time.Minute, via: via, host: "pc", await: await}.run(t.Context(), downloadOrder{Items: items})
}

func otherDownload(t *testing.T, root string, log func(string)) int {
	via := func(_ context.Context, _ downloadOrder, tell func(downloadEvent)) error {
		log("other")
		tell(downloadEvent{Result: &download.Result{Name: "a"}})
		return nil
	}
	return turns{res: openDownloads(t, root), me: lock.Info{Project: "p", PID: os.Getpid()}, turn: time.Minute, via: via}.run(t.Context(), downloadOrder{Items: []download.Item{{Name: "a"}}})
}

func openDownloads(t *testing.T, root string) *lock.Resource {
	res, err := lock.Open(root, downloadResource)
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
