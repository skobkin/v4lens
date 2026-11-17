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

// chipInfoStub adds QUERYCAP surfacing to a gate-test handle.
type chipInfoStub struct {
	gateProbeHandle

	driver, card string
}

func (s *chipInfoStub) ChipInfo(context.Context) (string, string, error) {
	return s.driver, s.card, nil
}

// TestGateHandleForwardsChipInfo: the optional QUERYCAP surface must
// survive the wrapper — production wraps every handle with GateHandle, so
// a wrapper that hid ChipInfoProvider would make deviceAppeared's type
// assertion fail and silently disable automatic probing entirely (D020
// blocker regression).
func TestGateHandleForwardsChipInfo(t *testing.T) {
	inner := &chipInfoStub{driver: "uvcvideo", card: "PW513: PW513"}
	wrapped := GateHandle(inner, &LaneGate{})

	ci, ok := wrapped.(device.ChipInfoProvider)
	if !ok {
		t.Fatal("GateHandle result must still implement ChipInfoProvider")
	}

	drv, card, err := ci.ChipInfo(context.Background())
	if err != nil {
		t.Fatalf("chip info through the wrapper: %v", err)
	}

	if drv != "uvcvideo" || card != "PW513: PW513" {
		t.Fatalf("driver/card = %q/%q, want the inner handle's values", drv, card)
	}
}

// TestGateHandleMissingChipInfoIsError: a backend without QUERYCAP
// surfacing, wrapped in GateHandle, still satisfies ChipInfoProvider — and
// the call must FAIL, so the app layer keeps driver/card empty. Missing
// information must never make a device auto-compatible (D020).
func TestGateHandleMissingChipInfoIsError(t *testing.T) {
	wrapped := GateHandle(&gateBareHandle{}, &LaneGate{})

	ci, ok := wrapped.(device.ChipInfoProvider)
	if !ok {
		t.Fatal("wrapper must always implement ChipInfoProvider so missing info surfaces as an error")
	}

	if _, _, err := ci.ChipInfo(context.Background()); err == nil {
		t.Fatal("missing QUERYCAP must error, not report an empty success")
	}
}

// gateBareHandle is a handle without the CaptureConfigurer capability.
type gateBareHandle struct {
	device.Handle
}

func (h *gateBareHandle) OpenStream(context.Context, device.StreamConfig) (device.Stream, error) {
	return nil, nil
}

// TestGateSetPerDeviceIdentity: the same stable key always yields the same
// gate — the identity that keeps the probe serialized against that
// device's own capture-lane mutations — while different keys get
// independent gates.
func TestGateSetPerDeviceIdentity(t *testing.T) {
	set := NewGateSet()

	ga1, ga2 := set.For("dev-a"), set.For("dev-a")

	if ga1 != ga2 {
		t.Fatal("same key must resolve to the same gate")
	}

	if ga1 == set.For("dev-b") {
		t.Fatal("different keys must resolve to different gates")
	}
}

// TestGateSetDevicesAreIndependent: while device A's lane is blocked (a
// wedged stream setup, a slow probe), device B's capture-lane operations
// must proceed — per-device gates mean one camera can never stall another.
func TestGateSetDevicesAreIndependent(t *testing.T) {
	set := NewGateSet()

	// Hold device A's gate indefinitely (simulating a blocked operation).
	aInside := make(chan struct{})
	releaseA := make(chan struct{})

	go set.For("dev-a").Run(func() {
		close(aInside)
		<-releaseA
	})

	<-aInside

	// Device B: stream setup through its gated handle must complete while
	// A is still held.
	done := make(chan struct{})

	go func() {
		defer close(done)

		h := GateHandle(&gateProbeHandle{}, set.For("dev-b"))

		if _, err := h.OpenStream(context.Background(), device.StreamConfig{}); err != nil {
			t.Errorf("device B stream setup failed: %v", err)
		}
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(releaseA)
		t.Fatal("device B blocked behind device A's lane gate")
	}

	// The probe for device B uses the same per-device gate and proceeds too.
	probeDone := make(chan struct{})

	go func() {
		defer close(probeDone)
		set.For("dev-b").Run(func() {})
	}()

	select {
	case <-probeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("device B probe blocked behind device A's lane gate")
	}

	close(releaseA)
}

// TestGateHandleSerializesSameDevice: the per-device gate still serializes
// that device's capture-lane sequences against each other (stream setup vs
// detached transaction vs a monitor-style section).
func TestGateHandleSerializesSameDevice(t *testing.T) {
	set := NewGateSet()

	inner := &gateProbeHandle{}
	h := GateHandle(inner, set.For("dev-key"))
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
			set.For("dev-key").Run(func() {})
		}()
	}

	wg.Wait()

	if inner.overlap.Load() {
		t.Fatal("gated capture-lane sections overlapped")
	}

	// 4 OpenStream + 4 ConfigureDetached sections; the 4 bare sections run
	// through the same gate but record nothing.
	if got := inner.done.Load(); got != 8 {
		t.Fatalf("gated sections completed = %d, want 8", got)
	}
}
