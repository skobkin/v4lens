package ui

import (
	"errors"
	"slices"
	"testing"
	"time"

	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

var errInjected = errors.New("injected")

func TestControlCallbacksDoNotWaitForTheDevice(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	release := r.cams[0].hold(t)

	done := make(chan struct{})

	go func() {
		defer close(done)

		drag(r.slider(idBright), 60)
		r.wbAuto().SetChecked(false)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a UI callback waited for the device")
	}

	if got := r.m.footerMsg.Text; got != "2 write(s) in flight" {
		t.Fatalf("footer = %q", got)
	}

	release()
	r.settle()

	if r.cams[0].value(idBright) != 60 || r.cams[0].value(idWBAuto) != 0 {
		t.Fatalf("device = %d/%d", r.cams[0].value(idBright), r.cams[0].value(idWBAuto))
	}

	if footerHas(r, "in flight") {
		t.Fatalf("footer = %q after the writes", r.m.footerMsg.Text)
	}
}

func TestDragDoesNotLeaveWritesInFlight(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	s := r.slider(idBright)

	for i := range 10 {
		s.OnChanged(float64(50 + i))
	}

	s.OnChangeEnded(60)
	r.until("the footer is done with the write", func() bool {
		return !footerHas(r, "in flight") && r.cams[0].value(idBright) == 60
	})
}

func TestEveryButtonPressIsWritten(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	release := r.cams[0].hold(t)
	btn := find[*widget.Button](r.renderer(idPanRel).Object())

	for range 12 {
		btn.OnTapped()
	}

	release()
	r.settle()

	if n := r.cams[0].writes(idPanRel); n != 12 {
		t.Fatalf("presses written = %d, want 12", n)
	}
}

func TestProfileApplyWinsOverAnEarlierWrite(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	key := r.m.selected

	if _, err := r.a.SaveProfile(key, "Desk"); err != nil {
		t.Fatal(err)
	}

	r.m.refreshProfiles()

	release := r.cams[0].hold(t)

	drag(r.slider(idWBTemp), 5000) // inactive: fails, and keeps the worker busy
	r.until("the first write starts", func() bool { return r.cams[0].writes(idWBTemp) == 1 })
	drag(r.slider(idBright), 80)
	r.m.profileSel.SetSelected("Desk")
	release()

	r.until("the profile is applied", func() bool { return footerHas(r, "Desk") })
	r.settle()

	if got := r.cams[0].value(idBright); got != 50 {
		t.Fatalf("brightness = %d, want the profile's 50", got)
	}

	if got := r.cams[0].values(idBright); slices.Contains(got, 80) {
		t.Fatalf("the edit made before the profile reached the device: %v", got)
	}
}

func TestSlowWriteAcrossDeviceSwitches(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))
	a, b := r.keyOf(0), r.keyOf(1)
	r.until("A is loaded", func() bool { return r.m.selected == a && r.m.snap != nil })
	r.drain(100 * time.Millisecond)

	release := r.cams[0].hold(t)

	drag(r.slider(idBright), 60)
	r.until("the write starts", func() bool { return r.cams[0].writes(idBright) == 1 })
	drag(r.slider(idBright), 70) // still queued: dropped by the switch

	r.m.selectDevice(b)
	r.m.selectDevice(a)

	if footerHas(r, "in flight") {
		t.Fatalf("footer = %q, the old device's writes are not ours", r.m.footerMsg.Text)
	}

	release()
	r.until("A is loaded again", func() bool { return r.m.snap != nil })
	r.drain(100 * time.Millisecond)

	if got := r.cams[0].value(idBright); got != 60 {
		t.Fatalf("device = %d, want 60", got)
	}

	if got := r.slider(idBright).Value; got != 60 {
		t.Fatalf("slider = %v, want the device's 60", got)
	}

	if footerHas(r, "failed", "in flight") || r.cams[1].writes(idBright) != 0 {
		t.Fatalf("footer = %q, writes to B = %d", r.m.footerMsg.Text, r.cams[1].writes(idBright))
	}
}

func TestLateResultOfAnOldCoalescerIsIgnored(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	old := r.m.coalescer

	r.m.selectDevice(r.m.selected)
	r.until("reloaded", func() bool { return r.m.snap != nil })
	r.drain(100 * time.Millisecond)

	r.m.onWriteResult(old, idBright, domain.WriteResult{Effective: &domain.ControlValue{ID: idBright, Int: 7}}, nil)

	if got := r.slider(idBright).Value; got != 50 {
		t.Fatalf("slider = %v, a result of the previous context was applied", got)
	}
}

func TestControlsKeepWorkingAfterHideAndReopen(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))

	drag(r.slider(idBright), 60)
	r.settle()

	r.m.onClose()
	r.m.showMainWindow()

	drag(r.slider(idBright), 80)
	r.settle()

	if got := r.cams[0].value(idBright); got != 80 {
		t.Fatalf("device = %d after reopening, want 80", got)
	}
}
