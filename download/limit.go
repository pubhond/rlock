package download

import (
	"context"
	"sync"
	"time"
)

// limiter spreads bytes evenly over time for all connections together.
type limiter struct {
	rate int64
	mu   sync.Mutex
	next time.Time
}

// Limit is one speed limit that several fetchers share.
type Limit struct{ limiter limiter }

// NewLimit allows rate bytes per second. 0 is no limit.
func NewLimit(rate int64) *Limit { return &Limit{limiter{rate: rate}} }

func (l *limiter) wait(ctx context.Context, n int) error {
	if l.rate <= 0 {
		return ctx.Err()
	}
	l.mu.Lock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	pause := l.next.Sub(now)
	l.next = l.next.Add(time.Duration(float64(n) / float64(l.rate) * float64(time.Second)))
	l.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(pause):
		return nil
	}
}
