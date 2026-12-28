package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/preview"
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

	entry, slider := r.brightEntry(), r.slider(idBright)
	check := r.wbAuto()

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
	for _, part := range []app.SnapshotPart{app.SnapshotControls, app.SnapshotFormat} {
		r.m.onEvent(app.SnapshotFailed{Key: r.m.selected, Part: part, Err: errors.New("ioctl broke")})
	}

	for _, got := range []string{panelText(r.m.imageP), r.m.format.empty.Text} {
		if !contains(got, "ioctl broke") || !contains(got, "Select it again") {
			t.Fatalf("message = %q", got)
		}
	}

	r.m.deviceSel.SetSelected(r.m.deviceSel.Selected)
	r.until("the retry loads", func() bool { return r.renderer(idBright) != nil })
}

// replug brings an unplugged camera back.
func (r *controlRig) replug(i int) {
	r.t.Helper()

	node := filepath.Join(r.sys, fmt.Sprintf("video%d", i))
	dev := filepath.Join(filepath.Dir(r.sys), "devices", fmt.Sprintf("cam%d", i))

	if err := os.Mkdir(node, 0o750); err != nil {
		r.t.Fatal(err)
	}

	if err := os.Symlink(dev, filepath.Join(node, "device")); err != nil {
		r.t.Fatal(err)
	}
}

func TestUnplugDuringAWriteDisablesEverything(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.m.SetPreviewManager(preview.NewManager(nil, nil))
	release := r.cams[0].hold(t)
	slider := r.slider(idBright)

	drag(slider, 60)
	r.until("the write starts", func() bool { return r.cams[0].writes(idBright) == 1 })
	drag(slider, 70)
	r.unplug(0)
	r.until("the controls are disabled", slider.Disabled)

	if r.slider(idBright) != slider {
		t.Fatal("the controls must stay visible")
	}

	for name, w := range map[string]fyne.Disableable{
		"save": r.m.saveBtn, "preview": r.m.previewBtn, "profile": r.m.profileSel,
		"apply": r.m.format.applyBtn, "format": r.m.format.formatSel,
	} {
		if !w.Disabled() {
			t.Fatalf("%s is enabled without a device", name)
		}
	}

	release()
	r.until("the footer is done with the writes", func() bool { return !footerHas(r, "in flight") })
	r.drain(100 * time.Millisecond)

	if n := r.cams[0].writes(idBright); n != 1 {
		t.Fatalf("writes = %d, want only the one already running", n)
	}

	r.replug(0)
	r.until("the controls work again", func() bool {
		return !r.slider(idBright).Disabled() && !r.m.saveBtn.Disabled() &&
			!r.m.previewBtn.Disabled() && !r.m.format.formatSel.Disabled()
	})

	drag(r.slider(idBright), 80)
	r.settle()

	if got := r.cams[0].value(idBright); got != 80 {
		t.Fatalf("device = %d after reconnecting", got)
	}
}

func TestSelectingADisconnectedDevice(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))
	b := r.keyOf(1)

	r.unplug(1)
	r.until("B is gone", func() bool { return !r.m.isConnected(b) })
	r.m.selectDevice(b)

	if got := panelText(r.m.imageP); got != "Disconnected" || r.m.format.empty.Text != "Disconnected" {
		t.Fatalf("panel = %q, format = %q", got, r.m.format.empty.Text)
	}

	if !r.m.saveBtn.Disabled() {
		t.Fatal("save is enabled for a disconnected device")
	}

	r.replug(1)
	r.until("B loads", func() bool { return r.renderer(idBright) != nil && !r.slider(idBright).Disabled() })
}
