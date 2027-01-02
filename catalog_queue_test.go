package main

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/catalog"
	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/remote"
)

type served struct{ url string }

func (served) Name() string                                              { return "queue-test" }
func (p served) Resolve(context.Context, string) ([]catalog.File, error) { return nil, nil }
func (p served) Describe(_ context.Context, ref string) (*catalog.Entry, error) {
	size := int64(len(queueZip()))
	return &catalog.Entry{
		Name: strings.ToUpper(ref), Kind: catalog.KindDataset, Source: ref, Licence: "mit",
		Files: []catalog.File{{Path: "images.zip", URL: p.url + "/images.zip", Size: size}},
	}, nil
}

func queueZip() []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create("one.txt")
	w.Write([]byte("one"))
	z.Close()
	return b.Bytes()
}

// queueEnv sets up a library with a source that serves one zip, and no real
// downloader in the background. extra goes into config.json.
func queueEnv(t *testing.T, extra string) queueHere {
	t.Helper()
	lib := syncEnv(t)
	t.Setenv("RLOCK_DIR", t.TempDir())
	if extra != "" {
		config := os.Getenv("RLOCK_CONFIG")
		data, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(config, append([]byte("{"+extra+","), data[1:]...), 0o600)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "images.zip", time.Time{}, bytes.NewReader(queueZip()))
	}))
	t.Cleanup(srv.Close)
	catalog.Register(served{url: srv.URL})
	old := startWorker
	startWorker = func() error { return nil }
	t.Cleanup(func() { startWorker = old })
	q, err := openQueue()
	if err != nil {
		t.Fatal(err)
	}
	if q.lib.Dir != lib {
		t.Fatalf("library = %s, want %s", q.lib.Dir, lib)
	}
	return q
}

func drain(t *testing.T, q queueHere) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	w := worker{queueHere: q, limit: download.NewLimit(0), poll: 10 * time.Millisecond}
	if err := w.run(ctx, true); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("the downloader did not finish")
	}
}

func order(t *testing.T, q queueHere, o queueOrder) remote.Request {
	t.Helper()
	got, err := q.do(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d requests", len(got))
	}
	return got[0]
}

func TestQueueDownloadsUnpacksAndKeepsOne(t *testing.T) {
	q := queueEnv(t, "")
	ask := queueOrder{Action: "request", Ref: "Set-A", Provider: "queue-test", Unpack: true, By: "agent"}
	r := order(t, q, ask)
	if r.Name != "set-a" || r.State != remote.RequestQueued {
		t.Fatalf("request = %+v", r)
	}
	if r.Files != nil {
		t.Error("addresses were handed out")
	}
	drain(t, q)
	r = order(t, q, queueOrder{Action: "status", Name: "set-a"})
	if r.State != remote.RequestReady || r.Path != "/datasets/set-a" {
		t.Fatalf("status = %+v", r)
	}
	dir := filepath.Join(q.lib.Dir, "set-a")
	if _, err := os.Stat(filepath.Join(dir, "images", "one.txt")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "images.zip")); err == nil {
		t.Error("the downloaded archive was kept")
	}
	// Asking again is answered at once and downloads nothing.
	if r = order(t, q, ask); r.State != remote.RequestReady {
		t.Errorf("asked again: %+v", r)
	}
}

func TestQueueUnpacksWhatIsThereAndKeepsTheArchive(t *testing.T) {
	q := queueEnv(t, "")
	order(t, q, queueOrder{Action: "request", Ref: "set-b", Provider: "queue-test"})
	drain(t, q)
	zipped := filepath.Join(q.lib.Dir, "set-b", "images.zip")
	if _, err := os.Stat(zipped); err != nil {
		t.Fatal(err)
	}
	order(t, q, queueOrder{Action: "request", Name: "set-b", Unpack: true})
	drain(t, q)
	if r := order(t, q, queueOrder{Action: "status", Name: "set-b"}); r.State != remote.RequestReady {
		t.Fatalf("status = %+v", r)
	}
	if _, err := os.Stat(zipped); err != nil {
		t.Error("an archive that was there was removed:", err)
	}
	if _, err := os.Stat(filepath.Join(q.lib.Dir, "set-b", "images", "one.txt")); err != nil {
		t.Error(err)
	}
}

func TestQueueApprovalCancelAndRetry(t *testing.T) {
	q := queueEnv(t, `"catalog_approve_over":"1k"`)
	// The zip is well under 1k, so it starts by itself.
	if r := order(t, q, queueOrder{Action: "request", Ref: "small", Provider: "queue-test"}); r.State != remote.RequestQueued {
		t.Fatalf("state = %s", r.State)
	}
	q.cfg.CatalogApproveOver = "0.01k"
	if r := order(t, q, queueOrder{Action: "request", Ref: "big", Provider: "queue-test"}); r.State != remote.RequestApproval {
		t.Fatalf("state = %s", r.State)
	}
	if r := order(t, q, queueOrder{Action: "cancel", Name: "big"}); r.State != remote.RequestCancelled {
		t.Fatalf("state = %s", r.State)
	}
	if r := order(t, q, queueOrder{Action: "retry", Name: "big"}); r.State != remote.RequestApproval {
		t.Fatalf("a retry got round the approval: %s", r.State)
	}
	if r := order(t, q, queueOrder{Action: "approve", Name: "big"}); r.State != remote.RequestQueued {
		t.Fatalf("state = %s", r.State)
	}
}

func TestQueueRefuses(t *testing.T) {
	q := queueEnv(t, `"catalog_budget":"0.01k"`)
	_, err := q.do(context.Background(), queueOrder{Action: "request", Ref: "set-c", Provider: "queue-test"})
	if err == nil || !strings.Contains(err.Error(), "budget") {
		t.Errorf("err = %v, want the budget", err)
	}
	if _, err := q.do(context.Background(), queueOrder{Action: "status", Name: "never"}); err == nil {
		t.Error("a status for something unknown")
	}
}

func TestQueueLeavesOtherDataAlone(t *testing.T) {
	q := queueEnv(t, "")
	mine := filepath.Join(q.lib.Dir, "set-a")
	os.MkdirAll(mine, 0o755)
	os.WriteFile(filepath.Join(mine, "mine.txt"), []byte("mine"), 0o644)
	_, err := q.do(context.Background(), queueOrder{Action: "request", Ref: "set-a", Provider: "queue-test"})
	if err == nil || !strings.Contains(err.Error(), "another name") {
		t.Errorf("err = %v, want it to refuse the folder of something else", err)
	}
	if r := order(t, q, queueOrder{Action: "request", Ref: "set-a", Provider: "queue-test", Name: "set-a2"}); r.State != remote.RequestQueued {
		t.Errorf("request under another name = %+v", r)
	}
}

// Data that took the name while a request was cancelled is not the request's.
func TestQueueRetryLeavesOtherDataReady(t *testing.T) {
	q := queueEnv(t, "")
	order(t, q, queueOrder{Action: "request", Ref: "set-a", Provider: "queue-test"})
	order(t, q, queueOrder{Action: "cancel", Name: "set-a"})
	if _, err := q.lib.Begin(remote.Dataset{Name: "set-a", About: "mine", Licence: "own", Sources: []string{"elsewhere"}}); err != nil {
		t.Fatal(err)
	}
	if err := q.lib.End("set-a", true); err != nil {
		t.Fatal(err)
	}
	order(t, q, queueOrder{Action: "retry", Name: "set-a"})
	drain(t, q)
	if r, err := q.queue.Get("set-a"); err != nil || r.State != remote.RequestFailed || !strings.Contains(r.Error, "another name") {
		t.Errorf("request = %+v, %v, want it refused", r, err)
	}
	if d, err := q.lib.Dataset("set-a"); err != nil || d.State != remote.DatasetReady {
		t.Errorf("the other dataset is %q, %v, want it still ready", d.State, err)
	}
}

func TestQueueCopiesOnlyTheSameFromAPeer(t *testing.T) {
	for name, tc := range map[string]struct {
		source string
		copied bool
	}{
		"same source":    {"set-a", true},
		"another source": {"someone-else", false},
	} {
		t.Run(name, func(t *testing.T) {
			q := queueEnv(t, `"catalog_copy_from":["peer"]`)
			bin := t.TempDir()
			for file, script := range map[string]string{
				"ssh":   `echo '{"folder":"/lib","datasets":[{"name":"set-a","state":"ready","sources":["` + tc.source + `"]}]}'`,
				"rsync": `for to; do :; done; echo x > "$to/from-peer.txt"`,
			} {
				if err := os.WriteFile(filepath.Join(bin, file), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			order(t, q, queueOrder{Action: "request", Ref: "set-a", Provider: "queue-test"})
			drain(t, q)
			if r := order(t, q, queueOrder{Action: "status", Name: "set-a"}); r.State != remote.RequestReady {
				t.Errorf("status = %+v", r)
			}
			_, err := os.Stat(filepath.Join(q.lib.Dir, "set-a", "from-peer.txt"))
			if copied := err == nil; copied != tc.copied {
				t.Errorf("copied = %t, want %t", copied, tc.copied)
			}
		})
	}
}

func TestQueueUnpacksSeveralWithinTheBudget(t *testing.T) {
	// Both fit, but not if the size of the library were counted once per archive.
	q := queueEnv(t, `"catalog_budget":"1k"`)
	dir := filepath.Join(q.lib.Dir, "two")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "dataset.json"), []byte(`{"about":"a","licence":"mit","state":"ready"}`), 0o644)
	for _, name := range []string{"a.zip", "b.zip", "c.zip"} {
		os.WriteFile(filepath.Join(dir, name), queueZip(), 0o644)
	}
	order(t, q, queueOrder{Action: "request", Name: "two", Unpack: true})
	drain(t, q)
	if r := order(t, q, queueOrder{Action: "status", Name: "two"}); r.State != remote.RequestReady {
		t.Errorf("status = %+v", r)
	}
}

func TestRmFilesAfterTheQueueUnpacked(t *testing.T) {
	q := queueEnv(t, "")
	order(t, q, queueOrder{Action: "request", Ref: "set-a", Provider: "queue-test", Unpack: true})
	drain(t, q)
	entry, err := catalog.Describe(context.Background(), catalog.Request{Ref: "set-a", Provider: "queue-test"})
	if err != nil {
		t.Fatal(err)
	}
	if said, err := removeFiles(entry); err != nil || !strings.Contains(said, "deleted its 1 files") {
		t.Errorf("removeFiles = %q, %v", said, err)
	}
	if _, err := os.Stat(filepath.Join(q.lib.Dir, "set-a")); !os.IsNotExist(err) {
		t.Errorf("the dataset is still there: %v", err)
	}
}
