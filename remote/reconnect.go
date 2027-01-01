package remote

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"time"
)

const (
	reconnectEvery    = 2 * time.Second
	reconnectPatience = 5 * time.Minute
)

type Reconnect struct {
	Every    time.Duration
	Patience time.Duration
}

func (r Reconnect) Await(ctx context.Context, reachable func(context.Context) bool) bool {
	ctx, cancel := context.WithTimeout(ctx, r.Patience)
	defer cancel()
	for {
		if reachable(ctx) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(r.Every):
		}
	}
}

// attend follows the job. The duration is how long the longest break in the connection lasted.
func (p Plan) attend(ctx context.Context, id string, stdout, stderr *lineWriter) (time.Duration, error) {
	link := Reconnect{Every: reconnectEvery, Patience: reconnectPatience}
	var from []string
	var longest time.Duration
	for {
		cmd := p.command(ctx, "attend", id, from...)
		cmd.Args = slices.Insert(cmd.Args, 1, "-q")
		cmd.Stdout, cmd.Stderr = stdout, stderr
		err := keepInTouch(cmd)
		if failed, ok := errors.AsType[*exec.ExitError](err); !ok || failed.ExitCode() != sshFailed || ctx.Err() != nil {
			return longest, err
		}
		fmt.Fprintln(os.Stderr, "[rlock]", lostMessage(p.Host, p.Detachable))
		lost := time.Now()
		back := link.Await(ctx, p.Reachable)
		longest = max(longest, time.Since(lost))
		if !back {
			return longest, err
		}
		fmt.Fprintf(os.Stderr, "[rlock] connected to %s again.\n", p.Host)
		from = []string{strconv.FormatInt(stdout.seen, 10), strconv.FormatInt(stderr.seen, 10)}
	}
}

func lostMessage(host string, detach bool) string {
	return fmt.Sprintf("lost the connection to %s, trying to reconnect. The job goes on there for about %s. If the connection is not back by then, %s stops the job and removes its files.", host, inWords(callerSilence+callerGrace), host) + when(detach, " A job sent with -detach would carry on.")
}

// goneMessage explains why there is no result after the connection was lost for this long.
func goneMessage(id, host string, lost time.Duration, detach bool) string {
	limit := callerSilence + callerGrace
	if lost < limit {
		return fmt.Sprintf("lost contact with job %s. %s stops it within %s unless it finishes first, so wait that long before you resubmit", id, host, limit)
	}
	which, advice := "the job", ""
	if detach {
		which, advice = "a job without -detach", ". Send it again with -detach, so that it does not depend on the connection"
	}
	return fmt.Sprintf("job %s was most likely stopped, not failed: the connection to %s was gone for %s, and %s is stopped and removed after about %s without one%s", id, host, inWords(lost), which, inWords(limit), advice)
}

func inWords(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.0f seconds", d.Seconds())
	}
	if minutes := int(d.Round(time.Minute).Minutes()); minutes != 1 {
		return fmt.Sprintf("%d minutes", minutes)
	}
	return "1 minute"
}

func when(ok bool, text string) string {
	if ok {
		return text
	}
	return ""
}
