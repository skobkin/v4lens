package viewmodel

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// WriteFunc performs one device write (routed through the device Session).
// It must give up without writing once ctx is canceled.
type WriteFunc func(ctx context.Context, id uint32, v domain.ControlValue) (domain.WriteResult, error)

// ResultFunc receives the outcome of every write that was not dropped by
// Reset or Stop. It runs on the worker goroutine. The UI refreshes the
// renderer only from WriteResult.Effective.
type ResultFunc func(id uint32, wr domain.WriteResult, err error)

// DefaultCoalescePeriod is the slider-write throttle (~1 write / 200 ms).
const DefaultCoalescePeriod = 200 * time.Millisecond

// PressQueueSize bounds the button presses waiting for the device.
const PressQueueSize = 32

// ErrPressQueueFull is returned for a press that was dropped.
var ErrPressQueueFull = errors.New("too many presses are waiting for the device")

// queuedWrite is one write waiting for, or held by, the worker.
type queuedWrite struct {
	id    uint32
	v     domain.ControlValue
	write WriteFunc
	press bool
	// gen is the generation the write belongs to once the worker holds it.
	gen uint64
}

// offer is a throttled value waiting for its period to end.
type offer struct {
	v domain.ControlValue
}

// Coalescer performs live control writes on one worker goroutine, so they
// reach the device in the order they were made and never block the caller.
//
// Slider movement is offered and written at most once per period; a commit
// goes out as soon as the worker is free. Either way only the newest value of
// a control waits, while presses are all kept (up to PressQueueSize). Reset
// and Stop cancel the running write and drop the rest. Once everything is
// written after a commit, the OnIdle function is run.
type Coalescer struct {
	write   WriteFunc
	onWrite ResultFunc
	onIdle  func(full bool)
	period  time.Duration
	clock   Clock

	mu     sync.Mutex
	queue  []queuedWrite
	offers map[uint32]*offer
	active *queuedWrite
	// gen is bumped by Reset and Stop; ctx covers the current generation.
	gen     uint64
	ctx     context.Context //nolint:containedctx // canceled and replaced by Reset
	cancel  context.CancelFunc
	stopped bool

	// A refresh is owed (needIdle, needFull) or running (idling).
	needIdle, needFull, idling bool

	wake chan struct{}
	// changed is closed and replaced whenever the worker finished something.
	changed chan struct{}
}

// NewCoalescer builds a coalescer writing through write.
func NewCoalescer(write WriteFunc, onWrite ResultFunc, period time.Duration, clock Clock) *Coalescer {
	if period <= 0 {
		period = DefaultCoalescePeriod
	}

	if clock == nil {
		clock = RealClock{}
	}

	c := &Coalescer{
		write:   write,
		onWrite: onWrite,
		period:  period,
		clock:   clock,
		offers:  map[uint32]*offer{},
		wake:    make(chan struct{}, 1),
		changed: make(chan struct{}),
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())

	go c.run()

	return c
}

// OnIdle sets the function run, on its own goroutine, when nothing is left to
// write after a commit. full means a layout-changing control was written.
// Runs never overlap; commits made during one lead to a single further run.
// Set it before the first write.
func (c *Coalescer) OnIdle(fn func(full bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.onIdle = fn
}

// Offer records the newest value for id and writes it after the coalescing
// period. Newer offers replace the waiting value without rescheduling.
func (c *Coalescer) Offer(id uint32, v domain.ControlValue) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.stopped {
		return
	}

	if o, ok := c.offers[id]; ok {
		o.v = v

		return
	}

	o := &offer{v: v}
	c.offers[id] = o

	go c.awaitPeriod(c.ctx, id, o, c.clock.After(c.period))
}

func (c *Coalescer) awaitPeriod(ctx context.Context, id uint32, o *offer, timer <-chan time.Time) {
	select {
	case <-timer:
	case <-ctx.Done():
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// A commit or Reset took the offer away meanwhile.
	if c.offers[id] != o {
		return
	}

	delete(c.offers, id)
	c.enqueueLocked(queuedWrite{id: id, v: o.v, write: c.write})
}

// Commit queues the final value of a control, replacing what still waits
// for it.
func (c *Coalescer) Commit(id uint32, v domain.ControlValue) {
	c.commit(queuedWrite{id: id, v: v, write: c.write}, false)
}

// CommitLayout is Commit for a layout-changing control, written by write.
func (c *Coalescer) CommitLayout(id uint32, v domain.ControlValue, write WriteFunc) {
	c.commit(queuedWrite{id: id, v: v, write: write}, true)
}

func (c *Coalescer) commit(w queuedWrite, full bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.stopped {
		return
	}

	delete(c.offers, w.id)
	c.needIdle = true
	c.needFull = c.needFull || full
	c.enqueueLocked(w)
}

// Press queues one action; presses are never merged.
func (c *Coalescer) Press(id uint32, v domain.ControlValue) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.stopped {
		return nil
	}

	waiting := 0

	for _, w := range c.queue {
		if w.press {
			waiting++
		}
	}

	if waiting >= PressQueueSize {
		return ErrPressQueueFull
	}

	delete(c.offers, id)
	c.needIdle = true
	c.enqueueLocked(queuedWrite{id: id, v: v, write: c.write, press: true})

	return nil
}

// enqueueLocked appends w. An older value of the same control is removed, so
// that w keeps its place in the order of commits.
func (c *Coalescer) enqueueLocked(w queuedWrite) {
	if !w.press {
		c.queue = slices.DeleteFunc(c.queue, func(q queuedWrite) bool { return !q.press && q.id == w.id })
	}

	c.queue = append(c.queue, w)
	c.wakeLocked()
}

func (c *Coalescer) wakeLocked() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Coalescer) changedLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// run is the worker: the only caller of the write functions.
func (c *Coalescer) run() {
	for range c.wake {
		for c.step() {
		}

		c.mu.Lock()
		stopped := c.stopped
		c.mu.Unlock()

		if stopped {
			return
		}
	}
}

// step performs the next queued write; false means there is none.
func (c *Coalescer) step() bool {
	c.mu.Lock()

	if c.stopped {
		c.mu.Unlock()

		return false
	}

	if len(c.queue) == 0 {
		c.startIdleLocked()
		c.changedLocked()
		c.mu.Unlock()

		return false
	}

	w := c.queue[0]
	c.queue = c.queue[1:]
	w.gen = c.gen
	c.active = &w
	ctx := c.ctx
	c.mu.Unlock()

	wr, err := w.write(ctx, w.id, w.v)

	c.mu.Lock()
	c.active = nil
	current := w.gen == c.gen
	c.mu.Unlock()

	if current && c.onWrite != nil {
		c.onWrite(w.id, wr, err)
	}

	return true
}

// startIdleLocked runs the owed OnIdle once nothing is left to write.
func (c *Coalescer) startIdleLocked() {
	if !c.needIdle || c.idling || len(c.offers) > 0 || c.onIdle == nil {
		return
	}

	full, fn := c.needFull, c.onIdle
	c.needIdle, c.needFull, c.idling = false, false, true

	go func() {
		fn(full)

		c.mu.Lock()
		defer c.mu.Unlock()

		c.idling = false
		c.wakeLocked()
	}()
}

// Pending reports whether a write for id is waiting for the device.
func (c *Coalescer) Pending(id uint32) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.pendingLocked(id)
}

func (c *Coalescer) pendingLocked(id uint32) bool {
	if _, ok := c.offers[id]; ok {
		return true
	}

	return slices.ContainsFunc(c.queue, func(w queuedWrite) bool { return w.id == id })
}

// Unsettled reports whether a write for id is waiting or being executed.
func (c *Coalescer) Unsettled(id uint32) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	// A write dropped by Reset may still be executing; it no longer counts.
	return c.pendingLocked(id) || (c.active != nil && c.active.id == id && c.active.gen == c.gen)
}

// UnsettledCount counts the writes still to be made: one per control, plus
// one per press.
func (c *Coalescer) UnsettledCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	presses := 0
	ids := map[uint32]bool{}
	add := func(w queuedWrite) {
		if w.press {
			presses++
		} else {
			ids[w.id] = true
		}
	}

	for _, w := range c.queue {
		add(w)
	}

	if c.active != nil && c.active.gen == c.gen {
		add(*c.active)
	}

	for id := range c.offers {
		ids[id] = true
	}

	return presses + len(ids)
}

// Flush waits until every write is done or dropped (or ctx is done).
func (c *Coalescer) Flush(ctx context.Context) error {
	for {
		c.mu.Lock()
		settled := len(c.queue) == 0 && len(c.offers) == 0 &&
			(c.active == nil || c.active.gen != c.gen)
		changed := c.changed
		c.mu.Unlock()

		if settled {
			return nil
		}

		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Reset drops all waiting writes and cancels the running one: a profile or
// format apply is about to change the device, so earlier intents must not
// land afterwards. The coalescer stays usable. A refresh follows if anything
// was dropped, as the widgets may show values that were never written.
func (c *Coalescer) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.stopped {
		return
	}

	if len(c.queue) > 0 || len(c.offers) > 0 || (c.active != nil && c.active.gen == c.gen) {
		c.needIdle = true
	}

	c.dropLocked()
	c.ctx, c.cancel = context.WithCancel(context.Background())
	c.wakeLocked()
}

// Stop drops everything and ends the worker. It does not wait for a write
// that is already executing.
func (c *Coalescer) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.stopped {
		return
	}

	c.stopped = true
	c.dropLocked()
	c.wakeLocked()
}

func (c *Coalescer) dropLocked() {
	c.gen++
	c.cancel()
	c.queue = nil
	c.offers = map[uint32]*offer{}
	c.changedLocked()
}
