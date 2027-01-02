package dashboard

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/pubhond/rlock/ext"
)

// PageHeader is sent by the dashboard page with every request.
const PageHeader = "X-Rlock-Page"

const (
	extensionLimit = 10 * time.Second
	extensionBody  = 1 << 20
)

// shownExtension is what the page needs to know of an extension with a dashboard part.
type shownExtension struct {
	Name    string      `json:"name"`
	Bundled bool        `json:"bundled"`
	Views   []ext.View  `json:"views"`
	Panels  []ext.Panel `json:"panels"`
}

// extensions are the ones that are on now. The config is read again each time,
// so that a switch applies without a restart.
func (s Server) extensions(host ext.Host) *ext.Set {
	if s.Extensions == nil {
		return &ext.Set{}
	}
	return s.Extensions(host)
}

// listExtensions tells the page which views and panels to add.
func (s Server) listExtensions(host ext.Host) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		shown := []shownExtension{}
		for _, l := range s.extensions(host).Enabled() {
			if d := l.Dashboard; d != nil {
				shown = append(shown, shownExtension{Name: l.Name, Bundled: l.Bundled(), Views: append([]ext.View{}, d.Views...), Panels: append([]ext.Panel{}, d.Panels...)})
			}
		}
		writeJSON(w, shown)
	}
}

// extensionScript is the script of a bundled extension, which runs in the page
// like the page's own. That of a third-party one only ever goes into its frame.
func (s Server) extensionScript(host ext.Host) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		l, ok := s.extensions(host).Find(r.PathValue("name"))
		if !ok || !l.Bundled() || l.Dashboard == nil {
			http.NotFound(w, r)
			return
		}
		script, err := l.File(l.Dashboard.Script)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(script)
	}
}

var (
	extensionPath = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*$`)
	// asking holds, for each third-party extension, the requests that run now.
	asking sync.Map
)

// extensionAtOnce is how many requests of one third-party extension run at once.
const extensionAtOnce = 4

// extensionRequest passes a request of /api/ext/<name>/ to that extension and
// to no other. One that hangs or fails is one failed request.
func (s Server) extensionRequest(host ext.Host) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// A GET passes the check against other websites, and would start the program of
		// an extension. So only the page may ask: it sends a header that another website
		// cannot send without asking first, which is refused here too.
		if site := r.Header.Get("Sec-Fetch-Site"); r.Header.Get(PageHeader) == "" || site != "" && site != "same-origin" {
			http.Error(w, "only the dashboard page may ask an extension", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			http.Error(w, "an extension takes GET and POST", http.StatusMethodNotAllowed)
			return
		}
		l, ok := s.extensions(host).Find(r.PathValue("name"))
		if !ok || l.Dashboard == nil {
			http.NotFound(w, r)
			return
		}
		// The same rule as in the page, for whoever asks without it.
		if !extensionPath.MatchString(r.PathValue("path")) {
			http.Error(w, "a path is words of letters, digits, _ and - with / between them", http.StatusNotFound)
			return
		}
		if !l.Bundled() {
			// Every request starts a program, so only a few run at once.
			room, _ := asking.LoadOrStore(l.Name, make(chan struct{}, extensionAtOnce))
			select {
			case room.(chan struct{}) <- struct{}{}:
				defer func() { <-room.(chan struct{}) }()
			default:
				http.Error(w, fmt.Sprintf("the extension %s is busy with %d requests", l.Name, extensionAtOnce), http.StatusTooManyRequests)
				return
			}
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, extensionBody))
		if err != nil {
			http.Error(w, "the request is too large", http.StatusRequestEntityTooLarge)
			return
		}
		ctx, stop := context.WithTimeout(r.Context(), extensionLimit)
		defer stop()
		answer := serveExtension(ctx, l, ext.Request{Method: r.Method, Path: r.PathValue("path"), Query: r.URL.Query(), ContentType: r.Header.Get("Content-Type"), Body: body})
		switch {
		case ctx.Err() != nil && r.Context().Err() == nil:
			http.Error(w, fmt.Sprintf("the extension %s did not answer in %s", l.Name, extensionLimit), http.StatusGatewayTimeout)
		case answer.Status < 200 || answer.Status > 599:
			http.Error(w, fmt.Sprintf("the extension %s gave no valid answer", l.Name), http.StatusBadGateway)
		case answer.Status >= 400:
			http.Error(w, answer.Error, answer.Status)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(answer.Status)
			w.Write(answer.Body)
		}
	}
}

// serveExtension does not wait longer than ctx for an answer, and turns a panic into one.
func serveExtension(ctx context.Context, l *ext.Loaded, r ext.Request) ext.Response {
	done := make(chan ext.Response, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				slog.Error("extension failed", "name", l.Name, "panic", p)
				done <- ext.Response{Status: http.StatusInternalServerError, Error: fmt.Sprintf("the extension %s failed", l.Name)}
			}
		}()
		done <- l.Ext().Serve(ctx, r)
	}()
	select {
	case answer := <-done:
		return answer
	case <-ctx.Done():
		return ext.Response{Status: http.StatusGatewayTimeout}
	}
}
