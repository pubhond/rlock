package main

import (
	"context"
	"time"

	"github.com/pubhond/rlock/remote"
)

const editEvery = time.Second

// queueWait ends when a run has waited as long as it may. For a tracked job,
// rlock job edit can move that limit while it waits. context.Cause tells that the
// limit was reached.
func queueWait(parent context.Context, jobID string, start time.Time, wait time.Duration) (context.Context, context.CancelFunc) {
	if jobID == "" || jobID == "new" {
		return context.WithDeadlineCause(parent, start.Add(wait), context.DeadlineExceeded)
	}
	ctx, cancel := context.WithCancelCause(parent)
	limit := func() time.Duration {
		if edited := remote.Edited(jobID).Wait(); edited > 0 {
			return time.Until(start.Add(edited))
		}
		return time.Until(start.Add(wait))
	}
	go func() {
		for {
			left := limit()
			if left <= 0 {
				cancel(context.DeadlineExceeded)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(min(left, editEvery)):
			}
		}
	}()
	return ctx, func() { cancel(context.Canceled) }
}
