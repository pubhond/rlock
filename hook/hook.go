package hook

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
)

var assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

type Handler struct {
	GlobalConfig string
	LockRoot     string
}

type input struct {
	Event     string `json:"hook_event_name"`
	TurnID    string `json:"turn_id"`
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
	Cwd string `json:"cwd"`
}

type output struct {
	HookSpecificOutput specific `json:"hookSpecificOutput"`
}

type specific struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision,omitempty"`
	PermissionDecisionReason string `json:"permissionDecisionReason,omitempty"`
	AdditionalContext        string `json:"additionalContext,omitempty"`
}

func (h Handler) Handle(r io.Reader, w io.Writer) error {
	var in input
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return err
	}
	if in.Event == "SessionStart" || in.Event == "SubagentStart" {
		return json.NewEncoder(w).Encode(output{HookSpecificOutput: specific{HookEventName: in.Event, AdditionalContext: h.advice()}})
	}
	if in.ToolName != "Bash" || in.ToolInput.Command == "" {
		return nil
	}
	if target := match.PaidStart(in.ToolInput.Command); target != "" {
		what, thing := "this starts an EC2 worker, which costs money for as long as it is up", "worker"
		if target == "runpod" {
			what, thing = "this rents or starts a RunPod pod, which costs money for as long as it runs", "pod"
		}
		decision, reason := "ask", "rlock: "+what+". Only the user decides that. Agents never start one by themselves, however long the queue is."
		if in.TurnID != "" {
			decision, reason = "deny", reason+" If the user wants a "+thing+", ask them to run it themselves in a terminal."
		}
		return json.NewEncoder(w).Encode(output{HookSpecificOutput: specific{
			HookEventName:            "PreToolUse",
			PermissionDecision:       decision,
			PermissionDecisionReason: reason,
		}})
	}
	hit, heavy, err := match.Resolver{Global: h.GlobalConfig}.Heavy(in.ToolInput.Command, in.Cwd)
	if err != nil || !heavy {
		return err
	}
	here, err := match.Load(h.GlobalConfig, in.Cwd)
	if err != nil {
		return err
	}
	out := output{HookSpecificOutput: specific{
		HookEventName:            "PreToolUse",
		PermissionDecision:       "deny",
		PermissionDecisionReason: h.reason(hit, here, in.ToolInput.Command),
	}}
	return json.NewEncoder(w).Encode(out)
}

func (h Handler) advice() string {
	text := `rlock: heavy commands (tests, builds, Docker, browsers) of all agents on this machine take turns in one queue.
- Run each of them as: rlock run -- <command>
- Waiting is normal. Do not start the command a second time or without rlock. For a long queue, add -wait 4h and run it in the background.
- Exit code 75: nothing was run. Exit code 125: the result is unknown, so look at rlock history before you run it again.
`
	if h.GlobalConfig == "" {
		return text
	}
	cfg, err := match.Load(h.GlobalConfig, "")
	if err != nil {
		return text
	}
	for _, p := range cfg.Places(h.GlobalConfig) {
		switch {
		case !p.Configured || !p.Allowed:
		case p.Name == "pc":
			text += "- rlock picks the place and says why, so leave -target out. -target local only rules out the PC.\n"
		case p.Name == "ec2":
			text += `- While an EC2 worker is up, waiting runs move there by themselves, so leave -target out. Use -target here only for a run that needs this machine, such as a service on its localhost.
- Never start an EC2 worker (rlock ec2 up). It costs money, and only the user decides that.
`
		}
	}
	return text
}

const estimateAdvice = `
START SOONER: several commands run at once here when rlock knows that they fit. Say roughly what this one needs, above all for a script:

  rlock run -needs cores=4,mem=3g,time=10m,ports=none -- ...

ports lists every fixed port it uses, databases too, as in ports=5020+5432. Add writes=none if it changes no files in the worktree, so that it can go next to another such run there. Give an honest time: it lets a run fill a gap. For a run that measures time, use rlock run -alone instead, and only while nothing waits: it can hold up all runs behind it. rlock may stop a run when memory gets short: add -must-finish for one that must not be stopped, such as a long run that cannot resume. It may wait longer, so only use it where that matters. A guess is fine: rlock says afterwards what it really used.
`

func Wrap(command string) string {
	return WrapResource(command, "")
}

func WrapResource(command, resource string) string {
	prefix := "rlock run "
	if resource != "" {
		prefix += "-resource " + match.Join([]string{resource}) + " "
	}
	first, _, _ := strings.Cut(command, " ")
	if !strings.ContainsAny(command, "\"'$`\\|&;<>(){}*?[]~!#\n") && !assignRe.MatchString(first) {
		return prefix + "-- " + command
	}
	return prefix + "-- bash -c " + match.Quote(command)
}

func (h Handler) reason(hit match.Hit, here match.Config, command string) string {
	estimate := ""
	if here.Jobs > 1 {
		estimate = estimateAdvice
	}
	wrapResource := ""
	if hit.Resource != here.Resource {
		wrapResource = hit.Resource
	}
	return fmt.Sprintf(`rlock: BLOCKED. %q is resource-heavy and must take its turn on the shared %q lock before it runs.

WHY: several projects and agents on this machine share its ports, Docker and CPU. Heavy runs started at the same time collide on ports and slow each other down, so they run one at a time through a first-in-first-out queue.

DO THIS: re-run the same command wrapped, nothing else changes:

  %s
%s
WHAT HAPPENS:
%s- Lock free: it starts immediately.
- Lock held: rlock prints who holds it and your queue position, waits, then starts by itself when it is your turn.
- The lock is released automatically the moment your command exits, even if it crashes or is killed. You never release it by hand, and releasing promptly is what lets the next queued run start.
- Waiting is normal. Do not kill the wait, do not retry in parallel, do not run the command unwrapped, and do not start another heavy command while you wait. Do other useful work instead.
- A queue wait can outlast the foreground Bash timeout, so prefer run_in_background: true for slow suites.

%sCURRENT STATE: %s`, hit.Segment, hit.Resource, WrapResource(command, wrapResource), estimate, h.elsewhere(), h.places(), h.describe(hit.Resource))
}

func (h Handler) describe(resource string) string {
	r, err := lock.Open(h.LockRoot, resource)
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	s := r.State()
	if s.Holder == nil {
		return "free"
	}
	return fmt.Sprintf("held by %s for %s, %d waiting", s.Holder.Label(), s.Holder.Age(), len(s.Queue))
}

// elsewhere tells about runs on another machine, where remote.json names one.
func (h Handler) elsewhere() string {
	if h.GlobalConfig == "" {
		return ""
	}
	cfg, err := match.Load(h.GlobalConfig, "")
	if err != nil || !cfg.Allows("pc") {
		return ""
	}
	if !match.HasPC(h.GlobalConfig) {
		return ""
	}
	return `- If a PC is set up for this project the command runs there, wrapper scripts included. Output streams back, and log files and changed files are copied back when it ends, not while it runs. Files that configure an agent, such as CLAUDE.md, and scripts outside the project are kept apart, and rlock prints where.
- If the PC is busy and this machine has room, the command runs here instead. Write it so it works on both, or use rlock run -target pc for one that only works on the PC.
`
}

// places says what each other target is for, so that an agent can tell whether
// this run belongs there. rlock does not judge that itself.
func (h Handler) places() string {
	if h.GlobalConfig == "" {
		return ""
	}
	cfg, err := match.Load(h.GlobalConfig, "")
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range cfg.Places(h.GlobalConfig) {
		// The PC needs no rule of its own here unless somebody gave it one.
		if p.Name == "local" || !p.Configured || !p.Allowed || p.Name == "pc" && p.UseFor == "" {
			continue
		}
		if !p.Up {
			b.WriteString("- EC2: no EC2 worker is up, and " + p.Rule() + " (costs money). Do not start it yourself.\n")
			continue
		}
		cost := ""
		if p.Billed {
			cost = " (costs money)"
		}
		fmt.Fprintf(&b, "- rlock run -target %s%s. Use it for: %s\n", p.Name, cost, p.Rule())
	}
	if b.Len() == 0 {
		return ""
	}
	return "OTHER PLACES IT CAN RUN, only if the run is what the place is for, and otherwise run it as above:\n" + b.String() + "\n"
}
