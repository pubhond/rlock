package dashboard

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pubhond/rlock/catalog"
	"github.com/pubhond/rlock/ec2"
	"github.com/pubhond/rlock/fastlane"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
)

const (
	DefaultAddr = "127.0.0.1:7373"
	Hostname    = "r.lock"
)

//go:embed index.html
var indexHTML []byte

type Run struct {
	history.Run
	Kind      string `json:"kind"`
	Directory string `json:"directory"`
	Log       string `json:"log,omitempty"`
}

type Advice struct {
	Project string `json:"project"`
	Command string `json:"command"`
	fastlane.Verdict
}

// catalogEntry is one catalog entry with the hosts where a dataset of that
// name is available.
type catalogEntry struct {
	catalog.Entry
	Available []string `json:"available"` // hosts where it is ready
	Places    []place  `json:"places"`
	State     string   `json:"state"`
	Summary   string   `json:"summary"`
}

type Server struct {
	Store        history.Store
	LockRoot     string
	GlobalConfig string
	CatalogDir   string
	Now          func() time.Time
	// Approve lets a waiting catalog request on a host go ahead.
	Approve func(ctx context.Context, host, name string) error
}

func (s Server) Handler() http.Handler {
	s.Store.Cache = &history.Cache{}
	library, forget := s.library()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /api/runs", s.runs)
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/worker", s.workerStatus())
	mux.HandleFunc("GET /api/datasets", s.datasets(library))
	mux.HandleFunc("GET /api/ec2", s.ec2Status())
	mux.HandleFunc("GET /api/advice", s.advice)
	mux.HandleFunc("GET /api/waiting", s.waiting)
	mux.HandleFunc("GET /api/hours", s.hours)
	mux.HandleFunc("GET /api/features", s.features)
	mux.HandleFunc("GET /api/catalog", s.catalog(library))
	mux.HandleFunc("GET /api/providers", s.providers)
	mux.HandleFunc("POST /api/catalog", s.addCatalog)
	mux.HandleFunc("POST /api/catalog/approve", s.approve(library, forget))
	mux.HandleFunc("GET /api/config", s.configPanel)
	mux.HandleFunc("POST /api/config/token", s.setToken)
	return localOnly(http.NewCrossOriginProtection().Handler(mux), s.config().DashboardHosts)
}

func (s Server) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(indexHTML)
}

func (s Server) runs(w http.ResponseWriter, r *http.Request) {
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			http.Error(w, "days must be a positive integer", http.StatusBadRequest)
			return
		}
		days = n
	}
	var window time.Duration
	if v := r.URL.Query().Get("ended_within"); v != "" {
		var err error
		if window, err = time.ParseDuration(v); err != nil || window <= 0 {
			http.Error(w, "ended_within must be a duration above 0, such as 90m", http.StatusBadRequest)
			return
		}
	}
	got, ok := s.history(w, r, s.now().Add(-time.Duration(days)*24*time.Hour))
	if !ok {
		return
	}
	if window > 0 {
		oldest := s.now().Add(-window)
		got = slices.DeleteFunc(got, func(run history.Run) bool { return ended(run).Before(oldest) })
	}
	out := make([]Run, len(got))
	kinds := map[string]string{}
	for i, run := range got {
		if len(run.Steps) == 0 {
			run.Steps = match.StepKinds(run.Command)
		}
		k, ok := kinds[run.Command]
		if !ok {
			k = match.Kind(run.Command)
			kinds[run.Command] = k
		}
		if run.Script != "" && len(run.Steps) > 0 {
			k = strings.Join(run.Steps, " + ")
		}
		out[i] = Run{Run: run, Kind: k, Directory: runDirectory(run), Log: savedLog(run)}
	}
	writeJSON(w, out)
}

func projectRoot(r history.Run) string {
	name := cmp.Or(r.Worktree, r.Project)
	for dir := r.Cwd; dir != "" && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == name {
			return dir
		}
	}
	return ""
}

func runDirectory(r history.Run) string {
	if root := projectRoot(r); root != "" {
		if rel, err := filepath.Rel(root, r.Cwd); err == nil {
			return rel
		}
	}
	return r.Cwd
}

func savedLog(r history.Run) string {
	root := projectRoot(r)
	if r.JobID == "" || r.Outcome == history.OK || root == "" {
		return ""
	}
	path := filepath.Join(root, ".rlock-artifacts", r.JobID, "run.log")
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

func (s Server) advice(w http.ResponseWriter, r *http.Request) {
	runs, ok := s.history(w, r, s.now().Add(-history.Retention))
	if !ok {
		return
	}
	type key struct{ project, command string }
	cwds := map[key]string{}
	var order []key
	for i := range runs {
		run := &runs[i]
		if run.Host != "" {
			continue
		}
		k := key{run.Project, run.Command}
		if _, ok := cwds[k]; !ok {
			order = append(order, k)
		}
		cwds[k] = run.Cwd
	}
	indexes := map[string]fastlane.Index{}
	lanes := map[string]fastlane.Lane{}
	files := projectFiles{}
	out := make([]Advice, 0, len(order))
	for _, k := range order {
		file := files.find(cwds[k])
		lane, ok := lanes[file]
		if !ok {
			dir := ""
			if file != "" {
				dir = filepath.Dir(file)
			}
			cfg, _ := match.Load(s.GlobalConfig, dir)
			isolated := strings.Join(cfg.Isolated, "\n")
			index, ok := indexes[isolated]
			if !ok {
				index = fastlane.NewIndex(runs, cfg.Isolated)
				indexes[isolated] = index
			}
			lane = fastlane.NewLane(cfg, index, fastlane.RulesFor(cfg))
			lanes[file] = lane
		}
		out = append(out, Advice{Project: k.project, Command: k.command, Verdict: lane.Decide(k.project, k.command)})
	}
	writeJSON(w, out)
}

type projectFiles map[string]string

func (f projectFiles) find(dir string) string {
	if dir == "" {
		return ""
	}
	if found, ok := f[dir]; ok {
		return found
	}
	found := filepath.Join(dir, match.ProjectFile)
	if _, err := os.Stat(found); err != nil {
		found = ""
		if parent := filepath.Dir(dir); parent != dir {
			found = f.find(parent)
		}
	}
	f[dir] = found
	return found
}

func (s Server) waiting(w http.ResponseWriter, r *http.Request) {
	var since time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		var err error
		if since, err = time.Parse(time.RFC3339, v); err != nil {
			http.Error(w, "since must be a time such as 2026-12-24T00:00:00Z", http.StatusBadRequest)
			return
		}
	}
	if runs, ok := s.history(w, r, s.now().Add(-history.Retention)); ok {
		selected := chosen(r.URL.Query())
		writeJSON(w, Waits(runs, func(run history.Run) bool { return !run.Start.Before(since) && selected(run) }))
	}
}

func (s Server) hours(w http.ResponseWriter, r *http.Request) {
	if runs, ok := s.history(w, r, s.now().Add(-history.Retention)); ok {
		writeJSON(w, Hours(runs, chosen(r.URL.Query()), s.now()))
	}
}

func (s Server) history(w http.ResponseWriter, r *http.Request, since time.Time) ([]history.Run, bool) {
	runs, err := s.Store.Since(since)
	if err != nil {
		slog.ErrorContext(r.Context(), "read history", "err", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return nil, false
	}
	if s.GlobalConfig != "" && s.Store.Dir != "" && r.URL.Path != "/api/advice" {
		if c, err := ec2.Load(s.GlobalConfig); err == nil {
			remoteRuns, err := s.workerHistory(c).Since(since)
			if err != nil {
				slog.ErrorContext(r.Context(), "read EC2 dashboard history", "err", err)
			} else if len(remoteRuns) > 0 {
				moved := map[string]bool{}
				for _, run := range runs {
					if run.Host == "EC2" {
						moved[run.JobID] = true
					}
				}
				for _, run := range remoteRuns {
					if !moved[run.JobID] {
						runs = append(runs, run)
					}
				}
				slices.SortStableFunc(runs, func(a, b history.Run) int { return a.Start.Compare(b.Start) })
			}
		}
	}
	return runs, true
}

func (s Server) status(w http.ResponseWriter, r *http.Request) {
	if runtime.GOOS == "darwin" {
		w.Header().Set("X-Rlock-Local", "Mac")
	}
	states, err := lock.List(s.LockRoot)
	if err != nil {
		slog.ErrorContext(r.Context(), "read lock state", "err", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if states == nil {
		states = []lock.State{}
	}
	writeJSON(w, remote.Features(s.config()).Shown(states))
}

func (s Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func URL(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}
	ips, err := net.LookupHost(Hostname)
	if err == nil && slices.Contains(ips, "127.0.0.1") {
		return "http://" + net.JoinHostPort(Hostname, port)
	}
	return "http://" + addr
}

// config is the global config, read again each time so that a switch applies without a restart.
func (s Server) config() match.Config {
	// A broken config leaves the optional parts off, and rlock run reports it.
	cfg, _ := match.Load(s.GlobalConfig, "")
	return cfg
}

// localOnly refuses requests for other host names than this machine's and those under "dashboard_hosts".
func localOnly(next http.Handler, more []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		switch name := strings.Trim(host, "[]"); {
		case slices.Contains([]string{"localhost", "127.0.0.1", "::1", Hostname}, name), slices.Contains(more, name):
			next.ServeHTTP(w, r)
		default:
			http.Error(w, "forbidden host", http.StatusForbidden)
		}
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Write(body)
}

func (s Server) workerStatus() http.HandlerFunc {
	var mu sync.Mutex
	var next time.Time
	var worker remote.WorkerStatus
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if s.GlobalConfig != "" && !s.now().Before(next) {
			var err error
			worker, err = remote.Status(context.WithoutCancel(r.Context()), filepath.Join(filepath.Dir(s.GlobalConfig), "remote.json"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				worker.Offline = true
			}
			next = s.now().Add(2 * time.Second)
		}
		writeJSON(w, worker)
	}
}

// library asks remote.ReadLibrary at most once a minute, because the answer
// measures folders on the PC. The datasets view and the catalog's per-host
// availability share this one cache. forget makes the next call ask again.
func (s Server) library() (read func(context.Context) remote.LibraryReport, forget func()) {
	var mu sync.Mutex
	var next time.Time
	var report remote.LibraryReport
	forget = func() {
		mu.Lock()
		defer mu.Unlock()
		next = time.Time{}
	}
	return func(ctx context.Context) remote.LibraryReport {
		mu.Lock()
		defer mu.Unlock()
		if s.GlobalConfig != "" && !s.now().Before(next) {
			home, _ := os.UserHomeDir()
			got, err := remote.ReadLibrary(ctx, home, filepath.Join(filepath.Dir(s.GlobalConfig), "remote.json"))
			next = s.now().Add(time.Minute)
			// Progress is worth asking for more often while there is some.
			for _, host := range got.Hosts {
				if slices.ContainsFunc(host.Requests, remote.Request.Active) {
					next = s.now().Add(15 * time.Second)
				}
			}
			switch {
			case err == nil:
				report = got
			case !errors.Is(err, os.ErrNotExist):
				// Keep the last-known library for the datasets view, but refresh
				// the per-host results when there are any, so the catalog still
				// shows which hosts answered even though the default host is down.
				if got.Hosts != nil {
					report.Hosts = got.Hosts
				}
				report.Error = err.Error()
				next = s.now().Add(10 * time.Second)
			}
		}
		return report
	}, forget
}

// datasets returns the library, or only that it is switched off.
func (s Server) datasets(library func(context.Context) remote.LibraryReport) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !remote.Features(s.config()).Datasets {
			writeJSON(w, remote.LibraryReport{Off: true})
			return
		}
		writeJSON(w, library(context.WithoutCancel(r.Context())))
	}
}

// catalogStore is the on-disk catalog, in CatalogDir or the default place.
func (s Server) catalogStore() catalog.Store {
	dir := s.CatalogDir
	if dir == "" {
		dir = catalog.DefaultDir()
	}
	return catalog.Store{Dir: dir}
}

// catalog lists every stored entry and whatever the hosts have or were asked
// for, each with how far it is on every host.
// It only contacts hosts when datasets are switched on, and is itself behind
// the "catalog" feature.
func (s Server) catalog(library func(context.Context) remote.LibraryReport) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		features := remote.Features(s.config())
		out := struct {
			Off               bool                      `json:"off,omitempty"`
			Entries           []catalogEntry            `json:"entries"`
			Hosts             []remote.HostAvailability `json:"hosts"`
			Error             string                    `json:"error"`
			ReadError         string                    `json:"readError,omitempty"`
			AvailabilityError string                    `json:"availabilityError,omitempty"`
		}{Entries: []catalogEntry{}, Hosts: []remote.HostAvailability{}}
		if !features.Catalog {
			out.Off = true
			writeJSON(w, out)
			return
		}
		entries, err := s.catalogStore().List()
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
		if features.Datasets {
			report = library(context.WithoutCancel(r.Context()))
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
}

// providers lists the catalog provider names.
func (s Server) providers(w http.ResponseWriter, r *http.Request) {
	if !remote.Features(s.config()).Catalog {
		writeJSON(w, []string{})
		return
	}
	writeJSON(w, catalog.Providers())
}

// addCatalog describes a reference through its provider and stores the entry.
func (s Server) addCatalog(w http.ResponseWriter, r *http.Request) {
	if !remote.Features(s.config()).Catalog {
		http.NotFound(w, r)
		return
	}
	if !requireJSON(w, r) {
		return
	}
	var req catalog.Request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	entry, err := catalog.Describe(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	entry.Added = s.now()
	switch err := s.catalogStore().Add(entry); {
	case errors.Is(err, catalog.ErrTaken):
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
func (s Server) configPanel(w http.ResponseWriter, r *http.Request) {
	out := struct {
		Off         bool     `json:"off,omitempty"`
		Hosts       []string `json:"hosts"`
		Providers   []string `json:"providers"`
		TokenSet    bool     `json:"tokenSet"`
		TokenSource string   `json:"tokenSource"`
	}{Hosts: []string{}, Providers: []string{}}
	if !remote.Features(s.config()).Catalog {
		out.Off = true
		writeJSON(w, out)
		return
	}
	if s.GlobalConfig != "" {
		if got, err := remote.Hosts(filepath.Join(filepath.Dir(s.GlobalConfig), "remote.json")); err == nil {
			out.Hosts = got
		}
	}
	token, _ := catalog.Token("huggingface")
	out.TokenSet = token != ""
	switch {
	case os.Getenv("RLOCK_HF_TOKEN") != "" || os.Getenv("HF_TOKEN") != "":
		out.TokenSource = "env"
	case token != "":
		out.TokenSource = "file"
	}
	out.Providers = catalog.Providers()
	writeJSON(w, out)
}

// setToken stores a provider token, and never echoes it back.
func (s Server) setToken(w http.ResponseWriter, r *http.Request) {
	if !remote.Features(s.config()).Catalog {
		http.NotFound(w, r)
		return
	}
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
	if err := catalog.SetToken(req.Provider, req.Token); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// features reports which optional parts of rlock are switched on.
func (s Server) features(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, remote.Features(s.config()))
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

func (s Server) ec2Status() http.HandlerFunc {
	var mu sync.Mutex
	var next, answered time.Time
	var status, last *ec2.Status

	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if s.GlobalConfig != "" && !s.now().Before(next) {
			next = s.now().Add(5 * time.Second)
			c, err := ec2.Load(s.GlobalConfig)
			status = nil
			if !errors.Is(err, os.ErrNotExist) {
				var current ec2.Status
				if err == nil {
					ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 18*time.Second)
					defer cancel()
					current, err = c.Dashboard(ctx)
				}
				if err != nil {
					slog.WarnContext(r.Context(), "read EC2 status", "err", err)
					current.State = "unavailable"
					next = s.now().Add(20 * time.Second)
				} else if s.Store.Dir != "" && len(current.Jobs) > 0 {
					if err := s.recordJobs(c, current.Jobs); err != nil {
						slog.ErrorContext(r.Context(), "save EC2 dashboard history", "err", err)
					}
				}
				if s.Store.Dir != "" && c.Account != "" {
					if err := s.interruptionHistory(c, &current); err != nil {
						slog.ErrorContext(r.Context(), "cache EC2 interruptions", "err", err)
					}
				}
				if err == nil {
					last, answered = &current, s.now()
				}
				status = &current
				if err != nil && last != nil && s.now().Sub(answered) < 2*time.Minute {
					status = last
				}
			} else {
				last = nil
			}
		}
		writeJSON(w, status)
	}
}
