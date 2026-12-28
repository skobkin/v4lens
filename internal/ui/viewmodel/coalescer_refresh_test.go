package viewmodel

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// manualClock fires its timers only when told; safe for the worker.
type manualClock struct {
	mu     sync.Mutex
	timers []chan time.Time
	asked  []time.Duration
}

func (c *manualClock) Now() time.Time { return time.Unix(0, 0) }

func (c *manualClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	ch := make(chan time.Time, 1)
	c.timers = append(c.timers, ch)
	c.asked = append(c.asked, d)

	return ch
}

func (c *manualClock) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.asked)
}

func (c *manualClock) fireAll() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, ch := range c.timers {
		ch <- time.Unix(0, 0)
	}

	c.timers = nil
}

func TestCoalescerRefreshWaitsForQuiet(t *testing.T) {
	clock := &manualClock{}

	var (
		refreshes atomic.Int64
		seq       atomic.Uint64
	)

	c := NewCoalescer(
		func(_ context.Context, _ uint32, v domain.ControlValue) (domain.WriteResult, error) {
			return domain.WriteResult{Effective: &v, Seq: seq.Add(1)}, nil
		}, nil, time.Hour, clock)
	c.OnIdle(func(bool) { refreshes.Add(1) })

	defer c.Stop()

	for i := range 5 {
		c.Commit(1, intValue(1, int64(i)))
		// Waiting for pending writes does not wait for the quiet period.
		flush(t, c)
		waitFor(t, func() bool { return clock.count() == i+1 })
	}

	if c.LastWrite(1) != 5 || c.LastWrite(2) != 0 {
		t.Fatalf("last write = %d/%d", c.LastWrite(1), c.LastWrite(2))
	}

	if refreshes.Load() != 0 || c.Idle() {
		t.Fatal("refreshed before the quiet period ended")
	}

	if clock.asked[0] != RefreshDebounce {
		t.Fatalf("quiet period = %v", clock.asked[0])
	}

	clock.fireAll()
	waitFor(t, c.Idle)

	if n := refreshes.Load(); n != 1 {
		t.Fatalf("refreshes = %d, want 1", n)
	}
}

func TestCoalescerRefreshesAfterResetDroppedWrites(t *testing.T) {
	dev := newGatedDevice()

	var refreshes atomic.Int32

	c := NewCoalescer(dev.write, nil, time.Hour, nil)
	c.OnIdle(func(bool) { refreshes.Add(1) })

	defer c.Stop()

	// Only an offer: nothing owes a refresh until it is dropped.
	c.Offer(1, intValue(1, 1))
	c.Reset()
	waitFor(t, func() bool { return refreshes.Load() == 1 })
	close(dev.release)
}

func TestCoalescerDropKeepsOtherWrites(t *testing.T) {
	dev := newGatedDevice()
	c := NewCoalescer(dev.write, nil, time.Hour, nil)

	defer c.Stop()

	c.Commit(1, intValue(1, 1))
	dev.next(t)
	c.Commit(2, intValue(2, 2))
	c.Commit(3, intValue(3, 3))
	c.Offer(2, intValue(2, 4))
	c.Drop(func(id uint32) bool { return id == 2 })
	close(dev.release)

	if v := dev.next(t); v.Int != 3 {
		t.Fatalf("next write = %d, want 3", v.Int)
	}

	flush(t, c)

	if c.UnsettledCount() != 0 {
		t.Fatalf("unsettled = %d", c.UnsettledCount())
	}
}

func TestCoalescerStopCancelsTheOwedRefresh(t *testing.T) {
	clock := &manualClock{}

	var refreshes atomic.Int32

	c := NewCoalescer(
		func(context.Context, uint32, domain.ControlValue) (domain.WriteResult, error) {
			return domain.WriteResult{}, nil
		}, nil, time.Hour, clock)
	c.OnIdle(func(bool) { refreshes.Add(1) })
	c.Commit(1, intValue(1, 1))
	waitFor(t, func() bool { return clock.count() == 1 })
	c.Stop()
	clock.fireAll()
	time.Sleep(20 * time.Millisecond)

	if refreshes.Load() != 0 {
		t.Fatal("refreshed after Stop")
	}
}

func TestCoalescerPressLayoutUsesItsWriteFunc(t *testing.T) {
	var ordinary, layout, full atomic.Int32

	write := func(n *atomic.Int32) WriteFunc {
		return func(context.Context, uint32, domain.ControlValue) (domain.WriteResult, error) {
			n.Add(1)

			return domain.WriteResult{}, nil
		}
	}
	c := NewCoalescer(write(&ordinary), nil, time.Hour, nil)
	c.OnIdle(func(f bool) {
		if f {
			full.Add(1)
		}
	})

	defer c.Stop()

	for range 2 {
		if err := c.PressLayout(1, intValue(1, 0), write(&layout)); err != nil {
			t.Fatal(err)
		}
	}

	waitFor(t, func() bool { return full.Load() == 1 })

	if layout.Load() != 2 || ordinary.Load() != 0 {
		t.Fatalf("layout writes = %d, ordinary = %d", layout.Load(), ordinary.Load())
	}
}
