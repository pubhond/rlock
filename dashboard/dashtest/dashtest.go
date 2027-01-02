// Package dashtest gives tests a dashboard that they are signed in to.
package dashtest

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/dashboard"
)

// SignedIn is the handler of srv for a browser that signed in: every request
// gets the cookie, and the key of the page unless it brings a header of its own.
func SignedIn(t testing.TB, srv dashboard.Server) http.Handler {
	t.Helper()
	if srv.KeyFile == "" {
		srv.KeyFile = filepath.Join(t.TempDir(), dashboard.KeyName)
	}
	key, err := dashboard.Key(srv.KeyFile)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, page := dashboard.Parts(r, key)
		r.AddCookie(cookie)
		if r.Header.Get(dashboard.PageHeader) == "" {
			r.Header.Set(dashboard.PageHeader, page)
		}
		h.ServeHTTP(w, r)
	})
}
