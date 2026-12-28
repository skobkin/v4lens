package ui

import (
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// volatileRig has a temperature control that is volatile while the automatic
// mode holds it, and starts in that state.
func volatileRig(t *testing.T) *controlRig {
	t.Helper()

	r := newControlRig(t, rigCamera("Cam A"))
	r.cams[0].mu.Lock()
	r.cams[0].volatileInactive = true
	r.cams[0].mu.Unlock()

	r.a.RefreshControls(r.m.selected)
	r.until("the flag shows", func() bool {
		return r.m.descriptorOf(idWBTemp).Flags.Has(domain.FlagVolatile)
	})

	return r
}

func (r *controlRig) unlocked() func() bool {
	return func() bool { return !r.slider(idWBTemp).Disabled() }
}

func TestAutoModeToggleKeepsADrag(t *testing.T) {
	r := volatileRig(t)
	s := r.slider(idBright)

	r.wbAuto().SetChecked(false)
	s.Value = 70
	s.OnChanged(70)
	r.until("temperature unlocks", r.unlocked())

	if r.slider(idBright) != s {
		t.Fatal("the dragged slider was replaced")
	}

	s.Value = 80
	s.OnChanged(80)
	s.OnChangeEnded(80)
	r.until("the value is written", func() bool { return r.cams[0].value(idBright) == 80 })
}

func TestAutoModeToggleKeepsTypedText(t *testing.T) {
	r := volatileRig(t)
	e := r.brightEntry()

	r.wbAuto().SetChecked(false)
	r.focus(e)
	e.SetText("64")
	r.until("temperature unlocks", r.unlocked())
	r.m.win.Canvas().Unfocus()
	r.until("the value is written", func() bool { return r.cams[0].value(idBright) == 64 })
}

// changed returns the shown snapshot with one descriptor edited, as a later
// read of the device would report it.
func (r *controlRig) changed(id uint32, edit func(*domain.ControlDescriptor)) app.ControlsSnapshot {
	snap := *r.m.snap
	snap.Descriptors = append([]domain.ControlDescriptor(nil), snap.Descriptors...)

	for i := range snap.Descriptors {
		if snap.Descriptors[i].ID == id {
			edit(&snap.Descriptors[i])
		}
	}

	return snap
}

func TestAutoModeToggleKeepsAWriteInFlight(t *testing.T) {
	r := volatileRig(t)
	release := r.cams[0].hold(t)

	drag(r.slider(idBright), 60)
	r.until("the write starts", func() bool { return r.cams[0].writes(idBright) == 1 })
	drag(r.slider(idBright), 80)
	r.m.onEvent(r.changed(idWBTemp, func(d *domain.ControlDescriptor) {
		d.Flags &^= domain.FlagInactive | domain.FlagVolatile
	}))
	release()
	r.until("the last value is written", func() bool { return r.cams[0].value(idBright) == 80 })
}

func TestRangeChangeKeepsWritesOfUnchangedControls(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	release := r.cams[0].hold(t)

	drag(r.slider(idBright), 60)
	r.until("the write starts", func() bool { return r.cams[0].writes(idBright) == 1 })
	drag(r.slider(idBright), 80)
	r.wbAuto().SetChecked(false)
	drag(r.slider(idWBTemp), 5000)

	r.m.onEvent(r.changed(idWBTemp, func(d *domain.ControlDescriptor) { d.Max = 7000 }))
	release()
	r.until("the unchanged controls are written", func() bool {
		return r.cams[0].value(idBright) == 80 && r.cams[0].value(idWBAuto) == 0
	})
	r.settle()

	if n := r.cams[0].writes(idWBTemp); n != 0 {
		t.Fatalf("writes made for the old range = %d", n)
	}
}

func TestRebuiltRowShowsItsPendingWrite(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	release := r.cams[0].hold(t)

	drag(r.slider(idBright), 60)
	r.until("the write starts", func() bool { return r.cams[0].writes(idBright) == 1 })
	drag(r.slider(idBright), 80)
	r.wbAuto().SetChecked(false)

	old := r.renderer(idBright)
	r.m.onEvent(r.changed(idWBTemp, func(d *domain.ControlDescriptor) { d.Max = 7000 }))

	if r.renderer(idBright) == old {
		t.Fatal("expected a rebuild")
	}

	if got := r.slider(idBright).Value; got != 80 || r.wbAuto().Checked {
		t.Fatalf("rebuilt rows show %v / %v, not the pending writes", got, r.wbAuto().Checked)
	}

	if got := r.m.snap.Values[idBright].Int; got == 80 {
		t.Fatal("the recorded device value must not claim the pending write")
	}

	release()
	r.settle()
}
