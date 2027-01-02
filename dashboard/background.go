package dashboard

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/pubhond/rlock/ext"
)

const (
	backgroundLook  = 30 * time.Second
	backgroundTries = 5
	backgroundSpan  = time.Hour
)

// backgroundWait is how long a program that ended stays down, by how often it ended.
var backgroundWait = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute}

// Background keeps the background work of the extensions that are on running
// until ctx ends. One that is switched off is stopped, and one that keeps
// ending is started again ever later, and not more than a few times an hour.
func (s Server) Background(ctx context.Context) {
	running := map[string]context.CancelFunc{}
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		wanted := map[string]*ext.Loaded{}
		for _, l := range s.extensions(ext.Host{GlobalConfig: s.GlobalConfig}).Enabled() {
			if l.Manifest.Background != nil {
				wanted[l.Name] = l
			}
		}
		for name, stop := range running {
			if wanted[name] == nil {
				stop()
				delete(running, name)
			}
		}
		for name, l := range wanted {
			if running[name] != nil {
				continue
			}
			mine, stop := context.WithCancel(ctx)
			running[name] = stop
			wg.Go(func() { keepRunning(mine, l) })
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backgroundLook):
		}
	}
}

func keepRunning(ctx context.Context, l *ext.Loaded) {
	var ended []time.Time
	for ctx.Err() == nil {
		err := runBackground(ctx, l)
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		ended = append(ended, now)
		for len(ended) > 0 && now.Sub(ended[0]) > backgroundSpan {
			ended = ended[1:]
		}
		wait := backgroundWait[min(len(ended), len(backgroundWait))-1]
		if len(ended) >= backgroundTries {
			wait = backgroundSpan - now.Sub(ended[0])
		}
		slog.Warn("the background work of an extension ended", "name", l.Name, "why", err, "again in", wait.Round(time.Second))
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// runBackground turns a panic of an extension that is compiled in into an error.
func runBackground(ctx context.Context, l *ext.Loaded) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("it failed: %v", p)
		}
	}()
	return l.Ext().Background(ctx)
}
