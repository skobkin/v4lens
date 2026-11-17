package app

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// gateProbeHandle records whether any two gate sections ever overlap: the
// whole point of GateHandle is that the probe's mutating write-back and
// V4Lens's own capture-lane sequences (stream setup, detached capture
// transactions) can never interleave.
type gateProbeHandle struct {
	device.Handle

	in      atomic.Int32
	overlap atomic.Bool
	done    atomic.Int32
}

func (h *gateProbeHandle) OpenStream(context.Context, device.StreamConfig) (device.Stream, error) {
	h.section()

	return nil, nil
}

// ConfigureDetached makes the stub a CaptureConfigurer, so GateHandle
// gates it exactly like the real backend path.
func (h *gateProbeHandle) ConfigureDetached(_ context.Context, _ domain.CaptureConfig) (domain.CaptureConfig, error) {
	h.section()

	return domain.CaptureConfig{}, nil
}

func (h *gateProbeHandle) section() {
	if h.in.Add(1) != 1 {
		h.overlap.Store(true)
	}

	time.Sleep(time.Millisecond)

	h.in.Add(-1)
	h.done.Add(1)
}

// TestGateHandleSerializesCaptureLane: concurrent stream setups, detached
// capture transactions and raw lane sections never overlap.
func TestGateHandleSerializesCaptureLane(t *testing.T) {
	lane := &LaneGate{}

	inner := &gateProbeHandle{}
	h := GateHandle(inner, lane)
	cc := h.(device.CaptureConfigurer)

	var wg sync.WaitGroup

	for range 4 {
		wg.Add(3)

		go func() {
			defer wg.Done()
			_, _ = h.OpenStream(context.Background(), device.StreamConfig{})
		}()
		go func() {
			defer wg.Done()
			_, _ = cc.ConfigureDetached(context.Background(), domain.CaptureConfig{})
		}()
		go func() {
			defer wg.Done()
			lane.Run(func() {})
		}()
	}

	wg.Wait()

	if inner.overlap.Load() {
		t.Fatal("gated capture-lane sections overlapped")
	}

	// 4 OpenStream + 4 ConfigureDetached sections; the 4 bare lane.Run
	// goroutines run through the same gate but record nothing.
	if got := inner.done.Load(); got != 8 {
		t.Fatalf("gated sections completed = %d, want 8", got)
	}
}

// TestGateHandleMissingConfigurer: the wrapper keeps profile.ApplyCapture's
// capability assertion honest when the wrapped backend cannot configure
// capture at all.
func TestGateHandleMissingConfigurer(t *testing.T) {
	h := GateHandle(&gateBareHandle{}, &LaneGate{})

	cc, ok := h.(device.CaptureConfigurer)
	if !ok {
		t.Fatal("GateHandle result must implement CaptureConfigurer")
	}

	if _, err := cc.ConfigureDetached(context.Background(), domain.CaptureConfig{}); err == nil {
		t.Fatal("gated ConfigureDetached without a backing configurer must fail")
	}
}

// gateBareHandle is a handle without the CaptureConfigurer capability.
type gateBareHandle struct {
	device.Handle
}

func (h *gateBareHandle) OpenStream(context.Context, device.StreamConfig) (device.Stream, error) {
	return nil, nil
}
