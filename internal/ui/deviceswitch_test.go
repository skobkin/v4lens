package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/app"
)

// panelText collects the labels shown by one tab.
func panelText(p *ControlPanel) string {
	var out []string

	walk(p.box, func(o fyne.CanvasObject) {
		if l, ok := o.(*widget.Label); ok {
			out = append(out, l.Text)
		}
	})

	return strings.Join(out, "\n")
}

func TestDeviceSwitchClearsThePanelsAtOnce(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))

	r.m.selectDevice(r.keyOf(1))

	if r.renderer(idBright) != nil {
		t.Fatal("the old device's controls are still up")
	}

	if got := panelText(r.m.imageP); got != "Loading…" {
		t.Fatalf("panel = %q", got)
	}

	if got := r.m.format.empty.Text; r.m.format.VM() != nil || got != "Loading…" {
		t.Fatalf("format tab = %q", got)
	}

	r.until("B is shown", func() bool { return r.renderer(idBright) != nil && r.m.format.VM() != nil })
}

func TestControlsOfTheOldDeviceCannotWrite(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))
	r.until("A is shown", func() bool { return r.m.selected == r.keyOf(0) })

	entry, slider := r.entry(idBright), r.slider(idBright)
	check := r.check(idWBAuto)

	r.focus(entry)
	entry.SetText("99")
	r.m.selectDevice(r.keyOf(1))

	if r.m.win.Canvas().Focused() != nil {
		t.Fatal("the removed field kept the focus")
	}

	r.until("B is shown", func() bool { return r.m.snap != nil })

	entry.FocusLost()
	entry.OnSubmitted("99")
	drag(slider, 99)
	check.SetChecked(false)
	r.drain(100 * time.Millisecond)

	for i, cam := range r.cams {
		if n := cam.writes(idBright) + cam.writes(idWBAuto); n != 0 {
			t.Fatalf("camera %d got %d writes from removed widgets", i, n)
		}
	}

	if footerHas(r, "in flight") {
		t.Fatalf("footer = %q", r.m.footerMsg.Text)
	}
}

func TestFailedSnapshotIsShown(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))

	r.m.selectDevice(r.m.selected)
	r.m.onEvent(app.SnapshotFailed{Key: r.m.selected, Err: errors.New("ioctl broke")})

	for _, got := range []string{panelText(r.m.imageP), r.m.format.empty.Text} {
		if !contains(got, "ioctl broke") || !contains(got, "Select it again") {
			t.Fatalf("message = %q", got)
		}
	}

	r.m.deviceSel.SetSelected(r.m.deviceSel.Selected)
	r.until("the retry loads", func() bool { return r.renderer(idBright) != nil })
}
