package v4l

import (
	"errors"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// fakeKernel replaces the system call: handled requests succeed, anything
// else is answered with errno.
func fakeKernel(t *testing.T, errno unix.Errno, handled map[uint32]func(unsafe.Pointer)) {
	t.Helper()

	orig := rawIoctl
	t.Cleanup(func() { rawIoctl = orig })

	rawIoctl = func(_ uintptr, req uint32, arg unsafe.Pointer) unix.Errno {
		h, ok := handled[req]
		if !ok {
			return errno
		}

		h(arg)

		return 0
	}
}

func TestMissingListsAreEmpty(t *testing.T) {
	for _, errno := range []unix.Errno{unix.ENOTTY, unix.EINVAL} {
		fakeKernel(t, errno, nil)

		if c, err := EnumerateControls(0); err != nil || len(c) != 0 {
			t.Errorf("%v controls: %v %v", errno, c, err)
		}

		if f, err := FormatDescs(0); err != nil || len(f) != 0 {
			t.Errorf("%v formats: %v %v", errno, f, err)
		}

		if s, err := EnumFrameSizes(0, "UYVY"); err != nil || len(s) != 0 {
			t.Errorf("%v sizes: %v %v", errno, s, err)
		}

		if in, err := EnumInputs(0); err != nil || len(in) != 0 {
			t.Errorf("%v inputs: %v %v", errno, in, err)
		}
	}
}

func TestOtherEnumerationErrorsAreReported(t *testing.T) {
	fakeKernel(t, unix.EIO, nil)

	if _, err := EnumerateControls(0); err == nil {
		t.Error("controls: EIO swallowed")
	}

	if _, err := FormatDescs(0); err == nil {
		t.Error("formats: EIO swallowed")
	}

	if _, err := EnumInputs(0); err == nil {
		t.Error("inputs: EIO swallowed")
	}

	if _, _, err := ActiveCaptureConfig(0); err == nil {
		t.Error("active config: EIO swallowed")
	}
}

func TestUnsupportedFormatReadIsMarked(t *testing.T) {
	for errno, want := range map[unix.Errno]bool{unix.ENOTTY: true, unix.EINVAL: true, unix.EIO: false} {
		fakeKernel(t, errno, nil)

		if errno == unix.EIO {
			// Let G_INPUT through, so that G_FMT is what fails.
			fakeKernel(t, errno, map[uint32]func(unsafe.Pointer){ReqsOf().GInput: func(unsafe.Pointer) {}})
		}

		if _, _, err := ActiveCaptureConfig(0); errors.Is(err, domain.ErrUnsupported) != want {
			t.Errorf("%v: %v", errno, err)
		}
	}
}

func TestCaptureConfigWithoutInputOrParm(t *testing.T) {
	format := func(arg unsafe.Pointer) {
		f := (*v4l2Format)(arg)
		f.Pix.Width, f.Pix.Height, f.Pix.PixelFormat = 640, 480, FourCC("UYVY")
	}
	fakeKernel(t, unix.ENOTTY, map[uint32]func(unsafe.Pointer){
		ReqsOf().GFmt: format,
		ReqsOf().SFmt: format,
	})

	want := domain.CaptureConfig{FourCC: "UYVY", Width: 640, Height: 480}

	got, _, err := ActiveCaptureConfig(0)
	if err != nil || !got.Equal(want) {
		t.Fatalf("active config = %+v, %v", got, err)
	}

	got, err = ApplyCaptureTransaction(0, want, false)
	if err != nil || !got.Equal(want) {
		t.Fatalf("applied config = %+v, %v", got, err)
	}
}

func TestStringWriteIsNulTerminated(t *testing.T) {
	var sent []byte

	fakeKernel(t, unix.ENOTTY, map[uint32]func(unsafe.Pointer){
		ReqsOf().SExtCtrls: func(arg unsafe.Pointer) {
			ctl := (*v4l2ExtControl)((*v4l2ExtControls)(arg).Controls)

			// Copied bytewise: the union is not pointer-aligned.
			var ptr *byte
			copy(unsafe.Slice((*byte)(unsafe.Pointer(&ptr)), unsafe.Sizeof(ptr)), //nolint:gosec // reading the uapi pointer arm
				unsafe.Slice((*byte)(unsafe.Pointer(&ctl.VLo)), unsafe.Sizeof(ptr))) //nolint:gosec // as above

			sent = append([]byte(nil), unsafe.Slice(ptr, ctl.Size)...) //nolint:gosec // payload of the sent size
		},
	})

	d := domain.ControlDescriptor{ID: 1, Type: domain.TypeString, ElemSize: 33, Elems: 1}

	for _, text := range []string{"", "abc"} {
		sent = nil

		if _, err := WriteControl(0, d, domain.NewStringValue(1, text)); err != nil {
			t.Fatal(err)
		}

		if string(sent) != text+"\x00" {
			t.Errorf("write %q sent %q", text, sent)
		}
	}
}

func TestStringReadWithZeroSize(t *testing.T) {
	fakeKernel(t, unix.ENOTTY, map[uint32]func(unsafe.Pointer){ReqsOf().GExtCtrls: func(unsafe.Pointer) {}})

	v, _, err := ReadControl(0, domain.ControlDescriptor{ID: 1, Type: domain.TypeString, Elems: 1})
	if err != nil || v.Str != "" {
		t.Fatalf("read = %+v, %v", v, err)
	}
}
