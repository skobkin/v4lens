package ui

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func focusIn(t *testing.T, tab *FormatTab, o fyne.Focusable) {
	t.Helper()
	tab.win.Canvas().Focus(o)

	if tab.win.Canvas().Focused() != o {
		t.Fatal("the field did not take the focus")
	}
}

// freeSizeTab shows a format with free-form sizes and its fields.
func freeSizeTab(t *testing.T) *FormatTab {
	t.Helper()

	tab := newStagingTab(t)
	tab.win.SetContent(tab.Object())
	tab.win.Resize(fyne.NewSize(600, 600))
	tab.formatSel.SetSelected("NV12")

	return tab
}

func TestFormatTabSizeIsStagedOnFocusLoss(t *testing.T) {
	tab := freeSizeTab(t)

	focusIn(t, tab, tab.wEntry)
	tab.wEntry.SetText("640")
	focusIn(t, tab, tab.hEntry)

	if got := tab.VM().Staged(); got.Width != 640 || got.Height != 720 {
		t.Fatalf("staged %d×%d", got.Width, got.Height)
	}

	tab.hEntry.SetText("tall")
	tab.win.Canvas().Unfocus()

	if tab.hEntry.Text != "720" || tab.VM().Staged().Height != 720 {
		t.Fatalf("field = %q, staged height %d", tab.hEntry.Text, tab.VM().Staged().Height)
	}
}

func TestFormatTabApplyRightAfterTyping(t *testing.T) {
	tab := freeSizeTab(t)
	q := make(dispatchQueue, 4)
	tab.Dispatch = q.dispatch
	applied := make(chan domain.CaptureConfig, 1)
	tab.Apply = func(_ string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
		applied <- cfg

		return cfg, nil
	}

	focusIn(t, tab, tab.wEntry)
	tab.wEntry.SetText("640")
	test.Tap(tab.applyBtn)
	q.expect()

	if cfg := <-applied; cfg.Width != 640 {
		t.Fatalf("applied %d×%d", cfg.Width, cfg.Height)
	}
}

// The typed size starts a rate query; the tap must not be lost to it.
func TestFormatTabApplyRightAfterTypingWaitsForRates(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: discreteRates(60), 640: discreteRates(30)})
	r.tab.win = test.NewWindow(r.tab.Object())
	r.tab.win.Resize(fyne.NewSize(600, 600))
	r.q.expect()
	r.tab.formatSel.SetSelected("NV12")
	r.q.expect()

	focusIn(t, r.tab, r.tab.wEntry)
	r.tab.wEntry.SetText("640")
	test.Tap(r.tab.applyBtn)

	select {
	case cfg := <-r.applied:
		t.Fatalf("applied %+v before the rates arrived", cfg)
	default:
	}

	r.q.expect() // the rates
	cfg := <-r.applied
	r.q.expect() // the result

	if cfg.Width != 640 || cfg.Interval == nil || *cfg.Interval != (domain.FrameInterval{Num: 1, Den: 30}) {
		t.Fatalf("applied %+v", cfg)
	}
}

func TestFormatTabFocusLossAfterDeviceSwitch(t *testing.T) {
	tab := freeSizeTab(t)
	old := tab.wEntry

	focusIn(t, tab, old)
	old.SetText("640")
	tab.ClearWithMessage("Loading…")

	if tab.win.Canvas().Focused() != nil {
		t.Fatal("the removed field kept the focus")
	}

	tab.Lookup = func() string { return "b" }
	active := activeUYVY()
	active.FourCC, active.Interval = "NV12", nil
	tab.SetSnapshot(oneInput, twoFormats, active)

	old.FocusLost()

	if tab.VM().Dirty() || tab.wEntry.Text != "1280" {
		t.Fatalf("staged %+v, field %q", tab.VM().Staged(), tab.wEntry.Text)
	}
}

func TestFormatTabRefreshKeepsSizeBeingTyped(t *testing.T) {
	tab := freeSizeTab(t)

	focusIn(t, tab, tab.wEntry)
	tab.wEntry.SetText("64")

	active := activeUYVY()
	active.Interval = nil
	tab.SetSnapshot(oneInput, twoFormats, active)

	if tab.wEntry.Text != "64" || !shows(tab, tab.wEntry) {
		t.Fatalf("field = %q while typing", tab.wEntry.Text)
	}
}
