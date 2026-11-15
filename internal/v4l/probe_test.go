package v4l

import (
	"errors"
	"os"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func TestClassifyProbeErr(t *testing.T) {
	t.Run("ebusy wraps busy sentinel", func(t *testing.T) {
		err := classifyProbeErr(fmtWrap("S_FMT", unix.EBUSY))
		if !errors.Is(err, domain.ErrBusy) {
			t.Fatalf("err = %v, want ErrBusy", err)
		}
	})

	t.Run("enoent and enodev wrap disconnected sentinel", func(t *testing.T) {
		for _, kn := range []error{unix.ENOENT, unix.ENODEV} {
			err := classifyProbeErr(fmtWrap("open", kn))
			if !errors.Is(err, domain.ErrDisconnected) {
				t.Fatalf("err = %v, want ErrDisconnected", err)
			}
		}
	})

	t.Run("unknown errors pass through", func(t *testing.T) {
		inner := fmtWrap("open", unix.EACCES)
		if got := classifyProbeErr(inner); !errors.Is(got, unix.EACCES) {
			t.Fatalf("err = %v, want passthrough", got)
		}
	})

	t.Run("nil stays nil", func(t *testing.T) {
		if got := classifyProbeErr(nil); got != nil {
			t.Fatalf("err = %v, want nil", got)
		}
	})
}

// fmtWrap builds an error shaped like the open/ioctl failures classifyProbeErr
// receives (path-wrapped syscall errno).
func fmtWrap(op string, errno error) error {
	return &os.PathError{Op: op, Path: "/dev/video0", Err: errno}
}

// TestIsBusySyscallError: guard the IsBusy path against raw syscall.Errno
// surfaces (ioctl failures do not arrive PathError-wrapped).
func TestIsBusySyscallError(t *testing.T) {
	if !IsBusy(syscall.EBUSY) {
		t.Fatal("raw EBUSY not classified busy")
	}
}
