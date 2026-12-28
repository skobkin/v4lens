package ui

import (
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func TestEntryCommitsOnFocusLoss(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	entry := r.entry(idBright)

	r.focus(entry)
	entry.SetText("64")
	r.m.win.Canvas().Unfocus()
	r.settle()

	if got := r.cams[0].value(idBright); got != 64 || r.cams[0].writes(idBright) != 1 {
		t.Fatalf("device = %d after %d writes", got, r.cams[0].writes(idBright))
	}

	// Passing through the field writes nothing.
	r.focus(entry)
	r.m.win.Canvas().Unfocus()
	r.drain(50 * time.Millisecond)

	if n := r.cams[0].writes(idBright); n != 1 {
		t.Fatalf("writes = %d after an unchanged visit", n)
	}
}

func TestAbandonedEditShowsTheCurrentValue(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	entry := r.entry(idBright)

	r.focus(entry)
	entry.SetText("abc")
	r.m.win.Canvas().Unfocus()

	if entry.Text != "50" {
		t.Fatalf("invalid text left behind: %q", entry.Text)
	}

	// A value that changed while the field had the focus is caught up.
	r.focus(entry)
	entry.SetText("5")

	if _, err := r.cams[0].Backend.WriteControl(t.Context(), idBright, domain.NewIntValue(idBright, domain.TypeInteger, 20)); err != nil {
		t.Fatal(err)
	}

	r.a.RefreshControls(r.m.selected)
	r.until("the refresh lands", func() bool { return r.slider(idBright).Value == 50 && r.m.snap.Values[idBright].Int == 20 })
	entry.SetText("50")
	r.m.win.Canvas().Unfocus()

	if entry.Text != "20" || r.slider(idBright).Value != 20 {
		t.Fatalf("field = %q, slider = %v", entry.Text, r.slider(idBright).Value)
	}

	r.drain(50 * time.Millisecond)

	if n := r.cams[0].writes(idBright); n != 0 {
		t.Fatalf("writes = %d", n)
	}
}

func TestDisabledEntryDoesNotCommit(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	entry := r.entry(idBright)

	r.focus(entry)
	entry.SetText("64")
	r.unplug(0)
	r.until("the field is disabled", entry.Disabled)
	r.m.win.Canvas().Unfocus()
	r.drain(50 * time.Millisecond)

	if entry.Text != "50" || footerHas(r, "failed", "in flight") {
		t.Fatalf("field = %q, footer = %q", entry.Text, r.m.footerMsg.Text)
	}
}
