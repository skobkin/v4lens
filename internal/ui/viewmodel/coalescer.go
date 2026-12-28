package viewmodel

import (
	"context"
	"errors"
	"fmt"
	"maps"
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

// RefreshDebounce is how long the device must be left unwritten before the
// refresh owed for earlier writes runs.
const RefreshDebounce = 150 * time.Millisecond

// PressQueueSize bounds the button presses waiting for the device.
const PressQueueSize = 32

// ErrPressQueueFull is returned for a press that was dropped.
var ErrPressQueueFull = errors.New("too many presses are waiting for the device")

// ErrDropped is returned by Flush when a write it waited for was discarded
// before it reached the device.
var ErrDropped = errors.New("a waiting write was discarded")

// ErrWriteFailed is wrapped by the error Flush returns when the last write of
// a control it waited for failed.
var ErrWriteFailed = errors.New("the last change failed")

// writeFailure is a failed write no later write of the control made up for.
type writeFailure struct {
	// n numbers the failures.
	n   uint64
	err error
}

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
// written after a commit and nothing new arrives for RefreshDebounce, the
// OnIdle function is run.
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
	// drops counts the times waiting writes were discarded.
	drops uint64
	// failures counts the failed writes, presses aside; failed holds those
	// still standing, per control.
	failures uint64
	failed   map[uint32]writeFailure
	// gen is bumped by Reset and Stop; ctx covers the current generation.
	gen     uint64
	ctx     context.Context //nolint:containedctx // canceled and replaced by Reset
	cancel  context.CancelFunc
	stopped bool

	// A refresh is owed (needIdle, needFull) or running (idling). quiet is
	// the debounce period in progress; any new work abandons it.
	needIdle, needFull, idling bool
	quiet                      *int
	// lastWrite is the sequence number of the latest write of each control.
	lastWrite map[uint32]uint64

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
		write:     write,
		onWrite:   onWrite,
		period:    period,
		clock:     clock,
		offers:    map[uint32]*offer{},
		lastWrite: map[uint32]uint64{},
		failed:    map[uint32]writeFailure{},
		wake:      make(chan struct{}, 1),
		changed:   make(chan struct{}),
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())

	go c.run()

	return c
}

// OnIdle sets the function run, on its own goroutine, when nothing has been
// left to write for RefreshDebounce after a commit. full means a layout-changing control was written.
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

	c.quiet = nil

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
	return c.press(queuedWrite{id: id, v: v, write: c.write, press: true}, false)
}

// PressLayout is Press for a layout-changing control, written by write.
func (c *Coalescer) PressLayout(id uint32, v domain.ControlValue, write WriteFunc) error {
	return c.press(queuedWrite{id: id, v: v, write: write, press: true}, true)
}

func (c *Coalescer) press(w queuedWrite, full bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.stopped {
		return nil
	}

	waiting := 0

	for _, q := range c.queue {
		if q.press {
			waiting++
		}
	}

	if waiting >= PressQueueSize {
		return ErrPressQueueFull
	}

	delete(c.offers, w.id)
	c.needIdle = true
	c.needFull = c.needFull || full
	c.enqueueLocked(w)

	return nil
}

// enqueueLocked appends w. An older value of the same control is removed, so
// that w keeps its place in the order of commits.
func (c *Coalescer) enqueueLocked(w queuedWrite) {
	if !w.press {
		c.queue = slices.DeleteFunc(c.queue, func(q queuedWrite) bool { return !q.press && q.id == w.id })
	}

	c.queue = append(c.queue, w)
	c.quiet = nil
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
	// Recorded together with settling, so that a snapshot older than the
	// write is never taken for newer than it.
	if err == nil {
		c.lastWrite[w.id] = wr.Seq
		delete(c.failed, w.id)
	}

	c.active = nil
	c.quiet = nil
	current := w.gen == c.gen
	// Cancelled before it reached the device. Counted here: by the time a
	// Flush looks, the next write may be running.
	if !current && err != nil {
		c.drops++
	}

	if current && err != nil && !w.press {
		c.failures++
		c.failed[w.id] = writeFailure{n: c.failures, err: err}
	}

	c.changedLocked()
	c.mu.Unlock()

	// A Reset may still come before the result is used. The write did land
	// before the apply behind that Reset, whose snapshot follows.
	if current && c.onWrite != nil {
		c.onWrite(w.id, wr, err)
	}

	return true
}

// startIdleLocked starts the quiet period before an owed OnIdle once nothing
// is left to write.
func (c *Coalescer) startIdleLocked() {
	if !c.needIdle || c.idling || c.quiet != nil || c.onIdle == nil || c.busyLocked() {
		return
	}

	q := new(int)
	c.quiet = q

	go c.awaitQuiet(c.ctx, q, c.clock.After(RefreshDebounce))
}

func (c *Coalescer) awaitQuiet(ctx context.Context, q *int, timer <-chan time.Time) {
	select {
	case <-timer:
	case <-ctx.Done():
		return
	}

	c.mu.Lock()

	// Work that arrived meanwhile starts a new period when it is done.
	if c.quiet != q || c.stopped {
		c.mu.Unlock()

		return
	}

	full, fn := c.needFull, c.onIdle
	c.needIdle, c.needFull, c.idling, c.quiet = false, false, true, nil
	c.mu.Unlock()

	fn(full)

	c.mu.Lock()
	defer c.mu.Unlock()

	c.idling = false
	c.wakeLocked()
}

// busyLocked reports writes waiting or being executed for this generation.
func (c *Coalescer) busyLocked() bool {
	return len(c.queue) > 0 || len(c.offers) > 0 || (c.active != nil && c.active.gen == c.gen)
}

// Idle reports that nothing is left to write and no refresh is owed or
// running.
func (c *Coalescer) Idle() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return !c.busyLocked() && !c.needIdle && !c.idling
}

// LastWrite returns the sequence number of the latest successful write of id.
func (c *Coalescer) LastWrite(id uint32) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.lastWrite[id]
}

// Waiting returns the newest value of id that has yet to reach the device.
func (c *Coalescer) Waiting(id uint32) (domain.ControlValue, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if o, ok := c.offers[id]; ok {
		return o.v, true
	}

	for _, w := range slices.Backward(c.queue) {
		if w.id == id {
			return w.v, true
		}
	}

	if c.active != nil && c.active.gen == c.gen && c.active.id == id {
		return c.active.v, true
	}

	return domain.ControlValue{}, false
}

// Drop discards the waiting writes of the controls match selects, leaving the
// others and a running write alone.
func (c *Coalescer) Drop(match func(id uint32) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	before := len(c.queue) + len(c.offers)
	c.queue = slices.DeleteFunc(c.queue, func(w queuedWrite) bool { return match(w.id) })
	maps.DeleteFunc(c.offers, func(id uint32, _ *offer) bool { return match(id) })

	if len(c.queue)+len(c.offers) == before {
		return
	}

	c.drops++
	c.needIdle = true
	c.quiet = nil
	c.changedLocked()
	c.wakeLocked()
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

// Flush waits until every write is done, ctx is done, or one of them is
// discarded (ErrDropped). It returns ErrWriteFailed when a control's last write
// failed meanwhile.
func (c *Coalescer) Flush(ctx context.Context) error {
	return c.Flusher()(ctx)
}

// Flusher returns a Flush that answers for the writes pending now, even if a
// Reset or Stop comes before it is run.
func (c *Coalescer) Flusher() func(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	drops, failures := c.drops, c.failures

	var running *queuedWrite
	if c.active != nil && c.active.gen == c.gen {
		running = c.active
	}

	return func(ctx context.Context) error {
		for {
			c.mu.Lock()

			if c.active != nil && c.active.gen == c.gen {
				running = c.active
			}

			// A cancelled write may still reach the device: wait to see.
			held := running != nil && c.active == running
			dropped := c.drops != drops
			settled := !held && !c.busyLocked()
			changed := c.changed

			var failure error

			for _, f := range c.failed {
				if f.n > failures {
					failure = fmt.Errorf("%w: %w", ErrWriteFailed, f.err)
				}
			}

			c.mu.Unlock()

			switch {
			case dropped:
				return ErrDropped
			case settled:
				return failure
			}

			select {
			case <-changed:
			case <-ctx.Done():
				return ctx.Err()
			}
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

	if c.busyLocked() {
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
	if len(c.queue)+len(c.offers) > 0 {
		c.drops++
	}

	c.gen++
	c.quiet = nil
	c.cancel()
	c.queue = nil
	c.offers = map[uint32]*offer{}
	c.changedLocked()
}
