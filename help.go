package main

import (
	"cmp"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/pubhond/rlock/dashboard"
	"github.com/pubhond/rlock/remote"
)

const (
	helpWidth  = 100
	flagColumn = 22
	helpAll    = "all"
	helpConfig = "config"
)

//go:embed docs/configuration.md
var settingsPage string

var (
	showEverything bool

	bracketed = regexp.MustCompile(`\[[^\]]*\]`)
	guideLink = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	bullet    = regexp.MustCompile(`^( *- )?(.*)$`)
)

type need struct {
	on   bool
	part string
	how  string
}

type example struct{ command, does string }

type page struct {
	name     string
	group    string
	short    string
	usage    []string
	text     []string
	exits    bool
	examples []example
	needs    []need
	flags    map[string]need
	hidden   []string
	describe map[string]string
}

func helpCmd(args []string) int {
	name := strings.Join(args, " ")
	switch name {
	case "":
		fmt.Print(usageText())
		return 0
	case helpConfig:
		printSettings(os.Stdout)
		return 0
	case helpAll:
		showEverything = true
		fmt.Print(usageText())
		for _, p := range pages(everySetup(), currentSetup()) {
			fmt.Printf("\n%s\n\n", strings.Repeat("-", helpWidth))
			words := strings.Fields(p.name)
			dispatch(words[0], append(words[1:], "-h"))
		}
		return 0
	}
	if _, ok := findPage(name); !ok {
		fmt.Fprintf(os.Stderr, "[rlock] no help for %q. rlock help lists the commands.\n", name)
		return exitUsage
	}
	return dispatch(args[0], append(args[1:], "-h"))
}

func isHelpFlag(arg string) bool { return arg == "-h" || arg == "-help" || arg == "--help" }

func plainHelp(name string, args []string) (rest []string, shown bool) {
	if len(args) == 0 {
		return args, false
	}
	first := isHelpFlag(args[0]) || args[0] == "help"
	switch {
	case first && (name == "gpu" || name == "service"):
		return []string{"status", "-h"}, false
	case first && slices.Contains([]string{"job", "catalog", "ec2", "runpod", "mcp", "hook", "temperature"}, name):
	case name == "runpod" && slices.ContainsFunc(args, isHelpFlag):
	case name == "ec2" && args[0] != "up" && args[0] != "down" && slices.ContainsFunc(args, isHelpFlag):
	default:
		return args, false
	}
	printPage(os.Stdout, name, flag.NewFlagSet(name, flag.ContinueOnError))
	return args, true
}

func parse(fs *flag.FlagSet, args []string, most int) (code int, ok bool) {
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		printPage(os.Stdout, fs.Name(), fs)
		return 0, false
	case err != nil:
		return misused(fs.Name(), "%v", err), false
	case most >= 0 && fs.NArg() > most:
		return misused(fs.Name(), "unexpected %q", fs.Arg(most)), false
	}
	return 0, true
}

func misused(name, format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "[rlock] "+format+"\n", args...)
	if p, ok := findPage(name); ok {
		fmt.Fprintf(os.Stderr, "Usage: rlock %s\nFlags and examples: rlock %s -h\n", strings.Join(p.usage, "\n       rlock "), p.name)
	}
	return exitUsage
}

func shownPages() []page {
	mine := currentSetup()
	if showEverything {
		return pages(everySetup(), mine)
	}
	return pages(mine, mine)
}

func findPage(name string) (page, bool) {
	everything := pages(everySetup(), currentSetup())
	for ; name != ""; name = name[:max(0, strings.LastIndex(name, " "))] {
		for _, p := range slices.Concat(shownPages(), everything) {
			if p.name == name && len(p.usage) > 0 {
				return p, true
			}
		}
	}
	return page{}, false
}

func usageText() string {
	var b strings.Builder
	b.WriteString("rlock: heavy commands of all projects and agents on this machine take turns\n")
	group := ""
	var off []string
	for _, p := range shownPages() {
		missing := p.missing()
		off = append(off, parts(slices.Concat(missing, slices.Collect(maps.Values(p.flags))))...)
		if p.group == "" || len(missing) > 0 && !showEverything {
			continue
		}
		if p.group != group {
			group = p.group
			fmt.Fprintf(&b, "\n%s\n", group)
		}
		for _, line := range p.usage {
			writeUsage(&b, line)
		}
		note := sentence(p.short)
		if len(missing) > 0 {
			note += " Needs " + ways(missing) + "."
		}
		writeWrapped(&b, note, "      ", "      ")
	}
	b.WriteString(`
More help
  rlock help <command>
      Flags and examples of a command, the same as rlock <command> -h.
  rlock help config
      Every setting of the files in ~/.config/rlock, and every environment variable.
  rlock help all
      Everything about every command.
`)
	if off = distinct(off); len(off) > 0 && !showEverything {
		b.WriteString("\n")
		writeWrapped(&b, "Left out, because it is not set up on this machine: "+strings.Join(off, ", ")+". rlock help all shows it and says what it needs.", "", "")
	}
	return b.String()
}

func parts(needs []need) []string {
	var names []string
	for _, n := range needs {
		if !n.on && n.part != "" {
			names = append(names, n.part)
		}
	}
	return distinct(names)
}

func ways(needs []need) string {
	var all []string
	for _, n := range needs {
		all = append(all, n.how)
	}
	return strings.Join(all, " and ")
}

func distinct(names []string) []string { return slices.Compact(slices.Sorted(slices.Values(names))) }

func (p page) missing() []need {
	return slices.DeleteFunc(slices.Clone(p.needs), func(n need) bool { return n.on })
}

func sentence(text string) string {
	return strings.ToUpper(text[:1]) + text[1:] + "."
}

func printPage(w io.Writer, name string, fs *flag.FlagSet) {
	p, ok := findPage(name)
	if !ok {
		return
	}
	fmt.Fprintf(w, "rlock %s: %s\n", p.name, p.short)
	if missing := p.missing(); len(missing) > 0 {
		fmt.Fprintln(w)
		writeWrapped(w, "Not set up on this machine. It needs "+ways(missing)+".", "", "")
	}
	fmt.Fprintln(w, "\nUsage:")
	for _, line := range p.usage {
		writeUsage(w, line)
	}
	for _, text := range p.text {
		fmt.Fprintln(w)
		writeWrapped(w, text, "", "")
	}
	off := p.printFlags(w, fs)
	if p.exits {
		fmt.Fprintln(w, "\nExit codes, besides those of the command itself:")
		for _, line := range exitCodes {
			fmt.Fprintf(w, "  %-5d%s\n", line.code, line.means)
		}
	}
	fmt.Fprintln(w, "\nExamples:")
	for _, e := range p.examples {
		fmt.Fprintf(w, "  rlock %s\n", e.command)
		writeWrapped(w, sentence(e.does), "      ", "      ")
	}
	if showEverything {
		p.printNeeds(w)
	} else if len(off) > 0 {
		fmt.Fprintln(w)
		writeWrapped(w, "More flags belong to parts that are not set up on this machine: "+strings.Join(off, ", ")+". rlock help all shows them and says what they need.", "", "")
	}
}

func (p page) printNeeds(w io.Writer) {
	lacking := map[string]string{}
	for _, n := range p.flags {
		if !n.on && len(p.missing()) == 0 {
			lacking[n.part] = n.how
		}
	}
	heading := "\nSome flags belong to parts that are not set up on this machine:\n"
	for _, part := range slices.Sorted(maps.Keys(lacking)) {
		fmt.Fprint(w, heading)
		heading = ""
		writeWrapped(w, "needs "+lacking[part], fmt.Sprintf("  %-*s  ", flagColumn, part), strings.Repeat(" ", flagColumn+4))
	}
}

func (p page) printFlags(w io.Writer, fs *flag.FlagSet) (off []string) {
	heading, available := "\nFlags:\n", len(p.missing()) == 0
	fs.VisitAll(func(f *flag.Flag) {
		n, bound := p.flags[f.Name]
		lacks := bound && !n.on && available
		switch {
		case slices.Contains(p.hidden, f.Name):
			return
		case lacks && !showEverything:
			off = append(off, parts([]need{n})...)
			return
		}
		value, text := flag.UnquoteUsage(f)
		text = cmp.Or(p.describe[f.Name], text)
		if usual := usualValue(f); usual != "" && !strings.Contains(text, "default") {
			text += " (default " + usual + ")"
		}
		if lacks {
			text += " [" + n.part + "]"
		}
		fmt.Fprint(w, heading)
		heading = ""
		writeWrapped(w, text, fmt.Sprintf("  %-*s  ", flagColumn, strings.TrimSpace("-"+f.Name+" "+value)), strings.Repeat(" ", flagColumn+4))
	})
	return distinct(off)
}

func usualValue(f *flag.Flag) string {
	if slices.Contains([]string{"0", "0s", "false"}, f.DefValue) {
		return ""
	}
	text := f.DefValue
	for _, zero := range []string{"m0s", "h0m"} {
		if short, ok := strings.CutSuffix(text, zero); ok {
			text = short + zero[:1]
		}
	}
	return text
}

func printSettings(w io.Writer) {
	text, _, _ := strings.Cut(settingsPage, "\n---\n")
	code := false
	for line := range strings.Lines(text) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "```") {
			code = !code
			continue
		}
		if code || line == "" {
			fmt.Fprintln(w, line)
			continue
		}
		line = guideLink.ReplaceAllStringFunc(line, func(link string) string {
			found := guideLink.FindStringSubmatch(link)
			if strings.Contains(found[2], "://") {
				return found[1] + " (" + found[2] + ")"
			}
			file, _, _ := strings.Cut(found[2], "#")
			return found[1] + " (" + path.Join("docs", file) + ")"
		})
		found := bullet.FindStringSubmatch(strings.NewReplacer("**", "", "`", "").Replace(line))
		writeWrapped(w, found[2], found[1], strings.Repeat(" ", len(found[1])))
	}
}

func writeUsage(w io.Writer, line string) {
	var b strings.Builder
	whole := bracketed.ReplaceAllStringFunc(line, func(s string) string { return strings.ReplaceAll(s, " ", "\x00") })
	writeWrapped(&b, whole, "  rlock ", "        ")
	io.WriteString(w, strings.ReplaceAll(b.String(), "\x00", " "))
}

func writeWrapped(w io.Writer, text, first, indent string) {
	line := first
	empty := true
	for word := range strings.FieldsSeq(text) {
		if !empty && len(line)+1+len(word) > helpWidth {
			fmt.Fprintln(w, line)
			line, empty = indent, true
		}
		if !empty {
			line += " "
		}
		line, empty = line+word, false
	}
	fmt.Fprintln(w, line)
}

var exitCodes = []struct {
	code  int
	means string
}{
	{exitUsage, "wrong flags or settings. Nothing was run"},
	{exitTimeout, "gave up waiting, or the system refused another process. Nothing was run"},
	{exitExpired, "stopped, because it ran longer than -timeout"},
	{exitUnknown, "the result is unknown. Look at rlock history before you run it again"},
	{exitNoExec, "the command does not exist or cannot be started"},
	{exitSignal, "interrupted while it waited"},
	{exitMemory, "stopped, because this machine ran out of memory"},
}

func everySetup() setup {
	return setup{
		on:     remote.Enabled{Downloads: true, Datasets: true, Containers: true, GPU: true, Detach: true, Catalog: true},
		remote: true, ec2: true, adhoc: true, runpod: true, worker: true, several: true, mac: true,
	}
}

func pages(s, mine setup) []page {
	batches := s.ec2 || s.runpod
	targets := strings.Join(slices.DeleteFunc([]string{when(s.ec2, "ec2"), when(s.runpod, "runpod")}, func(t string) bool { return t == "" }), "|")
	pc := when(s.remote, "[-pc] ")
	host := when(s.remote, "[-host alias] ")

	feature := func(on bool, part, names string) need {
		return need{on, part, fmt.Sprintf(`"features": {%s} in config.json (docs/optional-parts.md)`, names)}
	}
	var (
		needPC         = need{mine.remote, "a second computer", "a remote.json (docs/pc.md)"}
		needEC2        = need{mine.ec2, "EC2 workers", "an ec2-adhoc.json (provisioning/ec2/adhoc.md) or an ec2.json (provisioning/ec2/setup.md)"}
		needAdhoc      = need{mine.adhoc, "EC2 workers", "an ec2-adhoc.json (provisioning/ec2/adhoc.md)"}
		needRunPod     = need{mine.runpod, "RunPod pods", "a runpod.json (docs/runpod.md)"}
		needBatches    = need{mine.ec2 || mine.runpod, "EC2 workers", needAdhoc.how + " or " + needRunPod.how}
		needPlaces     = need{mine.remote || mine.ec2 || mine.runpod, "a second computer", needPC.how + ", " + needBatches.how}
		needSeveral    = need{mine.several, "several jobs at once", `"jobs" above 1 in config.json (docs/parallel.md)`}
		needWorker     = need{mine.worker, "running jobs for another computer", "a worker.json on the computer that runs jobs for another one (docs/pc.md)"}
		needMac        = need{mine.mac, "the dashboard as a service", "macOS"}
		needDetach     = feature(mine.on.Detach, "detached jobs", `"detach": true`)
		needDetachable = need{mine.on.Detach || mine.ec2 || mine.runpod, needDetach.part, needDetach.how}
		needContainers = feature(mine.on.Containers, "container jobs", `"containers": true`)
		needGPU        = feature(mine.on.GPU, "GPU jobs", `"gpu": true`)
		needDownloads  = feature(mine.on.Downloads, "a download queue", `"downloads": true`)
		needDatasets   = feature(mine.on.Datasets, "a dataset library", `"datasets": true`)
		needCatalog    = feature(mine.on.Catalog, "the catalog of models and datasets", `"catalog": true, "datasets": true`)
		needAsking     = need{mine.on.Catalog || mine.remote, needCatalog.part, needCatalog.how + " on the machine that keeps the files"}
		needJobs       = need{mine.on.Detach || mine.on.Containers || mine.on.GPU || mine.ec2 || mine.runpod, needDetach.part, needDetach.how}
		needMCP        = feature(mine.on.Containers && mine.on.Detach, "", `"containers": true, "detach": true`)
	)

	places := "where to run it: auto (rlock decides), here (only this machine)"
	places += when(s.remote, ", local (anywhere but the PC), pc (only the PC)")
	places += when(s.ec2, ", ec2 (the EC2 worker, which is paid for)")
	places += when(s.runpod, ", runpod (a RunPod pod, which is paid for)")
	kinds := strings.Join(slices.DeleteFunc([]string{"auto", "here", when(s.remote, "local"), when(s.remote, "pc"), when(s.ec2, "ec2"), when(s.runpod, "runpod")}, func(t string) bool { return t == "" }), "|")

	run := page{
		name: "run", group: "Run commands", short: "run a command when it is its turn", exits: true,
		usage: []string{fmt.Sprintf("run %s[-resource name] [-wait 30m] %s-- command [args...]",
			when(s.remote || batches, "[-target "+kinds+"] "), when(s.several, "[-alone] [-must-finish] [-needs estimate] "))},
		text: []string{
			"It waits until this command may start, runs it, and passes on its output and exit code. Heavy commands of all projects and agents on this machine take turns, so that they do not fight over processor, memory and ports. While it waits, it says who has the turn and why. Small commands can skip the wait, such as tests of one named file.",
			"Everything after -- is the command. Pipes, && and variables need a shell: rlock run -- bash -c '...'",
		},
		examples: []example{
			{"run -- go test ./...", "run the tests when it is their turn"},
			{"run -wait 4h -- npm run e2e", "wait up to 4 hours for a turn"},
			{"run -- bash -c 'cd web && npx vitest run 2>&1 | tail -20'", "run a line with a pipe"},
		},
		flags: map[string]need{
			"target": needPlaces, "alone": needSeveral, "must-finish": needSeveral, "needs": needSeveral,
			"detach": needDetachable, "tag": needDetach, "image": needContainers, "engine": needContainers, "shm-size": needContainers, "cache-mounts": needContainers, "gpu": needGPU,
			"cores": needBatches, "memory-mb": needBatches, "parts": needBatches, "inputs": needBatches, "worker": needEC2,
		},
		describe: map[string]string{"target": places},
	}
	if s.on.Detach || batches {
		run.describe["wait"] = "give up after waiting this long. Nothing is run then (default 30m, or 24h with -detach, at most 72h)"
	}
	if s.on.Detach {
		run.describe["timeout"] = "stop the command after this long, at most 24h (default 1h with -detach, else no limit)"
	}
	if s.remote {
		run.text = append(run.text, "The PC is the second computer in remote.json. Commands of a project that is listed there go to the PC when they can, and rlock says why when one stays here.")
	}
	if s.ec2 {
		run.text = append(run.text, "While an EC2 worker is up, a command that waits here moves there as soon as it has room. -target here prevents that.")
	}
	if batches {
		run.usage = append(run.usage, "run -target "+targets+" [-detach] [-parts a,b] [-cores 2] [-memory-mb 3072] [-inputs dir] -- command [args...]")
		run.text = append(run.text, "With -target "+strings.ReplaceAll(targets, "|", " or ")+" the command becomes a batch with a queue of its own. Each name in -parts is a run of the same command, with that name in RLOCK_PART.")
		run.examples = append(run.examples, example{"run -target " + strings.Split(targets, "|")[0] + " -parts store,service -cores 4 -- bash part.sh", "run part.sh twice at the same time, with store and service in RLOCK_PART"})
	}
	if s.on.Detach || s.on.Containers || s.on.GPU {
		run.usage = append(run.usage, "run "+when(s.on.Detach, "[-detach] [-tag t]... ")+"[-timeout 1h] [-env K=V]... -- command [args...]")
		run.text = append(run.text, when(s.remote, "Any of the flags "+when(s.on.Detach, "-detach, -tag, ")+when(s.on.Containers, "-image, ")+when(s.on.GPU, "-gpu, ")+"-timeout and -env means -target pc, unless you say -target local."))
	}
	if s.on.Detach {
		run.examples = append(run.examples, example{"run -detach -timeout 3h -- ./long-check.sh", "send a job, get its ID and carry on with other work"})
	}
	if s.on.Containers {
		run.usage = append(run.usage, "run -image name [-shm-size 8g] [-cache-mounts a,b] [-engine podman|docker] -- command")
	}
	if s.on.GPU {
		run.usage = append(run.usage, "run -gpu n|all|none -- command")
	}
	if s.several {
		run.examples = append(run.examples, example{"run -needs cores=4,mem=3g,time=10m,ports=none -- ./check.sh", "start sooner next to other jobs, because rlock knows what the script needs"})
	}
	run.text = slices.DeleteFunc(run.text, func(t string) bool { return t == "" })

	jobUsage := []string{"job list [-local] [-status s] [-limit 20] [-json]", "job status|logs|cancel|collect <job_id> [flags]", "job edit <job_id> [-wait 48h] [-timeout 6h]"}
	const anyJob = "0123abcd0123abcd0123abcd"

	all := []page{
		run,
		{
			name: "job", group: "Run commands", short: "look at, change and collect jobs and batches", usage: jobUsage, needs: []need{needJobs},
			text: []string{
				"A detached job, a container job and a batch have an ID, which rlock prints when it sends them. Each word after rlock job has flags of its own: rlock job logs -h.",
				"list shows the newest jobs, status one job, and logs its output. cancel stops a job. collect copies the files of a finished job back. edit changes how long a job waits or may run, while it is still queued.",
			},
			examples: []example{{"job list", "show the newest jobs"}, {"job logs " + anyJob + " -tail 50", "show the last 50 lines of a job"}},
		},
		{
			name: "job list", short: "show the newest jobs", usage: jobUsage[:1], needs: []need{needJobs},
			text:     []string{"The states are queued, running, succeeded, failed, cancelled and timed_out. A batch can also be lost, when its worker is gone, or unknown."},
			examples: []example{{"job list -status queued,running", "show only the jobs that are not finished"}},
		},
		{
			name: "job status", short: "show how one job stands", usage: []string{"job status <job_id> [-json]"}, needs: []need{needJobs},
			text:     []string{"For a job that waits, it also says what it waits for, when its turn is expected and when it gives up."},
			examples: []example{{"job status " + anyJob, "show one job"}},
		},
		{
			name: "job logs", short: "show the output of one job", usage: []string{"job logs <job_id> [-tail 200 | -offset n] [-stream combined|stdout|stderr] [-max-bytes n] [-collapse] [-json]"}, needs: []need{needJobs},
			text:     []string{"It prints what is there and stops. When there is more, it says with which -offset to go on. A batch only has -tail, for each of its parts."},
			examples: []example{{"job logs " + anyJob + " -tail 50", "show the last 50 lines"}, {"job logs " + anyJob + " -stream stderr", "show only what it wrote to stderr"}},
		},
		{
			name: "job cancel", short: "stop a job that waits or runs", usage: []string{"job cancel <job_id> [-grace 10s | -force] [-json]"}, needs: []need{needJobs},
			text:     []string{"The job is asked to stop first, and ended after -grace. A batch takes neither -grace nor -force."},
			examples: []example{{"job cancel " + anyJob, "stop one job"}},
		},
		{
			name: "job collect", short: "copy the files of a finished job back", usage: []string{"job collect <job_id> [-clean] [-json]"}, needs: []need{needJobs},
			text:     []string{"Changed files go into the checkout that the job was sent from, and its log and artifacts into .rlock-artifacts there. A file that changed here in the meantime is left alone, and so is a file that configures an agent, such as CLAUDE.md. rlock prints where the other version is."},
			examples: []example{{"job collect " + anyJob + " -clean", "copy everything, then remove the job from the machine that ran it"}},
		},
		{
			name: "job edit", short: "change a job that is still queued", usage: []string{"job edit <job_id> [-wait 48h] [-timeout 6h] [-json]", when(batches, "job edit <batch_id> [-wait 48h] [-cores 4] [-memory-mb 8192] [-json]")}, needs: []need{needJobs},
			text:     []string{"-wait counts from when the job was queued. To change the command, cancel the job and send it again."},
			examples: []example{{"job edit " + anyJob + " -wait 48h", "let the job wait for up to two days"}},
		},
		{
			name: "ec2", group: "Run commands", short: "look at and manage the EC2 worker", needs: []need{needEC2},
			usage: []string{when(s.adhoc, "ec2 up [-hours 6]|down [-force]"), when(s.ec2, "ec2 status|list|balance|collect <id>|cancel <id>|start <worker>|stop <worker>")},
			text: []string{
				"A worker costs money for as long as it is up. Only the user starts one: an agent never does so by itself, however long the queue is.",
				"up starts a worker for a few hours, and down removes it. status prints how the worker and its jobs stand, as JSON. list shows its batches. collect waits for a batch and brings its results here, and cancel stops one. balance, start and stop are for workers that you keep.",
			},
			examples: []example{{"ec2 status", "show the worker, what it costs and its jobs"}, {"ec2 collect " + anyJob, "wait for a batch and fetch its results"}},
		},
		{
			name: "ec2 up", short: "start an EC2 worker for a few hours, which costs money", usage: []string{"ec2 up [-hours 6]"}, needs: []need{needAdhoc, {mine.mac, "", "macOS, because launchd removes the worker again"}},
			text: []string{
				"Only the user decides to start a worker. An agent asks first and never runs this by itself.",
				"It rents a Spot instance in the AWS account of ec2-adhoc.json, installs the tools and runs a test job. The worker is removed after 10 minutes without a job, and at the latest after -hours. A snapshot of the downloads stays, so that the next worker starts sooner. AWS bills the snapshot too.",
			},
			examples: []example{{"ec2 up -hours 3", "start a worker that is removed after 3 hours at the latest"}},
		},
		{
			name: "ec2 down", short: "remove the EC2 worker", usage: []string{"ec2 down [-force]"}, needs: []need{needAdhoc},
			text:     []string{"It collects the results, saves a snapshot of the downloads and deletes the worker, its disks and its security group. It refuses while jobs run or wait there, unless you add -force."},
			examples: []example{{"ec2 down", "remove the worker once its jobs are done"}},
		},
		{
			name: "runpod", group: "Run commands", short: "look at and manage the RunPod pod", needs: []need{needRunPod},
			usage: []string{"runpod status|list|collect <id>|cancel <id>|start|stop|delete -force"},
			text: []string{
				"A pod costs money while it runs, and its disk also while it is stopped. Only the user decides to use one. rlock run -target runpod rents or starts the pod when there is work.",
				"status prints how the pod and its jobs stand, as JSON. list shows its batches. collect waits for a batch and brings its results here, and cancel stops one: neither starts a stopped pod, so run rlock runpod start first. delete -force removes the pod and its disk, with all results that were not collected.",
			},
			examples: []example{{"runpod status", "show the pod without starting it"}, {"runpod delete -force", "end all costs of the pod"}},
		},
		{
			name: "targets", group: "Run commands", short: "show where commands may run, and what each place is for", usage: []string{"targets [-json]"}, needs: []need{needPlaces},
			text:     []string{"\"targets\" in config.json turns a place off with \"allow\": false, and says in \"use_for\" what it is for."},
			examples: []example{{"targets", "list the places"}},
		},
		{
			name: "status", group: "See what happens", short: "show what runs and what waits, and why", usage: []string{"status " + pc + "[-json]"},
			text:     []string{"It lists the job that has the turn, those running next to it, and the queue in order."},
			examples: []example{{"status", "show the queue"}},
			flags:    map[string]need{"pc": needPC},
		},
		{
			name: "logs", group: "See what happens", short: "follow the output of running jobs", usage: []string{"logs [pid]"},
			text:     []string{"Without a number it follows every job, also those that start later, until Ctrl-C. With the process number of a job, from rlock status, it follows that one and stops when it ends. A job that writes to a terminal or to /dev/null cannot be followed."},
			examples: []example{{"logs", "follow every job"}, {"logs 4242", "follow the job with process number 4242"}},
		},
		{
			name: "history", group: "See what happens", short: "list the last runs with their waiting time, run time, CPU and memory", usage: []string{"history [-n 20] [-json]"},
			text:     []string{"rlock keeps 30 days on this machine, and sends them nowhere."},
			examples: []example{{"history -n 50", "show the last 50 runs"}},
		},
		{
			name: "draw", group: "See what happens", short: "plot in 3D what the jobs of the five biggest projects cost", usage: []string{"draw [-o file]"},
			text:     []string{"It writes one web page and opens it. Each dot is a job, placed by run time, cores and memory. The page holds commands from your history, so check it before you share it."},
			examples: []example{{"draw", "open the plots in the browser"}, {"draw -o jobs.html", "write them to a file and do not open it"}},
		},
		{
			name: "dashboard", group: "See what happens", short: "show the queue and the history in a browser", usage: []string{"dashboard [-addr " + dashboard.DefaultAddr + "]"},
			text:     []string{"It runs until you stop it. The page has no login, so keep it on 127.0.0.1."},
			examples: []example{{"dashboard", "serve the page on http://" + dashboard.DefaultAddr}},
		},
		{
			name: "gpu", group: "See what happens", short: "show the GPUs, their jobs and their queue", usage: []string{"gpu status " + pc + "[-json]"}, needs: []need{needGPU},
			examples: []example{{"gpu status", "show the cards of this machine"}},
			flags:    map[string]need{"pc": needPC},
		},
		{
			name: "images", group: "See what happens", short: "list the container images that have a name for -image", usage: []string{"images " + pc + "[-json]"}, needs: []need{needContainers},
			text:     []string{"The names come from RLOCK_IMAGE_<name> in worker.json, on the machine that runs the containers."},
			examples: []example{{"images", "list the images of this machine"}},
			flags:    map[string]need{"pc": needPC},
		},
		downloadPage(s, pc, needPC, needDownloads, needDatasets),
		{
			name: "datasets", group: "Downloads", short: "show the library of public data that all projects share", usage: []string{"datasets [name] " + pc + "[-json]"}, needs: []need{needDatasets},
			text: []string{"Look here before you download anything. " + when(s.on.Containers, "Every container job sees the library read-only as /datasets/<name>. ") + when(s.on.Downloads, "rlock download -dataset adds to it. ") +
				when(s.remote, "It is the library of this machine, or that of the PC when this machine has none or with -pc.")},
			examples: []example{{"datasets", "list every dataset"}, {"datasets wikitext-103", "show one dataset with its files"}},
			flags:    map[string]need{"pc": needPC},
		},
		{
			name: "catalog", group: "Downloads", short: "ask for models and datasets, and keep a list of them", needs: []need{needCatalog},
			usage: []string{"catalog request <ref or name> " + host + "[-unpack] [-json]", "catalog status [name] " + host + "[-json]", "catalog cancel|retry|approve <name> " + host + "[-json]", "catalog list [-json]", "catalog add <ref>", "catalog sync " + pc + "<name>", "catalog rm [-files] <name>", "catalog worker [-until-idle]"},
			text: []string{
				"A ref is a HuggingFace org/name, the page of such a repo, or the address of one file. Each word after rlock catalog has flags of its own: rlock catalog request -h.",
				"request puts a download in the queue of the machine that should have the files, and returns at once. status shows how far it is, and where a job finds the files. list, add, sync and rm are for a list that you keep and download by hand.",
			},
			examples: []example{{"catalog request openai-community/gpt2", "ask for a model"}, {"catalog status", "show the queue"}},
		},
		{
			name: "catalog request", short: "ask for a model or dataset", needs: []need{needAsking},
			usage:    []string{"catalog request <ref or name> " + host + "[-unpack] [-name n] [-kind model|dataset] [-provider http|huggingface] [-about \"...\"] [-licence \"...\"] [-sha256 sum] [-json]"},
			text:     []string{"The answer is ready with the path of the files, or says that they are on their way. Asking twice is safe. A licence is needed, so give it when the source does not state one. With -unpack and the name of a dataset that is there, its archives are unpacked."},
			examples: []example{{"catalog request openai-community/gpt2", "ask for a model"}, {"catalog request https://example.org/images.zip -licence cc0 -unpack", "ask for a file and unpack it"}},
			flags:    map[string]need{"host": needPC}, hidden: []string{"license"},
		},
		{
			name: "catalog status", short: "show how far the requests are", usage: []string{"catalog status [name] " + host + "[-json]"}, needs: []need{needAsking},
			text:     []string{"The states are queued, approval, downloading, unpacking, ready, failed and cancelled. Without a name it shows all requests."},
			examples: []example{{"catalog status gpt2", "show one request"}},
			flags:    map[string]need{"host": needPC},
		},
		{
			name: "catalog cancel", short: "stop a request", usage: []string{"catalog cancel <name> " + host + "[-json]"}, needs: []need{needAsking},
			text:     []string{"What has arrived stays, and a retry goes on from there."},
			examples: []example{{"catalog cancel gpt2", "stop one request"}},
			flags:    map[string]need{"host": needPC},
		},
		{
			name: "catalog retry", short: "queue a failed or cancelled request again", usage: []string{"catalog retry <name> " + host + "[-json]"}, needs: []need{needAsking},
			examples: []example{{"catalog retry gpt2", "try one request again"}},
			flags:    map[string]need{"host": needPC},
		},
		{
			name: "catalog approve", short: "let a request that waits for approval go ahead", usage: []string{"catalog approve <name> " + host + "[-json]"}, needs: []need{needAsking},
			text:     []string{"Requests only wait for approval when catalog_approve_over is set in config.json. The dashboard has a button for it."},
			examples: []example{{"catalog approve gpt2", "approve one request"}},
			flags:    map[string]need{"host": needPC},
		},
		{
			name: "catalog list", short: "show the list that this machine keeps", usage: []string{"catalog list [-json] [-dir folder]"}, needs: []need{needCatalog},
			examples: []example{{"catalog list", "show every entry"}},
		},
		{
			name: "catalog add", short: "put a model or dataset on the list", needs: []need{needCatalog},
			usage:    []string{"catalog add <ref> [-name n] [-kind model|dataset] [-provider http|huggingface] [-about \"...\"] [-licence \"...\"] [-sha256 sum] [-dir folder]"},
			text:     []string{"It downloads nothing yet. An entry never replaces one from another source: give it another name, or remove that one first."},
			examples: []example{{"catalog add openai-community/gpt2", "add a model"}, {"catalog add https://example.org/images.zip -about \"Photos of birds\" -licence cc0", "add a file"}},
			hidden:   []string{"license"},
		},
		{
			name: "catalog sync", short: "download an entry of the list into the dataset library", usage: []string{"catalog sync " + pc + "[-rate 700k] [-parallel 4] [-dir folder] <name>"}, needs: []need{needCatalog},
			text:     []string{"It waits for its turn with every other download. Run it again to resume."},
			examples: []example{{"catalog sync gpt2", "download one entry"}},
			flags:    map[string]need{"pc": needPC}, hidden: []string{"serve"},
		},
		{
			name: "catalog rm", short: "remove an entry from the list", usage: []string{"catalog rm [-files] [-dir folder] <name>"}, needs: []need{needCatalog},
			text:     []string{"With -files it also deletes the files that a sync or a request brought to this machine, and what was unpacked from them. Everything else stays."},
			examples: []example{{"catalog rm gpt2", "remove the entry and keep the files"}},
		},
		{
			name: "catalog worker", short: "download what is in the queue of this machine", usage: []string{"catalog worker [-until-idle]"}, needs: []need{needCatalog},
			text:     []string{"A request starts one by itself, which leaves when the queue is empty. Run it as a service to go on by itself after a restart."},
			examples: []example{{"catalog worker", "download requests until you stop it"}},
		},
		{
			name: "init", group: "Set up", short: "write a .rlock.json for a project", usage: []string{"init [-f] [dir]"},
			text:     []string{"It fills in the name of the project, and the targets of its Makefile that look like tests. The file is optional: without it, rlock knows the usual test and build commands. rlock help config lists what else can go in it."},
			examples: []example{{"init", "write .rlock.json in this folder"}},
		},
		{
			name: "hook", group: "Set up", short: "tell Claude Code or Codex to use the queue", usage: []string{"hook"},
			text: []string{
				"The agent calls this by itself, once it is in its hook settings. It reads the event as JSON on stdin. At the start of a session it explains the rules. When an agent starts a heavy command without rlock, it stops the command and says how to run it.",
				"docs/projects.md has the lines for ~/.claude/settings.json and ~/.codex/hooks.json.",
			},
			examples: []example{{"hook < event.json", "answer one event, to see what the agent gets"}},
		},
		{
			name: "service", group: "Set up", short: "keep the dashboard running at login", usage: []string{"service install|uninstall|status [-addr " + dashboard.DefaultAddr + "]"}, needs: []need{needMac},
			text:     []string{"install also restarts the dashboard on a new version of rlock. On Linux, run rlock dashboard under systemd instead."},
			examples: []example{{"service install", "start the dashboard now and at every login"}},
		},
		{
			name: "mcp", group: "Set up", short: "offer container jobs on the PC to agents, as an MCP server", usage: []string{"mcp"}, needs: []need{needPC, needMCP},
			text:     []string{"It speaks MCP on stdin and stdout. An agent starts it from its MCP settings."},
			examples: []example{{"mcp", "answer MCP messages until stdin ends"}},
		},
		{
			name: "cleanup", group: "Set up", short: "list or remove what old jobs left behind on a worker", usage: []string{"cleanup [-apply]"}, needs: []need{needWorker},
			text:     []string{"It covers old job folders, containers that stopped a day ago, images and volumes without a name, Go build results and downloads. Read the list before you use -apply. A stopped container that has to stay belongs in RLOCK_CLEANUP_KEEP in worker.json. With RLOCK_CLEANUP set to daily, rlock does all this by itself after a job."},
			examples: []example{{"cleanup", "show what would go"}, {"cleanup -apply", "remove it"}},
		},
		{
			name: "temperature", group: "Set up", short: "save the processor temperature and free drive space that a Windows PC sends", usage: []string{"temperature"}, needs: []need{needWorker},
			text:     []string{"The script provisioning/start.ps1 on Windows sends lines to it: a number is degrees Celsius, and \"free N\" is how many bytes are free on the Windows drive. Jobs then use fewer cores while the processor is hot, and none start when the drive is full."},
			examples: []example{{"temperature < readings.txt", "save the readings in a file"}},
		},
	}
	for i := range all {
		all[i].usage = slices.DeleteFunc(all[i].usage, func(line string) bool { return line == "" })
	}
	return all
}

func downloadPage(s setup, pc string, needPC, needDownloads, needDatasets need) page {
	to := "-to folder"
	if s.downloadsDir || s.remote {
		to = "[-to folder]"
	}
	p := page{
		name: "download", group: "Downloads", short: "download files, one project at a time", needs: []need{needDownloads},
		usage: []string{"download " + pc + to + " [-rate 700k] [-parallel 4] [-sha256 sum] URL...", "download " + pc + to + " -list file     (lines: URL [name] [sha256=...] [size=...])"},
		text: []string{
			"Downloads take turns on the internet line. A long one lets the others go every 15 minutes. Run it again to resume: complete files are skipped.",
		},
		examples: []example{{"download -to data https://example.org/set.zip", "download one file into data"}, {"download -to data -list files.txt -rate 2m", "download a list, at 2 MB per second at most"}},
		flags:    map[string]need{"pc": needPC, "dataset": needDatasets, "about": needDatasets, "licence": needDatasets},
		hidden:   []string{"serve", "license"},
	}
	switch {
	case s.downloadsDir:
		p.text = append(p.text, "Without -to the files go to the folder of the project in downloads_dir.")
	case s.remote:
		p.text = append(p.text, "Leaving out -to works with -pc, if downloads_dir is set on the PC.")
	}
	if s.remote {
		p.text = append(p.text, "With -pc the files go straight to the PC, and the folder starts with the name of a cache there, such as data/my-set, which a job with -cache-mounts data sees as /cache/data/my-set.")
	}
	if s.on.Datasets {
		p.usage = append(p.usage, "download "+pc+"-dataset name [-about \"...\" -licence \"...\"] URL... | -list file")
		p.examples = append(p.examples, example{`download -dataset wikitext-103 -about "Text of Wikipedia articles" -licence "CC BY-SA 3.0" -list files.txt`, "add a dataset to the library"})
	}
	return p
}
