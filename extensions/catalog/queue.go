package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
)

// queueOrder is one thing to do with the queue of a machine. It travels as JSON
// to "rlock catalog queue" on the host that has the library.
type queueOrder struct {
	Action   string `json:"action"` // request, status, cancel, retry or approve
	Name     string `json:"name,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Provider string `json:"provider,omitempty"`
	Kind     string `json:"kind,omitempty"`
	About    string `json:"about,omitempty"`
	Licence  string `json:"licence,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Unpack   bool   `json:"unpack,omitempty"`
	By       string `json:"by,omitempty"`
}

type queueAnswer struct {
	Host     string           `json:"host"`
	Requests []remote.Request `json:"requests"`
}

// spare is left free on the disk, like a download does.
const spare = 5 << 30

// sizeSetting reads a size such as 100g from config.json. 0 means not set.
func sizeSetting(name, value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	number, unit := strings.ToLower(value), int64(1)
	for suffix, size := range map[string]int64{"k": 1e3, "m": 1e6, "g": 1e9, "t": 1e12} {
		if rest, ok := strings.CutSuffix(number, suffix); ok {
			number, unit = rest, size
			break
		}
	}
	var n float64
	if _, err := fmt.Sscan(number, &n); err != nil || n <= 0 {
		return 0, fmt.Errorf("%s in config.json needs a size such as 20g, not %q", name, value)
	}
	return int64(n * float64(unit)), nil
}

// queueHere does an order with the library of this machine.
type queueHere struct {
	home  string
	cfg   match.Config
	lib   remote.Library
	queue remote.Requests
}

func openQueue() (queueHere, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return queueHere{}, err
	}
	cfg, err := match.Load(match.GlobalPath(), "")
	if err != nil {
		return queueHere{}, err
	}
	// The library comes first: a machine without one passes the order on,
	// whether or not the catalog is switched on here.
	lib, err := remote.OpenLibrary(home)
	if err != nil {
		return queueHere{}, err
	}
	if !remote.Features(cfg).Catalog {
		return queueHere{}, offError()
	}
	return queueHere{home: home, cfg: cfg, lib: lib, queue: remote.RequestsIn(home)}, nil
}

func (q queueHere) do(ctx context.Context, order queueOrder) ([]remote.Request, error) {
	one := func(r remote.Request, err error) ([]remote.Request, error) {
		if err != nil {
			return nil, err
		}
		return q.shown(r.Name)
	}
	switch order.Action {
	case "request":
		return one(q.request(ctx, order))
	case "status":
		return q.shown(order.Name)
	case "cancel", "retry", "approve":
		return one(q.change(order.Action, order.Name))
	}
	return nil, fmt.Errorf("unknown action %q", order.Action)
}

// shown is the whole queue, or the one with this name. A dataset that is in the
// library without having been asked for counts as ready.
func (q queueHere) shown(name string) ([]remote.Request, error) {
	all, err := q.queue.Shown(q.lib)
	if err != nil || name == "" {
		return all, err
	}
	all = slices.DeleteFunc(all, func(r remote.Request) bool { return r.Name != name })
	if len(all) > 0 {
		return all, nil
	}
	d, err := q.lib.Dataset(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s is not in the library here and nobody asked for it", name)
	}
	if err != nil {
		return nil, err
	}
	r := remote.Request{Name: name, About: d.About, Licence: d.Licence, State: d.State, Done: d.Bytes, Total: d.Bytes}
	if d.State == remote.DatasetReady {
		r.Path = "/datasets/" + name
	}
	return []remote.Request{r}, nil
}

func (q queueHere) change(action, name string) (remote.Request, error) {
	if _, err := q.queue.Get(name); err != nil {
		return remote.Request{}, err
	}
	r, err := q.queue.Change(name, func(r *remote.Request) error {
		switch {
		case action == "cancel" && r.State != remote.RequestReady:
			r.State, r.Note, r.Error = remote.RequestCancelled, "", ""
		case action == "retry" && (r.State == remote.RequestFailed || r.State == remote.RequestCancelled):
			r.State, r.Error = remote.RequestQueued, ""
			if !r.Approved && q.needsApproval(r.Total) {
				r.State = remote.RequestApproval
			}
		case action == "approve" && r.State == remote.RequestApproval:
			r.State, r.Note, r.Approved = remote.RequestQueued, "", true
		default:
			return fmt.Errorf("cannot %s %s: it is %s", action, name, r.State)
		}
		return nil
	})
	if err == nil && r.State == remote.RequestQueued {
		err = startWorker()
	}
	return r, err
}

func (q queueHere) needsApproval(size int64) bool {
	over, err := sizeSetting("catalog_approve_over", q.cfg.CatalogApproveOver)
	// A setting that cannot be read must not let everything through.
	return err != nil || over > 0 && (size == 0 || size > over)
}

// request puts one model or dataset into the queue, or says where it already is.
func (q queueHere) request(ctx context.Context, order queueOrder) (remote.Request, error) {
	var none remote.Request
	if order.Ref == "" {
		return q.unpackPresent(order)
	}
	req := Request{Ref: order.Ref, Provider: order.Provider, Kind: Kind(order.Kind), Name: order.Name, About: order.About, Licence: order.Licence, SHA256: order.SHA256}
	req.Known = func(name string) (string, string) {
		d, _ := q.lib.Dataset(name)
		return d.About, d.Licence
	}
	entry, err := Describe(ctx, req)
	if err != nil {
		return none, err
	}
	files := entry.Files
	if len(files) == 0 {
		if files, err = Resolve(ctx, entry); err != nil {
			return none, err
		}
	}
	name := entry.Name
	want := remote.Request{
		Name: name, Kind: string(entry.Kind), Provider: entry.Provider, Source: entry.Source, Unpack: order.Unpack, By: order.By,
		About: entry.Description, Licence: entry.Licence,
	}
	known := true
	for _, f := range files {
		if f.Size <= 0 && entry.Provider == "http" {
			f.Size = announcedSize(ctx, f.URL)
		}
		want.Files = append(want.Files, remote.RequestFile{Path: f.Path, URL: f.URL, SHA256: f.SHA256, Size: f.Size})
		want.Total += f.Size
		known = known && f.Size > 0
	}
	if _, err := Items(files); err != nil {
		return none, err
	}
	if !known {
		want.Total = 0
	}
	old, err := q.queue.Get(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		old = remote.Request{}
	case err != nil:
		return none, err
	case old.Source != "" && old.Source != want.Source && old.State != remote.RequestCancelled && old.State != remote.RequestFailed:
		return none, fmt.Errorf("%s is already taken by %s: give this one another name with -name", name, old.Source)
	}
	d, err := q.lib.Dataset(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return none, err
	}
	if err := q.lib.Free(syncDataset(entry, ""), entry.Origin()); err != nil {
		return none, err
	}
	// Asking again for something on its way, or already there, changes nothing
	// apart from adding the wish to unpack it.
	there := old.State == remote.RequestReady && d.State == remote.DatasetReady
	if old.Source == want.Source && (old.Active() || old.State == remote.RequestApproval || there && (old.Unpack || !want.Unpack)) {
		return q.queue.Change(name, func(r *remote.Request) error {
			r.Unpack = r.Unpack || want.Unpack
			return nil
		})
	}
	if err := q.room(want); err != nil {
		return none, err
	}
	want.State, want.Added = remote.RequestQueued, time.Now()
	want.Approved = old.Approved && old.Source == want.Source
	if !want.Approved && q.needsApproval(want.Total) {
		want.State, want.Note = remote.RequestApproval, "waits for: rlock catalog approve "+name
	}
	r, err := q.queue.Change(name, func(r *remote.Request) error { *r = want; return nil })
	if err == nil && r.State == remote.RequestQueued {
		err = startWorker()
	}
	return r, err
}

// unpackPresent asks to unpack the archives of a dataset that is in the library.
func (q queueHere) unpackPresent(order queueOrder) (remote.Request, error) {
	var none remote.Request
	d, err := q.lib.Dataset(order.Name)
	if err != nil {
		return none, fmt.Errorf("%s is not in the library here, so say where to get it: %w", order.Name, err)
	}
	if d.State != remote.DatasetReady || !order.Unpack {
		if old, err := q.queue.Get(order.Name); err == nil {
			return old, nil
		}
		if d.State != remote.DatasetReady {
			return none, fmt.Errorf("%s is %s here, so say where to get it", order.Name, d.State)
		}
		return remote.Request{Name: order.Name}, nil
	}
	r, err := q.queue.Change(order.Name, func(r *remote.Request) error {
		if !r.Active() {
			// No files: nothing is downloaded and the archives are kept.
			*r = remote.Request{Name: order.Name, About: d.About, Licence: d.Licence, By: order.By, State: remote.RequestQueued, Added: time.Now()}
		}
		r.Unpack = true
		return nil
	})
	if err == nil {
		err = startWorker()
	}
	return r, err
}

// room refuses a request that would not fit on the disk or in the budget,
// counting what the others in the queue still have to get.
func (q queueHere) room(want remote.Request) error {
	budget, err := sizeSetting("catalog_budget", q.cfg.CatalogBudget)
	if err != nil {
		return err
	}
	report, err := q.lib.Report(q.home)
	if err != nil {
		return err
	}
	var held, coming int64
	for _, d := range report.Datasets {
		held += d.DiskBytes
	}
	for _, r := range report.Requests {
		if r.Name != want.Name && (r.Active() || r.State == remote.RequestApproval) {
			coming += max(r.Total-r.Done, 0)
		}
	}
	need := max(want.Total-q.lib.Arrived(want.Name, want.Files), 0)
	if report.Disk != nil && need+coming > report.Disk.Free-spare {
		return fmt.Errorf("not enough disk space: %s to get, %s free and %s already on its way", download.Bytes(need), download.Bytes(report.Disk.Free), download.Bytes(coming))
	}
	if budget > 0 && held+coming+need > budget {
		return fmt.Errorf("over the library budget of %s: it holds %s, %s is on its way and this needs %s", download.Bytes(budget), download.Bytes(held), download.Bytes(coming), download.Bytes(need))
	}
	return nil
}

// announcedSize asks a server how big a file is, so that there is a percentage
// to show. 0 means that it does not say.
func announcedSize(ctx context.Context, url string) int64 {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0
	}
	req.Header.Set("User-Agent", "rlock")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	return max(resp.ContentLength, 0)
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// startWorker starts a downloader in the background that leaves once the queue
// is empty. A second one notices the first and leaves at once. Tests replace it.
var startWorker = func() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := remote.RequestsIn(home).Dir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(dir, "worker.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(exe, "catalog", "worker", "-until-idle")
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// worker downloads and unpacks what is in the queue.
type worker struct {
	queueHere
	limit *download.Limit
	poll  time.Duration
}

func (w worker) run(ctx context.Context, untilIdle bool) error {
	release, ok, err := w.queue.Claim()
	if err != nil || !ok {
		return err
	}
	defer func() { release() }()
	// Work that a stopped downloader left behind starts again where it was.
	all, err := w.queue.List()
	if err != nil {
		return err
	}
	for _, r := range all {
		if r.State == remote.RequestDownloading || r.State == remote.RequestUnpacking {
			w.queue.Change(r.Name, func(r *remote.Request) error { r.State = remote.RequestQueued; return nil })
		}
	}
	parallel := min(max(w.cfg.CatalogParallel, 0), 8)
	if parallel == 0 {
		parallel = 2
	}
	line, err := lock.Open(lock.DefaultRoot(), remote.DownloadQueue)
	if err != nil {
		return err
	}
	var turn *lock.Lease
	defer func() {
		if turn != nil {
			turn.Release()
		}
	}()
	running := map[string]context.CancelFunc{}
	ended := make(chan string)
	for {
		all, err := w.queue.List()
		if err != nil {
			return err
		}
		var waiting []remote.Request
		for _, r := range all {
			stop, mine := running[r.Name]
			switch {
			case mine && r.State == remote.RequestCancelled:
				stop()
			case !mine && r.State == remote.RequestQueued:
				waiting = append(waiting, r)
			}
		}
		// Other downloads on this machine get the line once these are done.
		giveWay := turn != nil && len(line.State().Queue) > 0
		if turn != nil && len(running) == 0 && (giveWay || len(waiting) == 0) {
			turn.Release()
			turn, giveWay = nil, false
		}
		if len(waiting) > 0 && len(running) < parallel && !giveWay {
			if turn == nil {
				me := lock.Info{Project: "catalog", Command: "download the catalog queue", PID: os.Getpid()}
				if turn, err = line.Acquire(ctx, me, func(lock.Wait) {}); err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return err
				}
				continue // what waited may have changed meanwhile
			}
			for _, r := range waiting[:min(len(waiting), parallel-len(running))] {
				job, stop := context.WithCancel(ctx)
				running[r.Name] = stop
				go func() {
					w.handle(job, r.Name)
					ended <- r.Name
				}()
			}
		}
		if untilIdle && len(running) == 0 && len(waiting) == 0 {
			// A request may arrive while this one leaves: let go first, then look again.
			release()
			release = func() {}
			if all, err = w.queue.List(); err != nil || !slices.ContainsFunc(all, func(r remote.Request) bool { return r.State == remote.RequestQueued }) {
				return err
			}
			if release, ok, err = w.queue.Claim(); err != nil || !ok {
				release = func() {}
				return err
			}
			continue
		}
		select {
		case <-ctx.Done():
			for range running {
				<-ended
			}
			return nil
		case name := <-ended:
			running[name]()
			delete(running, name)
		case <-time.After(w.poll):
		}
	}
}

// handle does one request and records how it went.
func (w worker) handle(ctx context.Context, name string) {
	var r remote.Request
	set := func(state string, edit func(*remote.Request)) error {
		got, err := w.queue.Change(name, func(r *remote.Request) error {
			if r.State == remote.RequestCancelled {
				return context.Canceled
			}
			r.State, r.Note = state, ""
			if edit != nil {
				edit(r)
			}
			return nil
		})
		r = got
		return err
	}
	first := remote.RequestDownloading
	if q, err := w.queue.Get(name); err == nil && len(q.Files) == 0 {
		first = remote.RequestUnpacking
	}
	if set(first, func(r *remote.Request) { r.Error = "" }) != nil {
		return
	}
	dir, err := w.begin(r)
	begun := dir != ""
	var fresh []string
	if err == nil && begun {
		fresh, err = w.fetch(ctx, r, dir)
	}
	if err == nil {
		// Read again: someone may have asked to unpack while it downloaded.
		if err = set(remote.RequestDownloading, nil); err == nil && r.Unpack {
			if err = set(remote.RequestUnpacking, nil); err == nil {
				err = w.unpack(ctx, r.Name, fresh)
			}
		}
	}
	if !begun {
		// Unpacking what was there leaves the dataset as ready as before, and one
		// that was refused belongs to someone else.
	} else if endErr := w.lib.End(name, err == nil); err == nil {
		err = endErr
	}
	switch {
	case ctx.Err() != nil:
		// Cancelled stays cancelled; a stopping downloader leaves it for the next one.
		set(remote.RequestQueued, nil)
	case err != nil:
		set(remote.RequestFailed, func(r *remote.Request) { r.Error = err.Error() })
		fmt.Fprintf(os.Stderr, "[rlock] %s failed: %v\n", name, err)
	default:
		set(remote.RequestReady, func(r *remote.Request) {
			if d, err := w.lib.Dataset(name); err == nil {
				r.Done = d.Bytes
				r.Total = max(r.Total, d.Bytes)
			}
		})
		fmt.Fprintf(os.Stderr, "[rlock] %s is ready\n", name)
	}
}

func requested(r remote.Request) Entry {
	return Entry{Name: r.Name, Kind: Kind(r.Kind), Provider: r.Provider, Source: r.Source, Description: r.About, Licence: r.Licence}
}

// begin opens the dataset that a request fills and returns its folder, or none
// for a request without files and for a dataset that is not the request's.
func (w worker) begin(r remote.Request) (string, error) {
	if len(r.Files) == 0 {
		return "", nil
	}
	names := make([]string, len(r.Files))
	for i, f := range r.Files {
		names[i] = f.Path
	}
	entry := requested(r)
	return w.lib.BeginFrom(syncDataset(entry, r.By), entry.Origin(), names)
}

// fetch brings the files of a request into its dataset. It returns the names of
// those that it downloaded itself.
func (w worker) fetch(ctx context.Context, r remote.Request, dir string) (fresh []string, err error) {
	w.copyFromPeer(ctx, requested(r), dir)
	unpacked := remote.Unpacked(dir)
	var files []File
	for _, f := range r.Files {
		// An archive that was unpacked and removed is not needed again.
		gone := slices.ContainsFunc(unpacked, func(a remote.Archive) bool {
			_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(a.Into)))
			return err == nil && a.Name == f.Path && (f.SHA256 == "" || a.SHA256 == "" || strings.EqualFold(a.SHA256, f.SHA256))
		})
		if !gone {
			files = append(files, File{Path: f.Path, URL: f.URL, SHA256: f.SHA256, Size: f.Size})
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	fetcher := download.New(dir, 0, 4)
	fetcher.Shared = w.limit
	items, err := Items(files)
	if err != nil {
		return nil, err
	}
	var failed []string
	err = Fetch(ctx, fetcher, items, func(res download.Result) {
		switch {
		case res.Error != "":
			failed = append(failed, res.Name+": "+res.Error)
		case !res.Had:
			fresh = append(fresh, res.Name)
		}
	})
	if err != nil {
		return nil, err
	}
	if len(failed) > 0 {
		return nil, fmt.Errorf("%d of %d files failed, first %s", len(failed), len(files), failed[0])
	}
	return fresh, nil
}

// copyFromPeer takes a dataset from a machine nearby that has it from the same
// source, before the internet line is used. Whatever does not arrive or does not match is
// downloaded as usual, so a failure here is only noted.
func (w worker) copyFromPeer(ctx context.Context, entry Entry, dir string) {
	name := entry.Name
	for _, peer := range w.cfg.CatalogCopyFrom {
		if !validPeer.MatchString(peer) {
			continue
		}
		ask, cancel := context.WithTimeout(ctx, 30*time.Second)
		out, err := exec.CommandContext(ask, "ssh", "-oBatchMode=yes", "-oConnectTimeout=4", peer, "~/.local/bin/rlock", "datasets", name, "-json").Output()
		cancel()
		var has remote.LibraryReport
		if err != nil || json.Unmarshal(out, &has) != nil || len(has.Datasets) != 1 || has.Datasets[0].State != remote.DatasetReady || !entry.From(has.Datasets[0].Sources) || !filepath.IsAbs(has.Folder) || strings.ContainsAny(has.Folder, " '\"\\$`;&|<>()*?\n") {
			continue
		}
		cmd := exec.CommandContext(ctx, "rsync", "-rt", "--partial", "--exclude=/dataset.json", "--exclude=/.rlock-catalog.json", "--exclude=/.rlock-downloads.lock", "-e", "ssh -oBatchMode=yes -oConnectTimeout=4",
			peer+":"+path.Join(has.Folder, name)+"/", dir+"/")
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "[rlock] could not copy %s from %s: %v: %s\n", name, peer, err, strings.TrimSpace(string(out)))
			continue
		}
		fmt.Fprintf(os.Stderr, "[rlock] copied %s from %s\n", name, peer)
		return
	}
}

var validPeer = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]*$`)

// unpack unpacks every archive of the dataset. One that was just downloaded is
// removed afterwards; one that was there before is kept, because a job may read
// it.
func (w worker) unpack(ctx context.Context, dataset string, fresh []string) error {
	dir := filepath.Join(w.lib.Dir, dataset)
	var archives []string
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() && p != dir {
			// Archives inside what was unpacked stay as they are.
			if strings.HasPrefix(e.Name(), ".rlock-") || slices.ContainsFunc(remote.Unpacked(dir), func(a remote.Archive) bool { return filepath.Join(dir, a.Into) == p }) {
				return filepath.SkipDir
			}
		}
		if _, ok := ArchiveFolder(e.Name()); ok && e.Type().IsRegular() {
			rel, err := filepath.Rel(dir, p)
			archives = append(archives, filepath.ToSlash(rel))
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	budget, err := sizeSetting("catalog_budget", w.cfg.CatalogBudget)
	if err != nil {
		return err
	}
	for _, name := range archives {
		into, _ := ArchiveFolder(name)
		done := slices.ContainsFunc(remote.Unpacked(dir), func(a remote.Archive) bool {
			_, err := os.Stat(filepath.Join(dir, a.Into))
			return err == nil && a.Name == name
		})
		if done {
			continue
		}
		var disk syscall.Statfs_t
		if err := syscall.Statfs(dir, &disk); err != nil {
			return err
		}
		room := int64(disk.Bavail)*int64(disk.Bsize) - spare
		if budget > 0 {
			report, err := w.lib.Report(w.home)
			if err != nil {
				return err
			}
			left := budget
			for _, d := range report.Datasets {
				left -= d.DiskBytes
			}
			room = min(room, left)
		}
		archive := filepath.Join(dir, filepath.FromSlash(name))
		info, err := os.Stat(archive)
		if err != nil {
			return err
		}
		var sum string
		for _, rec := range download.Records(dir) {
			if rec.Name == name {
				sum = rec.SHA256
			}
		}
		if _, err := Unpack(ctx, dir, name, room); err != nil {
			return err
		}
		if err := remote.NoteUnpacked(dir, remote.Archive{Name: name, SHA256: sum, Size: info.Size(), Into: into}); err != nil {
			return err
		}
		if slices.Contains(fresh, name) {
			if err := os.Remove(archive); err != nil {
				return err
			}
		}
	}
	return nil
}

func catalogWorkerCmd(args []string) int {
	fs := flag.NewFlagSet("catalog worker", flag.ContinueOnError)
	idle := fs.Bool("until-idle", false, "leave once the queue is empty")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	q, err := openQueue()
	if err != nil {
		return catalogFail(err)
	}
	rate, err := download.ParseRate(q.cfg.DownloadRate)
	if err != nil {
		return catalogFail(err)
	}
	ctx, stop := interruptible()
	defer stop()
	if err := (worker{queueHere: q, limit: download.NewLimit(rate), poll: time.Second}).run(ctx, *idle); err != nil {
		return catalogFail(err)
	}
	return 0
}

// catalogQueueCmd is the side that receives an order over SSH.
func catalogQueueCmd(in io.Reader, out io.Writer) int {
	var order queueOrder
	if err := json.NewDecoder(in).Decode(&order); err != nil {
		return catalogFail(err)
	}
	q, err := openQueue()
	if err != nil {
		return catalogFail(err)
	}
	ctx, stop := interruptible()
	defer stop()
	got, err := q.do(ctx, order)
	if err != nil {
		return catalogFail(err)
	}
	json.NewEncoder(out).Encode(queueAnswer{Requests: got})
	return 0
}

// sendOrder does an order here or on a host: the named one, or else this
// machine when it has a library and the default host when it has none.
func sendOrder(ctx context.Context, host string, order queueOrder) (queueAnswer, error) {
	name, _ := os.Hostname()
	if host == "" || host == "local" || host == name {
		q, err := openQueue()
		if err == nil {
			got, err := q.do(ctx, order)
			return queueAnswer{Host: firstOf(name, "local"), Requests: got}, err
		}
		if host != "" || !errors.Is(err, remote.ErrNoLibrary) || !hasRemote() {
			return queueAnswer{}, err
		}
	}
	var answer queueAnswer
	host, err := remote.TellQueue(ctx, remoteConfig(), host, order, &answer)
	answer.Host = host
	return answer, err
}

// approveRequest is what the Approve button of the dashboard does.
func approveRequest(ctx context.Context, host, name string) error {
	_, err := sendOrder(ctx, host, queueOrder{Action: "approve", Name: name})
	return err
}

// catalogOrderCmd is request, status, cancel, retry and approve.
func catalogOrderCmd(action string, args []string) int {
	fs := flag.NewFlagSet("catalog "+action, flag.ContinueOnError)
	host := fs.String("host", "", "SSH alias of the machine that keeps the files (default this one if it has a library, else the host in remote.json)")
	asJSON := fs.Bool("json", false, "print JSON")
	order := queueOrder{Action: action}
	if action == "request" {
		fs.BoolVar(&order.Unpack, "unpack", false, "unpack zip and tar files before it counts as ready")
		fs.StringVar(&order.Name, "name", "", "name of its folder in the library (default that of the source, in small letters)")
		fs.StringVar(&order.Provider, "provider", "", "http or huggingface (default what the reference looks like)")
		fs.StringVar(&order.Kind, "kind", "", "model or dataset, for a repo name that is both")
		fs.StringVar(&order.About, "about", "", "what it is, when the source does not say")
		fs.StringVar(&order.Licence, "licence", "", "its licence, when the source does not say")
		fs.StringVar(&order.Licence, "license", "", "same as -licence")
		fs.StringVar(&order.SHA256, "sha256", "", "checksum that the file must have, for a single file")
	}
	what := map[string]string{"request": "a HuggingFace repo, the address of a file or a known name", "status": ""}
	if _, ok := what[action]; !ok {
		what[action] = "the name of a request"
	}
	word, code, ok := catalogArg(fs, args, what[action])
	if !ok {
		return code
	}
	ctx, stop := interruptible()
	defer stop()
	answer, err := submit(ctx, *host, order, word)
	if err != nil {
		return catalogFail(err)
	}
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(answer)
		return 0
	}
	if len(answer.Requests) == 0 {
		fmt.Printf("nothing was asked for on %s\n", answer.Host)
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tHOST\tSTATE\tSIZE\tDETAIL")
	for _, r := range answer.Requests {
		state := r.State
		if state == remote.RequestDownloading && r.Total > 0 {
			state = fmt.Sprintf("%s %d%%", state, min(100*r.Done/r.Total, 100))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Name, answer.Host, state, entrySize(r.Total), firstOf(r.Error, r.Note, r.Path))
	}
	tw.Flush()
	return 0
}

// submit completes an order with the word that was asked for and with who
// asks, and does it here or on the host.
func submit(ctx context.Context, host string, order queueOrder, word string) (queueAnswer, error) {
	if word != "" {
		order.Name = firstOf(order.Name, word)
		if order.Action == "request" {
			orderFor(&order, word)
		}
	}
	cwd, _ := os.Getwd()
	cfg, _ := match.Load(match.GlobalPath(), cwd)
	id := identify(cwd, cfg)
	order.By = strings.TrimSpace(id.Project + " " + id.Worktree)
	answer, err := sendOrder(ctx, host, order)
	if answer.Requests == nil {
		answer.Requests = []remote.Request{}
	}
	return answer, err
}

// orderFor tells a reference from the name of something already known. A name
// that the catalog of this machine has stands for its source there.
func orderFor(order *queueOrder, word string) {
	if !remote.ValidDataset(word) || strings.Contains(word, "/") {
		if order.Name == word {
			order.Name = ""
		}
		order.Ref = word
		return
	}
	e, err := (Store{Dir: DefaultDir()}).Get(word)
	if err != nil || e.Source == "" {
		return // the host knows it, or says what is missing
	}
	order.Ref, order.Provider = e.Source, firstOf(order.Provider, e.Provider)
	order.About, order.Licence = firstOf(order.About, e.Description), firstOf(order.Licence, e.Licence)
	order.Kind = firstOf(order.Kind, string(e.Kind))
	if e.Provider == "http" && len(e.Files) == 1 {
		order.SHA256 = firstOf(order.SHA256, e.Files[0].SHA256)
	}
}
