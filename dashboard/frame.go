package dashboard

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/pubhond/rlock/ext"
)

//go:embed frame.js
var frameScript string

// framePolicy lets the page of a third-party extension run its own script and
// nothing else: no request, no picture or frame from anywhere, no form. With
// sandbox it has an origin of its own, also when its address is opened directly.
const framePolicy = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"

// frameStyle gives a frame the colours and the type of the dashboard.
var frameStyle = colours(string(indexHTML)) + `
*, *::before, *::after { box-sizing: border-box; }
html { color-scheme: light dark; }
body { margin: 0; background: var(--ground); color: var(--ink); font: 400 0.875rem/1.45 "Avenir Next", system-ui, sans-serif; font-variant-numeric: tabular-nums; accent-color: var(--focus); }
h1, h2, h3, p, ul, ol { margin: 0; }
h2 { font-size: 1.25rem; line-height: 1.25; font-weight: 600; }
button, input, select { font: inherit; color: inherit; }
`

// colours are the variables of the dashboard page, for light and dark.
func colours(page string) string {
	from := strings.Index(page, ":root {")
	dark := strings.Index(page, "@media (prefers-color-scheme: dark)")
	if from < 0 || dark < from {
		return ""
	}
	end := strings.Index(page[dark:], "\n      }\n")
	if end < 0 {
		return ""
	}
	return page[from : dark+end+len("\n      }\n")]
}

// pagePolicy is sent with the dashboard page. A frame on it may only ever show
// a page of an extension, so one cannot send itself to another website. And
// no other page may show the dashboard in a frame: a server on another port of
// this host could else lay something over it and borrow the clicks of the user.
func pagePolicy(r *http.Request) string {
	return frames(r) + "; frame-ancestors 'self'"
}

func frames(r *http.Request) string {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		host, port = r.Host, ""
	}
	if _, err := strconv.ParseUint(port, 10, 16); port != "" && err != nil || strings.ContainsAny(host, " ;,'\"") || host == "" {
		return "frame-src 'none'"
	}
	if strings.Contains(host, ":") {
		// A policy cannot name an IPv6 address, so there it is the whole dashboard.
		return "frame-src 'self'"
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return "frame-src " + scheme + "://" + r.Host + "/ext/"
}

// inline keeps text from ending the element that it is put into.
var inline = strings.NewReplacer("</", `<\/`, "<!--", `<\!--`)

// extensionFrame is the page of one view or panel of a third-party extension.
// rlock makes it: the script and style of the extension are put inside, so
// that the frame needs to load nothing.
func (s Server) extensionFrame(host ext.Host) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		l, ok := s.extensions(host).Find(r.PathValue("name"))
		if !ok || l.Bundled() || l.Dashboard == nil {
			http.NotFound(w, r)
			return
		}
		kind, id := "view", r.URL.Query().Get("view")
		known := false
		for _, v := range l.Dashboard.Views {
			known = known || v.ID == id
		}
		if !known {
			kind, id = "panel", r.URL.Query().Get("panel")
			for _, p := range l.Dashboard.Panels {
				known = known || p.ID == id
			}
		}
		if !known {
			http.NotFound(w, r)
			return
		}
		script, err := l.File(l.Dashboard.Script)
		var style []byte
		if err == nil && l.Dashboard.Style != "" {
			style, err = l.File(l.Dashboard.Style)
		}
		if err != nil {
			http.Error(w, "the files of the extension could not be read", http.StatusInternalServerError)
			return
		}
		// The settings are not given to the page: they may hold a key, and this document
		// needs only the cookie of the login. The backend has them.
		// json.Marshal writes < and > as escapes, so this cannot end the script.
		frame, err := json.Marshal(map[string]any{"name": l.Name, "kind": kind, "id": id})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		var page bytes.Buffer
		page.WriteString("<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>")
		page.WriteString(l.Name)
		page.WriteString("</title>\n<style>")
		page.WriteString(inline.Replace(frameStyle))
		page.WriteString("</style>\n<style>")
		page.WriteString(inline.Replace(string(style)))
		page.WriteString("</style></head>\n<body><div id=\"root\"></div>\n<script>const FRAME = ")
		page.Write(frame)
		page.WriteString(";\n")
		page.WriteString(frameScript)
		page.WriteString("</script>\n<script>")
		page.WriteString(inline.Replace(string(script)))
		page.WriteString("</script></body></html>\n")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", framePolicy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(page.Bytes())
	}
}
