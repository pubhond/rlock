package download_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pubhond/rlock/download"
)

var body = func() []byte {
	b, r := make([]byte, 400_000), rand.New(rand.NewPCG(1, 2))
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}()

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func serve(tag string, b []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", tag)
		http.ServeContent(w, r, "x.bin", time.Time{}, bytes.NewReader(b))
	}
}

// cut sends only the first bytes of the answer and then drops the connection.
func cut(h http.Handler, after int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes()[:min(after, rec.Body.Len())])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
}

func fetcher(dir string) *download.Fetcher {
	f := download.New(dir, 0, 2)
	f.Pause, f.Patience, f.Stall = time.Millisecond, 4, 300*time.Millisecond
	return f
}

func one(t *testing.T, f *download.Fetcher, it download.Item) download.Result {
	t.Helper()
	items := []download.Item{it}
	if err := download.Check(items); err != nil {
		t.Fatal(err)
	}
	var got []download.Result
	if err := f.Run(t.Context(), items, func(r download.Result) { got = append(got, r) }); err != nil || len(got) != 1 {
		t.Fatalf("Run = %v with %d results", err, len(got))
	}
	return got[0]
}

func TestFetch(t *testing.T) {
	t.Parallel()
	other := bytes.Repeat([]byte("other"), 50_000)
	good := serve(`"a"`, body)
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	page := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<h1>Log in</h1>")
	}
	silent := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "400000")
		w.Write(body[:10])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	for name, tc := range map[string]struct {
		answers []http.HandlerFunc // the last one repeats
		item    download.Item
		want    []byte
		fail    string
		calls   int32
	}{
		"in one go":                     {answers: []http.HandlerFunc{good}, want: body, calls: 1},
		"with the right checksum":       {answers: []http.HandlerFunc{good}, item: download.Item{SHA256: sum(body), Size: 400_000}, want: body, calls: 1},
		"dropped twice":                 {answers: []http.HandlerFunc{cut(good, 150_000), cut(good, 100_000), good}, item: download.Item{SHA256: sum(body)}, want: body, calls: 3},
		"the file changed on the way":   {answers: []http.HandlerFunc{cut(good, 150_000), serve(`"b"`, other)}, want: other, calls: 2},
		"a server that cannot resume":   {answers: []http.HandlerFunc{cut(good, 150_000), func(w http.ResponseWriter, _ *http.Request) { w.Write(body) }}, want: body, calls: 2},
		"a connection that goes silent": {answers: []http.HandlerFunc{silent, good}, want: body, calls: 2},
		"busy at first":                 {answers: []http.HandlerFunc{status(503), status(429), good}, want: body, calls: 3},
		"always busy":                   {answers: []http.HandlerFunc{status(503)}, fail: "gave up after 4 attempts", calls: 4},
		"not there":                     {answers: []http.HandlerFunc{status(404)}, fail: "404", calls: 1},
		"a login page":                  {answers: []http.HandlerFunc{page}, fail: "web page instead of the file", calls: 1},
		"another size":                  {answers: []http.HandlerFunc{good}, item: download.Item{Size: 5}, fail: "expected 5", calls: 1},
		"a damaged copy, then a good":   {answers: []http.HandlerFunc{serve(`"b"`, other), good}, item: download.Item{SHA256: sum(body)}, want: body, calls: 2},
		"always damaged":                {answers: []http.HandlerFunc{serve(`"b"`, other)}, item: download.Item{SHA256: sum(body)}, fail: "wrong twice", calls: 2},
		"an empty file":                 {answers: []http.HandlerFunc{status(200)}, fail: "empty", calls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.answers[min(int(calls.Add(1)), len(tc.answers))-1](w, r)
			}))
			defer srv.Close()
			dir := t.TempDir()
			tc.item.URL = srv.URL + "/sets/x.bin?key=secret"
			got := one(t, fetcher(dir), tc.item)
			if calls.Load() != tc.calls {
				t.Errorf("%d requests, want %d", calls.Load(), tc.calls)
			}
			data, err := os.ReadFile(filepath.Join(dir, "x.bin"))
			if tc.fail != "" {
				if !strings.Contains(got.Error, tc.fail) || strings.Contains(got.Error, "secret") {
					t.Errorf("Error = %q, want it to contain %q and no key", got.Error, tc.fail)
				}
				if err == nil {
					t.Error("a failed download left a file under the final name")
				}
				return
			}
			if got.Error != "" || err != nil || !bytes.Equal(data, tc.want) || got.SHA256 != sum(tc.want) {
				t.Fatalf("result %+v, %v, %d bytes", got, err, len(data))
			}
			left, _ := filepath.Glob(filepath.Join(dir, "*.part*"))
			record, _ := os.ReadFile(filepath.Join(dir, ".rlock-downloads.txt"))
			if len(left) > 0 || !strings.HasPrefix(string(record), sum(tc.want)) || strings.Contains(string(record), "secret") {
				t.Errorf("left over %v, record %q", left, record)
			}
			if again := one(t, fetcher(dir), tc.item); !again.Had || calls.Load() != tc.calls {
				t.Errorf("a second run downloaded it again: %+v", again)
			}
		})
	}
}

func TestStopAndResume(t *testing.T) {
	t.Parallel()
	var sent atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if from := r.Header.Get("Range"); from != "" {
			var n int64
			fmt.Sscanf(from, "bytes=%d-", &n)
			sent.Store(n)
		}
		serve(`"a"`, body)(w, r)
	}))
	defer srv.Close()
	dir := t.TempDir()
	items := []download.Item{{URL: srv.URL + "/x.bin"}}
	if err := download.Check(items); err != nil {
		t.Fatal(err)
	}
	slow := fetcher(dir)
	slow.Rate = 400_000
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	if err := slow.Run(ctx, items, func(r download.Result) { t.Errorf("reported %+v", r) }); err == nil {
		t.Fatal("a download that was cut short must say so")
	}
	if n := slow.Received(); n < 60_000 || n > 260_000 {
		t.Errorf("received %d bytes in 0.4 s at 400 KB/s", n)
	}
	if got := one(t, fetcher(dir), items[0]); got.SHA256 != sum(body) || sent.Load() == 0 {
		t.Errorf("result %+v, resumed at %d", got, sent.Load())
	}
}

func TestExistingFileIsLeftAlone(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(serve(`"a"`, body))
	defer srv.Close()
	dir := t.TempDir()
	mine := filepath.Join(dir, "x.bin")
	if err := os.WriteFile(mine, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, it := range []download.Item{{SHA256: sum(body)}, {Size: 400_000}} {
		it.URL = srv.URL + "/x.bin"
		if got := one(t, fetcher(dir), it); !strings.Contains(got.Error, "left alone") {
			t.Errorf("result %+v", got)
		}
	}
	if data, _ := os.ReadFile(mine); string(data) != "mine" {
		t.Error("the file was changed")
	}
}

func TestListAndCheck(t *testing.T) {
	t.Parallel()
	items, err := download.ReadList(strings.NewReader("# set\n\nhttps://a.example/b/c%20d.zip?x=1\nhttps://a.example/2 sub/two.bin sha256=" + strings.ToUpper(sum(body)) + " size=7\n"))
	if err != nil || download.Check(items) != nil || len(items) != 2 {
		t.Fatalf("%v %v", items, err)
	}
	if items[0].Name != "c d.zip" || items[1].Name != "sub/two.bin" || items[1].Size != 7 || items[1].SHA256 != sum(body) {
		t.Errorf("items %+v", items)
	}
	for name, it := range map[string]download.Item{
		"parent folder":  {URL: "https://a.example/x", Name: "../x"},
		"absolute":       {URL: "https://a.example/x", Name: "/etc/x"},
		"no name":        {URL: "https://a.example/"},
		"dots":           {URL: "https://a.example/.."},
		"local file":     {URL: "file:///etc/passwd"},
		"an option":      {URL: "-o"},
		"short checksum": {URL: "https://a.example/x", SHA256: "abc"},
		"reserved":       {URL: "https://a.example/x", Name: "x.part"},
	} {
		if download.Check([]download.Item{it}) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if download.Check([]download.Item{{URL: "https://a/x"}, {URL: "https://b/x"}}) == nil {
		t.Error("two files with one name were accepted")
	}
	for text, want := range map[string]int64{"": 0, "700k": 700_000, "1.5M": 1_500_000, "2000": 2000, "5": -1, "fast": -1, "-1m": -1} {
		got, err := download.ParseRate(text)
		if (err != nil) != (want < 0) || err == nil && got != want {
			t.Errorf("ParseRate(%q) = %d, %v", text, got, err)
		}
	}
}

func TestPlantedLinks(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(serve(`"a"`, body))
	t.Cleanup(srv.Close)
	for name, tc := range map[string]struct {
		link, to string
		name     string
		within   bool
		fail     bool
	}{
		"the part":                  {link: "set/x.bin.part", to: "host/file"},
		"what is known of the part": {link: "set/x.bin.part.json", to: "host/file"},
		"the lock":                  {link: "set/.rlock-downloads.lock", to: "host/new"},
		"the record":                {link: "set/.rlock-downloads.txt", to: "host/file"},
		"a part that is not there":  {link: "set/x.bin.part", to: "host/new"},
		"a part inside the folder":  {link: "set/x.bin.part", to: "set/mine"},
		"the file itself":           {link: "set/x.bin", to: "host/file", fail: true},
		"a subfolder":               {link: "set/sub", to: "host", name: "sub/x.bin", fail: true},
		"a folder above the file":   {link: "set/sub", to: "host", name: "sub/deep/x.bin", fail: true},
		"the folder, in a cache":    {link: "set", to: "host", within: true, fail: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			host, dir := filepath.Join(root, "host"), filepath.Join(root, "cache", "set")
			for _, d := range []string{host, filepath.Join(root, "cache")} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.within {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range []string{filepath.Join(host, "file"), filepath.Join(root, "cache", "mine")} {
				if err := os.WriteFile(file, []byte("mine"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			at := func(path string) string {
				if rest, ok := strings.CutPrefix(path, "set/"); ok {
					return filepath.Join(dir, rest)
				}
				if path == "set" {
					return dir
				}
				return filepath.Join(root, path)
			}
			if tc.to == "set/mine" {
				if err := os.WriteFile(at(tc.to), []byte("mine"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(at(tc.to), at(tc.link)); err != nil {
				t.Fatal(err)
			}
			f := fetcher(dir)
			if tc.within {
				f.Within = filepath.Join(root, "cache")
			}
			items := []download.Item{{URL: srv.URL + "/x.bin", Name: tc.name}}
			if err := download.Check(items); err != nil {
				t.Fatal(err)
			}
			var got download.Result
			err := f.Run(t.Context(), items, func(r download.Result) { got = r })
			if failed := err != nil || got.Error != ""; failed != tc.fail {
				t.Errorf("Run = %v, result %+v", err, got)
			}
			if entries, _ := os.ReadDir(host); len(entries) != 1 {
				t.Errorf("%d files are outside the folder, want the one that was there", len(entries))
			}
			for _, file := range []string{filepath.Join(host, "file"), at("set/mine")} {
				if data, err := os.ReadFile(file); err == nil && string(data) != "mine" {
					t.Errorf("%s was changed to %d bytes", file, len(data))
				}
			}
			if !tc.fail {
				if data, _ := os.ReadFile(filepath.Join(dir, "x.bin")); !bytes.Equal(data, body) {
					t.Errorf("the download has %d bytes", len(data))
				}
			}
		})
	}
}

func TestPipesDoNotHoldUpADownload(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(serve(`"a"`, body))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	for _, name := range []string{".rlock-downloads.txt", ".rlock-downloads.lock", "x.bin.part", "x.bin.part.json"} {
		if err := syscall.Mkfifo(filepath.Join(dir, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		done <- fetcher(dir).Run(context.Background(), []download.Item{{URL: srv.URL + "/x.bin", Name: "x.bin"}}, func(download.Result) {})
	}()
	select {
	case err := <-done:
		if data, _ := os.ReadFile(filepath.Join(dir, "x.bin")); err != nil || !bytes.Equal(data, body) {
			t.Errorf("Run = %v, with %d bytes", err, len(data))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the download hangs")
	}
}

func TestDownloadsThatStartTogether(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(serve(`"a"`, body))
	t.Cleanup(srv.Close)
	for range 30 {
		dir := filepath.Join(t.TempDir(), "new")
		var wg sync.WaitGroup
		for _, name := range []string{"x.bin", "y.bin"} {
			wg.Go(func() {
				if err := fetcher(dir).Run(t.Context(), []download.Item{{URL: srv.URL + "/x.bin", Name: name}}, func(download.Result) {}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
}

func TestRecordFollowsTheFile(t *testing.T) {
	t.Parallel()
	other := bytes.Repeat([]byte("other"), 50_000)
	serving := atomic.Pointer[[]byte]{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serve(`"`+sum(*serving.Load())+`"`, *serving.Load())(w, r)
	}))
	defer srv.Close()
	dir := t.TempDir()
	for _, content := range [][]byte{body, other, body} {
		serving.Store(&content)
		os.Remove(filepath.Join(dir, "x.bin"))
		if got := one(t, fetcher(dir), download.Item{URL: srv.URL + "/x.bin"}); got.Error != "" {
			t.Fatal(got.Error)
		}
	}
	records := download.Records(dir)
	if last := records[len(records)-1]; last.SHA256 != sum(body) {
		t.Errorf("the record says %s, the file is %s", last.SHA256, sum(body))
	}
}
