package dashboard_test

import (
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

// locked is a dashboard with the example extension and the catalog's kind of
// requests, and its key. Nobody is signed in.
func locked(t *testing.T, config string) (http.Handler, string, string) {
	t.Helper()
	globalConfig, _ := exttest.Install(t, "../examples/extensions/hello", config)
	file := dashboard.KeyFile(globalConfig)
	key, err := dashboard.Key(file)
	if err != nil {
		t.Fatal(err)
	}
	return dashboard.Server{LockRoot: t.TempDir(), GlobalConfig: globalConfig, Extensions: func(h ext.Host) *ext.Set {
		cfg, _ := match.Load(globalConfig, "")
		return ext.Load(cfg, globalConfig, []ext.Bundled{brokenOne}, h, ext.Taken{})
	}}.Handler(), key, file
}

type visit struct {
	method, path, body string
	cookie, page       bool
	headers            []string
}

func (v visit) at(h http.Handler, key string) *httptest.ResponseRecorder {
	if v.method == "" {
		v.method = "GET"
	}
	req := httptest.NewRequest(v.method, "http://127.0.0.1:7373"+v.path, strings.NewReader(v.body))
	if v.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	cookie, page := dashboard.Parts(req, key)
	if v.cookie {
		req.AddCookie(cookie)
	}
	if v.page {
		req.Header.Set(dashboard.PageHeader, page)
	}
	for i := 0; i+1 < len(v.headers); i += 2 {
		req.Header.Set(v.headers[i], v.headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// everyRoute turns the patterns of the dashboard into requests.
func everyRoute(t *testing.T) []visit {
	t.Helper()
	var all []visit
	for _, pattern := range dashboard.Patterns() {
		method, path, found := strings.Cut(pattern, " ")
		methods := []string{method}
		if !found {
			path, methods = pattern, []string{"GET", "POST", "PUT", "DELETE", "HEAD", "OPTIONS"}
		}
		path = strings.NewReplacer("{$}", "", "{name}", "hello", "{path...}", "last").Replace(path)
		if strings.ContainsAny(path, "{}") {
			t.Fatalf("the test does not know how to ask for %s", pattern)
		}
		if strings.HasSuffix(path, "/frame") {
			path += "?view=hello"
		}
		for _, m := range methods {
			all = append(all, visit{method: m, path: path})
		}
	}
	if len(all) < 15 {
		t.Fatalf("only %d routes", len(all))
	}
	// And what is no route at all: the login stands before the answer that there is none.
	for _, path := range []string{"/api", "/api/", "/api/nothing", "/ext/hello/ui.css", "/favicon.ico", "//api/runs", "/login/more", "/.git/config", "/API/runs"} {
		all = append(all, visit{path: path}, visit{method: "POST", path: path, body: "{}"})
	}
	return all
}

// Without the login nothing is answered, whatever the route, and nothing of the user is in the refusal.
func TestNothingWithoutTheLogin(t *testing.T) {
	h, key, _ := locked(t, `{"extensions":{"hello":{"on":true,"greeting":"kept-apart"},"broken":true}}`)
	for _, v := range everyRoute(t) {
		for name, who := range map[string]visit{
			"nobody":               {},
			"only the page key":    {page: true},
			"a cookie of any kind": {headers: []string{"Cookie", "rlock_7373=1; rlock=1; session=1"}},
			"a wrong page key":     {cookie: true, headers: []string{dashboard.PageHeader, "1"}},
		} {
			v.cookie, v.page, v.headers = who.cookie, who.page, who.headers
			rec := v.at(h, key)
			static := v.method == "GET" && (v.path == "/" || strings.HasSuffix(v.path, "/script.js") || strings.Contains(v.path, "/frame?"))
			switch {
			case name == "a wrong page key" && static:
				// These hold nothing of the user, and a browser loads them without a header.
				if rec.Code != 200 && rec.Code != 404 {
					t.Errorf("%s %s with the cookie: %d", v.method, v.path, rec.Code)
				}
				continue
			case v.method == "GET" && v.path == "/" && rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "/login":
			case rec.Code == http.StatusUnauthorized && rec.Header().Get(dashboard.LoginHeader) != "":
			default:
				t.Errorf("%s %s as %s: %d %s", v.method, v.path, name, rec.Code, rec.Body)
			}
			if body := rec.Body.String(); strings.Contains(body, "kept-apart") || strings.Contains(body, key) || len(body) > 300 {
				t.Errorf("%s %s as %s says too much: %s", v.method, v.path, name, body)
			}
			if rec.Header().Get("Set-Cookie") != "" {
				t.Errorf("%s %s as %s sets a cookie", v.method, v.path, name)
			}
		}
	}
}

// Signed in, the same routes answer.
func TestEveryRouteWithTheLogin(t *testing.T) {
	h, key, _ := locked(t, `{"extensions":{"hello":true,"broken":true}}`)
	for _, v := range everyRoute(t) {
		v.cookie, v.page = true, true
		if rec := v.at(h, key); rec.Code == http.StatusUnauthorized || rec.Code == http.StatusSeeOther {
			t.Errorf("%s %s: %d %s", v.method, v.path, rec.Code, rec.Body)
		}
	}
}

func TestSignIn(t *testing.T) {
	h, key, _ := locked(t, `{}`)
	page := visit{path: "/login"}.at(h, key)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "rlock dashboard link") || !strings.Contains(page.Header().Get("Content-Security-Policy"), "script-src 'sha256-") || strings.Contains(page.Body.String(), key) {
		t.Fatalf("the page of the login: %d %v", page.Code, page.Header())
	}
	for name, tc := range map[string]struct {
		v    visit
		want int
	}{
		"a wrong key":               {visit{method: "POST", path: "/login", body: `{"key":"` + strings.Repeat("a", 43) + `"}`}, 401},
		"no key":                    {visit{method: "POST", path: "/login", body: `{}`}, 401},
		"the cookie as the key":     {visit{method: "POST", path: "/login", body: `{"key":"` + cookieOf(t, key) + `"}`}, 401},
		"a form":                    {visit{method: "POST", path: "/login", body: "key=" + key, headers: []string{"Content-Type", "application/x-www-form-urlencoded"}}, 415},
		"text that a form can send": {visit{method: "POST", path: "/login", body: `{"key":"` + key + `"}`, headers: []string{"Content-Type", "text/plain"}}, 415},
		"another website":           {visit{method: "POST", path: "/login", body: `{"key":"` + key + `"}`, headers: []string{"Origin", "https://other.example", "Sec-Fetch-Site", "cross-site"}}, 403},
		"another host name":         {visit{method: "POST", path: "/login", body: `{"key":"` + key + `"}`, headers: []string{"Host", "other.example"}}, 403},
		"the key in the address":    {visit{method: "GET", path: "/?key=" + key}, 303},
		"PUT":                       {visit{method: "PUT", path: "/login", body: `{"key":"` + key + `"}`}, 405},
	} {
		rec := tc.v.at(h, key)
		if name == "another host name" {
			req := httptest.NewRequest("POST", "http://other.example/login", strings.NewReader(tc.v.body))
			req.Header.Set("Content-Type", "application/json")
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, req)
		}
		if rec.Code != tc.want || rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s: %d %s, cookie %q", name, rec.Code, rec.Body, rec.Header().Get("Set-Cookie"))
		}
	}

	rec := visit{method: "POST", path: "/login", body: `{"key":"` + key + `"}`, headers: []string{"Origin", "http://127.0.0.1:7373", "Sec-Fetch-Site", "same-origin"}}.at(h, key)
	if rec.Code != 200 {
		t.Fatalf("the right key: %d %s", rec.Code, rec.Body)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %v", cookies)
	}
	c := cookies[0]
	if c.Name != "rlock_7373" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || c.MaxAge < 300*24*3600 {
		t.Errorf("cookie = %+v", c)
	}
	var got struct{ Page string }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Page) != 64 {
		t.Fatalf("answer = %s", rec.Body)
	}
	// What the browser keeps is not the key, and one part is not the other.
	if c.Value == key || got.Page == key || c.Value == got.Page || strings.Contains(rec.Body.String(), key) {
		t.Error("the browser is given the key itself, or the same value twice")
	}
	req := httptest.NewRequest("GET", "http://127.0.0.1:7373/api/status", nil)
	req.AddCookie(c)
	req.Header.Set(dashboard.PageHeader, got.Page)
	status := httptest.NewRecorder()
	h.ServeHTTP(status, req)
	if status.Code != 200 {
		t.Errorf("signed in: %d %s", status.Code, status.Body)
	}
	// The two parts do not stand in for each other.
	req = httptest.NewRequest("GET", "http://127.0.0.1:7373/api/status", nil)
	req.AddCookie(&http.Cookie{Name: c.Name, Value: got.Page})
	req.Header.Set(dashboard.PageHeader, c.Value)
	status = httptest.NewRecorder()
	h.ServeHTTP(status, req)
	if status.Code != 401 {
		t.Errorf("the parts the wrong way round: %d", status.Code)
	}
}

func cookieOf(t *testing.T, key string) string {
	t.Helper()
	c, _ := dashboard.Parts(httptest.NewRequest("GET", "http://127.0.0.1:7373/", nil), key)
	return c.Value
}

// A browser keeps the cookies of all ports of a host together. The name says
// which port a cookie is for, and a cookie is not enough to read anything.
func TestCookieOfAnotherPort(t *testing.T) {
	h, key, _ := locked(t, `{}`)
	for host, want := range map[string]string{"127.0.0.1:7373": "rlock_7373", "127.0.0.1:7374": "rlock_7374", "localhost": "rlock_80", "[::1]:7373": "rlock_7373", "r.lock:17373": "rlock_17373"} {
		req := httptest.NewRequest("GET", "http://"+host+"/", nil)
		if c, _ := dashboard.Parts(req, key); c.Name != want {
			t.Errorf("%s: cookie %s, want %s", host, c.Name, want)
		}
	}
	// The cookie of the dashboard on 7373 is sent to the one on 7374 as well. It does not know the name.
	req := httptest.NewRequest("GET", "http://127.0.0.1:7374/", nil)
	req.AddCookie(&http.Cookie{Name: "rlock_7373", Value: cookieOf(t, key)})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("the cookie of another port: %d", rec.Code)
	}
	// Another server on this host that was sent the cookie has no page key: it gets the empty page and no data.
	for _, path := range []string{"/api/runs", "/api/status", "/api/extensions", "/api/ext/hello/last"} {
		if rec := (visit{path: path, cookie: true}).at(h, key); rec.Code != 401 {
			t.Errorf("%s with the cookie only: %d", path, rec.Code)
		}
	}
	if rec := (visit{method: "POST", path: "/api/ext/hello/greet", body: `{"name":"x"}`, cookie: true}).at(h, key); rec.Code != 401 {
		t.Errorf("a change with the cookie only: %d", rec.Code)
	}
}

// A new key signs every browser out, without a restart.
func TestNewKeySignsOut(t *testing.T) {
	h, key, file := locked(t, `{}`)
	in := visit{path: "/api/status", cookie: true, page: true}
	if rec := in.at(h, key); rec.Code != 200 {
		t.Fatalf("signed in: %d", rec.Code)
	}
	fresh, err := dashboard.NewKey(file)
	if err != nil || fresh == key {
		t.Fatalf("NewKey = %q, %v", fresh, err)
	}
	if rec := in.at(h, key); rec.Code != 401 {
		t.Errorf("with the old key: %d", rec.Code)
	}
	if rec := in.at(h, fresh); rec.Code != 200 {
		t.Errorf("with the new key: %d", rec.Code)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the key file: %v, %v", info.Mode(), err)
	}
	if left, _ := filepath.Glob(file + ".*"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A key that others can read, or that is gone, lets nobody in, and the answer says what to do.
func TestKeyThatCannotBeUsed(t *testing.T) {
	for name, tc := range map[string]struct {
		spoil func(t *testing.T, file string)
		want  string
	}{
		"open to others": {func(t *testing.T, file string) { os.Chmod(file, 0o644) }, "can be read by others"},
		"gone":           {func(t *testing.T, file string) { os.Remove(file) }, "no such file"},
		"empty":          {func(t *testing.T, file string) { os.WriteFile(file, nil, 0o600) }, "holds no key"},
		"a link": {func(t *testing.T, file string) {
			os.Rename(file, file+".real")
			os.Symlink(file+".real", file)
		}, "not a plain file"},
	} {
		t.Run(name, func(t *testing.T) {
			h, key, file := locked(t, `{}`)
			tc.spoil(t, file)
			// The refusal names the command, and not the folder: whoever is refused need not learn it.
			if rec := (visit{path: "/api/status", cookie: true, page: true}).at(h, key); rec.Code != 401 || !strings.Contains(rec.Body.String(), "rlock dashboard link") || strings.Contains(rec.Body.String(), filepath.Dir(file)) {
				t.Errorf("signed in before: %d %s", rec.Code, rec.Body)
			}
			// The user is told what is wrong where they look for it.
			if _, err := dashboard.ReadKey(file); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReadKey = %v, want %q", err, tc.want)
			}
			if rec := (visit{method: "POST", path: "/login", body: `{"key":"` + key + `"}`}).at(h, key); rec.Code != 401 || rec.Header().Get("Set-Cookie") != "" {
				t.Errorf("signing in: %d %s", rec.Code, rec.Body)
			}
			if rec := (visit{method: "POST", path: "/login", body: `{"key":""}`}).at(h, key); rec.Code != 401 {
				t.Errorf("signing in with nothing: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// The one setting switches the login off. The older checks stay.
func TestLoginSwitchedOff(t *testing.T) {
	h, key, _ := locked(t, `{"dashboard_login":false,"extensions":{"hello":true}}`)
	if rec := (visit{path: "/api/status"}).at(h, key); rec.Code != 200 {
		t.Errorf("status: %d %s", rec.Code, rec.Body)
	}
	if rec := (visit{path: "/api/ext/hello/last"}).at(h, key); rec.Code != 403 {
		t.Errorf("an extension without the header of the page: %d", rec.Code)
	}
	if rec := (visit{path: "/api/ext/hello/last", headers: []string{dashboard.PageHeader, "1"}}).at(h, key); rec.Code != 200 {
		t.Errorf("an extension with it: %d %s", rec.Code, rec.Body)
	}
	if rec := (visit{path: "/api/ext/hello/last", headers: []string{dashboard.PageHeader, "1", "Sec-Fetch-Site", "cross-site"}}).at(h, key); rec.Code != 403 {
		t.Errorf("another website: %d", rec.Code)
	}
}

// With the login on, the older checks still stand before and behind it.
func TestOlderChecksStayWithTheLogin(t *testing.T) {
	h, key, _ := locked(t, `{"extensions":{"hello":true}}`)
	in := func(v visit) visit { v.cookie, v.page = true, true; return v }
	for name, tc := range map[string]struct {
		v    visit
		want int
	}{
		"a changing request of another website": {in(visit{method: "POST", path: "/api/ext/hello/greet", body: `{"name":"x"}`, headers: []string{"Origin", "https://other.example", "Sec-Fetch-Site", "cross-site"}}), 403},
		"a reading request of another website":  {in(visit{path: "/api/ext/hello/last", headers: []string{"Sec-Fetch-Site", "cross-site"}}), 403},
		"another site of this machine":          {in(visit{path: "/api/ext/hello/last", headers: []string{"Sec-Fetch-Site", "same-site"}}), 403},
		"the page":                              {in(visit{path: "/api/ext/hello/last", headers: []string{"Sec-Fetch-Site", "same-origin"}}), 200},
	} {
		if rec := tc.v.at(h, key); rec.Code != tc.want {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	req := httptest.NewRequest("GET", "http://other.example/api/status", nil)
	cookie, page := dashboard.Parts(req, key)
	req.AddCookie(cookie)
	req.Header.Set(dashboard.PageHeader, page)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Errorf("another host name: %d", rec.Code)
	}
}

// No other page may show the dashboard in a frame, and the page of the login in none at all.
func TestPagesCannotBeFramed(t *testing.T) {
	h, key, _ := locked(t, `{}`)
	rec := visit{path: "/", cookie: true}.at(h, key)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'self'") || rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Errorf("the dashboard: %d %v", rec.Code, rec.Header())
	}
	rec = visit{path: "/login"}.at(h, key)
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("the login: %v", rec.Header())
	}
}

// An extension that answers 401 is not the login: the page must be able to tell the two apart.
func TestRefusalOfAnExtensionIsNotTheLogin(t *testing.T) {
	globalConfig, folder := exttest.Install(t, "../examples/extensions/hello", `{"extensions":{"hello":true}}`)
	if err := os.WriteFile(filepath.Join(folder, "hello.sh"), []byte("#!/bin/sh\necho '{\"status\":401,\"error\":\"go away\"}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	key, err := dashboard.Key(dashboard.KeyFile(globalConfig))
	if err != nil {
		t.Fatal(err)
	}
	h := dashboard.Server{LockRoot: t.TempDir(), GlobalConfig: globalConfig, Extensions: func(host ext.Host) *ext.Set {
		cfg, _ := match.Load(globalConfig, "")
		return ext.Load(cfg, globalConfig, nil, host, ext.Taken{})
	}}.Handler()
	rec := visit{path: "/api/ext/hello/last", cookie: true, page: true}.at(h, key)
	if rec.Code != 401 || rec.Header().Get(dashboard.LoginHeader) != "" || !strings.Contains(rec.Body.String(), "go away") {
		t.Errorf("the extension: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

// Behind a proxy that adds TLS the cookie is for TLS only.
func TestCookieBehindTLS(t *testing.T) {
	h, key, _ := locked(t, `{}`)
	for proto, want := range map[string]bool{"https": true, "http": false, "": false} {
		rec := visit{method: "POST", path: "/login", body: `{"key":"` + key + `"}`, headers: []string{"X-Forwarded-Proto", proto}}.at(h, key)
		if cookies := rec.Result().Cookies(); len(cookies) != 1 || cookies[0].Secure != want {
			t.Errorf("X-Forwarded-Proto %q: %v", proto, cookies)
		}
	}
}

// Two that start at once and find no key end up with the same one.
func TestKeyIsMadeOnce(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sub", dashboard.KeyName)
	keys := make(chan string, 16)
	for range 16 {
		go func() {
			key, err := dashboard.Key(file)
			if err != nil {
				t.Error(err)
			}
			keys <- key
		}()
	}
	first := <-keys
	for range 15 {
		if key := <-keys; key != first {
			t.Fatalf("two keys: %q and %q", first, key)
		}
	}
	if saved, err := dashboard.ReadKey(file); err != nil || saved != first {
		t.Errorf("the file holds %q, %v", saved, err)
	}
	if left, _ := filepath.Glob(file + ".*"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
