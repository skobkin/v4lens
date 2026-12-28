package ui

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func TestDragEndedByDisablingShowsTheKnownValue(t *testing.T) {
	newTestEnv(t)

	r := newControlRenderer(
		domain.ControlDescriptor{ID: 1, Name: "Gain", Type: domain.TypeInteger, Max: 10, Step: 1},
		&domain.ControlValue{ID: 1, Type: domain.TypeInteger, Int: 5}, Hooks{})
	slider := find[*widget.Slider](r.Object())

	slider.Value = 8
	slider.OnChanged(8)
	r.SetDisabled(true, "locked")

	if entry := find[*commitEntry](r.Object()); slider.Value != 5 || entry.Text != "5" {
		t.Fatalf("slider %v, entry %q, want 5", slider.Value, entry.Text)
	}
}

func TestInvalidTextInAValuelessFieldRevertsToTheDash(t *testing.T) {
	newTestEnv(t)

	for name, d := range map[string]domain.ControlDescriptor{
		"slider":  {ID: 1, Name: "A", Type: domain.TypeInteger, Max: 10, Step: 1},
		"entry":   {ID: 1, Name: "B", Type: domain.TypeInteger, Min: -1 << 40, Max: 1 << 40, Step: 1},
		"bitmask": {ID: 1, Name: "C", Type: domain.TypeBitmask, Max: 0xff},
	} {
		d.Flags = domain.FlagWriteOnly
		entry := find[*commitEntry](newControlRenderer(d, nil, Hooks{}).Object())
		entry.SetText("junk")
		entry.OnSubmitted("junk")

		if entry.Text != "" || entry.PlaceHolder != noValue {
			t.Errorf("%s: field %q, placeholder %q", name, entry.Text, entry.PlaceHolder)
		}
	}
}

func TestTickedWriteOnlyBoxDropsTheDash(t *testing.T) {
	newTestEnv(t)

	r := newControlRenderer(
		domain.ControlDescriptor{ID: 1, Name: "Mute", Type: domain.TypeBoolean, Max: 1, Flags: domain.FlagWriteOnly},
		nil, Hooks{Commit: func(uint32, domain.ControlValue) {}})
	box := find[*widget.Check](r.Object())
	test.Tap(box)

	if box.Partial || box.Text != "" || !box.Checked {
		t.Fatalf("partial=%v text=%q checked=%v", box.Partial, box.Text, box.Checked)
	}
}

// desktopCanvas adds what the desktop canvas does and the test one does not:
// focusing a content object while a dialog is open moves the content's focus.
type desktopCanvas struct{ fyne.Canvas }

func (c desktopCanvas) Focus(o fyne.Focusable) {
	overlays := c.Overlays().List()
	for _, v := range overlays {
		c.Overlays().Remove(v)
	}

	c.Canvas.Focus(o)

	for _, v := range overlays {
		c.Overlays().Add(v)
	}
}

type desktopWindow struct {
	fyne.Window

	canvas desktopCanvas
}

func (w desktopWindow) Canvas() fyne.Canvas { return w.canvas }

func TestRemovedFieldDoesNotGetTheKeyboardBackFromADialog(t *testing.T) {
	for name, remove := range map[string]func(*controlRig) *commitEntry{
		"control": func(r *controlRig) *commitEntry {
			e := r.brightEntry()
			r.focus(e)

			return e
		},
		"format": func(r *controlRig) *commitEntry {
			r.m.tabs.SelectIndex(3)
			e := r.m.format.wEntry
			e.Show()
			r.m.win.Canvas().Focus(e)

			return e
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := rigCamera("Cam A")
			c.Formats[0].Sizes = []domain.FrameSize{{
				Type: domain.FrameSizeStepwise, Width: 1280, Height: 720,
				MinW: 160, MaxW: 1920, StepW: 1, MinH: 120, MaxH: 1080, StepH: 1,
			}}
			r := newControlRig(t, c, rigCamera("Cam B"))
			desktop := desktopCanvas{r.m.win.Canvas()}
			r.m.imageP.canvas = desktop
			r.m.format.win = desktopWindow{r.m.win, desktop}
			e := remove(r)

			if r.m.win.Canvas().Focused() != fyne.Focusable(e) {
				t.Fatal("the field did not take the focus")
			}

			d := dialog.NewInformation("Title", "Text", r.m.win)
			d.Show()
			r.m.selectDevice(r.keyOf(1))

			// Closing the dialog reveals what the content still focuses.
			for _, v := range r.m.win.Canvas().Overlays().List() {
				r.m.win.Canvas().Overlays().Remove(v)
			}

			if got := r.m.win.Canvas().Focused(); got == fyne.Focusable(e) {
				t.Fatal("the removed field has the keyboard again")
			}
		})
	}
}
