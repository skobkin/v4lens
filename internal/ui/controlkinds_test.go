package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/device/fakebackend"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// An arrow key changes and releases in one step, so nothing stays "dragged".
func TestKeyboardSliderChangeIsWrittenAndReleased(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	s := r.slider(idBright)

	s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyRight})
	r.settle()

	if got := r.cams[0].value(idBright); got != 51 {
		t.Fatalf("device = %d", got)
	}

	if _, err := r.cams[0].Backend.WriteControl(t.Context(), idBright, domain.NewIntValue(idBright, domain.TypeInteger, 20)); err != nil {
		t.Fatal(err)
	}

	r.a.RefreshControls(r.m.selected)
	r.until("the slider follows the device", func() bool { return s.Value == 20 })
}

func TestExecuteOnWriteControlRunsOncePerDrag(t *testing.T) {
	c := rigCamera("Cam A")
	c.Controls[0].Flags = domain.FlagExecuteOnWrite
	r := newControlRig(t, c)
	s := r.slider(idBright)

	s.OnChanged(60)
	s.OnChanged(70)
	r.drain(300 * time.Millisecond)

	if n := r.cams[0].writes(idBright); n != 0 {
		t.Fatalf("writes during the drag = %d", n)
	}

	s.OnChangeEnded(70)
	r.settle()

	if n := r.cams[0].writes(idBright); n != 1 {
		t.Fatalf("writes = %d, want 1", n)
	}
}

func TestLayoutControlRefreshesTheFormatToo(t *testing.T) {
	const idLayout = 0x01990930

	c := rigCamera("Cam A")
	c.Controls = append(c.Controls, fakebackend.ControlSpec{
		ID: idLayout, Name: "Rotate", Type: domain.TypeBoolean, Max: 1, Flags: domain.FlagModifyLayout,
	})
	r := newControlRig(t, c)
	before := r.m.fmtSnap

	find[*widget.Check](r.renderer(idLayout).Object()).SetChecked(true)
	r.settle()
	r.until("the format is read again", func() bool { return r.m.fmtSnap != before })

	if got := r.cams[0].value(idLayout); got != 1 {
		t.Fatalf("device = %d", got)
	}
}

func TestLayoutSliderWritesOnReleaseOnly(t *testing.T) {
	const idRotation = 0x01990931

	c := rigCamera("Cam A")
	c.Controls = append(c.Controls, fakebackend.ControlSpec{
		ID: idRotation, Name: "Rotation", Type: domain.TypeInteger, Max: 100, Flags: domain.FlagModifyLayout,
	})
	r := newControlRig(t, c)
	s := r.slider(idRotation)

	for i := 1; i <= 20; i++ {
		s.Value = float64(i)
		s.OnChanged(float64(i))
		r.drain(15 * time.Millisecond)
	}

	if n := r.cams[0].writes(idRotation); n != 0 {
		t.Fatalf("writes during the drag = %d", n)
	}

	s.OnChangeEnded(20)
	r.settle()

	if n := r.cams[0].writes(idRotation); n != 1 || r.cams[0].value(idRotation) != 20 {
		t.Fatalf("writes = %d, device = %d", n, r.cams[0].value(idRotation))
	}
}

func TestLayoutActionTakesTheExclusivePathEveryTime(t *testing.T) {
	const idSwitch = 0x01990932

	c := rigCamera("Cam A")
	c.Controls = append(c.Controls, fakebackend.ControlSpec{
		ID: idSwitch, Name: "Switch mode", Type: domain.TypeButton, Flags: domain.FlagModifyLayout,
	})
	r := newControlRig(t, c)
	before := r.m.fmtSnap

	release := r.cams[0].hold(t)
	button := find[*widget.Button](r.renderer(idSwitch).Object())

	for range 3 {
		button.OnTapped()
	}

	// An exclusive write holds the device: nothing else gets in meanwhile.
	r.until("the first write starts", func() bool { return r.cams[0].writes(idSwitch) == 1 })

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	if _, err := r.a.WriteControl(ctx, r.m.selected, idBright, domain.NewIntValue(idBright, domain.TypeInteger, 1)); err == nil {
		t.Fatal("the write was not exclusive")
	}

	release()
	r.until("the format is read again", func() bool { return r.m.fmtSnap != before })
	r.settle()

	if n := r.cams[0].writes(idSwitch); n != 3 {
		t.Fatalf("writes = %d, want one per press", n)
	}

	granted := strings.Count(r.log.String(), "name=write-modify-layout")
	if granted != 3 {
		t.Fatalf("exclusive mutations = %d, want one per press", granted)
	}
}
