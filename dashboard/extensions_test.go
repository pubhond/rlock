package dashboard_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/dashboard"
	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/ext/exttest"
	"github.com/pubhond/rlock/match"
)

// broken is an extension that is compiled in and fails at every request.
type broken struct{ ext.Extension }

func (broken) Serve(context.Context, ext.Request) ext.Response { panic("broken on purpose") }

var brokenOne = ext.Bundled{
	Manifest: []byte(`{"name":"broken","api":1,"dashboard":{"script":"ui.js","views":[{"id":"broken","label":"Broken"}]}}`),
	New:      func(ext.Host, map[string]json.RawMessage) ext.Extension { return broken{} },
}

// withHello is a dashboard with the example extension and one that is broken.
func withHello(t *testing.T, config string) http.Handler {
	t.Helper()
	globalConfig, _ := exttest.Install(t, "../examples/extensions/hello", config)
	return dashboard.Server{LockRoot: t.TempDir(), GlobalConfig: globalConfig, Extensions: func(h ext.Host) *ext.Set {
		cfg, _ := match.Load(globalConfig, "")
		return ext.Load(cfg, globalConfig, []ext.Bundled{brokenOne}, h, ext.Taken{})
	}}.Handler()
}

func ask(h http.Handler, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:7373"+path, strings.NewReader(body))
	req.Header.Set(dashboard.PageHeader, "1")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i+1] == "" {
			req.Header.Del(headers[i])
			continue
		}
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestExtensionOnTheDashboard(t *testing.T) {
	h := withHello(t, `{"extensions":{"hello":{"on":true,"greeting":"Good day"},"broken":true}}`)

	var shown []struct {
		Name    string
		Bundled bool
		Views   []ext.View
		Panels  []ext.Panel
	}
	if err := json.Unmarshal(ask(h, "GET", "/api/extensions", "").Body.Bytes(), &shown); err != nil {
		t.Fatal(err)
	}
	if len(shown) != 2 || shown[0].Name != "broken" || !shown[0].Bundled || shown[1].Name != "hello" || shown[1].Bundled || len(shown[1].Views) != 1 || len(shown[1].Panels) != 1 {
		t.Fatalf("extensions = %+v", shown)
	}

	if rec := ask(h, "POST", "/api/ext/hello/greet", `{"name":"Ada"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Good day, Ada!") {
		t.Errorf("POST greet = %d %s", rec.Code, rec.Body)
	}
	if rec := ask(h, "GET", "/api/ext/hello/last", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"last":"Ada"`) || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("GET last = %d %s", rec.Code, rec.Body)
	}
	if rec := ask(h, "GET", "/api/ext/hello/nothing", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "no such request") {
		t.Errorf("GET nothing = %d %s", rec.Code, rec.Body)
	}
	if rec := ask(h, "DELETE", "/api/ext/hello/last", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE = %d", rec.Code)
	}
	if rec := ask(h, "POST", "/api/ext/hello/greet", strings.Repeat(" ", 1<<20+1)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body above the limit = %d", rec.Code)
	}
	// A panic is one failed request, and the dashboard goes on.
	if rec := ask(h, "GET", "/api/ext/broken/anything", ""); rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "on purpose") {
		t.Errorf("a broken extension = %d %s", rec.Code, rec.Body)
	}
	if rec := ask(h, "GET", "/api/status", ""); rec.Code != 200 {
		t.Errorf("the core after a broken extension = %d", rec.Code)
	}
	// One extension never answers for another, and a name is not a path.
	for _, path := range []string{"/api/ext/other/last", "/api/ext/hello%2f..%2fbroken/last", "/api/ext/../status"} {
		if rec := ask(h, "GET", path, ""); rec.Code == 200 {
			t.Errorf("GET %s = 200 %s", path, rec.Body)
		}
	}
}

// Another website can make a browser send a GET. It must not reach the program of an extension.
func TestOnlyThePageAsksAnExtension(t *testing.T) {
	h := withHello(t, `{"extensions":{"hello":true}}`)
	tests := map[string]struct {
		method  string
		headers []string
		want    int
	}{
		"the page":                       {"GET", []string{"Sec-Fetch-Site", "same-origin"}, 200},
		"a program without a browser":    {"GET", nil, 200},
		"no header of the page":          {"GET", []string{dashboard.PageHeader, ""}, 403},
		"another website":                {"GET", []string{"Sec-Fetch-Site", "cross-site"}, 403},
		"another site of this machine":   {"GET", []string{"Sec-Fetch-Site", "same-site"}, 403},
		"an address typed by hand":       {"GET", []string{"Sec-Fetch-Site", "none", dashboard.PageHeader, ""}, 403},
		"the question before a request":  {"OPTIONS", []string{dashboard.PageHeader, "", "Origin", "https://other.example", "Access-Control-Request-Headers", "x-rlock-page"}, 403},
		"a POST from another website":    {"POST", []string{"Origin", "https://other.example", "Sec-Fetch-Site", "cross-site"}, 403},
		"a frame of an extension itself": {"GET", []string{"Origin", "null", "Sec-Fetch-Site", "cross-site"}, 403},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			rec := ask(h, tc.method, "/api/ext/hello/last", "", tc.headers...)
			if rec.Code != tc.want {
				t.Errorf("%d %s, want %d", rec.Code, rec.Body, tc.want)
			}
			if rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Error("the answer allows another origin to read it")
			}
		})
	}
}

func TestFrameOfAnExtension(t *testing.T) {
	h := withHello(t, `{"extensions":{"hello":{"on":true,"greeting":"</script><script>alert(1)</script>"},"broken":true}}`)
	rec := ask(h, "GET", "/ext/hello/frame?view=hello", "")
	if rec.Code != 200 {
		t.Fatalf("frame = %d %s", rec.Code, rec.Body)
	}
	policy := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"sandbox allow-scripts;", "default-src 'none'", "script-src 'unsafe-inline'", "form-action 'none'", "frame-ancestors 'self'"} {
		if !strings.Contains(policy, want) {
			t.Errorf("no %q in the policy of the frame: %s", want, policy)
		}
	}
	for _, unwanted := range []string{"allow-same-origin", "allow-top-navigation", "allow-popups", "allow-forms", "connect-src", "http:", "https:", "*"} {
		if strings.Contains(policy, unwanted) {
			t.Errorf("%q in the policy of the frame: %s", unwanted, policy)
		}
	}
	page := rec.Body.String()
	for _, want := range []string{`"name":"hello"`, `"kind":"view"`, `"id":"hello"`, "rlock.onRefresh(show)", "--ink:", "prefers-color-scheme: dark", "#root {"} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in the frame", want)
		}
	}
	// A setting cannot end the script that it is written into.
	if strings.Count(page, "<script>") != 2 || strings.Count(page, "</script>") != 2 {
		t.Errorf("the frame has %d script elements that open and %d that close, want 2 of each", strings.Count(page, "<script>"), strings.Count(page, "</script>"))
	}
	if rec := ask(h, "GET", "/ext/hello/frame?panel=last", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"kind":"panel"`) {
		t.Errorf("frame of the panel = %d", rec.Code)
	}
	for path, want := range map[string]int{
		"/ext/hello/frame":               404, // neither a view nor a panel
		"/ext/hello/frame?view=other":    404,
		"/ext/hello/frame?view=../hello": 404,
		"/ext/other/frame?view=hello":    404,
		"/ext/broken/frame?view=broken":  404, // one that is compiled in has no frame
		"/ext/hello/script.js":           404, // and the script of one in a folder never runs in the page
		"/ext/hello/ui.js":               404,
		"/ext/hello/hello.sh":            404,
		"/ext/hello/extension.json":      404,
	} {
		if rec := ask(h, "GET", path, ""); rec.Code != want {
			t.Errorf("GET %s = %d, want %d", path, rec.Code, want)
		}
	}
}

// The page says which frames it may hold, so that a frame cannot send itself to another website.
func TestPagePolicy(t *testing.T) {
	h := withHello(t, `{"dashboard_hosts":["dash.example"]}`)
	tests := map[string]string{
		"127.0.0.1:7373":   "frame-src http://127.0.0.1:7373/ext/",
		"localhost:7373":   "frame-src http://localhost:7373/ext/",
		"dash.example":     "frame-src http://dash.example/ext/",
		"[::1]:7373":       "frame-src 'self'",
		"localhost:1;x *;": "frame-src 'none'",
	}
	for host, want := range tests {
		req := httptest.NewRequest("GET", "http://127.0.0.1:7373/", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Security-Policy"); rec.Code == 200 && got != want {
			t.Errorf("host %q: policy %q, want %q", host, got, want)
		}
	}
}

func TestExtensionOffOnTheDashboard(t *testing.T) {
	h := withHello(t, `{"extensions":{"hello":false}}`)
	if rec := ask(h, "GET", "/api/extensions", ""); strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("extensions = %s", rec.Body)
	}
	for _, path := range []string{"/api/ext/hello/last", "/ext/hello/frame?view=hello"} {
		if rec := ask(h, "GET", path, ""); rec.Code != 404 {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
}

// The server checks a path as the page does, for whoever asks without the page.
func TestPathOfAnExtensionRequest(t *testing.T) {
	h := withHello(t, `{"extensions":{"hello":true}}`)
	for _, path := range []string{"..%2f..%2fstatus", "last%3Fq=1", "a%20b", "last%2f", "last.json", "%2e%2e"} {
		req := httptest.NewRequest("GET", "http://127.0.0.1:7373/api/ext/hello/"+path, nil)
		req.Header.Set(dashboard.PageHeader, "1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

// The settings may hold a key, and the document of a frame is there for any
// program on this machine. So they are not in it.
func TestFrameHasNoSettings(t *testing.T) {
	h := withHello(t, `{"extensions":{"hello":{"on":true,"greeting":"kept-apart"}}}`)
	rec := ask(h, "GET", "/ext/hello/frame?view=hello", "", dashboard.PageHeader, "")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "kept-apart") {
		t.Errorf("%d, and the settings are in the frame: %v", rec.Code, strings.Contains(rec.Body.String(), "kept-apart"))
	}
}

// A third-party extension does not get more than a few requests at once: each is a program.
func TestExtensionIsBusy(t *testing.T) {
	globalConfig, folder := exttest.Install(t, "../examples/extensions/hello", `{"extensions":{"hello":true}}`)
	if err := os.WriteFile(filepath.Join(folder, "hello.sh"), []byte("#!/bin/sh\nsleep 0.5\necho '{\"status\":200,\"body\":1}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := dashboard.Server{LockRoot: t.TempDir(), GlobalConfig: globalConfig, Extensions: func(host ext.Host) *ext.Set {
		cfg, _ := match.Load(globalConfig, "")
		return ext.Load(cfg, globalConfig, nil, host, ext.Taken{})
	}}.Handler()
	codes := make(chan int, 8)
	for range 8 {
		go func() { codes <- ask(h, "GET", "/api/ext/hello/last", "").Code }()
	}
	count := map[int]int{}
	for range 8 {
		count[<-codes]++
	}
	if count[200] != 4 || count[http.StatusTooManyRequests] != 4 {
		t.Errorf("answers = %v, want 4 that ran and 4 that were refused", count)
	}
	if rec := ask(h, "GET", "/api/ext/hello/last", ""); rec.Code != 200 {
		t.Errorf("afterwards: %d %s", rec.Code, rec.Body)
	}
}
