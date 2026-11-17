package app

import (
	"context"
	"fmt"
	"sync"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// LaneGate serializes the MUTATING capture-lane sequences against each
// other and against the usage probe: stream setup (S_FMT → REQBUFS →
// STREAMON on the preview open), the detached capture transaction
// (S_INPUT + S_FMT + S_PARM on the short-lived configuration fd), and the
// probe's own G_FMT → S_FMT write-back (D019).
//
// The kernel serializes individual ioctls but not multi-ioctl sequences:
// without this gate the probe's G_FMT(old) → S_FMT(old) write-back could
// interleave with another writer's format window — e.g. land AFTER our
// stream setup negotiated a new format and silently revert it right before
// STREAMON. State checks before and after the probe cannot rule that out;
// only mutual exclusion can. Every gate section is pure device I/O that
// makes progress on its own, so gate holders never wait on each other and
// the gate cannot deadlock.
//
// The teardown direction (STREAMOFF/munmap/close on stop or suspend) is
// deliberately not gated: it writes no format state, and probe evidence
// that overlapped a teardown is discarded by the monitor's post-probe
// re-checks (HeldKeys includes the stopping set). The residual hazard — a
// probe whose EBUSY came from a stream that tears down completely within
// the probe's duration — is documented in D019 and only exists while the
// opt-in probe is enabled.
type LaneGate struct {
	mu sync.Mutex
}

// Run executes fn inside the lane gate.
func (g *LaneGate) Run(fn func()) {
	g.mu.Lock()
	defer g.mu.Unlock()

	fn()
}

// GateSet holds one LaneGate per stable device key. The active usage probe
// and a device's capture-lane sequences share the per-device gate; devices
// are independent by construction, so a blocked (or wedged) lane on one
// camera never blocks another camera's probing, preview or applies.
type GateSet struct {
	mu    sync.Mutex
	gates map[string]*LaneGate
}

// NewGateSet builds an empty gate set.
func NewGateSet() *GateSet {
	return &GateSet{gates: map[string]*LaneGate{}}
}

// For returns the gate of one stable device key, creating it on first use.
// The same key always yields the same gate — that identity is what keeps
// the probe serialized against the device's own capture-lane mutations.
func (s *GateSet) For(key string) *LaneGate {
	s.mu.Lock()
	defer s.mu.Unlock()

	g, ok := s.gates[key]
	if !ok {
		g = &LaneGate{}
		s.gates[key] = g
	}

	return g
}

// laneGatedHandle wraps a device handle so its mutating capture-lane
// methods run inside the gate. Everything else passes through untouched:
// ordinary control writes and format READS are single kernel-atomic
// ioctls and need no gating.
type laneGatedHandle struct {
	device.Handle

	lane *LaneGate
	cc   device.CaptureConfigurer

	// ci forwards the wrapped handle's QUERYCAP surface (the automatic
	// probe policy's driver/card input, D020). The embedded device.Handle
	// interface does not expose the optional method, so without this field
	// the wrapper would hide ChipInfoProvider from the app's type
	// assertion and NO device would ever be auto-probed.
	ci device.ChipInfoProvider
}

// GateHandle wraps h so OpenStream and ConfigureDetached run inside lane.
// Production wires the same gate into Options.Lane, so the status monitor's
// probe is serialized against these sequences.
func GateHandle(h device.Handle, lane *LaneGate) device.Handle {
	cc, _ := h.(device.CaptureConfigurer)
	ci, _ := h.(device.ChipInfoProvider)

	return laneGatedHandle{Handle: h, lane: lane, cc: cc, ci: ci}
}

// OpenStream gates the whole stream-setup transaction (S_FMT, REQBUFS,
// STREAMON and the MMAP setup on the backend path): a probe interleaving
// with it could revert the just-negotiated capture format.
func (h laneGatedHandle) OpenStream(ctx context.Context, cfg device.StreamConfig) (st device.Stream, err error) {
	h.lane.Run(func() { st, err = h.Handle.OpenStream(ctx, cfg) })

	return st, err
}

// ConfigureDetached gates the detached capture transaction (S_INPUT, S_FMT,
// S_PARM, read-backs on the short-lived configuration fd). The error text
// mirrors profile.ApplyCapture's own missing-capability wording.
func (h laneGatedHandle) ConfigureDetached(ctx context.Context, cfg domain.CaptureConfig) (eff domain.CaptureConfig, err error) {
	if h.cc == nil {
		return domain.CaptureConfig{}, fmt.Errorf("backend cannot configure capture")
	}

	h.lane.Run(func() { eff, err = h.cc.ConfigureDetached(ctx, cfg) })

	return eff, err
}

// ChipInfo forwards the wrapped handle's QUERYCAP driver/card. The wrapper
// always implements device.ChipInfoProvider: when the inner backend cannot
// surface QUERYCAP it returns an ERROR — the app layer keeps driver/card
// empty, and missing information must never make a device auto-compatible
// (D020).
func (h laneGatedHandle) ChipInfo(ctx context.Context) (driver, card string, err error) {
	if h.ci == nil {
		return "", "", fmt.Errorf("backend cannot surface QUERYCAP driver/card")
	}

	return h.ci.ChipInfo(ctx)
}
