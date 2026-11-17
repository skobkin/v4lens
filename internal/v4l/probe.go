package v4l

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// ProbeBusy runs the ACTIVE usage probe for node: it opens a detached
// short-lived fd, performs G_FMT, then S_FMT with the IDENTICAL just-read
// raw struct. While any fd has buffers allocated or is streaming, drivers
// with streaming exclusivity answer EBUSY (verified on uvcvideo,
// D013/D014); a nil result proves the format lane was writable.
//
// S_FMT is a MUTATING ioctl on every driver. The kernel does not guarantee
// that writing back the just-read values is side-effect-free, and on
// drivers WITHOUT streaming exclusivity the write-back rewrites the
// device-global format even while another application streams — the
// verified EBUSY-while-streaming behavior is a uvcvideo property, not a
// portable guarantee. There is also NO portable non-mutating busy probe:
// G_FMT and TRY_FMT both succeed while streaming (D013). The probe
// therefore runs only when the app-layer policy allows it (D019/D020):
// when the user explicitly enables probing of all devices
// (config.Prefs.ProbeActive), or AUTOMATICALLY on the explicitly verified
// driver/device combinations listed in ProbeAutoCompatible while the
// opt-out preference (config.Prefs.ProbeKnownCompatible) is unset —
// never unconditionally, and never on unverified hardware. Callers
// serialize it against V4Lens's own capture-lane sequences (stream setup,
// detached capture transactions) through the app LaneGate — state checks
// before/after the ioctl cannot rule out an interleaving write-back.
// A nil result (free) may clear sticky busy evidence; an inconclusive or
// disabled probe never does.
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
	// result byte-identically to keep this probe as non-invasive as S_FMT
	// can possibly be (D013/D014, D018, D019) — still a mutating ioctl.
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
