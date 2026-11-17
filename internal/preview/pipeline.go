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

// holdsLane reports whether the pipeline still holds the capture lane:
// streaming and suspended pipelines hold it by definition, and a mid-run
// failure keeps the stream fd, STREAMON and MMAP buffers until Stop.
// Start-time failures hold nothing: an unsupported FOURCC never opens a
// stream, and open errors (EBUSY, I/O) close the fd on every path — probe
// suppression for those states would hide a real external owner forever.
func (p *Pipeline) holdsLane() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	switch p.state {
	case StateStreaming, StateFrozen:

		return true
	case StateError, StateUnsupported:

		return p.stream != nil
	default:

		return false
	}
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
func (p *Pipeline) Start(ctx context.Context, cfg domain.CaptureConfig) error {
	if !Supported(cfg.FourCC) {
		p.mu.Lock()

		if p.active {
			p.mu.Unlock()

			return errors.New("preview already running")
		}

		p.setStateLocked(StateUnsupported, "Preview unavailable for "+string(cfg.FourCC)+" (no decoder)")
		detail := p.detail
		p.mu.Unlock()

		p.emit(Event{State: StateUnsupported, Detail: detail})

		return nil
	}

	return p.startGeneration(ctx, cfg)
}

// startGeneration opens the stream and launches capture + render loops
// for a new generation (initial start or post-suspend resume). Pipelines
// are single-use: after Stop, restart goes through a fresh Pipeline (the
// Manager owns that lifecycle).
func (p *Pipeline) startGeneration(ctx context.Context, cfg domain.CaptureConfig) error {
	p.mu.Lock()

	if p.active {
		p.mu.Unlock()

		return errors.New("preview already running")
	}

	select {
	case <-p.stopCh:
		p.mu.Unlock()

		return errors.New("preview stopped")
	default:
	}

	p.gen++
	gen := p.gen

	p.active = true

	stop := make(chan struct{})
	p.genStop = stop

	p.setStateLocked(StateStreaming, "")
	p.mu.Unlock()

	p.wg.Add(1)

	go func() {
		defer p.wg.Done()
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
		p.setStateLocked(state, err.Error())
		detail := p.detail
		p.mu.Unlock()

		p.emit(Event{State: state, Detail: detail})

		return
	}

	p.mu.Lock()

	select {
	case <-stop: // suspended/stopped while the fd was being set up
		p.mu.Unlock()

		_ = st.Stop()

		return
	default:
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
			if ok && err != nil {
				p.mu.Lock()
				p.setStateLocked(StateError, err.Error())
				p.mu.Unlock()

				p.emit(Event{State: StateError, Detail: err.Error(), Img: p.currentImage(), Seq: seq})
			}
		case f, ok := <-st.Frames():
			if !ok {
				// Stream closed: device gone, suspended or stopped.
				if !suspended() && !p.isStopped() {
					p.mu.Lock()
					p.setStateLocked(StateError, "stream ended unexpectedly")
					p.mu.Unlock()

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
			// destined for the garbage collector unread.
			if !lastSnap.IsZero() && p.snapshotEvery > 0 && time.Since(lastSnap) < p.snapshotEvery {
				continue
			}

			img, derr := p.decodeFrame(f, &scratch, &seq)
			if derr != nil {
				continue // state/detail already updated for the UI
			}

			seq++
			lastSnap = time.Now()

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
func (p *Pipeline) decodeFrame(f domain.Frame, scratch *image.Image, seq *uint64) (image.Image, error) {
	dec := For(f.Layout.FourCC)

	if dec == nil {
		p.mu.Lock()
		p.setStateLocked(StateUnsupported, "Preview unavailable for "+string(f.Layout.FourCC)+" (no decoder)")
		detail := p.detail
		p.mu.Unlock()

		p.emit(Event{State: StateUnsupported, Detail: detail, Seq: *seq})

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

func (p *Pipeline) isStopped() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.state == StateStopped
}

// renderLoop republishes the newest frame at the render ceiling (~30 fps).
// The generation check keeps a tick already in flight when its generation
// is suspended from emitting a stale Streaming event after the Frozen one.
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
			p.mu.Lock()
			stale := gen != p.gen
			p.mu.Unlock()

			if stale {
				return
			}

			pf := p.latest.Load()

			if pf == nil || pf.seq == lastSeq {
				continue
			}

			lastSeq = pf.seq

			p.emit(Event{State: StateStreaming, Img: pf.img, Seq: pf.seq, Layout: pf.layout})
		}
	}
}

// SuspendForReconfigure freezes preview for a format transaction: the
// stream fd is released, the last displayed frame is retained (Frozen).
// The returned resume func reopens the stream with the new configuration.
func (p *Pipeline) SuspendForReconfigure(ctx context.Context, key string) (
	func(context.Context, domain.CaptureConfig) error, bool, error,
) {
	if key != p.key {
		return nil, false, nil
	}

	p.mu.Lock()

	if !p.active || p.stream == nil {
		p.mu.Unlock()

		return nil, false, nil
	}

	st := p.stream
	p.stream = nil

	oldStop := p.genStop
	p.genStop = nil

	p.gen++
	p.active = false

	p.setStateLocked(StateFrozen, "Reconfiguring format…")

	p.mu.Unlock()

	if oldStop != nil {
		close(oldStop)
	}

	// Release the stream fd: the whole capture transaction then runs on
	// the configuration fd (or the reopened stream fd on resume).
	_ = st.Stop()

	p.emit(Event{State: StateFrozen, Detail: "Reconfiguring format…", Img: p.currentImage()})

	resume := func(ctx context.Context, newCfg domain.CaptureConfig) error {
		return p.startGeneration(ctx, newCfg)
	}

	return resume, true, nil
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
