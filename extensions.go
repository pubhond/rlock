package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/extensions"
	"github.com/pubhond/rlock/joblog"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/mcp"
)

// coreCommands are the first words that rlock itself answers to. No extension may take one.
var coreCommands = []string{
	"help", "run", "local-worker", "ec2", "runpod", "worker", "status", "history", "draw", "logs", joblog.RelayCommand, "dashboard", "service", "init",
	"cleanup", "temperature", "hook", "job", "targets", "gpu", "images", "download", "datasets", "mcp", "extensions", "paths",
}

// loadExtensions finds the extensions of this machine. Only the global config
// switches one on: what a project folder says about them is never read.
func loadExtensions(host ext.Host) *ext.Set {
	// A broken config leaves them all off, and the command that needs it reports it.
	cfg, _ := match.Load(match.GlobalPath(), "")
	host.GlobalConfig, host.Parse, host.Misused = match.GlobalPath(), parse, misused
	return ext.Load(cfg, match.GlobalPath(), extensions.Bundled(), host, ext.Taken{Commands: coreCommands, Tools: mcp.ToolNames()})
}

func isExtension(word string) bool {
	_, ok := loadExtensions(ext.Host{}).Command(word)
	return ok
}

// extensionCmd runs a command of an extension. One that is off only says how to switch it on.
func extensionCmd(l *ext.Loaded, args []string) int {
	help := slices.ContainsFunc(args[1:], isHelpFlag)
	if len(args) == 1 && slices.ContainsFunc(l.Commands, func(c ext.Command) bool { return strings.HasPrefix(c.Name, args[0]+" ") }) {
		return misused(args[0], "expected a command after %s", args[0])
	}
	switch {
	case l.On, l.PassesOn(args) && hasRemote():
	case help && l.Bundled():
		// The help of a part that comes with rlock is there whether or not it is on.
	default:
		fmt.Fprintf(os.Stderr, "[rlock] the %s extension is off on this machine. To turn it on, add %s to %s\n", l.Name, l.SwitchOn(), match.GlobalPath())
		return 1
	}
	if help && !l.Bundled() {
		printPage(os.Stdout, strings.Join(slices.DeleteFunc(slices.Clone(args), isHelpFlag), " "), flag.NewFlagSet(args[0], flag.ContinueOnError))
		return 0
	}
	ctx, stop := interruptible()
	defer stop()
	return l.Ext().Command(ctx, args)
}

// withExtensions adds the help pages of the extensions: those that are on, and
// those that come with rlock, which say what they need while they are off.
func withExtensions(all []page, s, mine setup, needPC need) []page {
	for _, l := range loadExtensions(ext.Host{}).All {
		how := l.SwitchOn()
		if len(l.Needs) > 0 {
			how += fmt.Sprintf(` and "features": {%s}`, strings.Join(quoted(l.Needs), ", "))
		}
		how += " in config.json (docs/extensions.md)"
		part := "the " + l.Name + " extension"
		for _, c := range l.Commands {
			p := page{name: c.Name, group: c.Group, short: c.Short, text: c.Text, hidden: c.HiddenFlags, flags: map[string]need{}}
			p.needs = []need{{l.On || c.PassesOn && mine.remote, part, how}}
			if !strings.Contains(c.Name, " ") && p.group == "" {
				p.group = "Extensions"
			}
			for _, line := range c.Usage {
				line = strings.ReplaceAll(line, "{pc}", when(s.remote, "[-pc] "))
				p.usage = append(p.usage, strings.ReplaceAll(line, "{host}", when(s.remote, "[-host alias] ")))
			}
			for _, e := range c.Examples {
				p.examples = append(p.examples, example{e.Command, e.Does})
			}
			for _, f := range c.RemoteFlags {
				p.flags[f] = needPC
			}
			// A page goes behind the last one of its group, so that the group is listed once.
			at := len(all)
			for i, q := range all {
				if p.group != "" && q.group == p.group {
					at = i + 1
					for at < len(all) && all[at].group == "" {
						at++
					}
				}
			}
			all = slices.Insert(all, at, p)
		}
	}
	return all
}

func quoted(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = fmt.Sprintf("%q: true", n)
	}
	return out
}

// extensionsCmd lists what is installed and what is on.
func extensionsCmd(args []string) int {
	fs := flag.NewFlagSet("extensions", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	set := loadExtensions(ext.Host{})
	type row struct {
		Name    string `json:"name"`
		Kind    string `json:"kind"`
		On      bool   `json:"on"`
		Version string `json:"version,omitempty"`
		About   string `json:"about,omitempty"`
		Dir     string `json:"dir,omitempty"`
		Problem string `json:"problem,omitempty"`
	}
	rows := []row{}
	for _, l := range set.All {
		kind := "third-party"
		if l.Bundled() {
			kind = "bundled"
		}
		rows = append(rows, row{Name: l.Name, Kind: kind, On: l.On, Version: l.Version, About: l.About, Dir: l.Dir})
	}
	for _, p := range set.Problems {
		if i := slices.IndexFunc(rows, func(r row) bool { return r.Name == p.Name }); i >= 0 {
			rows[i].Problem = p.Text
			continue
		}
		rows = append(rows, row{Name: p.Name, Kind: "third-party", Problem: p.Text})
	}
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(rows)
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tKIND\tSTATE\tABOUT")
	for _, r := range rows {
		state := "off"
		switch {
		case r.Problem != "":
			state = "broken"
		case r.On:
			state = "on"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Name, r.Kind, state, firstLine(r.Problem, r.About))
	}
	tw.Flush()
	fmt.Printf("\nSwitch one on with \"extensions\": {\"<name>\": true} in %s. Third-party ones are folders in %s.\n", match.GlobalPath(), ext.Dir(match.GlobalPath()))
	return 0
}

func firstLine(texts ...string) string {
	for _, t := range texts {
		if t != "" {
			return t
		}
	}
	return ""
}

// warnExtensions says once why an extension that the config names does not work.
func warnExtensions(set *ext.Set) {
	for _, p := range set.Problems {
		fmt.Fprintf(os.Stderr, "[rlock] the extension %s is not used: %s\n", p.Name, p.Text)
	}
}
