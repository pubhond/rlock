package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
)

// catalogEntry is one catalog entry with the hosts where a dataset of that
// name is available.
type catalogEntry struct {
	Entry
	Available []string `json:"available"` // hosts where it is ready
	Places    []place  `json:"places"`
	State     string   `json:"state"`
	Summary   string   `json:"summary"`
}

// What the tests put in the place of the real thing.
var (
	storeDir = DefaultDir
	now      = time.Now
	approve  = approveRequest
)

// Serve answers the requests of the Catalog and Configure pages.
func (e extension) Serve(ctx context.Context, r ext.Request) ext.Response {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /entries", e.listEntries)
	mux.HandleFunc("POST /entries", addEntry)
	mux.HandleFunc("POST /approve", e.approveEntry)
	mux.HandleFunc("GET /providers", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, Providers()) })
	mux.HandleFunc("GET /config", e.configPanel)
	mux.HandleFunc("POST /token", setToken)
	return ext.Handle(ctx, mux, r)
}

func writeJSON(w http.ResponseWriter, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Write(body)
}

// library is what the dashboard knows of the hosts, and nothing outside it.
func (e extension) library(ctx context.Context) remote.LibraryReport {
	if e.host.Library == nil {
		return remote.LibraryReport{}
	}
	return e.host.Library(ctx)
}

// listEntries lists every stored entry and whatever the hosts have or were
// asked for, each with how far it is on every host. It only contacts hosts
// when datasets are switched on.
func (e extension) listEntries(w http.ResponseWriter, r *http.Request) {
	out := struct {
		Entries           []catalogEntry            `json:"entries"`
		Hosts             []remote.HostAvailability `json:"hosts"`
		Error             string                    `json:"error"`
		ReadError         string                    `json:"readError,omitempty"`
		AvailabilityError string                    `json:"availabilityError,omitempty"`
	}{Entries: []catalogEntry{}, Hosts: []remote.HostAvailability{}}
	entries, err := (Store{Dir: storeDir()}).List()
	switch {
	case err == nil || errors.Is(err, os.ErrNotExist):
		// The store is empty or fully readable.
	case entries == nil:
		// The store directory itself could not be read.
		out.Error = err.Error()
		writeJSON(w, out)
		return
	default:
		// One or more entries failed to decode. Serve the good ones and
		// report the rest, so one corrupt file does not hide the catalog.
		out.ReadError = err.Error()
	}
	var report remote.LibraryReport
	// A broken config leaves the hosts out, and rlock run reports it.
	if cfg, _ := match.Load(e.host.GlobalConfig, ""); remote.Features(cfg).Datasets {
		report = e.library(context.WithoutCancel(r.Context()))
	}
	if report.Hosts != nil {
		out.Hosts = report.Hosts
	}
	if report.Error != "" {
		out.AvailabilityError = report.Error
	}
	out.Entries = rows(entries, report.Hosts)
	writeJSON(w, out)
}

// addEntry describes a reference through its provider and stores the entry.
func addEntry(w http.ResponseWriter, r *http.Request) {
	if !requireJSON(w, r) {
		return
	}
	var req Request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	entry, err := Describe(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	entry.Added = now()
	switch err := (Store{Dir: storeDir()}).Add(entry); {
	case errors.Is(err, ErrTaken):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, entry)
}

// configPanel describes the hosts, providers and whether a HuggingFace token
// is set, so the Configure view can show them.
func (e extension) configPanel(w http.ResponseWriter, r *http.Request) {
	out := struct {
		Hosts       []string `json:"hosts"`
		Providers   []string `json:"providers"`
		TokenSet    bool     `json:"tokenSet"`
		TokenSource string   `json:"tokenSource"`
	}{Hosts: []string{}, Providers: []string{}}
	if e.host.GlobalConfig != "" {
		if got, err := remote.Hosts(filepath.Join(filepath.Dir(e.host.GlobalConfig), "remote.json")); err == nil {
			out.Hosts = got
		}
	}
	token, _ := Token("huggingface")
	out.TokenSet = token != ""
	switch {
	case os.Getenv("RLOCK_HF_TOKEN") != "" || os.Getenv("HF_TOKEN") != "":
		out.TokenSource = "env"
	case token != "":
		out.TokenSource = "file"
	}
	out.Providers = Providers()
	writeJSON(w, out)
}

// setToken stores a provider token, and never echoes it back.
func setToken(w http.ResponseWriter, r *http.Request) {
	if !requireJSON(w, r) {
		return
	}
	var req struct {
		Provider string `json:"provider"`
		Token    string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if req.Provider == "" {
		http.Error(w, "a provider is needed", http.StatusBadRequest)
		return
	}
	if err := SetToken(req.Provider, req.Token); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// approveEntry passes an approval on to the queue of a host. It only works
// for a request that waits for one.
func (e extension) approveEntry(w http.ResponseWriter, r *http.Request) {
	if !requireJSON(w, r) {
		return
	}
	var req struct {
		Name string `json:"name"`
		Host string `json:"host"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	waits := slices.ContainsFunc(e.library(r.Context()).Hosts, func(h remote.HostAvailability) bool {
		return h.Host == req.Host && slices.ContainsFunc(h.Requests, func(q remote.Request) bool {
			return q.Name == req.Name && q.State == remote.RequestApproval
		})
	})
	if !waits {
		http.Error(w, "nothing with this name waits for approval there", http.StatusConflict)
		return
	}
	if err := approve(r.Context(), req.Host, req.Name); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if e.host.Forget != nil {
		e.host.Forget()
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// requireJSON rejects a POST whose Content-Type is not application/json.
func requireJSON(w http.ResponseWriter, r *http.Request) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return false
	}
	return true
}
