package ui

import (
	"errors"
	"fmt"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

var errRead = errors.New("ioctl broke")

// reload selects the device anew with the given read failures.
func (r *controlRig) reload(enumErr, formatErr error) {
	r.cams[0].failReads(enumErr, formatErr)
	r.m.selectDevice(r.m.selected)
}

func TestFailedControlReadEndsLoadingOnTheControlTabs(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.reload(errRead, nil)
	r.until("the failure is shown", func() bool {
		return contains(panelText(r.m.imageP), "Could not read the controls: ioctl broke") && r.m.fmtSnap != nil
	})
}

func TestFailedFormatReadEndsLoadingOnTheFormatTab(t *testing.T) {
	for err, want := range map[error]string{
		errRead: "Could not read the capture format: ioctl broke",
		fmt.Errorf("G_FMT: %w", domain.ErrUnsupported): "This device does not report a capture format.",
	} {
		r := newControlRig(t, rigCamera("Cam A"))
		r.reload(nil, err)
		r.until("the failure is shown", func() bool {
			return contains(r.m.format.empty.Text, want) && r.renderer(idBright) != nil
		})
	}
}

func TestFailedRefreshKeepsTheControlsAndSaysSo(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	s := r.slider(idBright)
	r.cams[0].failReads(errRead, nil)

	go r.a.RefreshControls(r.m.selected)

	r.until("the failure is in the footer", func() bool { return footerHas(r, "Could not read the controls") })

	if r.slider(idBright) != s {
		t.Fatal("the controls were removed")
	}
}

func TestFailedWriteAndRefreshRestoreTheKnownValue(t *testing.T) {
	c := rigCamera("Cam A")
	c.Controls[0].WriteErr = errInjected
	r := newControlRig(t, c)
	s := r.slider(idBright)
	r.cams[0].failReads(errRead, nil)

	drag(s, 90)
	r.until("the slider returns", func() bool { return s.Value == 50 })
}

func TestReadFailureMessageGoesWhenThePartIsReadAgain(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))

	for name, errs := range map[string][2]error{"controls": {errRead, nil}, "capture format": {nil, errRead}} {
		r.cams[0].failReads(errs[0], errs[1])

		go r.a.Refresh(r.m.selected)

		want := "Could not read the " + name
		r.until("the failure is in the footer", func() bool { return footerHas(r, want) })
		r.cams[0].failReads(nil, nil)

		go r.a.Refresh(r.m.selected)

		r.until("the message is gone", func() bool { return !footerHas(r, want) })
	}
}
