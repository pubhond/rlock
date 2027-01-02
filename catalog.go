package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pubhond/rlock/catalog"
	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/download/queue"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/remote"
)

// catalogDir returns the catalog store folder: -dir or the default place.
func catalogDir(dir string) string {
	if dir != "" {
		return dir
	}
	return catalog.DefaultDir()
}

// catalogCmd dispatches the rlock catalog subcommands. The whole command is
// behind the "catalog" feature, like the dashboard's catalog routes.
func catalogCmd(args []string) int {
	if len(args) == 0 {
		return misused("catalog", "expected a command after catalog")
	}
	// Help is there whether or not the catalog is switched on.
	help := slices.ContainsFunc(args[1:], isHelpFlag)
	cwd, _ := os.Getwd()
	cfg, err := match.Load(match.GlobalPath(), cwd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] config:", err)
	}
	// Asking a host for something needs the catalog there, not here.
	switch args[0] {
	case "request", "status", "cancel", "retry", "approve":
		if help || remote.Features(cfg).Catalog || hasRemote() {
			return catalogOrderCmd(args[0], args[1:])
		}
	}
	if !help && !remote.Features(cfg).Catalog {
		fmt.Fprintln(os.Stderr, "[rlock]", offError("the catalog is", "catalog"))
		return 1
	}
	switch args[0] {
	case "worker":
		return catalogWorkerCmd(args[1:])
	case "queue":
		return catalogQueueCmd(os.Stdin, os.Stdout)
	case "list":
		return catalogListCmd(args[1:])
	case "add":
		return catalogAddCmd(args[1:])
	case "sync":
		return catalogSyncCmd(args[1:])
	case "rm":
		return catalogRmCmd(args[1:])
	}
	return misused("catalog", "unknown command %q", args[0])
}

// catalogFail reports a runtime error and exits non-zero.
func catalogFail(err error) int {
	fmt.Fprintln(os.Stderr, "[rlock]", err)
	return 1
}

// entrySize writes a size the way the download package does, or a dash for none.
func entrySize(n int64) string {
	if n == 0 {
		return "-"
	}
	return download.Bytes(n)
}

func catalogListCmd(args []string) int {
	fs := flag.NewFlagSet("catalog list", flag.ContinueOnError)
	dir := fs.String("dir", "", "catalog folder (default ~/.local/state/rlock/catalog)")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	entries, err := (catalog.Store{Dir: catalogDir(*dir)}).List()
	// A missing folder is an empty catalog; one corrupt entry is reported but
	// never hides the rest.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, "[rlock] catalog:", err)
	}
	if entries == nil {
		entries = []catalog.Entry{}
	}
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(entries)
		return 0
	}
	if len(entries) == 0 {
		fmt.Println("the catalog is empty")
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tKIND\tPROVIDER\tLICENCE\tSIZE\tSOURCE")
	for _, e := range entries {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", e.Name, e.Kind, e.Provider, e.Licence, entrySize(e.Size), e.Source)
	}
	tw.Flush()
	return 0
}

// catalogArg parses flags that may stand before and behind one word. what says
// what the word is, for when it is missing. Without what, it may be left out.
func catalogArg(fs *flag.FlagSet, args []string, what string) (word string, code int, ok bool) {
	var words []string
	for {
		if code, ok := parse(fs, args, -1); !ok {
			return "", code, false
		}
		if fs.NArg() == 0 {
			break
		}
		words, args = append(words, fs.Arg(0)), fs.Args()[1:]
	}
	switch {
	case len(words) > 1:
		return "", misused(fs.Name(), "unexpected %q", words[1]), false
	case len(words) == 1:
		return words[0], 0, true
	case what != "":
		return "", misused(fs.Name(), "expected %s", what), false
	}
	return "", 0, true
}

func catalogAddCmd(args []string) int {
	fs := flag.NewFlagSet("catalog add", flag.ContinueOnError)
	dir := fs.String("dir", "", "catalog folder (default ~/.local/state/rlock/catalog)")
	var req catalog.Request
	fs.StringVar(&req.Name, "name", "", "name of the entry, and of its folder in the library (default that of the source, in small letters)")
	fs.StringVar((*string)(&req.Kind), "kind", "", "model or dataset, for a repo name that is both")
	fs.StringVar(&req.Provider, "provider", "", "http or huggingface (default what the reference looks like)")
	fs.StringVar(&req.About, "about", "", "what it is, when the source does not say")
	fs.StringVar(&req.Licence, "licence", "", "its licence, when the source does not say")
	fs.StringVar(&req.Licence, "license", "", "same as -licence")
	fs.StringVar(&req.SHA256, "sha256", "", "checksum that the file must have, for a single file")
	ref, code, ok := catalogArg(fs, args, "a HuggingFace repo or the address of a file")
	if !ok {
		return code
	}
	req.Ref = ref
	ctx, stop := interruptible()
	defer stop()
	entry, err := catalog.Describe(ctx, req)
	if err != nil {
		return catalogFail(err)
	}
	entry.Added = time.Now()
	if err := (catalog.Store{Dir: catalogDir(*dir)}).Add(entry); err != nil {
		return catalogFail(err)
	}
	printEntry(entry)
	return 0
}

func printEntry(e catalog.Entry) {
	if e.Kind != "" {
		fmt.Printf("%s (%s)\n", e.Name, e.Kind)
	} else {
		fmt.Println(e.Name)
	}
	if e.Description != "" {
		fmt.Println(e.Description)
	}
	fmt.Printf("provider: %s\n", e.Provider)
	fmt.Printf("licence:  %s\n", e.Licence)
	fmt.Printf("size:     %s in %d files\n", entrySize(e.Size), len(e.Files))
	if e.Source != "" {
		fmt.Printf("source:   %s\n", e.Source)
	}
}

// catalogSyncOrder is what the receiving side of catalog sync reads from stdin.
type catalogSyncOrder struct {
	Entry catalog.Entry `json:"entry"`
	queue.Order
}

func catalogSyncCmd(args []string) int {
	fs := flag.NewFlagSet("catalog sync", flag.ContinueOnError)
	dir := fs.String("dir", "", "catalog folder (default ~/.local/state/rlock/catalog)")
	pc := fs.Bool("pc", false, "download on the PC")
	rate := fs.String("rate", "", "highest speed of all files together, such as 700k or 2m (default download_rate in the config, else no limit)")
	parallel := fs.Int("parallel", 4, "how many files at the same time, at most 16")
	serve := fs.Bool("serve", false, "used by -pc on the other side")
	name, code, ok := catalogArg(fs, args, "")
	switch {
	case !ok:
		return code
	case *serve:
		return queue.Serve(os.Stdin, os.Stdout, receiveSync)
	case name == "":
		return misused("catalog sync", "expected the name of an entry")
	}
	cwd, _ := os.Getwd()
	cfg, err := match.Load(match.GlobalPath(), cwd)
	if err != nil {
		return catalogFail(err)
	}
	order := queue.Order{Parallel: *parallel}
	if order.Rate, err = download.ParseRate(cmp.Or(*rate, cfg.DownloadRate)); err != nil {
		return catalogFail(err)
	}
	if *parallel < 1 || *parallel > 16 {
		return catalogFail(errors.New("-parallel needs a number from 1 to 16"))
	}
	entry, err := (catalog.Store{Dir: catalogDir(*dir)}).Get(name)
	if err != nil {
		return catalogFail(err)
	}
	// Downloads share the internet line, so this one takes its turn as well.
	res, err := lock.Open(lock.DefaultRoot(), queue.Resource)
	if err != nil {
		return catalogFail(err)
	}
	id := identify(cwd, cfg)
	order.Project = id.Project
	t := queue.Turns{Res: res, Turn: queue.Turn, Me: lock.Info{Project: id.Project, Worktree: id.Worktree, Cwd: cwd, PID: os.Getpid()}}
	var place string
	var via func(context.Context, catalogSyncOrder, func(queue.Event)) error
	if *pc {
		d, err := remote.NewDownloader(remoteConfig())
		if err != nil {
			return catalogFail(err)
		}
		t.Host, t.Await, place = d.Host(), d.Await, d.Host()+":/datasets/"+entry.Name
		via = func(ctx context.Context, o catalogSyncOrder, tell func(queue.Event)) error {
			return queue.Send(d.ServeCommand(ctx, "catalog", "sync", "-serve"), o, tell)
		}
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return catalogFail(err)
		}
		lib, err := remote.OpenLibrary(home)
		if err != nil {
			return catalogFail(err)
		}
		if err := lib.Free(syncDataset(entry, ""), entry.Origin()); err != nil {
			return catalogFail(err)
		}
		place = filepath.Join(lib.Dir, entry.Name)
		via = func(ctx context.Context, o catalogSyncOrder, tell func(queue.Event)) error {
			return syncInto(ctx, lib, o, tell)
		}
	}
	ctx, stop := interruptible()
	defer stop()
	files, err := catalog.Resolve(ctx, entry)
	if err != nil {
		return catalogFail(err)
	}
	if order.Items, err = catalog.Items(files); err != nil {
		return catalogFail(err)
	}
	t.Me.Command = fmt.Sprintf("sync %s to %s", entry.Name, place)
	var results []download.Result
	t.Via = func(ctx context.Context, o queue.Order, tell func(queue.Event)) error {
		return via(ctx, catalogSyncOrder{Entry: entry, Order: o}, func(e queue.Event) {
			if e.Result != nil {
				results = append(results, *e.Result)
			}
			tell(e)
		})
	}
	code = t.Run(ctx, order)
	printSyncResults(results, place)
	return code
}

// receiveSync is the side that receives a catalog sync on the PC.
func receiveSync(ctx context.Context, home string, order catalogSyncOrder, tell func(queue.Event)) error {
	lib, err := remote.OpenLibrary(home)
	if err != nil {
		return err
	}
	return syncInto(ctx, lib, order, tell)
}

func syncDataset(e catalog.Entry, by string) remote.Dataset {
	d := remote.Dataset{Name: e.Name, About: e.Description, Licence: e.Licence, AddedBy: by}
	if e.Source != "" {
		d.Sources = []string{e.Source}
	}
	return d
}

// syncInto puts the files of an entry into a dataset of the library. A file that
// fails is told, not returned as an error. However it ends, the dataset says
// whether it is complete.
func syncInto(ctx context.Context, lib remote.Library, order catalogSyncOrder, tell func(queue.Event)) error {
	e := order.Entry
	names := make([]string, len(order.Items))
	for i, it := range order.Items {
		names[i] = it.Name
	}
	dir, err := lib.BeginFrom(syncDataset(e, order.Project), e.Origin(), names)
	if err != nil {
		return err
	}
	failed := order.Failed
	f := download.New(dir, order.Rate, order.Parallel)
	err = queue.Follow(f, func(report func(download.Result)) error { return catalog.Fetch(ctx, f, order.Items, report) }, func(ev queue.Event) {
		failed = failed || ev.Result != nil && ev.Result.Error != ""
		tell(ev)
	})
	return errors.Join(err, lib.End(e.Name, err == nil && !failed))
}

func printSyncResults(results []download.Result, place string) {
	slices.SortFunc(results, func(a, b download.Result) int { return strings.Compare(a.Name, b.Name) })
	for _, r := range results {
		switch at := place + "/" + r.Name; {
		case r.Error != "":
			fmt.Printf("failed: %s: %s\n", r.Name, r.Error)
		case r.Had:
			fmt.Printf("skipped: %s (already there)\n", at)
		default:
			fmt.Printf("saved: %s\n", at)
		}
	}
}

func catalogRmCmd(args []string) int {
	fs := flag.NewFlagSet("catalog rm", flag.ContinueOnError)
	dir := fs.String("dir", "", "catalog folder (default ~/.local/state/rlock/catalog)")
	files := fs.Bool("files", false, "also delete the files that the catalog brought into the library of this machine")
	name, code, ok := catalogArg(fs, args, "the name of an entry")
	if !ok {
		return code
	}
	store := catalog.Store{Dir: catalogDir(*dir)}
	entry, err := store.Get(name)
	if err != nil {
		return catalogFail(err)
	}
	said := ""
	if *files {
		if said, err = removeFiles(entry); err != nil {
			return catalogFail(fmt.Errorf("%w. The entry is still in the catalog: without -files only the entry is removed", err))
		}
	}
	if err := store.Delete(name); err != nil {
		return catalogFail(err)
	}
	fmt.Printf("removed %s from the catalog%s\n", name, said)
	return 0
}

// removeFiles deletes what an entry brought into the library of this machine,
// and says what happened.
func removeFiles(entry catalog.Entry) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	lib, err := remote.OpenLibrary(home)
	if errors.Is(err, remote.ErrNoLibrary) {
		return ". This machine has no dataset library, so no files were deleted", nil
	}
	if err != nil {
		return "", err
	}
	removed, left, err := lib.RemoveFrom(entry.Name, entry.Origin())
	switch {
	case errors.Is(err, os.ErrNotExist):
		return ". Its files are not in the library of this machine, so none were deleted", nil
	case err != nil:
		return "", err
	case left > 0:
		return fmt.Sprintf(", and deleted %d files. %d files that it did not bring are still in %s", removed, left, filepath.Join(lib.Dir, entry.Name)), nil
	}
	return fmt.Sprintf(", and deleted its %d files", removed), nil
}
