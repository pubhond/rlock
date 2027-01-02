package download

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	recordName = ".rlock-downloads.txt"
	folderLock = ".rlock-downloads.lock"
	chunk      = 32 << 10
	diskSpare  = 5 << 30
)

// Fetcher downloads into Dir. Every connection shares Rate, in bytes per second.
type Fetcher struct {
	Dir      string
	Within   string
	Rate     int64
	Parallel int
	Client   *http.Client
	Patience int           // attempts in a row without a single new byte
	Pause    time.Duration // before the second attempt, doubling up to a minute
	Stall    time.Duration // give up on a connection that sends nothing for this long
	// Shared, when set, limits several fetchers together and replaces Rate.
	Shared *Limit
	// Get, when set, replaces the built-in client. It writes the whole file to
	// the path part, where an empty file waits for it, and says its content type.
	// Every check stays the same.
	Get      func(ctx context.Context, it Item, part string) (kind string, err error)
	limit    limiter
	received atomic.Int64
	record   sync.Mutex
	noted    map[string]string
	root     *os.Root
}

// Result says how one file ended. Error is empty when it is complete.
type Result struct {
	Name   string `json:"name"`
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Had    bool   `json:"had,omitempty"`
	Note   string `json:"note,omitempty"`
	Error  string `json:"error,omitempty"`
}

type permanent struct{ error }

func New(dir string, rate int64, parallel int) *Fetcher {
	client := &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, MaxIdleConnsPerHost: parallel, TLSHandshakeTimeout: 30 * time.Second, ResponseHeaderTimeout: time.Minute, ForceAttemptHTTP2: true,
	}}
	return &Fetcher{Dir: dir, Rate: rate, Parallel: parallel, Client: client, Patience: 40, Pause: 2 * time.Second, Stall: time.Minute}
}

// Received is the number of bytes that came in so far.
func (f *Fetcher) Received() int64 { return f.received.Load() }

// Run fetches the items and reports each one that ends. An item cut short by
// ctx is not reported: what arrived stays in a .part file and Run resumes it.
func (f *Fetcher) Run(ctx context.Context, items []Item, report func(Result)) error {
	root, err := f.open()
	if err != nil {
		return err
	}
	defer root.Close()
	f.root = root
	unlock, err := f.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	f.limit.rate = f.Rate
	f.noted = map[string]string{}
	f.unlink(recordName)
	data, _ := root.ReadFile(recordName)
	for _, r := range records(data) {
		f.noted[r.Name] = r.SHA256
	}
	work := make(chan Item)
	var wg sync.WaitGroup
	var one sync.Mutex
	for range max(1, f.Parallel) {
		wg.Go(func() {
			for it := range work {
				r, err := f.fetch(ctx, it)
				if err != nil {
					if ctx.Err() != nil {
						continue
					}
					r = Result{Name: it.Name, Error: err.Error()}
					if strings.Contains(r.Error, "path escapes from parent") {
						r.Error = "a link on the way to this file leads out of the folder, and rlock does not follow it"
					}
				}
				one.Lock()
				report(r)
				one.Unlock()
			}
		})
	}
feed:
	for _, it := range items {
		select {
		case work <- it:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	return ctx.Err()
}

func (f *Fetcher) open() (*os.Root, error) {
	base := cmp.Or(f.Within, f.Dir)
	rel, err := filepath.Rel(base, f.Dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(base)
	if err != nil || rel == "." {
		return root, err
	}
	defer root.Close()
	if err := root.MkdirAll(rel, 0o755); err != nil {
		return nil, err
	}
	return root.OpenRoot(rel)
}

func (f *Fetcher) unlink(name string) {
	if info, err := f.root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		f.root.Remove(name)
	}
}

// Busy says whether a download holds the folder.
func Busy(dir string) bool {
	file, err := os.Open(filepath.Join(dir, folderLock))
	if err != nil {
		return false
	}
	defer file.Close()
	return syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}

// lock keeps a second download out of the folder, such as one left over from a lost connection.
func (f *Fetcher) lock(ctx context.Context) (func(), error) {
	f.unlink(folderLock)
	file, err := f.root.OpenFile(folderLock, os.O_CREATE|os.O_RDWR, 0o600)
	for tries := 0; errors.Is(err, os.ErrNotExist) && tries < 20; tries++ {
		file, err = f.root.OpenFile(folderLock, os.O_CREATE|os.O_RDWR, 0o600)
	}
	if err != nil {
		return nil, err
	}
	for syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return func() { file.Close() }, nil
}

func (f *Fetcher) fetch(ctx context.Context, it Item) (Result, error) {
	if info, err := f.root.Lstat(it.Name); err == nil {
		return f.existing(info, it)
	}
	if err := f.root.MkdirAll(filepath.Dir(it.Name), 0o755); err != nil {
		return Result{}, err
	}
	part := it.Name + partSuffix
	for again := false; ; again = true {
		get := f.complete
		if f.Get != nil {
			get = f.getWhole
		}
		if err := get(ctx, it, part); err != nil {
			return Result{}, err
		}
		sum, size, err := f.hash(part)
		if err != nil {
			return Result{}, err
		}
		if it.SHA256 == "" || it.SHA256 == sum {
			f.forget(part)
			if err := f.root.Rename(part, it.Name); err != nil {
				return Result{}, err
			}
			return Result{Name: it.Name, Size: size, SHA256: sum}, f.note(it, sum, size)
		}
		f.forget(part)
		f.root.Remove(part)
		if again {
			return Result{}, fmt.Errorf("the checksum was wrong twice: got %s, expected %s", sum, it.SHA256)
		}
	}
}

func (f *Fetcher) existing(info os.FileInfo, it Item) (Result, error) {
	if !info.Mode().IsRegular() {
		return Result{}, errors.New("a link, a folder or something else with this name is in the way. rlock does not follow links here")
	}
	if it.Size > 0 && it.Size != info.Size() {
		return Result{}, fmt.Errorf("a file with this name exists with %d bytes instead of %d. It was left alone: move it away first", info.Size(), it.Size)
	}
	if it.SHA256 != "" {
		sum, _, err := f.hash(it.Name)
		if err != nil {
			return Result{}, err
		}
		if sum != it.SHA256 {
			return Result{}, errors.New("a file with this name exists with another checksum. It was left alone: move it away first")
		}
		// A file that was put here by hand counts once its checksum is right.
		if err := f.note(it, sum, info.Size()); err != nil {
			return Result{}, err
		}
	}
	return Result{Name: it.Name, Size: info.Size(), SHA256: it.SHA256, Had: true}, nil
}

// Speed is the limit that holds for f in bytes per second, or 0 for none.
func (f *Fetcher) Speed() int64 {
	if f.Shared != nil {
		return f.Shared.limiter.rate
	}
	return f.Rate
}

// getWhole fetches the file with Get, from the start.
func (f *Fetcher) getWhole(ctx context.Context, it Item, part string) error {
	// What the built-in client noted about its own part must not outlive it.
	f.forget(part)
	if err := f.roomFor(part, it.Size); err != nil {
		return err
	}
	// Made through the root, so that no link leads the other program elsewhere.
	f.root.Remove(part)
	file, err := f.root.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	file.Close()
	kind, err := f.Get(ctx, it, filepath.Join(f.Dir, part))
	size := f.sizeOf(part)
	if err == nil {
		err = plausible(it, size, kind)
	}
	if err == nil && size == 0 {
		err = errors.New("the server sent an empty file")
	}
	if err != nil {
		f.root.Remove(part)
	}
	return err
}

// roomFor keeps some of the disk free.
func (f *Fetcher) roomFor(part string, need int64) error {
	if free, err := freeSpace(filepath.Join(f.Dir, filepath.Dir(part))); err == nil && need > free-diskSpare {
		return fmt.Errorf("not enough disk space: %s to go and %s free, of which %s must stay free", Bytes(need), Bytes(free), Bytes(diskSpare))
	}
	return nil
}

// complete tries until the part file holds the whole file.
func (f *Fetcher) complete(ctx context.Context, it Item, part string) error {
	pause := f.Pause
	for misses := 0; ; {
		before := f.sizeOf(part)
		err := f.attempt(ctx, it, part)
		if err == nil || ctx.Err() != nil {
			return err
		}
		if _, ok := errors.AsType[permanent](err); ok {
			return err
		}
		if f.sizeOf(part) > before {
			misses, pause = 0, f.Pause
		} else if misses++; misses >= f.Patience {
			return fmt.Errorf("gave up after %d attempts without progress: %w", misses, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
		pause = min(2*pause, time.Minute)
	}
}

// version identifies the copy on the server, so that parts of two versions are never joined.
type version struct {
	URL  string `json:"url"`
	Tag  string `json:"tag,omitempty"`
	Size int64  `json:"size,omitempty"`
}

var contentRange = regexp.MustCompile(`^bytes (\d+)-\d+/(\d+)$`)

func (f *Fetcher) attempt(ctx context.Context, it Item, part string) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	f.unlink(part)
	f.unlink(part + ".json")
	have, was := f.sizeOf(part), version{}
	if data, err := f.root.ReadFile(part + ".json"); err == nil {
		json.Unmarshal(data, &was)
	}
	if was.URL != it.URL || was.Tag == "" {
		have = 0
	}
	if have > 0 && have == was.Size {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, it.URL, nil)
	if err != nil {
		return permanent{errors.New("this address does not work")}
	}
	req.Header.Set("User-Agent", "rlock")
	req.Header.Set("Accept-Encoding", "identity")
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		req.Header.Set("If-Range", was.Tag)
	}
	resp, err := f.Client.Do(req)
	if err != nil {
		return withoutAddress(err)
	}
	defer resp.Body.Close()
	now := version{URL: it.URL, Tag: tagOf(resp), Size: max(resp.ContentLength, 0)}
	switch code := resp.StatusCode; {
	case code == http.StatusPartialContent && have > 0:
		m := contentRange.FindStringSubmatch(resp.Header.Get("Content-Range"))
		if m == nil || m[1] != strconv.FormatInt(have, 10) {
			f.root.Remove(part)
			return errors.New("the server sent another part than asked for")
		}
		now.Size, _ = strconv.ParseInt(m[2], 10, 64)
	case code == http.StatusOK:
		have = 0
	case code == http.StatusRequestedRangeNotSatisfiable:
		f.root.Remove(part)
		return errors.New("the server refused to resume")
	case code == http.StatusTooManyRequests || code == http.StatusRequestTimeout || code >= 500:
		return fmt.Errorf("the server answered %s", resp.Status)
	default:
		return permanent{fmt.Errorf("the server answered %s", resp.Status)}
	}
	if err := plausible(it, now.Size, resp.Header.Get("Content-Type")); err != nil {
		return permanent{err}
	}
	if err := f.roomFor(part, now.Size-have); err != nil {
		return permanent{err}
	}
	data, err := json.Marshal(now)
	if err != nil {
		return err
	}
	mode := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if have == 0 {
		mode |= os.O_TRUNC
	}
	out, err := f.root.OpenFile(part, mode, 0o644)
	if err != nil {
		return permanent{err}
	}
	defer out.Close()
	if err := f.root.WriteFile(part+".json", data, 0o600); err != nil {
		return permanent{err}
	}
	if err := f.copy(ctx, stop, out, resp.Body); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if got := f.sizeOf(part); now.Size > 0 && got != now.Size {
		return fmt.Errorf("got %d of %d bytes", got, now.Size)
	} else if it.Size > 0 && got != it.Size {
		return permanent{fmt.Errorf("got %d bytes, expected %d", got, it.Size)}
	} else if got == 0 {
		return permanent{errors.New("the server sent an empty file")}
	}
	return nil
}

func (f *Fetcher) copy(ctx context.Context, stop func(), out io.Writer, in io.Reader) error {
	stalled := time.AfterFunc(f.Stall, stop)
	defer stalled.Stop()
	buf := make([]byte, chunk)
	for {
		stalled.Reset(f.Stall)
		n, err := in.Read(buf)
		stalled.Stop()
		if n > 0 {
			f.received.Add(int64(n))
			if _, err := out.Write(buf[:n]); err != nil {
				return permanent{err}
			}
			limit := &f.limit
			if f.Shared != nil {
				limit = &f.Shared.limiter
			}
			if err := limit.wait(ctx, n); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return withoutAddress(err)
		}
	}
}

// plausible catches answers that are no error and still not the file, such as a login page.
func plausible(it Item, size int64, kind string) error {
	if it.Size > 0 && size > 0 && size != it.Size {
		return fmt.Errorf("the server has %d bytes, expected %d", size, it.Size)
	}
	page, _, _ := mime.ParseMediaType(kind)
	wanted := slices.Contains([]string{".html", ".htm", ".xhtml"}, strings.ToLower(path.Ext(it.Name)))
	if page == "text/html" && !wanted && it.SHA256 == "" {
		return errors.New("the server sent a web page instead of the file. It may want a login, or the address is that of a page about the file")
	}
	return nil
}

// tagOf is empty when the server gives nothing that proves a later answer is the same file.
func tagOf(resp *http.Response) string {
	if tag := resp.Header.Get("ETag"); tag != "" && !strings.HasPrefix(tag, "W/") {
		return tag
	}
	return resp.Header.Get("Last-Modified")
}

// note adds a finished file to the list in the folder: checksum, size, name and address.
func (f *Fetcher) note(it Item, sum string, size int64) error {
	f.record.Lock()
	defer f.record.Unlock()
	if f.noted[it.Name] == sum {
		return nil
	}
	f.noted[it.Name] = sum
	f.unlink(recordName)
	out, err := f.root.OpenFile(recordName, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s  %d  %s  %s\n", sum, size, it.Name, shown(it.URL))
	return errors.Join(err, out.Close())
}

func (f *Fetcher) forget(part string) { f.root.Remove(part + ".json") }

func (f *Fetcher) hash(name string) (string, int64, error) {
	in, err := f.root.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	h := sha256.New()
	n, err := io.Copy(h, in)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func (f *Fetcher) sizeOf(name string) int64 {
	info, err := f.root.Stat(name)
	if err != nil {
		return 0
	}
	return info.Size()
}

func freeSpace(dir string) (int64, error) {
	var disk syscall.Statfs_t
	err := syscall.Statfs(dir, &disk)
	return int64(disk.Bavail) * int64(disk.Bsize), err
}

// withoutAddress drops the address from an error of net/http, because its query may hold a key.
func withoutAddress(err error) error {
	var wrapped interface{ Unwrap() error }
	if errors.As(err, &wrapped) && strings.Contains(err.Error(), "://") {
		return wrapped.Unwrap()
	}
	return err
}

// Bytes writes a size the way people read it.
func Bytes(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.0f MB", float64(n)/1e6)
	}
	return fmt.Sprintf("%.0f KB", float64(n)/1e3)
}
