package ui

import (
	"testing"

	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func TestReadOnlyControlShowsItsValue(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))

	if got := panelText(r.m.advP); !contains(got, "42") || !contains(got, "read-only") {
		t.Fatalf("panel = %q", got)
	}
}

func TestMissingValuesShowADash(t *testing.T) {
	newTestEnv(t)

	items := []domain.MenuItem{{Index: 0, Name: "Off"}}
	descs := []domain.ControlDescriptor{
		{ID: 1, Name: "Slider", Type: domain.TypeInteger, Max: 10, Step: 1},
		{ID: 2, Name: "Flag", Type: domain.TypeBoolean, Max: 1},
		{ID: 3, Name: "Menu", Type: domain.TypeMenu, MenuItems: items},
		{ID: 4, Name: "Text", Type: domain.TypeString},
		{ID: 5, Name: "Shown", Type: domain.TypeInteger, Max: 10, Step: 1, Flags: domain.FlagReadOnly},
	}

	p := NewControlPanel(Hooks{})
	p.SetContent(descs, nil, false)

	entry := func(id uint32) *commitEntry { return find[*commitEntry](p.Renderer(id).Object()) }
	check := find[*widget.Check](p.Renderer(2).Object())
	sel := find[*widget.Select](p.Renderer(3).Object())

	assertDashes := func() {
		t.Helper()

		if entry(1).Text != "" || entry(1).PlaceHolder != "—" || entry(4).PlaceHolder != "—" {
			t.Fatalf("entries: %q %q %q", entry(1).Text, entry(1).PlaceHolder, entry(4).PlaceHolder)
		}

		if !check.Partial || check.Text != "—" || sel.Selected != "" || sel.PlaceHolder != "—" {
			t.Fatalf("check %v %q, select %q %q", check.Partial, check.Text, sel.Selected, sel.PlaceHolder)
		}

		if got := panelText(p); !contains(got, "—") {
			t.Fatalf("read-only row = %q", got)
		}
	}

	assertDashes()

	p.Update(descs, map[uint32]domain.ControlValue{
		1: {ID: 1, Int: 3}, 2: domain.NewBoolValue(2, true), 3: {ID: 3, Type: domain.TypeMenu},
		4: domain.NewStringValue(4, "hi"), 5: {ID: 5, Int: 7},
	}, func(uint32) bool { return false }, func(uint32) bool { return false })

	if entry(1).Text != "3" || check.Partial || !check.Checked || check.Text != "" || sel.Selected != "Off" ||
		entry(4).Text != "hi" {
		t.Fatalf("values not shown: %q %v %q %q", entry(1).Text, check.Checked, sel.Selected, entry(4).Text)
	}

	p.Update(descs, nil, func(uint32) bool { return false }, func(uint32) bool { return false })
	assertDashes()
}

func TestPanelUpdateToleratesAWriteFinishingUnderIt(t *testing.T) {
	newTestEnv(t)

	descs := []domain.ControlDescriptor{{ID: 1, Name: "Gain", Type: domain.TypeInteger, Max: 10, Step: 1}}
	p := NewControlPanel(Hooks{})
	p.SetContent(descs, map[uint32]domain.ControlValue{1: {ID: 1, Int: 8}}, false)

	// The write is unsettled when first asked about, and newer than the
	// values from then on.
	asked := false
	unsettled := func(uint32) bool {
		was := asked
		asked = true

		return !was
	}
	older := func(uint32) bool {
		was := asked
		asked = true

		return was
	}

	p.Update(descs, map[uint32]domain.ControlValue{1: {ID: 1, Int: 3}}, unsettled, older)

	if got := find[*widget.Slider](p.Renderer(1).Object()).Value; got != 8 {
		t.Fatalf("slider = %v, want the written 8", got)
	}
}
