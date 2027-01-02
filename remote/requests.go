package remote

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pubhond/rlock/download"
)

// States of a request in the queue of a library.
const (
	RequestQueued      = "queued"
	RequestApproval    = "approval"
	RequestDownloading = "downloading"
	RequestUnpacking   = "unpacking"
	RequestReady       = "ready"
	RequestFailed      = "failed"
	RequestCancelled   = "cancelled"
)

// RequestFile is one file that a request downloads.
type RequestFile struct {
	Path   string `json:"path"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// Request asks for a model or dataset to be put into the library of one
// machine. There is one per name, so asking twice gives the same one.
type Request struct {
	Name     string `json:"name"`
	Kind     string `json:"kind,omitempty"`
	Provider string `json:"provider,omitempty"`
	Source   string `json:"source,omitempty"`
	About    string `json:"about,omitempty"`
	Licence  string `json:"licence,omitempty"`
	Unpack   bool   `json:"unpack,omitempty"`
	By       string `json:"by,omitempty"`
	State    string `json:"state"`
	// Approved stays once given, so that a retry does not ask again.
	Approved bool  `json:"approved,omitempty"`
	Done     int64 `json:"done"`
	Total    int64 `json:"total"` // 0 when the size is not known
	// Note says why a request waits, and Error why it failed.
	Note    string        `json:"note,omitempty"`
	Error   string        `json:"error,omitempty"`
	Added   time.Time     `json:"added"`
	Updated time.Time     `json:"updated"`
	Files   []RequestFile `json:"files,omitempty"`
	// Path is where a job finds the files once they are there.
	Path string `json:"path,omitempty"`
}

// Active says whether a downloader still has work to do for the request.
func (r Request) Active() bool {
	return r.State == RequestQueued || r.State == RequestDownloading || r.State == RequestUnpacking
}

// Requests is the queue on disk, one file per request.
type Requests struct{ Dir string }

// RequestsIn is the queue of the account with this home folder.
func RequestsIn(home string) Requests {
	return Requests{Dir: filepath.Join(home, ".local", "state", "rlock", "requests")}
}

func (q Requests) file(name string) string { return filepath.Join(q.Dir, name+".json") }

// List returns every request, the oldest first. A file that cannot be read is left out.
func (q Requests) List() ([]Request, error) {
	entries, err := os.ReadDir(q.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []Request
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !validDataset.MatchString(name) {
			continue
		}
		if r, err := q.Get(name); err == nil {
			all = append(all, r)
		}
	}
	slices.SortStableFunc(all, func(a, b Request) int { return a.Added.Compare(b.Added) })
	return all, nil
}

// Get reads one request.
func (q Requests) Get(name string) (Request, error) {
	var r Request
	if !validDataset.MatchString(name) {
		return r, fmt.Errorf("%q is not a dataset name", name)
	}
	data, err := os.ReadFile(q.file(name))
	if errors.Is(err, os.ErrNotExist) {
		return r, fmt.Errorf("nobody asked for %s here: %w", name, os.ErrNotExist)
	}
	if err != nil {
		return r, err
	}
	err = json.Unmarshal(data, &r)
	r.Name = name
	return r, err
}

// Change reads, edits and writes one request while no other process does. edit
// gets the zero Request with the name when there is none yet. An error of edit
// leaves the file as it was.
func (q Requests) Change(name string, edit func(*Request) error) (Request, error) {
	if !validDataset.MatchString(name) {
		return Request{}, fmt.Errorf("%q is not a dataset name", name)
	}
	if err := os.MkdirAll(q.Dir, 0o700); err != nil {
		return Request{}, err
	}
	lock, err := os.OpenFile(filepath.Join(q.Dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return Request{}, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return Request{}, err
	}
	r, err := q.Get(name)
	if errors.Is(err, os.ErrNotExist) {
		r = Request{Name: name}
	} else if err != nil {
		return Request{}, err
	}
	if err := edit(&r); err != nil {
		return r, err
	}
	r.Name, r.Updated = name, time.Now()
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return r, err
	}
	// The addresses may hold a key, so nobody else reads them.
	if err := os.WriteFile(q.file(name)+".new", append(data, '\n'), 0o600); err != nil {
		return r, err
	}
	return r, os.Rename(q.file(name)+".new", q.file(name))
}

// workerLock is held by the one downloader of a queue for as long as it runs.
const workerLock = ".worker"

// Claim makes this process the downloader of the queue. ok is false when
// another one runs.
func (q Requests) Claim() (release func(), ok bool, err error) {
	if err := os.MkdirAll(q.Dir, 0o700); err != nil {
		return nil, false, err
	}
	file, err := os.OpenFile(filepath.Join(q.Dir, workerLock), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, false, nil
	}
	return func() { file.Close() }, true, nil
}

// Running says whether a downloader works on the queue.
func (q Requests) Running() bool {
	file, err := os.Open(filepath.Join(q.Dir, workerLock))
	if err != nil {
		return false
	}
	defer file.Close()
	// A shared lock only fails while the downloader holds its exclusive one.
	return syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}

const startGrace = 10 * time.Second

// Shown returns the queue as it really is, without the files and their
// addresses: progress is measured in the library, and work that no downloader
// does any more shows as queued.
func (q Requests) Shown(l Library) ([]Request, error) {
	all, err := q.List()
	running := q.Running()
	for i := range all {
		r := &all[i]
		if r.State == RequestDownloading {
			r.Done = l.Arrived(r.Name, r.Files)
		}
		// A downloader that was just started needs a moment to take its lock.
		if r.Active() && !running && time.Since(r.Updated) > startGrace {
			r.State, r.Note = RequestQueued, "no downloader is running here: rlock catalog worker starts one"
		}
		if r.State == RequestReady {
			r.Path = inDatasets + "/" + r.Name
		}
		r.Files = nil
	}
	return all, err
}

// Arrived counts the bytes of these files that are in the dataset, whole or in part.
func (l Library) Arrived(name string, files []RequestFile) (done int64) {
	dir := filepath.Join(l.Dir, name)
	unpacked := Unpacked(dir)
	for _, f := range files {
		if !filepath.IsLocal(f.Path) {
			continue
		}
		at := filepath.Join(dir, filepath.FromSlash(f.Path))
		if info, err := os.Stat(at); err == nil {
			done += info.Size()
		} else if info, err := os.Stat(at + ".part"); err == nil {
			done += info.Size()
		} else if i := slices.IndexFunc(unpacked, func(u Archive) bool { return u.Name == f.Path }); i >= 0 {
			done += unpacked[i].Size
		}
	}
	return done
}

// settled says what a dataset is when its description still says downloading
// although no download holds its folder.
func (l Library) settled(d Dataset) Dataset {
	if d.State == DatasetLoading && !download.Busy(filepath.Join(l.Dir, d.Name)) {
		d.State = DatasetIncomplete
	}
	return d
}

// unpackedFile lists the archives of a dataset that were unpacked.
const unpackedFile = ".rlock-unpacked.json"

// Archive is one archive that was unpacked into a folder of its dataset.
type Archive struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size"`
	Into   string `json:"into"`
}

// Unpacked reads which archives of a dataset folder were unpacked.
func Unpacked(dir string) (all []Archive) {
	if data, err := os.ReadFile(filepath.Join(dir, unpackedFile)); err == nil {
		json.Unmarshal(data, &all)
	}
	return all
}

// NoteUnpacked remembers an unpacked archive, so it is not downloaded again
// after it was removed.
func NoteUnpacked(dir string, a Archive) error {
	all := slices.DeleteFunc(Unpacked(dir), func(o Archive) bool { return o.Name == a.Name })
	data, err := json.Marshal(append(all, a))
	if err != nil {
		return err
	}
	file := filepath.Join(dir, unpackedFile)
	if err := os.WriteFile(file+".new", data, 0o644); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// Dataset reads one dataset as it really is.
func (l Library) Dataset(name string) (Dataset, error) {
	if !validDataset.MatchString(name) {
		return Dataset{}, fmt.Errorf("%q is not a dataset name", name)
	}
	d, err := l.read(name)
	if err != nil {
		return d, err
	}
	return l.settled(d), nil
}
