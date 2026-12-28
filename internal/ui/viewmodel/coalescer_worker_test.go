package viewmodel

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// gatedDevice records writes; each one waits until the test lets it through.
type gatedDevice struct {
	started chan domain.ControlValue
	release chan struct{}
	ctxErrs chan error
}

func newGatedDevice() *gatedDevice {
	return &gatedDevice{
		started: make(chan domain.ControlValue, 64),
		release: make(chan struct{}),
		ctxErrs: make(chan error, 64),
	}
}

func (d *gatedDevice) write(ctx context.Context, _ uint32, v domain.ControlValue) (domain.WriteResult, error) {
	d.started <- v
	<-d.release
	d.ctxErrs <- ctx.Err()

	return domain.WriteResult{Accepted: true, Effective: &v}, nil
}

func (d *gatedDevice) next(t *testing.T) domain.ControlValue {
	t.Helper()

	select {
	case v := <-d.started:
		return v
	case <-time.After(2 * time.Second):
		t.Fatal("no write started")

		return domain.ControlValue{}
	}
}

func intValue(id uint32, v int64) domain.ControlValue {
	return domain.NewIntValue(id, domain.TypeInteger, v)
}

func flush(t *testing.T, c *Coalescer) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := c.Flush(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}
}

// returns runs fn and fails when it blocks.
func returns(t *testing.T, what string, fn func()) {
	t.Helper()

	done := make(chan struct{})

	go func() {
		defer close(done)

		fn()
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s blocked on the device", what)
	}
}

func TestCoalescerWritesInCommitOrderWithoutBlocking(t *testing.T) {
	dev := newGatedDevice()
	c := NewCoalescer(dev.write, nil, time.Hour, nil)

	defer c.Stop()

	returns(t, "commit", func() { c.Commit(1, intValue(1, 1)) })

	if v := dev.next(t); v.Int != 1 {
		t.Fatalf("first write = %d", v.Int)
	}

	returns(t, "commit", func() {
		c.Commit(2, intValue(2, 2))
		c.Commit(1, intValue(1, 3))
		c.Commit(1, intValue(1, 4))
		c.Commit(3, intValue(3, 5))
	})

	if !c.Unsettled(1) || !c.Unsettled(2) || c.UnsettledCount() != 3 {
		t.Fatalf("unsettled = %d", c.UnsettledCount())
	}

	close(dev.release)

	var got []int64
	for range 3 {
		got = append(got, dev.next(t).Int)
	}

	// The gating control committed first is written first; 3 never goes out.
	if got[0] != 2 || got[1] != 4 || got[2] != 5 {
		t.Fatalf("writes = %v, want [2 4 5]", got)
	}

	flush(t, c)

	if c.UnsettledCount() != 0 {
		t.Fatalf("unsettled after flush = %d", c.UnsettledCount())
	}
}

func TestCoalescerPressesNeverCollapse(t *testing.T) {
	dev := newGatedDevice()
	c := NewCoalescer(dev.write, nil, time.Hour, nil)

	defer c.Stop()

	if err := c.Press(1, intValue(1, 0)); err != nil {
		t.Fatal(err)
	}

	dev.next(t)

	for i := range PressQueueSize {
		if err := c.Press(1, intValue(1, int64(i+1))); err != nil {
			t.Fatalf("press %d: %v", i, err)
		}
	}

	if err := c.Press(1, intValue(1, 99)); !errors.Is(err, ErrPressQueueFull) {
		t.Fatalf("press into a full queue = %v", err)
	}

	close(dev.release)

	for i := range PressQueueSize {
		if v := dev.next(t); v.Int != int64(i+1) {
			t.Fatalf("press %d wrote %d", i, v.Int)
		}
	}

	flush(t, c)

	select {
	case v := <-dev.started:
		t.Fatalf("dropped press was written: %d", v.Int)
	default:
	}
}

func TestCoalescerResetCancelsAndIgnoresLateResult(t *testing.T) {
	dev := newGatedDevice()

	var results atomic.Int32

	c := NewCoalescer(dev.write, func(uint32, domain.WriteResult, error) { results.Add(1) }, time.Hour, nil)

	defer c.Stop()

	c.Commit(1, intValue(1, 1))
	dev.next(t)
	c.Commit(2, intValue(2, 2))

	returns(t, "reset", c.Reset)

	if c.UnsettledCount() != 0 || c.Unsettled(1) || c.Unsettled(2) {
		t.Fatalf("unsettled after reset = %d", c.UnsettledCount())
	}

	c.Commit(3, intValue(3, 3))
	close(dev.release)

	if v := dev.next(t); v.Int != 3 {
		t.Fatalf("write after reset = %d, want 3", v.Int)
	}

	flush(t, c)

	if err := <-dev.ctxErrs; !errors.Is(err, context.Canceled) {
		t.Fatalf("context of the dropped write = %v", err)
	}

	waitFor(t, func() bool { return results.Load() == 1 })
}

func TestCoalescerStopDoesNotWaitForTheDevice(t *testing.T) {
	dev := newGatedDevice()

	var results, idles atomic.Int32

	c := NewCoalescer(dev.write, func(uint32, domain.WriteResult, error) { results.Add(1) }, time.Hour, nil)
	c.OnIdle(func(bool) { idles.Add(1) })

	c.Commit(1, intValue(1, 1))
	dev.next(t)
	c.Commit(2, intValue(2, 2))

	returns(t, "stop", c.Stop)
	close(dev.release)

	if err := <-dev.ctxErrs; !errors.Is(err, context.Canceled) {
		t.Fatalf("context after stop = %v", err)
	}

	time.Sleep(20 * time.Millisecond)

	select {
	case v := <-dev.started:
		t.Fatalf("queued write ran after stop: %d", v.Int)
	default:
	}

	if results.Load() != 0 || idles.Load() != 0 {
		t.Fatalf("results=%d idles=%d after stop", results.Load(), idles.Load())
	}
}

func TestCoalescerIdleRefreshesOnceAfterCommits(t *testing.T) {
	dev := newGatedDevice()
	refreshes := make(chan bool, 16)
	c := NewCoalescer(dev.write, nil, time.Hour, nil)
	c.OnIdle(func(full bool) { refreshes <- full })

	defer c.Stop()

	for i := range 5 {
		c.Commit(uint32(i), intValue(uint32(i), 1))
	}

	close(dev.release)
	flush(t, c)

	select {
	case full := <-refreshes:
		if full {
			t.Fatal("plain commits asked for a full refresh")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no refresh")
	}

	c.CommitLayout(1, intValue(1, 2), dev.write)

	select {
	case full := <-refreshes:
		if !full {
			t.Fatal("layout write needs a full refresh")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no refresh after the layout write")
	}

	time.Sleep(2 * RefreshDebounce)

	if n := len(refreshes); n != 0 {
		t.Fatalf("%d extra refreshes", n)
	}
}

func TestCoalescerIdleRefreshesDoNotQueue(t *testing.T) {
	var running, total atomic.Int32

	gate := make(chan struct{})
	c := NewCoalescer(
		func(context.Context, uint32, domain.ControlValue) (domain.WriteResult, error) {
			return domain.WriteResult{}, errors.New("boom")
		}, nil, time.Hour, nil)
	c.OnIdle(func(bool) {
		if running.Add(1) != 1 {
			t.Error("refreshes overlap")
		}

		total.Add(1)
		<-gate
		running.Add(-1)
	})

	defer c.Stop()

	c.Commit(1, intValue(1, 1))
	waitFor(t, func() bool { return total.Load() == 1 })

	for i := range 10 {
		c.Commit(1, intValue(1, int64(i)))

		if err := c.Flush(context.Background()); !errors.Is(err, ErrWriteFailed) {
			t.Fatalf("flush: %v", err)
		}
	}

	close(gate)
	waitFor(t, func() bool { return total.Load() == 2 })
	time.Sleep(2 * RefreshDebounce)

	if total.Load() != 2 {
		t.Fatalf("refreshes = %d, want 2", total.Load())
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition never met")
		}

		time.Sleep(time.Millisecond)
	}
}

func TestFlushTellsDroppedFromDone(t *testing.T) {
	d := newGatedDevice()
	c := NewCoalescer(d.write, nil, time.Hour, nil)
	defer c.Stop()

	c.Commit(1, intValue(1, 1))
	d.next(t)

	// Only the running write is pending, and it gets through.
	landing := c.Flusher()
	c.Reset()
	d.release <- struct{}{}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := landing(ctx); err != nil {
		t.Fatalf("a write that landed: %v", err)
	}

	c.Commit(1, intValue(1, 2))
	d.next(t)
	c.Commit(1, intValue(1, 3))

	waiting := c.Flusher()
	c.Reset()
	d.release <- struct{}{}

	if err := waiting(ctx); !errors.Is(err, ErrDropped) {
		t.Fatalf("a waiting write that was dropped: %v", err)
	}

	// A reset with nothing waiting drops nothing.
	flush(t, c)
	idle := c.Flusher()
	c.Reset()

	if err := idle(ctx); err != nil {
		t.Fatalf("nothing pending: %v", err)
	}
}

// The next write may be running before Flush looks again.
func TestFlushSeesALostWriteOvertakenByAnother(t *testing.T) {
	missed := 0

	for range 50 {
		started := make(chan int64, 8)
		gate := make(chan struct{})
		c := NewCoalescer(func(ctx context.Context, _ uint32, v domain.ControlValue) (domain.WriteResult, error) {
			started <- v.Int

			if v.Int == 1 {
				<-ctx.Done()
				<-gate

				return domain.WriteResult{}, ctx.Err()
			}

			time.Sleep(5 * time.Millisecond)

			return domain.WriteResult{}, nil
		}, nil, time.Hour, nil)
		c.Commit(1, intValue(1, 1))
		<-started

		flush := c.Flusher()
		res := make(chan error, 1)

		go func() { res <- flush(context.Background()) }()

		time.Sleep(time.Millisecond)
		c.Reset()
		c.Commit(1, intValue(1, 2))
		time.Sleep(time.Millisecond)
		close(gate)

		if err := <-res; !errors.Is(err, ErrDropped) {
			missed++
		}

		c.Stop()
	}

	if missed > 0 {
		t.Fatalf("Flush did not report the lost write %d times of 50", missed)
	}
}

func TestFlushReportsAFailedLastWrite(t *testing.T) {
	refused := errors.New("refused")
	gate := make(chan struct{})
	c := NewCoalescer(func(_ context.Context, _ uint32, v domain.ControlValue) (domain.WriteResult, error) {
		<-gate

		if v.Int < 0 {
			return domain.WriteResult{}, refused
		}

		return domain.WriteResult{}, nil
	}, nil, time.Hour, nil)
	defer c.Stop()

	c.Commit(1, intValue(1, -1))
	c.Commit(2, intValue(2, 1))

	failing := c.Flusher()

	close(gate)

	if err := failing(context.Background()); !errors.Is(err, ErrWriteFailed) || !errors.Is(err, refused) {
		t.Fatalf("a failed write: %v", err)
	}

	// An earlier failure is not reported again.
	if err := c.Flush(context.Background()); err != nil {
		t.Fatalf("nothing pending: %v", err)
	}
}
