package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/download/queue"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
)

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
	order := queue.Order{To: *to, Parallel: *parallel}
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
	var via func(context.Context, queue.Order, func(queue.Event)) error = downloadHere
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
		via = func(ctx context.Context, o queue.Order, tell func(queue.Event)) error {
			return receive(ctx, home, o, tell)
		}
		place = filepath.Join(library.Dir, *dataset)
	case *to == "":
		if order.To, err = defaultFolder(home, id.Project); err != nil {
			return fail(err)
		}
		if order.To == "" {
			return fail(fmt.Errorf("-to needs a folder, or set downloads_dir in %s", match.GlobalPath()))
		}
		place = order.To
		fmt.Fprintln(os.Stderr, "[rlock] saving to", place)
	default:
		if order.To, err = filepath.Abs(*to); err != nil {
			return fail(err)
		}
		if order.Within, err = remote.CacheOf(home, order.To); err != nil {
			return fail(err)
		}
		place = order.To
	}
	res, err := lock.Open(lock.DefaultRoot(), queue.Resource)
	if err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	what := fmt.Sprintf("download %d files to %s", len(order.Items), place)
	if len(order.Items) == 1 {
		what = fmt.Sprintf("download %s to %s", order.Items[0].Name, place)
	}
	t := queue.Turns{Res: res, Me: lock.Info{Project: id.Project, Worktree: id.Worktree, Cwd: cwd, Command: what, PID: os.Getpid()}, Turn: queue.Turn, Via: via, Host: host, Await: await}
	return t.Run(ctx, order)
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

func downloadHere(ctx context.Context, order queue.Order, tell func(queue.Event)) error {
	f := download.New(order.To, order.Rate, order.Parallel)
	f.Within = order.Within
	return queue.Follow(f, func(report func(download.Result)) error { return f.Run(ctx, order.Items, report) }, tell)
}

// downloadThere downloads on the PC while this side holds the turn.
func downloadThere(d remote.Downloader) func(context.Context, queue.Order, func(queue.Event)) error {
	return func(ctx context.Context, order queue.Order, tell func(queue.Event)) error {
		return queue.Send(d.Command(ctx), order, tell)
	}
}

// serveDownloads is the side that receives the files.
func serveDownloads(in io.Reader, out io.Writer) int {
	return queue.Serve(in, out, func(ctx context.Context, home string, order queue.Order, tell func(queue.Event)) error {
		if err := download.Check(order.Items); err != nil {
			return err
		}
		return receive(ctx, home, order, tell)
	})
}

// receive puts the files of an order on this machine.
func receive(ctx context.Context, home string, order queue.Order, tell func(queue.Event)) error {
	lib, order, there, err := placeDownloads(home, order)
	if err != nil {
		return err
	}
	for _, r := range there {
		tell(queue.Event{Result: &r})
	}
	if len(order.Items) == 0 {
		return nil
	}
	failed := order.Failed
	err = downloadHere(ctx, order, func(e queue.Event) {
		failed = failed || e.Result != nil && e.Result.Error != ""
		tell(e)
	})
	if order.Dataset != nil {
		err = errors.Join(err, lib.End(order.Dataset.Name, err == nil && !failed))
	}
	return err
}

// defaultFolder is where a download without -to goes: a folder of the project
// in the folder with the name downloads. It is empty when no setting names one.
func defaultFolder(home, project string) (string, error) {
	dir, err := remote.DownloadsFolder(home)
	if err != nil || dir == "" {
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
func placeDownloads(home string, order queue.Order) (remote.Library, queue.Order, []download.Result, error) {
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
			order.Within, to, err = remote.CacheFolder(home, order.Project, order.To)
		default:
			to, err = defaultFolder(home, order.Project)
			switch {
			case err != nil:
			case to == "":
				err = fmt.Errorf("-to needs a folder, or downloads_dir in %s on the machine that downloads", match.GlobalPath())
			default:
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
