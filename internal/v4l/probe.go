package v4l

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// ProbeBusy reports whether node currently has a streaming owner. It opens
// a detached short-lived fd and performs the verified no-op probe
// (D013/D014): G_FMT, then S_FMT with the IDENTICAL just-read values —
// while any fd has buffers allocated or is streaming, the kernel answers
// EBUSY; otherwise writing the just-read values back is a no-op that does
// not disturb anyone. Callers MUST NOT probe while their own stream or
// capture transaction is active (the probe would EBUSY against ourselves).
//
// Error taxonomy (classifyProbeErr): EBUSY wraps domain.ErrBusy; a vanished
// node wraps domain.ErrDisconnected; any other error passes through so the
// caller can keep the previous state. This is a node-level function like
// ConfigureDetached — deliberately NOT on device.Handle: the control fd
// stays in panel mode and probes must not serialize through the session
// worker.
func ProbeBusy(node string) error {
	file, err := os.OpenFile(node, os.O_RDWR|unix.O_NONBLOCK, 0) //nolint:gosec // short-lived probe fd for the discovered node
	if err != nil {
		return classifyProbeErr(fmt.Errorf("open %s: %w", node, err))
	}

	defer func() { _ = file.Close() }()

	fd := file.Fd()

	// Raw structs, deliberately not GetFormat/SetFormat: the typed
	// PixFormat view does not carry the driver-managed fields (colorspace,
	// flags, ycbcr_enc, quantization, xfer_func), so marshaling through it
	// would S_FMT zeroed values over the driver's colorimetry — rewriting
	// the live format of a free device. The write-back must echo the G_FMT
	// result byte-identically to honor the documented no-op contract
	// (D013/D014, D018).
	var f v4l2Format
	f.Type = bufTypeVideoCapture

	if err := ioctl(fd, ReqsOf().GFmt, unsafe.Pointer(&f)); err != nil { //nolint:gosec // pointer to local uapi struct
		return classifyProbeErr(fmt.Errorf("G_FMT %s: %w", node, err))
	}

	if err := ioctl(fd, ReqsOf().SFmt, unsafe.Pointer(&f)); err != nil { //nolint:gosec // pointer to local uapi struct
		return classifyProbeErr(fmt.Errorf("S_FMT %s: %w", node, err))
	}

	return nil
}

// classifyProbeErr maps kernel probe errors onto the domain sentinels;
// unknown errors (including EACCES) pass through unchanged so callers keep
// the previous state instead of guessing. The busy classification is the
// package-wide wrapBusy rule, so operation evidence and probe evidence
// stay consistent.
func classifyProbeErr(err error) error {
	switch {
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ENODEV):
		return fmt.Errorf("%w: %w", domain.ErrDisconnected, err)
	default:

		return wrapBusy(err)
	}
}
