package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pubhond/rlock/ext"
)

// backgroundLook is how often the set of extensions is read again.
var backgroundLook = 30 * time.Second

const (
	backgroundTries = 5
	backgroundSpan  = time.Hour
)

// backgroundWait is how long a program that ended stays down, by how often it ended.
var backgroundWait = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute}

// Background keeps the background work of the extensions that are on running
// until ctx ends. One that is switched off is stopped, and one that keeps
// ending is started again ever later, and not more than a few times an hour.
// One whose settings, manifest or program changed is stopped and started anew.
func (s Server) Background(ctx context.Context) {
	type work struct {
		stop context.CancelFunc
		done chan struct{}
		as   string
	}
	running := map[string]work{}
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		wanted := map[string]*ext.Loaded{}
		for _, l := range s.extensions(ext.Host{GlobalConfig: s.GlobalConfig}).Enabled() {
			if l.Manifest.Background != nil {
				wanted[l.Name] = l
			}
		}
		for name, w := range running {
			if l := wanted[name]; l == nil || stamp(l) != w.as {
				w.stop()
				// The old one is gone before a new one starts, so that two never share the state folder.
				<-w.done
				delete(running, name)
			}
		}
		for name, l := range wanted {
			if _, ok := running[name]; ok {
				continue
			}
			mine, stop := context.WithCancel(ctx)
			w := work{stop: stop, done: make(chan struct{}), as: stamp(l)}
			running[name] = w
			wg.Go(func() {
				defer close(w.done)
				keepRunning(mine, l)
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backgroundLook):
		}
	}
}

// stamp changes when the settings, the manifest or the program of an extension do.
func stamp(l *ext.Loaded) string {
	text, _ := json.Marshal([]any{l.Manifest, l.Settings, l.Dir})
	if l.Bundled() {
		return string(text)
	}
	info, err := os.Stat(filepath.Join(l.Dir, filepath.FromSlash(l.Run)))
	if err != nil {
		return string(text)
	}
	return fmt.Sprint(string(text), info.Size(), info.ModTime().UnixNano())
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
