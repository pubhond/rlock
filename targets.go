package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/pubhond/rlock/match"
)

// pcAllowed says whether runs may go to the PC. A config that cannot be read
// sends nothing away.
func pcAllowed() bool {
	cfg, err := match.Load(match.GlobalPath(), "")
	return err == nil && cfg.Allows("pc")
}

// mayStart refuses, and says why, to wake workers of a target that is off, which
// would be paid for. Collecting and cancelling what was sent there stay possible.
func mayStart(target string) bool {
	cfg, err := match.Load(match.GlobalPath(), "")
	switch {
	case os.Getenv("RLOCK_HELD") != "" || os.Getenv("RLOCK_WORKER") != "":
		fmt.Fprintf(os.Stderr, "[rlock] a job cannot start %s, because that costs money. Only the user starts it, outside rlock run.\n", target)
	case err != nil:
		fmt.Fprintln(os.Stderr, "[rlock] nothing is started while the config cannot be read:", err)
	case !cfg.Allows(target):
		fmt.Fprintf(os.Stderr, "[rlock] %s is off: %s has \"allow\": false for it. See rlock targets.\n", target, match.GlobalPath())
	default:
		return true
	}
	return false
}

// targetsCmd shows where runs may go and what each place is for.
func targetsCmd(args []string) int {
	fs := flag.NewFlagSet("targets", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	cfg, err := match.Load(match.GlobalPath(), "")
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock] config:", err)
		return exitUsage
	}
	places := cfg.Places(match.GlobalPath())
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(places)
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TARGET\tSTATE\tUSE IT FOR")
	for _, p := range places {
		state := "allowed"
		switch {
		case !p.Configured:
			state = "not set up"
		case !p.Allowed:
			state = "off"
		case !p.Up:
			state = "no worker up"
		case p.Billed:
			state = "allowed, billed"
		}
		use := p.Rule()
		if !p.Configured || !p.Allowed {
			use = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", p.Name, state, use)
	}
	tw.Flush()
	return 0
}
