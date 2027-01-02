// Package queue lets downloads take turns on the internet line, here or on
// another machine.
package queue

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"time"

	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/remote"
)

const (
	// Resource is the lock that downloads take turns on.
	Resource = remote.DownloadQueue
	// Turn is how long a download goes on while another waits.
	Turn          = 15 * time.Minute
	beat          = 10 * time.Second
	silence       = 90 * time.Second
	progressEvery = time.Minute
	repeatEvery   = 60 * time.Second
	exitSignal    = 130
)

// Order is what the receiving side reads from stdin.
type Order struct {
	Project  string          `json:"project"`
	To       string          `json:"to"`
	Rate     int64           `json:"rate"`
	Parallel int             `json:"parallel"`
	Items    []download.Item `json:"items"`
	Dataset  *remote.Dataset `json:"dataset,omitempty"`
	Failed   bool            `json:"failed,omitempty"` // a file failed in an earlier turn

	Within string `json:"-"`
}

// Event is a line that the receiving side writes to stdout.
type Event struct {
	Result   *download.Result `json:"result,omitempty"`
	Received int64            `json:"received,omitempty"`
	Error    string           `json:"error,omitempty"`
	End      bool             `json:"end,omitempty"`
}

// Turns downloads in Turns with everything else that uses the internet line.
type Turns struct {
	Res  *lock.Resource
	Me   lock.Info
	Turn time.Duration
	Via  func(context.Context, Order, func(Event)) error

	// Only for downloads on another machine: its name, and how to wait until it answers again.
	Host  string
	Await func(context.Context) bool
}

func (t Turns) Run(ctx context.Context, order Order) int {
	total, failed := len(order.Items), []download.Result{}
	had, bytes := 0, int64(0)
	for len(order.Items) > 0 {
		lease, err := t.wait(ctx)
		if err != nil {
			return t.interrupted(len(order.Items))
		}
		mine, yield := context.WithCancel(ctx)
		go t.yieldAfter(mine, t.Turn, yield)
		ended := map[string]bool{}
		started, printed, received := time.Now(), time.Now(), int64(0)
		fmt.Fprintf(os.Stderr, "[rlock] downloading, %d of %d files to go.\n", len(order.Items), total)
		tell := func(e Event) {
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
			err = t.Via(mine, order, tell)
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
			gaveWay = !lost || t.Await(ctx)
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

func (t Turns) interrupted(left int) int {
	fmt.Fprintf(os.Stderr, "[rlock] interrupted with %d files to go. Run the same command again to continue.\n", left)
	return exitSignal
}

func (t Turns) wait(ctx context.Context) (*lock.Lease, error) {
	last, printed := -1, time.Time{}
	return t.Res.Acquire(ctx, t.Me, func(w lock.Wait) {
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
func (t Turns) reconnect(mine context.Context, yield func()) bool {
	fmt.Fprintf(os.Stderr, "[rlock] lost the connection to %s, trying to reconnect. The download continues where it stopped.\n", t.Host)
	away, back := context.WithCancel(mine)
	defer back()
	go t.yieldAfter(away, 0, yield)
	return t.Await(mine)
}

// yieldAfter ends the turn once it lasted this long and another download waits.
func (t Turns) yieldAfter(ctx context.Context, turn time.Duration, yield func()) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(turn):
	}
	for len(t.Res.State().Queue) == 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(t.Res.Poll * 8):
		}
	}
	yield()
}

// Follow tells about every file that ends during run, and how much came in.
func Follow(f *download.Fetcher, run func(report func(download.Result)) error, tell func(Event)) error {
	events, done := make(chan Event), make(chan error, 1)
	go func() {
		done <- run(func(r download.Result) { events <- Event{Result: &r, Received: f.Received()} })
		close(events)
	}()
	tick := time.NewTicker(beat)
	defer tick.Stop()
	for {
		select {
		case e, ok := <-events:
			if !ok {
				return <-done
			}
			tell(e)
		case <-tick.C:
			tell(Event{Received: f.Received()})
		}
	}
}

// Send gives an order to a receiving side and passes on what it tells.
func Send(cmd *exec.Cmd, order any, tell func(Event)) error {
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
		tick := time.NewTicker(beat)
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
	var last Event
	for lines := json.NewDecoder(out); ; {
		var e Event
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

// Serve reads one order, does it and tells how it goes. It stops when the
// caller goes silent.
func Serve[Order any](in io.Reader, out io.Writer, do func(context.Context, string, Order, func(Event)) error) int {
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
		tell.Encode(Event{Error: err.Error()})
		return 1
	}
	silent := time.AfterFunc(silence, stop)
	go func() {
		defer stop()
		for {
			if _, err := lines.ReadByte(); err != nil {
				return
			}
			silent.Reset(silence)
		}
	}()
	err = do(ctx, home, order, func(e Event) {
		if tell.Encode(e) != nil {
			stop()
		}
	})
	if err != nil {
		tell.Encode(Event{Error: err.Error()})
		return 1
	}
	tell.Encode(Event{End: true})
	return 0
}
