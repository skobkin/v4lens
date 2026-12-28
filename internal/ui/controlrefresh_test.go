package ui

import (
	"slices"
	"testing"

	"fyne.io/fyne/v2"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func (r *controlRig) brightEntry() *commitEntry {
	r.t.Helper()

	return find[*commitEntry](r.renderer(idBright).Object())
}

// focus puts the keyboard into a field of the Image tab.
func (r *controlRig) focus(o fyne.Focusable) {
	r.t.Helper()
	r.m.tabs.SelectIndex(1)
	r.m.win.Canvas().Focus(o)

	if r.m.win.Canvas().Focused() != o {
		r.t.Fatal("the field did not take the focus")
	}
}

func (r *controlRig) saveDesk() {
	r.t.Helper()

	if _, err := r.a.SaveProfile(r.m.selected, "Desk"); err != nil {
		r.t.Fatal(err)
	}

	r.m.refreshProfiles()
	r.until("the profile is listed", func() bool { return slices.Contains(r.m.profileSel.Options, "Desk") })
	r.m.profileSel.SetSelected("Desk")
	r.until("the profile is applied", func() bool { return footerHas(r, "applied") })
	r.settle()
	r.m.lastMsg = ""
	r.m.updateFooter()
}

func TestWritesMarkTheProfileModifiedAndSaveClearsIt(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.saveDesk()

	if got := r.m.profileState.Text; got != "Profile matches device" {
		t.Fatalf("state after apply = %q", got)
	}

	drag(r.slider(idBright), 77)
	r.until("the state shows the edit", func() bool { return contains(r.m.profileState.Text, "1 difference(s)") })

	r.m.saveBtn.OnTapped()
	r.until("the save shows", func() bool { return r.m.profileState.Text == "Profile matches device" })
}

func TestSaveWaitsForTheWritesMadeBeforeIt(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.saveDesk()

	release := r.cams[0].hold(t)

	drag(r.slider(idBright), 90)
	r.m.saveBtn.OnTapped()
	release()

	r.until("the profile is saved", func() bool {
		p, err := r.store.Load(r.m.selected, "Desk")
		if err != nil {
			return false
		}

		for _, c := range p.Controls {
			if c.ID == idBright {
				return c.Value.Int == 90
			}
		}

		return false
	})
}

func TestDependentControlUnlocksWithoutARebuild(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	temp := r.renderer(idWBTemp)
	slider := r.slider(idWBTemp)

	if !slider.Disabled() {
		t.Fatal("temperature must start disabled")
	}

	r.wbAuto().SetChecked(false)
	r.until("temperature unlocks", func() bool { return !slider.Disabled() })

	if r.renderer(idWBTemp) != temp {
		t.Fatal("the panel was rebuilt")
	}
}

func TestDragSurvivesARefreshCausedByAnotherControl(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	s := r.slider(idBright)

	// Mid-drag: moved, not released.
	s.Value = 70
	s.OnChanged(70)
	r.settle()

	if _, err := r.cams[0].Backend.WriteControl(t.Context(), idBright, domain.NewIntValue(idBright, domain.TypeInteger, 20)); err != nil {
		t.Fatal(err)
	}

	r.wbAuto().SetChecked(false)
	r.until("the refresh lands", func() bool { return !r.slider(idWBTemp).Disabled() })

	if r.slider(idBright) != s || s.Value != 70 {
		t.Fatalf("dragged slider was overwritten: %v", s.Value)
	}

	// The release writes the dragged value; the next refresh confirms it.
	s.OnChangeEnded(70)
	r.settle()

	if s.Value != 70 || r.cams[0].value(idBright) != 70 {
		t.Fatalf("after release: slider %v, device %d", s.Value, r.cams[0].value(idBright))
	}
}

func TestRefreshLeavesTypedTextAlone(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	entry := r.brightEntry()

	r.focus(entry)
	entry.SetText("6")

	r.wbAuto().SetChecked(false)
	r.until("the refresh lands", func() bool { return !r.slider(idWBTemp).Disabled() })

	if entry.Text != "6" || r.m.win.Canvas().Focused() != entry {
		t.Fatalf("typed text = %q", entry.Text)
	}
}

func TestFailedWriteShowsTheDeviceValueAgain(t *testing.T) {
	c := rigCamera("Cam A")
	c.Controls[0].WriteErr = errInjected
	r := newControlRig(t, c)
	s := r.slider(idBright)

	drag(s, 90)
	r.until("the slider returns and the failure shows", func() bool {
		return s.Value == 50 && footerHas(r, "Write failed")
	})
}

func TestLayoutChangeRebuildsThePanel(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	old := r.renderer(idBright)

	snap := *r.m.snap
	descs := append([]domain.ControlDescriptor(nil), snap.Descriptors...)

	for i := range descs {
		if descs[i].ID == idBright {
			descs[i].Max = 200
		}
	}

	snap.Descriptors = descs
	r.m.onEvent(snap)

	if r.renderer(idBright) == old || r.slider(idBright).Max != 200 {
		t.Fatal("a changed range must rebuild the control")
	}
}

func TestNextEditClearsTheLastMessage(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.m.lastMsg = "Profile \"Desk\" applied."
	r.m.updateFooter()

	release := r.cams[0].hold(t)

	drag(r.slider(idBright), 60)

	if got := r.m.footerMsg.Text; got != "1 write(s) in flight" {
		t.Fatalf("footer = %q", got)
	}

	release()
	r.settle()
}
