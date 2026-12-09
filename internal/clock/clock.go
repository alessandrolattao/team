// Package clock is where the CLI reads the time and waits: every reading of the time and every pause go through
// it, so the tests can run them on a fake clock. In production it is the time package.
package clock

import (
	"context"
	"sync"
	"time"
)

// Clock reads the time and waits.
type Clock interface {
	// Now is the time.
	Now() time.Time
	// Sleep waits for d, and returns early, with the context's error, as soon as the context ends (a SIGTERM or a
	// SIGINT, where the command listens for them).
	Sleep(ctx context.Context, d time.Duration) error
}

// system is the time package's clock.
type system struct{}

func (system) Now() time.Time { return time.Now() }

func (system) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

var (
	mu      sync.RWMutex
	current Clock = system{}
)

func get() Clock {
	mu.RLock()
	defer mu.RUnlock()
	return current
}

// Use makes c the clock until the function it returns is called, which puts the previous one back: for the
// tests.
func Use(c Clock) (restore func()) {
	mu.Lock()
	defer mu.Unlock()
	prev := current
	current = c
	return func() {
		mu.Lock()
		defer mu.Unlock()
		current = prev
	}
}

// Now is the time.
func Now() time.Time { return get().Now() }

// Unix is the time in seconds, as `date +%s`.
func Unix() int64 { return Now().Unix() }

// Sleep waits for d, or until the context ends.
func Sleep(ctx context.Context, d time.Duration) error { return get().Sleep(ctx, d) }

// Seconds is a number of seconds as a duration; s may have a fraction, as sleep takes it.
func Seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// Fake is a clock for the tests: its time moves only when it sleeps, by the time slept, and it records every
// sleep. Before each sleep it calls OnSleep, when set, with the sleep's length and its number (from 1): a test
// changes the world there, between two looks, or cancels the context to stop the wait there.
type Fake struct {
	mu      sync.Mutex
	now     time.Time
	slept   []time.Duration
	OnSleep func(d time.Duration, n int)
}

// NewFake is a fake clock at that time.
func NewFake(at time.Time) *Fake { return &Fake{now: at} }

// Now is the fake time.
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// Sleep records d and moves the time on by it, unless the context ended, before it or in OnSleep.
func (f *Fake) Sleep(ctx context.Context, d time.Duration) error {
	f.mu.Lock()
	f.slept = append(f.slept, d)
	n := len(f.slept)
	hook := f.OnSleep
	f.mu.Unlock()
	if hook != nil {
		hook(d, n)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.Advance(d)
	return nil
}

// Advance moves the fake time on by d.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

// Slept are the sleeps asked for, in their order.
func (f *Fake) Slept() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.slept...)
}
