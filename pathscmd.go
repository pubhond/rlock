package main

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/pubhond/rlock/paths"
	"github.com/pubhond/rlock/remote"
)

// whoWrites says what a write mode means for jobs.
var whoWrites = map[string]string{
	paths.WriteNone:    "no job",
	paths.WriteShared:  "every job",
	paths.WriteProject: "each project, in its own folder",
	paths.WriteJob:     "each job, in its own folder",
}

func pathsCmd(args []string) int {
	fs := flag.NewFlagSet("paths", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	pc := fs.Bool("pc", false, "ask the PC")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	report, err := readPaths(*pc)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(report)
		return 0
	}
	printPaths(os.Stdout, report)
	return 0
}

func readPaths(pc bool) (remote.PathsReport, error) {
	if !pc {
		home, err := os.UserHomeDir()
		if err != nil {
			return remote.PathsReport{}, err
		}
		return remote.Paths(home)
	}
	ctx, stop := interruptible()
	defer stop()
	var report remote.PathsReport
	host, err := remote.Ask(ctx, remoteConfig(), &report, "paths", "-json")
	report.Host = host
	return report, err
}

func printPaths(w io.Writer, r remote.PathsReport) {
	if len(r.Paths) == 0 {
		fmt.Fprintf(w, "No folder has a name%s. docs/paths.md says how to give one.\n", onHost(r.Host))
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tFOLDER\tWHO WRITES\tPROJECTS\tSET IN\tSTATE")
		var wrong []string
		for _, e := range r.Paths {
			projects, state := cmp.Or(strings.Join(e.Projects, ", "), "all"), e.State
			// The text of an error is too long for a column.
			if !slices.Contains([]string{paths.OK, paths.Missing, paths.NotMounted}, state) {
				wrong, state = append(wrong, e.Name+": "+state), "wrong, see below"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", e.Name, e.Folder, cmp.Or(whoWrites[e.Write], e.Write), projects, e.Source, state)
		}
		tw.Flush()
		r.Problems = append(wrong, r.Problems...)
	}
	for _, p := range r.Problems {
		fmt.Fprintln(w, "[rlock]", p)
	}
}

func onHost(host string) string {
	if host == "" {
		return " on this machine"
	}
	return " on " + host
}
