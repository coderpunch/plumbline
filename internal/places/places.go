// Package places bounds the units of work that hold much memory at the same
// time (Spec 10.2.5). A bound on the size of one unit is not enough: the sum
// of a role is the size of a unit times the number of the units, and a
// client or the code of a job chooses that number.
package places

import (
	"context"
	"time"
)

// Places is a fixed number of places. A unit of work takes one before it
// reads its input into memory, and gives it back when it has written its
// result.
type Places struct {
	taken chan struct{}
	wait  time.Duration
}

// New returns n places. Take waits at most wait for one of them.
func New(n int, wait time.Duration) *Places {
	return &Places{taken: make(chan struct{}, n), wait: wait}
}

// Take takes a place. It waits for one at most the wait of New, and returns
// false when none became free or when ctx ended. After true the caller must
// call Leave one time.
//
// A caller holds at most one place of all Places: with two, callers that
// wait for each other never go on.
func (p *Places) Take(ctx context.Context) bool {
	select {
	case p.taken <- struct{}{}:
		return true
	default:
	}
	if p.wait <= 0 {
		return false
	}
	t := time.NewTimer(p.wait)
	defer t.Stop()
	select {
	case p.taken <- struct{}{}:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

// Leave gives a place back.
func (p *Places) Leave() { <-p.taken }

// Len is the number of places.
func (p *Places) Len() int { return cap(p.taken) }

// Taken is the number of taken places.
func (p *Places) Taken() int { return len(p.taken) }

// Wait is the longest wait of Take.
func (p *Places) Wait() time.Duration { return p.wait }
