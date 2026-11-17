//go:build integration

// Real-device verification of the usage probe (D018, D019): the active
// G_FMT → identical S_FMT transaction (opt-in by preference; the probe is
// a mutating ioctl pair with driver-dependent behavior) must report EBUSY
// exactly while an owner streams — without disturbing that stream. Run
// manually on the development machine only:
//
//	go test -tags integration -run TestProbeBusy ./internal/v4l/ -v
//
// V4LENS_DEVICE selects the capture node (default /dev/video0).
package v4l

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func probeDeviceNode(t *testing.T) string {
	t.Helper()

	dev := os.Getenv("V4LENS_DEVICE")
	if dev == "" {
		dev = "/dev/video0"
	}

	return dev
}

// TestProbeBusyFreeWhenIdle: an idle device probes free.
func TestProbeBusyFreeWhenIdle(t *testing.T) {
	node := probeDeviceNode(t)

	if err := ProbeBusy(node); err != nil {
		t.Fatalf("idle probe = %v, want nil", err)
	}
}

// TestProbeBusyDetectsOwnStream: while our own MMAP stream is up, the probe
// must report EBUSY — and free again after the stream stops.
func TestProbeBusyDetectsOwnStream(t *testing.T) {
	node := probeDeviceNode(t)

	h, err := NewHandle(node)
	if err != nil {
		t.Fatalf("open handle: %v", err)
	}

	defer func() { _ = h.Close() }()

	ctx := context.Background()

	caps, err := h.DeviceCaps(ctx)
	if err != nil {
		t.Fatalf("caps: %v", err)
	}

	if !caps.SinglePlanar {
		t.Skip("MPLANE-only device: probe not applicable")
	}

	cfg, _, err := ActiveCaptureConfig(h.fd())
	if err != nil {
		t.Fatalf("G_FMT: %v", err)
	}

	st, err := h.OpenStream(ctx, device.StreamConfig{Capture: cfg, BufferCount: 4})
	if err != nil {
		if errors.Is(err, domain.ErrBusy) {
			t.Skip("device busy (external owner); own-stream check not applicable")
		}

		t.Fatalf("open stream: %v", err)
	}

	err = ProbeBusy(node)
	if !errors.Is(err, domain.ErrBusy) {
		t.Fatalf("probe during own stream = %v, want ErrBusy", err)
	}

	// Usage detection must never disturb the detected stream: after the
	// probe's EBUSY, the stream must still deliver frames.
	select {
	case <-st.Frames():
	case err := <-st.Err():
		t.Fatalf("stream disturbed by the probe: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("stream delivered no frame within 2 s after the probe")
	}

	_ = st.Stop()

	if err := ProbeBusy(node); err != nil {
		t.Fatalf("probe after stream stop = %v, want nil", err)
	}
}
