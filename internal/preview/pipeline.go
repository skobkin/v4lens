package preview

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

var errStopped = errors.New("preview stopped")

// State is the truthful preview lifecycle state.
type State int8

const (
	// StateStopped means no preview (initial or after Stop).
	StateStopped State = iota
	// StateStreaming means frames are decoding and rendering.
	StateStreaming
	// StateFrozen means our own stream was suspended for a format
	// reconfiguration; the last displayed frame is retained.
	StateFrozen
	// StateUnsupported means the capture config cannot be previewed
	// (no decoder, or a capture buffer type the MVP cannot stream).
	StateUnsupported
	// StateBusy means the stream could not be opened because an external
	// owner holds the device.
	StateBusy
	// StateError means preview failed (stream or decode errors).
	StateError
)

// String renders the state for logs and UI.
func (s State) String() string {
	switch s {
	case StateStreaming:

		return "Streaming"
	case StateFrozen:

		return "Frozen"
	case StateUnsupported:

		return "Unsupported"
	case StateBusy:

		return "Busy"
	case StateError:

		return "Error"
	default:

		return "Stopped"
	}
}

// failed reports a state that only a restart leaves.
func (s State) failed() bool {
	return s == StateUnsupported || s == StateBusy || s == StateError
}

// Event is one preview update for the UI. Img is the latest decoded image
// (nil unless Streaming/Frozen). Published images are IMMUTABLE snapshots:
// the pipeline never mutates or reuses their backing memory after
// publication, so receivers may retain them for any length of time and
// read them from any goroutine.
type Event struct {
	Key    string
	State  State
	Detail string // human-readable detail (unavailable FOURCC, error text)

	Img    image.Image
	Seq    uint64
	Layout domain.FrameLayout
}

// Opener opens one device stream (wired to the app layer, which resolves
// the key to its Handle).
type Opener func(ctx context.Context, key string, cfg device.StreamConfig) (device.Stream, error)

// DefaultRenderInterval is the UI render ceiling (~30 fps).
const DefaultRenderInterval = 33 * time.Millisecond

// pubFrame is one latest-slot publication.
type pubFrame struct {
	img    image.Image
	seq    uint64
	layout domain.FrameLayout
}

// Pipeline runs the streaming lane for one device: capture loop (prompt
// drain; decode into a private scratch buffer only for frames the render
// ceiling could still show) → immutable snapshot publication at ≤ the
// render rate → latest-slot atomic swap → render ticker → events. Format
// reconfiguration suspends (Frozen, stream fd released) and resumes the
// stream — the concrete implementation behind the app-layer StreamOwner
// contract.
type Pipeline struct {
	key           string
	open          Opener
	log           *slog.Logger
	renderEvery   time.Duration
	snapshotEvery time.Duration

	events chan Event

	mu      sync.Mutex
	stream  device.Stream
	genStop chan struct{}
	state   State
	detail  string

	// gen counts generations (bumped on start AND on suspend to invalidate
	// the previous capture/render loops); active says one is up.
	gen    int
	active bool
	// opening is closed once the latest generation's open has resolved: the
	// stream is installed, released again, or was never obtained.
	opening chan struct{}

	latest atomic.Pointer[pubFrame]

	stopCh  chan struct{}
	stopOne sync.Once
	wg      sync.WaitGroup
}

// NewPipeline builds a pipeline for one device key.
func NewPipeline(key string, open Opener, log *slog.Logger) *Pipeline {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	return &Pipeline{
		key:           key,
		open:          open,
		log:           log,
		renderEvery:   DefaultRenderInterval,
		snapshotEvery: DefaultRenderInterval,
		events:        make(chan Event, 8),
		stopCh:        make(chan struct{}),
	}
}

// Events returns the bounded event stream (drop-oldest under pressure).
func (p *Pipeline) Events() <-chan Event {
	return p.events
}

// State returns the current state and detail.
func (p *Pipeline) State() (State, string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.state, p.detail
}

func (p *Pipeline) setStateLocked(state State, detail string) {
	p.state = state
	p.detail = detail
}

// emit publishes an event without ever blocking the producer.
func (p *Pipeline) emit(ev Event) {
	ev.Key = p.key

	select {
	case p.events <- ev:
	default:
		// Drop the oldest event to make room; the render ticker republishes
		// the latest frame anyway.
		select {
		case <-p.events:
		default:
		}

		select {
		case p.events <- ev:
		default:
		}
	}
}

// Start begins previewing cfg. Unsupported FOURCCs never open a stream;
// the pipeline reports StateUnsupported honestly (controls keep working).
// Pipelines are single-use: after Stop, restart goes through a fresh Pipeline
// (the Manager owns that lifecycle).
func (p *Pipeline) Start(ctx context.Context, cfg domain.CaptureConfig) error {
	return p.startGeneration(ctx, cfg)
}

// startGeneration opens the stream and launches capture + render loops
// for a new generation (initial start or post-suspend resume).
func (p *Pipeline) startGeneration(ctx context.Context, cfg domain.CaptureConfig) error {
	p.mu.Lock()

	if p.active {
		p.mu.Unlock()

		return errors.New("preview already running")
	}

	select {
	case <-p.stopCh:
		p.mu.Unlock()

		return errStopped
	default:
	}

	if !Supported(cfg.FourCC) {
		detail := "Preview unavailable for " + string(cfg.FourCC) + " (no decoder)"
		p.setStateLocked(StateUnsupported, detail)
		p.mu.Unlock()

		p.emit(Event{State: StateUnsupported, Detail: detail})

		return nil
	}

	p.gen++
	gen := p.gen

	p.active = true

	stop := make(chan struct{})
	p.genStop = stop

	opened := make(chan struct{})
	p.opening = opened

	p.setStateLocked(StateStreaming, "")
	// Under the lock, so a concurrent Stop cannot be waiting already.
	p.wg.Add(1)
	p.mu.Unlock()

	go func() {
		defer p.wg.Done()
		defer close(opened)

		p.run(ctx, gen, stop, cfg)
	}()

	return nil
}

// run opens the stream and starts the loops for generation gen.
func (p *Pipeline) run(ctx context.Context, gen int, stop chan struct{}, cfg domain.CaptureConfig) {
	st, err := p.open(ctx, p.key, device.StreamConfig{Capture: cfg, BufferCount: 4})
	if err != nil {
		var state State

		switch {
		case errors.Is(err, domain.ErrBusy):
			state = StateBusy
		case errors.Is(err, domain.ErrUnsupported):
			state = StateUnsupported
		default:
			state = StateError
		}

		p.mu.Lock()

		// A suspended or stopped generation must not report anything.
		if gen != p.gen || !p.active {
			p.mu.Unlock()

			return
		}

		p.active = false
		p.genStop = nil
		p.setStateLocked(state, err.Error())
		p.mu.Unlock()

		p.emit(Event{State: state, Detail: err.Error()})

		return
	}

	p.mu.Lock()

	// Suspended or stopped while the fd was being set up. The stop channel is
	// closed only after the lock is dropped, so it cannot be the test.
	if gen != p.gen || !p.active {
		p.mu.Unlock()

		_ = st.Stop()

		return
	}

	p.stream = st
	p.mu.Unlock()

	p.wg.Add(2)

	go func() {
		defer p.wg.Done()
		p.captureLoop(gen, stop, st)
	}()

	go func() {
		defer p.wg.Done()
		p.renderLoop(gen, stop)
	}()
}

// captureLoop drains frames promptly (never blocking the driver buffer
// return), decodes into the pipeline-private scratch image and stores an
// immutable snapshot of the newest decoded frame in the latest slot.
func (p *Pipeline) captureLoop(gen int, stop chan struct{}, st device.Stream) {
	var (
		// scratch is the reusable decoders' private refill buffer. It never
		// escapes the capture goroutine: every publication is a fresh
		// immutable snapshot copied out of it (decodeFrame).
		scratch image.Image
		seq     uint64
		// lastSnap is when this generation last published; zero means the
		// first frame of the generation, which always publishes (the
		// Frozen→Streaming resume depends on that).
		lastSnap time.Time
	)

	suspended := func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()

		return gen != p.gen
	}

	for {
		select {
		case <-stop:

			return
		case <-p.stopCh:

			return
		case err, ok := <-st.Err():
			if ok && err != nil && p.failGeneration(gen, StateError, err.Error()) {
				p.emit(Event{State: StateError, Detail: err.Error(), Img: p.currentImage(), Seq: seq})
			}
		case f, ok := <-st.Frames():
			if !ok {
				// Stream closed: device gone, suspended or stopped.
				if p.failGeneration(gen, StateError, "stream ended unexpectedly") {
					p.emit(Event{State: StateError, Detail: "stream ended", Seq: seq})
				}

				return
			}

			if suspended() {
				return
			}

			// The render loop only ever displays the newest frame at the
			// render ceiling, so a frame arriving within one snapshot
			// window of the last publication would be superseded before
			// any tick could show it. Drop it here: prompt driver-buffer
			// drain with neither decode work nor an immutable copy that is
			// destined for the garbage collector unread. The window is
			// measured arrival-to-arrival (not from the end of the previous
			// decode) and keeps a quarter of slack, so a camera running at
			// the render rate (30 fps vs the 33 ms ceiling) is not halved by
			// decode time or arrival jitter.
			arrived := time.Now()

			if !lastSnap.IsZero() && p.snapshotEvery > 0 && arrived.Sub(lastSnap) < p.snapshotEvery*3/4 {
				continue
			}

			img, derr := p.decodeFrame(gen, f, &scratch, &seq)
			if derr != nil {
				continue // state/detail already updated for the UI
			}

			seq++
			lastSnap = arrived

			p.latest.Store(&pubFrame{img: img, seq: seq, layout: f.Layout})
		}
	}
}

// decodeFrame decodes one frame and returns the image to PUBLISH. Reusable
// decoders refill the pipeline-private scratch image, and the published
// value is a fresh immutable snapshot copied out of it: the UI (the Fyne
// canvas) may retain a published image for arbitrarily long and rasterize
// it on its own schedule, so reusing published backing memory — the old
// 3-slot ring — raced the decoder's next refill and could show torn
// frames. Memory stays bounded: one scratch image, one latest slot, and
// the bounded drop-oldest event channel; snapshots are garbage-collected
// as soon as the UI moves past them.
func (p *Pipeline) decodeFrame(gen int, f domain.Frame, scratch *image.Image, seq *uint64) (image.Image, error) {
	dec := For(f.Layout.FourCC)

	if dec == nil {
		detail := "Preview unavailable for " + string(f.Layout.FourCC) + " (no decoder)"

		if p.failGeneration(gen, StateUnsupported, detail) {
			p.emit(Event{State: StateUnsupported, Detail: detail, Seq: *seq})
		}

		return nil, fmt.Errorf("no decoder for %s", f.Layout.FourCC)
	}

	if rd, ok := dec.(ReusableDecoder); ok {
		img, err := rd.DecodeInto(f.Data, f.Layout, *scratch)
		if err != nil {
			return nil, err
		}

		*scratch = img

		// Publish the immutable snapshot, never the scratch image itself.
		// The reusable decoders' output shape is *image.YCbCr; a future
		// different shape falls back to the fresh-image path.
		if ycbcr, ok := img.(*image.YCbCr); ok {
			return snapshotYCbCr(ycbcr), nil
		}

		return dec.Decode(f.Data, f.Layout)
	}

	// Fresh-image decoders (MJPEG): publication immutability is trivial.
	return dec.Decode(f.Data, f.Layout)
}

// snapshotYCbCr deep-copies a *image.YCbCr into fresh memory, preserving
// geometry, subsampling ratio and the source plane strides.
func snapshotYCbCr(src *image.YCbCr) *image.YCbCr {
	dst := image.NewYCbCr(src.Rect, src.SubsampleRatio)

	copyPlane(dst.Y, dst.YStride, src.Y, src.YStride, src.Rect.Dy())

	rows := chromaPlaneRows(src)
	copyPlane(dst.Cb, dst.CStride, src.Cb, src.CStride, rows)
	copyPlane(dst.Cr, dst.CStride, src.Cr, src.CStride, rows)

	return dst
}

// chromaPlaneRows returns the chroma-plane row count for an image's
// subsampling ratio (mirrors image.NewYCbCr's plane layout; the decoders
// only produce 4:2:0 and 4:2:2, both handled here).
func chromaPlaneRows(src *image.YCbCr) int {
	h := src.Rect.Dy()

	if src.SubsampleRatio == image.YCbCrSubsampleRatio420 {
		return (h + 1) / 2
	}

	return h
}

// copyPlane copies rows of a byte plane between possibly different
// strides, defensively bounded by both planes.
func copyPlane(dst []byte, dstStride int, src []byte, srcStride int, rows int) {
	width := min(dstStride, srcStride)

	for row := range rows {
		d, s := row*dstStride, row*srcStride

		if d+width > len(dst) || s+width > len(src) {
			return
		}

		copy(dst[d:d+width], src[s:s+width])
	}
}

// failGeneration records a failure of a streaming generation. It reports
// false when the generation was suspended or stopped meanwhile, or already
// failed: the first failure is the informative one.
func (p *Pipeline) failGeneration(gen int, state State, detail string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if gen != p.gen || !p.active || p.state != StateStreaming {
		return false
	}

	p.setStateLocked(state, detail)

	return true
}

// renderLoop republishes the newest frame at the render ceiling (~30 fps).
func (p *Pipeline) renderLoop(gen int, stop chan struct{}) {
	ticker := time.NewTicker(p.renderEvery)
	defer ticker.Stop()

	var lastSeq uint64

	for {
		select {
		case <-stop:

			return
		case <-p.stopCh:

			return
		case <-ticker.C:
			if !p.renderLatest(gen, &lastSeq) {
				return
			}
		}
	}
}

// renderLatest emits the newest frame unless it was shown already; false means
// that the generation is over. The state is checked and the event emitted under
// one lock: the events of a failure or suspend follow their state change, so no
// Streaming event can come after them.
func (p *Pipeline) renderLatest(gen int, lastSeq *uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if gen != p.gen {
		return false
	}

	// A last frame must not repaint a failed preview as live.
	if p.state != StateStreaming {
		return true
	}

	pf := p.latest.Load()
	if pf == nil || pf.seq == *lastSeq {
		return true
	}

	*lastSeq = pf.seq

	p.emit(Event{State: StateStreaming, Img: pf.img, Seq: pf.seq, Layout: pf.layout})

	return true
}

// SuspendForReconfigure releases the stream for a format transaction,
// waiting for one that is still opening. A live preview freezes on the last
// displayed frame; a failed one (Unsupported, Busy, Error) keeps its state,
// as it has nothing to claim as previewing. The returned resume func reopens
// the stream with the new configuration.
func (p *Pipeline) SuspendForReconfigure(ctx context.Context, key string) (
	func(context.Context, domain.CaptureConfig) error, bool, error,
) {
	return p.suspend(ctx, key, true)
}

// suspend implements SuspendForReconfigure; a failed preview is claimed, and so
// restarted by the resume, only with failedToo.
func (p *Pipeline) suspend(ctx context.Context, key string, failedToo bool) (
	func(context.Context, domain.CaptureConfig) error, bool, error,
) {
	if key != p.key {
		return nil, false, nil
	}

	if err := p.lockOpened(ctx); err != nil {
		return nil, false, err
	}

	failed := p.state.failed()

	if (failed && !failedToo) || (!failed && (!p.active || p.stream == nil)) {
		p.mu.Unlock()

		return nil, false, nil
	}

	st := p.stream
	p.stream = nil

	oldStop := p.genStop
	p.genStop = nil

	p.gen++
	p.active = false

	if !failed {
		p.setStateLocked(StateFrozen, "Reconfiguring format…")
	}

	p.mu.Unlock()

	if oldStop != nil {
		close(oldStop)
	}

	// Release the stream fd: the whole capture transaction then runs on
	// the configuration fd (or the reopened stream fd on resume).
	if st != nil {
		_ = st.Stop()
	}

	if !failed {
		p.emit(Event{State: StateFrozen, Detail: "Reconfiguring format…", Img: p.currentImage()})
	}

	return p.resume, true, nil
}

// resume restarts the stream after a suspend. A pipeline stopped meanwhile (the
// window was closed) has nothing to restart, which is not a failure.
func (p *Pipeline) resume(ctx context.Context, cfg domain.CaptureConfig) error {
	err := p.startGeneration(ctx, cfg)
	if errors.Is(err, errStopped) {
		return nil
	}

	return err
}

// restartFailed starts a failed preview again with cfg and leaves any other one
// alone.
func (p *Pipeline) restartFailed(ctx context.Context, cfg domain.CaptureConfig) error {
	if st, _ := p.State(); !st.failed() {
		return nil
	}

	resume, owned, err := p.suspend(ctx, p.key, true)
	if err != nil || !owned {
		return err
	}

	return resume(ctx, cfg)
}

// lockOpened takes p.mu once no open is in flight. It waits without the lock,
// which the opening goroutine needs to finish. On error p.mu is not held.
func (p *Pipeline) lockOpened(ctx context.Context) error {
	for {
		p.mu.Lock()

		if !p.active || p.stream != nil {
			return nil
		}

		opened := p.opening
		p.mu.Unlock()

		select {
		case <-opened:
		case <-ctx.Done():
			return fmt.Errorf("wait for the opening stream: %w", ctx.Err())
		}
	}
}

// Stop tears the preview down. The final event carries StateStopped;
// after Stop the pipeline is single-use (restart via a fresh Pipeline).
func (p *Pipeline) Stop() {
	p.stopOne.Do(func() { close(p.stopCh) })

	p.mu.Lock()
	st := p.stream
	p.stream = nil
	stop := p.genStop
	p.genStop = nil

	p.active = false
	p.setStateLocked(StateStopped, "")
	p.mu.Unlock()

	if stop != nil {
		close(stop)
	}

	if st != nil {
		_ = st.Stop()
	}

	p.wg.Wait()

	p.emit(Event{State: StateStopped})
}

func (p *Pipeline) currentImage() image.Image {
	if pf := p.latest.Load(); pf != nil {
		return pf.img
	}

	return nil
}
