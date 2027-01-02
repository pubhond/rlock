package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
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

const (
	downloadResource = remote.DownloadQueue
	downloadTurn     = 15 * time.Minute
	downloadBeat     = 10 * time.Second
	downloadSilence  = 90 * time.Second
	progressEvery    = time.Minute
)

// downloadOrder is what the receiving side reads from stdin.
type downloadOrder struct {
	Project  string          `json:"project"`
	To       string          `json:"to"`
	Rate     int64           `json:"rate"`
	Parallel int             `json:"parallel"`
	Items    []download.Item `json:"items"`
	Dataset  *remote.Dataset `json:"dataset,omitempty"`
	Failed   bool            `json:"failed,omitempty"` // a file failed in an earlier turn

	within string
}

// downloadEvent is a line that the receiving side writes to stdout.
type downloadEvent struct {
	Result   *download.Result `json:"result,omitempty"`
	Received int64            `json:"received,omitempty"`
	Error    string           `json:"error,omitempty"`
	End      bool             `json:"end,omitempty"`
}

func downloadCmd(args []string) int {
	fs := flag.NewFlagSet("download", flag.ContinueOnError)
	pc := fs.Bool("pc", false, "download on the PC")
	to := fs.String("to", "", "folder for the files (default the folder of the project in downloads_dir)")
	list := fs.String("list", "", "file with one download per line, or - to read them from stdin")
	rate := fs.String("rate", "", "highest speed of all files together, in bytes per second, such as 700k or 2m (default download_rate in the config, else no limit)")
	parallel := fs.Int("parallel", 4, "how many files at the same time, at most 16")
	sum := fs.String("sha256", "", "checksum that the file must have, for a single URL")
	dataset := fs.String("dataset", "", "add the files to this dataset in the library, instead of -to")
	about := fs.String("about", "", "what the dataset is. A new one needs it")
	var licence string
	fs.StringVar(&licence, "licence", "", "licence of the dataset. A new one needs it")
	fs.StringVar(&licence, "license", "", "same as -licence")
	serve := fs.Bool("serve", false, "used by -pc on the other side")
	if code, ok := parse(fs, args, -1); !ok {
		return code
	}
	if *serve {
		return serveDownloads(os.Stdin, os.Stdout)
	}
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return exitUsage
	}
	cwd, _ := os.Getwd()
	cfg, err := match.Load(match.GlobalPath(), cwd)
	if err != nil {
		return fail(err)
	}
	switch on := remote.Features(cfg); {
	case !on.Downloads:
		return fail(offError("downloads are", "downloads"))
	case *dataset != "" && !on.Datasets:
		return fail(offError("datasets are", "datasets"))
	}
	order := downloadOrder{To: *to, Parallel: *parallel}
	if order.Rate, err = download.ParseRate(cmp.Or(*rate, cfg.DownloadRate)); err != nil {
		return fail(err)
	}
	if order.Items, err = downloadItems(*list, *sum, fs.Args()); err != nil {
		return fail(err)
	}
	if *parallel < 1 || *parallel > 16 {
		return fail(errors.New("-parallel needs a number from 1 to 16"))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	var library remote.Library
	if *dataset != "" {
		if *to != "" {
			return fail(errors.New("-dataset has a folder of its own, so leave out -to"))
		}
		// The library of this machine comes first. Without one, the PC keeps it.
		if !*pc {
			library, err = remote.OpenLibrary(home)
			switch {
			case errors.Is(err, remote.ErrNoLibrary) && hasRemote():
				*pc = true
			case err != nil:
				return fail(err)
			}
		}
	} else if *about != "" || licence != "" {
		return fail(errors.New("-about and -licence go with -dataset"))
	}
	id := identify(cwd, cfg)
	order.Project = id.Project
	if *dataset != "" {
		order.Dataset = &remote.Dataset{Name: *dataset, About: *about, Licence: licence, AddedBy: strings.TrimSuffix(id.Project+" "+id.Worktree, " ")}
	}
	var via func(context.Context, downloadOrder, func(downloadEvent)) error = downloadHere
	var host string
	var await func(context.Context) bool
	var place string
	switch {
	case *pc:
		d, err := remote.NewDownloader(filepath.Join(filepath.Dir(match.GlobalPath()), "remote.json"))
		if err != nil {
			return fail(err)
		}
		via, host, await, place = downloadThere(d), d.Host(), d.Await, d.Host()+":"+*to
		switch {
		case *dataset != "":
			place = d.Host() + ":/datasets/" + *dataset
		case *to == "":
			place = "the downloads folder of " + d.Host()
		}
	case *dataset != "":
		via = func(ctx context.Context, o downloadOrder, tell func(downloadEvent)) error {
			return receive(ctx, home, o, tell)
		}
		place = filepath.Join(library.Dir, *dataset)
	case *to == "":
		if cfg.DownloadsDir == "" {
			return fail(fmt.Errorf("-to needs a folder, or set downloads_dir in %s", match.GlobalPath()))
		}
		if order.To, err = defaultFolder(home, cfg.DownloadsDir, id.Project); err != nil {
			return fail(err)
		}
		place = order.To
		fmt.Fprintln(os.Stderr, "[rlock] saving to", place)
	default:
		if order.To, err = filepath.Abs(*to); err != nil {
			return fail(err)
		}
		if order.within, err = remote.CacheOf(home, order.To); err != nil {
			return fail(err)
		}
		place = order.To
	}
	res, err := lock.Open(lock.DefaultRoot(), downloadResource)
	if err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	what := fmt.Sprintf("download %d files to %s", len(order.Items), place)
	if len(order.Items) == 1 {
		what = fmt.Sprintf("download %s to %s", order.Items[0].Name, place)
	}
	t := turns{res: res, me: lock.Info{Project: id.Project, Worktree: id.Worktree, Cwd: cwd, Command: what, PID: os.Getpid()}, turn: downloadTurn, via: via, host: host, await: await}
	return t.run(ctx, order)
}

func downloadItems(list, sum string, urls []string) ([]download.Item, error) {
	var items []download.Item
	for _, u := range urls {
		items = append(items, download.Item{URL: u})
	}
	if sum != "" {
		if len(items) != 1 || list != "" {
			return nil, errors.New("-sha256 goes with a single URL. In a list, put sha256=... behind the address")
		}
		items[0].SHA256 = sum
	}
	if list != "" {
		in := os.Stdin
		if list != "-" {
			f, err := os.Open(list)
			if err != nil {
				return nil, err
			}
			defer f.Close()
			in = f
		}
		more, err := download.ReadList(in)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", list, err)
		}
		items = append(items, more...)
	}
	return items, download.Check(items)
}

// turns downloads in turns with everything else that uses the internet line.
type turns struct {
	res  *lock.Resource
	me   lock.Info
	turn time.Duration
	via  func(context.Context, downloadOrder, func(downloadEvent)) error

	// Only for downloads on another machine: its name, and how to wait until it answers again.
	host  string
	await func(context.Context) bool
}

func (t turns) run(ctx context.Context, order downloadOrder) int {
	total, failed := len(order.Items), []download.Result{}
	had, bytes := 0, int64(0)
	for len(order.Items) > 0 {
		lease, err := t.wait(ctx)
		if err != nil {
			return t.interrupted(len(order.Items))
		}
		mine, yield := context.WithCancel(ctx)
		go t.yieldAfter(mine, t.turn, yield)
		ended := map[string]bool{}
		started, printed, received := time.Now(), time.Now(), int64(0)
		fmt.Fprintf(os.Stderr, "[rlock] downloading, %d of %d files to go.\n", len(order.Items), total)
		tell := func(e downloadEvent) {
			received = max(received, e.Received)
			if r := e.Result; r != nil {
				ended[r.Name] = true
				switch {
				case r.Error != "":
					failed = append(failed, *r)
					fmt.Fprintf(os.Stderr, "[rlock] FAILED %s: %s\n", r.Name, r.Error)
				case r.Had:
					had++
					if r.Note != "" {
						fmt.Fprintf(os.Stderr, "[rlock] not downloaded again: %s is %s\n", r.Name, r.Note)
					}
				default:
					bytes += r.Size
					if total <= 20 {
						fmt.Fprintf(os.Stderr, "[rlock] complete: %s, %s, sha256 %s\n", r.Name, download.Bytes(r.Size), r.SHA256)
					}
				}
			}
			if time.Since(printed) >= progressEvery {
				printed = time.Now()
				fmt.Fprintf(os.Stderr, "[rlock] %d of %d files to go, %s in this turn (%s/s).\n", len(order.Items)-len(ended), total, download.Bytes(received), download.Bytes(int64(float64(received)/time.Since(started).Seconds())))
			}
		}
		// When the connection drops, the other side stops and this side starts it again.
		lost := false
		for again := true; again; {
			err = t.via(mine, order, tell)
			order.Failed = len(failed) > 0
			order.Items = slices.DeleteFunc(slices.Clone(order.Items), func(i download.Item) bool { return ended[i.Name] })
			clear(ended)
			lost = mine.Err() == nil && len(order.Items) > 0 && remote.ConnectionLost(err)
			again = lost && t.reconnect(mine, yield)
		}
		gaveWay := mine.Err() != nil
		yield()
		lease.Release()
		if gaveWay && ctx.Err() == nil && len(order.Items) > 0 {
			fmt.Fprintln(os.Stderr, "[rlock] letting another download go first. This one continues where it stopped.")
			gaveWay = !lost || t.await(ctx)
		}
		switch {
		case ctx.Err() != nil:
			return t.interrupted(len(order.Items))
		case err != nil && !gaveWay && len(order.Items) > 0:
			fmt.Fprintf(os.Stderr, "[rlock] stopped with %d files to go: %v. Run the same command again to continue.\n", len(order.Items), err)
			return 1
		}
	}
	fmt.Fprintf(os.Stderr, "[rlock] %d of %d files complete (%d were there already, %s downloaded), %d failed.\n", total-len(failed), total, had, download.Bytes(bytes), len(failed))
	if len(failed) > 0 {
		return 1
	}
	return 0
}

func (t turns) interrupted(left int) int {
	fmt.Fprintf(os.Stderr, "[rlock] interrupted with %d files to go. Run the same command again to continue.\n", left)
	return exitSignal
}

func (t turns) wait(ctx context.Context) (*lock.Lease, error) {
	last, printed := -1, time.Time{}
	return t.res.Acquire(ctx, t.me, func(w lock.Wait) {
		if w.Position == last && time.Since(printed) < 10*repeatEvery {
			return
		}
		last, printed = w.Position, time.Now()
		if w.Holder != nil {
			fmt.Fprintf(os.Stderr, "[rlock] waiting for the internet line, #%d in the queue. Now: %s. This starts by itself, so do not download it another way.\n", w.Position+1, w.Holder.Label())
		}
	})
}

// reconnect keeps the turn until the machine answers again, unless another download waits.
func (t turns) reconnect(mine context.Context, yield func()) bool {
	fmt.Fprintf(os.Stderr, "[rlock] lost the connection to %s, trying to reconnect. The download continues where it stopped.\n", t.host)
	away, back := context.WithCancel(mine)
	defer back()
	go t.yieldAfter(away, 0, yield)
	return t.await(mine)
}

// yieldAfter ends the turn once it lasted this long and another download waits.
func (t turns) yieldAfter(ctx context.Context, turn time.Duration, yield func()) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(turn):
	}
	for len(t.res.State().Queue) == 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(t.res.Poll * 8):
		}
	}
	yield()
}

func downloadHere(ctx context.Context, order downloadOrder, tell func(downloadEvent)) error {
	f := download.New(order.To, order.Rate, order.Parallel)
	f.Within = order.within
	return follow(f, func(report func(download.Result)) error { return f.Run(ctx, order.Items, report) }, tell)
}

// follow tells about every file that ends during run, and how much came in.
func follow(f *download.Fetcher, run func(report func(download.Result)) error, tell func(downloadEvent)) error {
	events, done := make(chan downloadEvent), make(chan error, 1)
	go func() {
		done <- run(func(r download.Result) { events <- downloadEvent{Result: &r, Received: f.Received()} })
		close(events)
	}()
	tick := time.NewTicker(downloadBeat)
	defer tick.Stop()
	for {
		select {
		case e, ok := <-events:
			if !ok {
				return <-done
			}
			tell(e)
		case <-tick.C:
			tell(downloadEvent{Received: f.Received()})
		}
	}
}

// downloadThere downloads on the PC while this side holds the turn.
func downloadThere(d remote.Downloader) func(context.Context, downloadOrder, func(downloadEvent)) error {
	return func(ctx context.Context, order downloadOrder, tell func(downloadEvent)) error {
		return sendDownloads(d.Command(ctx), order, tell)
	}
}

// sendDownloads gives an order to a receiving side and passes on what it tells.
func sendDownloads(cmd *exec.Cmd, order any, tell func(downloadEvent)) error {
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		defer in.Close()
		if json.NewEncoder(in).Encode(order) != nil {
			return
		}
		tick := time.NewTicker(downloadBeat)
		defer tick.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-tick.C:
				if _, err := in.Write([]byte{'\n'}); err != nil {
					return
				}
			}
		}
	}()
	var last downloadEvent
	for lines := json.NewDecoder(out); ; {
		var e downloadEvent
		if lines.Decode(&e) != nil {
			break
		}
		last = e
		tell(e)
	}
	err = cmd.Wait()
	switch {
	case last.Error != "":
		return errors.New(last.Error)
	case last.End:
		return nil
	case err == nil:
		return errors.New("the other side stopped without a result")
	}
	return err
}

// serveDownloads is the side that receives the files.
func serveDownloads(in io.Reader, out io.Writer) int {
	return serveOrder(in, out, func(ctx context.Context, home string, order downloadOrder, tell func(downloadEvent)) error {
		if err := download.Check(order.Items); err != nil {
			return err
		}
		return receive(ctx, home, order, tell)
	})
}

// serveOrder reads one order, does it and tells how it goes. It stops when the
// caller goes silent.
func serveOrder[Order any](in io.Reader, out io.Writer, do func(context.Context, string, Order, func(downloadEvent)) error) int {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	lines, tell := bufio.NewReader(in), json.NewEncoder(out)
	var order Order
	line, err := lines.ReadBytes('\n')
	if err == nil {
		err = json.Unmarshal(line, &order)
	}
	home, homeErr := os.UserHomeDir()
	if err = errors.Join(err, homeErr); err != nil {
		tell.Encode(downloadEvent{Error: err.Error()})
		return 1
	}
	silent := time.AfterFunc(downloadSilence, stop)
	go func() {
		defer stop()
		for {
			if _, err := lines.ReadByte(); err != nil {
				return
			}
			silent.Reset(downloadSilence)
		}
	}()
	err = do(ctx, home, order, func(e downloadEvent) {
		if tell.Encode(e) != nil {
			stop()
		}
	})
	if err != nil {
		tell.Encode(downloadEvent{Error: err.Error()})
		return 1
	}
	tell.Encode(downloadEvent{End: true})
	return 0
}

// receive puts the files of an order on this machine.
func receive(ctx context.Context, home string, order downloadOrder, tell func(downloadEvent)) error {
	lib, order, there, err := placeDownloads(home, order)
	if err != nil {
		return err
	}
	for _, r := range there {
		tell(downloadEvent{Result: &r})
	}
	if len(order.Items) == 0 {
		return nil
	}
	failed := order.Failed
	err = downloadHere(ctx, order, func(e downloadEvent) {
		failed = failed || e.Result != nil && e.Result.Error != ""
		tell(e)
	})
	if order.Dataset != nil {
		err = errors.Join(err, lib.End(order.Dataset.Name, err == nil && !failed))
	}
	return err
}

// defaultFolder is where a download without -to goes: a folder of the project in downloads_dir.
func defaultFolder(home, setting, project string) (string, error) {
	dir, err := remote.Folder(home, "downloads_dir", setting)
	if err != nil {
		return "", err
	}
	// A project name that is no plain folder name could lead outside downloads_dir.
	if filepath.IsLocal(project) && !strings.ContainsAny(project, `/\`) {
		dir = filepath.Join(dir, project)
	}
	return dir, nil
}

// placeDownloads decides where the files go. What the dataset library has
// already is not downloaded into it again.
func placeDownloads(home string, order downloadOrder) (remote.Library, downloadOrder, []download.Result, error) {
	lib, libErr := remote.OpenLibrary(home)
	known := map[string][]download.Record{}
	if libErr == nil {
		known = lib.Known()
	}
	// Jobs see the library as /datasets only where there are containers.
	cfg, err := match.Load(match.GlobalPath(), "")
	if err != nil {
		return lib, order, nil, err
	}
	shown := func(at string) string {
		if remote.Features(cfg).Containers {
			return at
		}
		return lib.Local(at)
	}
	inLibrary := func(it download.Item) string {
		if it.SHA256 == "" && strings.Contains(it.URL, "?") {
			return ""
		}
		for _, r := range known[it.Address()] {
			if (it.SHA256 == "" || it.SHA256 == r.SHA256) && (it.Size == 0 || it.Size == r.Size) {
				return r.Name
			}
		}
		return ""
	}
	if order.Dataset == nil {
		var to string
		switch {
		case order.To != "":
			order.within, to, err = remote.CacheFolder(home, order.Project, order.To)
		case cfg.DownloadsDir == "":
			err = fmt.Errorf("-to needs a folder, or downloads_dir in %s on the machine that downloads", match.GlobalPath())
		default:
			if to, err = defaultFolder(home, cfg.DownloadsDir, order.Project); err == nil {
				fmt.Fprintln(os.Stderr, "[rlock] saving to", to)
			}
		}
		for _, it := range order.Items {
			if at := inLibrary(it); at != "" && err == nil {
				fmt.Fprintf(os.Stderr, "[rlock] %s is also in the dataset library, as %s.\n", it.Name, shown(at))
			}
		}
		order.To = to
		return lib, order, nil, err
	}
	if libErr != nil {
		return lib, order, nil, libErr
	}
	var there []download.Result
	var missing []download.Item
	d := *order.Dataset
	for _, it := range order.Items {
		if it.Name == "dataset.json" {
			return lib, order, nil, errors.New("the name dataset.json is taken by the library, so give the file another one")
		}
		at := inLibrary(it)
		if at != "" && !strings.HasPrefix(at, "/datasets/"+d.Name+"/") {
			there = append(there, download.Result{Name: it.Name, Had: true, Note: "in the library as " + shown(at)})
			continue
		}
		missing = append(missing, it)
		if source := it.Address(); len(order.Items) <= 20 {
			d.Sources = append(d.Sources, source)
		} else if source = source[:strings.LastIndex(source, "/")+1]; !slices.Contains(d.Sources, source) && len(d.Sources) < 20 {
			d.Sources = append(d.Sources, source)
		}
	}
	order.Items = missing
	if len(missing) == 0 {
		return lib, order, there, nil
	}
	order.To, err = lib.Begin(d)
	return lib, order, there, err
}

func datasetsCmd(args []string) int {
	fs := flag.NewFlagSet("datasets", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	pc := fs.Bool("pc", false, "ask the PC, also when this machine has a library")
	name := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	most := 1
	if name != "" {
		most = 0
	}
	if code, ok := parse(fs, args, most); !ok {
		return code
	}
	name = cmp.Or(name, fs.Arg(0))
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	var answer remote.LibraryReport
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	cwd, _ := os.Getwd()
	cfg, err := match.Load(match.GlobalPath(), cwd)
	if err != nil {
		return fail(err)
	}
	// A worker without a library says so itself, which names the missing setting.
	if !remote.Features(cfg).Datasets && (cfg.Features.Datasets != nil || !remote.IsWorker(home)) {
		return fail(offError("datasets are", "datasets"))
	}
	var lib remote.Library
	local := !*pc
	if local {
		if lib, err = remote.OpenLibrary(home); errors.Is(err, remote.ErrNoLibrary) && hasRemote() {
			local = false
		} else if err != nil {
			return fail(err)
		}
	}
	// Without containers there is no /datasets, so show where the files really are.
	mounted := !local || remote.Features(cfg).Containers
	if local {
		if answer, err = lib.Report(home); err != nil {
			return fail(err)
		}
		if name != "" {
			answer.Datasets = slices.DeleteFunc(answer.Datasets, func(d remote.Dataset) bool { return d.Name != name })
			if len(answer.Datasets) == 0 {
				return fail(fmt.Errorf("there is no dataset %q", name))
			}
			if answer.Files, err = lib.Files(name, 50); err != nil {
				return fail(err)
			}
		}
	} else {
		ctx, stop := interruptible()
		defer stop()
		ask := []string{"datasets", "-json"}
		if name != "" {
			if !remote.ValidDataset(name) {
				return fail(fmt.Errorf("%q is not a dataset name", name))
			}
			ask = append(ask, name)
		}
		if _, err := remote.Ask(ctx, remoteConfig(), &answer, ask...); err != nil {
			return fail(err)
		}
	}
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(answer)
		return 0
	}
	if name != "" {
		d := answer.Datasets[0]
		fmt.Printf("%s (%s)\n%s\nlicence:  %s\nsize:     %s in %d files\nadded:    %s by %s\n", d.Name, d.State, lock.Printable(d.About, 1000), lock.Printable(d.Licence, 200), download.Bytes(d.Bytes), d.Files, d.Added.Format("2006-01-02"), lock.Printable(d.AddedBy, 170))
		for _, s := range d.Sources {
			fmt.Println("source:  ", s)
		}
		if mounted {
			fmt.Printf("\nIn a job with -image:\n")
		} else {
			fmt.Printf("\nFiles:\n")
		}
		for _, f := range answer.Files {
			if !mounted {
				f = lib.Local(f)
			}
			fmt.Println(" ", f)
		}
		if more := d.Files - len(answer.Files); more > 0 {
			fmt.Printf("  and %d more\n", more)
		}
		return 0
	}
	if len(answer.Datasets) == 0 {
		fmt.Println("the dataset library is empty")
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tSIZE\tFILES\tLICENCE\tABOUT")
	for _, d := range answer.Datasets {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", d.Name, d.State, download.Bytes(d.Bytes), d.Files, lock.Printable(d.Licence, 200), lock.Printable(d.About, 1000))
	}
	tw.Flush()
	if answer.Disk != nil {
		var used int64
		for _, d := range answer.Datasets {
			used += d.DiskBytes
		}
		fmt.Printf("\nThey use %s. The disk has %s free of %s.\n", download.Bytes(used), download.Bytes(answer.Disk.Free), download.Bytes(answer.Disk.Bytes))
	}
	where := "A job with -image reads them in /datasets/<name>."
	if !mounted {
		where = "They are in " + filepath.Join(lib.Dir, "<name>") + "."
	}
	fmt.Println("\n" + where + " More about one: rlock datasets <name>")
	return 0
}
