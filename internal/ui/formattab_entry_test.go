package ui

import (
	"testing"
	"time"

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

func TestFormatTabUnreportedSizeRestoresTheFields(t *testing.T) {
	tab := freeSizeTab(t)

	focusIn(t, tab, tab.wEntry)
	tab.wEntry.SetText("99999")
	tab.win.Canvas().Unfocus()

	if tab.wEntry.Text != "1280" || tab.VM().Staged().Width != 1280 {
		t.Fatalf("field = %q, staged %d", tab.wEntry.Text, tab.VM().Staged().Width)
	}

	if !contains(tab.status.Text, "not a reported size") {
		t.Fatalf("status = %q", tab.status.Text)
	}
}

func TestFormatTabApplyAfterRejectedInputDoesNothing(t *testing.T) {
	for name, field := range map[string]func(*FormatTab) *commitEntry{
		"unreported size": func(tab *FormatTab) *commitEntry { return tab.wEntry },
		"not a number":    func(tab *FormatTab) *commitEntry { return tab.hEntry },
	} {
		t.Run(name, func(t *testing.T) {
			tab := freeSizeTab(t)
			q := make(dispatchQueue, 4)
			tab.Dispatch = q.dispatch
			applied := make(chan domain.CaptureConfig, 2)
			tab.Apply = func(_ string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
				applied <- cfg

				return cfg, nil
			}

			// Something else is staged, so that Apply is usable.
			focusIn(t, tab, tab.wEntry)
			tab.wEntry.SetText("640")
			tab.win.Canvas().Unfocus()

			e := field(tab)
			focusIn(t, tab, e)
			e.SetText("99999x")

			if name == "unreported size" {
				e.SetText("99999")
			}

			test.Tap(tab.applyBtn)

			if len(applied) != 0 || tab.applying[tab.key] {
				t.Fatal("applied something other than what was typed")
			}

			if tab.status.Text == applyingText || contains(tab.status.Text, "unapplied") {
				t.Fatalf("the message is gone: %q", tab.status.Text)
			}

			// The fields now show what a further tap applies.
			test.Tap(tab.applyBtn)
			q.expect()

			if cfg := <-applied; cfg.Width != 640 {
				t.Fatalf("applied %d×%d", cfg.Width, cfg.Height)
			}
		})
	}
}

func TestFormatTabRejectedSizeCancelsTheQueuedApply(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: discreteRates(60), 640: discreteRates(30)})
	r.tab.win = test.NewWindow(r.tab.Object())
	r.tab.win.Resize(fyne.NewSize(600, 600))
	r.q.expect()
	r.tab.formatSel.SetSelected("NV12")
	r.q.expect()

	focusIn(t, r.tab, r.tab.wEntry)
	r.tab.wEntry.SetText("640")
	test.Tap(r.tab.applyBtn)

	focusIn(t, r.tab, r.tab.hEntry)
	r.tab.hEntry.SetText("tall")
	r.tab.win.Canvas().Unfocus()
	r.q.expect() // the rates

	if r.tab.applying[r.tab.key] || !contains(r.tab.status.Text, "numeric") {
		t.Fatalf("applying = %v, status = %q", r.tab.applying[r.tab.key], r.tab.status.Text)
	}
}

func TestFormatTabRejectedRateBlocksTheApply(t *testing.T) {
	stepwise := []domain.IntervalCap{{
		Type: domain.IntervalStepwise,
		Min:  domain.FrameInterval{Num: 1, Den: 60}, Max: domain.FrameInterval{Num: 1, Den: 5},
		Step: domain.FrameInterval{Num: 1, Den: 60},
	}}
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: stepwise, 640: stepwise})
	r.tab.win = test.NewWindow(r.tab.Object())
	r.tab.win.Resize(fyne.NewSize(600, 600))
	r.q.expect()
	r.tab.sizeSel.SetSelected("640×480")
	r.q.expect()

	focusIn(t, r.tab, r.tab.fpsEntry)
	r.tab.fpsEntry.SetText("fast")
	test.Tap(r.tab.applyBtn)

	if r.tab.applying[r.tab.key] || !contains(r.tab.status.Text, "invalid frame rate") {
		t.Fatalf("applying = %v, status = %q", r.tab.applying[r.tab.key], r.tab.status.Text)
	}
}

func TestFormatTabQueuedApplySurvivesAnUnchangedSnapshot(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: discreteRates(60), 640: discreteRates(30)})
	r.tab.win = test.NewWindow(r.tab.Object())
	r.tab.win.Resize(fyne.NewSize(600, 600))
	r.q.expect()
	r.tab.formatSel.SetSelected("NV12")
	r.q.expect()

	focusIn(t, r.tab, r.tab.wEntry)
	r.tab.wEntry.SetText("640")
	test.Tap(r.tab.applyBtn)
	r.tab.SetSnapshot(oneInput, twoFormats, activeUYVY())
	r.q.expect() // the superseded rates
	r.q.expect() // the rates of the refreshed tab

	select {
	case cfg := <-r.applied:
		if cfg.Width != 640 {
			t.Fatalf("applied %d×%d", cfg.Width, cfg.Height)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("the apply was forgotten, status %q", r.tab.status.Text)
	}
}

func TestFormatTabRefusalIsForgottenByARebuild(t *testing.T) {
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
	focusIn(t, tab, tab.hEntry)
	tab.hEntry.SetText("tall")
	tab.win.Canvas().Unfocus()

	active := activeUYVY()
	active.Interval = nil
	tab.SetSnapshot(oneInput, twoFormats, active)
	test.Tap(tab.applyBtn)

	if !tab.applying[tab.key] {
		t.Fatalf("an unrelated Apply was swallowed, status %q", tab.status.Text)
	}

	q.expect()
	<-applied
}

func TestFormatTabSaysWhenARateWasClamped(t *testing.T) {
	stepwise := []domain.IntervalCap{{
		Type: domain.IntervalStepwise,
		Min:  domain.FrameInterval{Num: 1, Den: 60}, Max: domain.FrameInterval{Num: 1, Den: 5},
		Step: domain.FrameInterval{Num: 1, Den: 60},
	}}
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: stepwise, 640: stepwise})
	r.q.expect()

	const note = "500 fps is not supported; using 60 fps."

	r.tab.fpsEntry.SetText("500")
	r.tab.fpsEntry.OnSubmitted("500")

	if !contains(r.tab.status.Text, note) {
		t.Fatalf("status = %q", r.tab.status.Text)
	}

	// Applying, and the refresh it brings, keep saying it.
	r.tab.applyBtn.OnTapped()
	cfg := <-r.applied
	r.q.expect()

	if !contains(r.tab.status.Text, note) {
		t.Fatalf("status after apply = %q", r.tab.status.Text)
	}

	r.tab.SetSnapshot(oneInput, twoFormats, cfg)
	r.q.expect()

	if !contains(r.tab.status.Text, note) {
		t.Fatalf("status after the refresh = %q", r.tab.status.Text)
	}

	r.tab.sizeSel.SetSelected("640×480")
	r.q.expect()

	if contains(r.tab.status.Text, note) {
		t.Fatalf("status after another choice = %q", r.tab.status.Text)
	}
}

func TestFormatTabForgetsTheClampNoteWhenTheRateMovesOn(t *testing.T) {
	stepwise := []domain.IntervalCap{{
		Type: domain.IntervalStepwise,
		Min:  domain.FrameInterval{Num: 1, Den: 60}, Max: domain.FrameInterval{Num: 1, Den: 5},
		Step: domain.FrameInterval{Num: 1, Den: 60},
	}}
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: stepwise})
	r.q.expect()

	r.tab.fpsEntry.SetText("500")
	r.tab.fpsEntry.OnSubmitted("500")
	r.tab.applyBtn.OnTapped()
	<-r.applied
	r.q.expect()

	// Something else, such as a profile, sets another rate.
	active := activeUYVY()
	active.Interval = &domain.FrameInterval{Num: 1, Den: 30}
	r.tab.SetSnapshot(oneInput, twoFormats, active)
	r.q.expect()

	if contains(r.tab.status.Text, "500 fps") {
		t.Fatalf("status = %q, want the note gone", r.tab.status.Text)
	}
}
