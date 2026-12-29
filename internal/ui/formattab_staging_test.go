package ui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/ui/viewmodel"
)

func size(w, h uint32) domain.FrameSize {
	return domain.FrameSize{Type: domain.FrameSizeDiscrete, Width: w, Height: h}
}

var twoFormats = []domain.FormatDesc{
	{FourCC: "UYVY", Sizes: []domain.FrameSize{size(1280, 720), size(640, 480)}},
	{FourCC: "MJPG", Sizes: []domain.FrameSize{size(3840, 2160), size(1280, 720)}},
	{FourCC: "YUYV", Sizes: []domain.FrameSize{size(800, 600)}},
	{FourCC: "NV12", Sizes: []domain.FrameSize{{
		Type: domain.FrameSizeStepwise, MinW: 160, MaxW: 1920, StepW: 2, MinH: 120, MaxH: 1080, StepH: 2,
	}}},
}

var oneInput = []domain.InputInfo{{Index: 0, Name: "Camera 1"}}

func activeUYVY() domain.CaptureConfig {
	return domain.CaptureConfig{
		FourCC: "UYVY", Width: 1280, Height: 720,
		Interval: &domain.FrameInterval{Num: 1, Den: 60},
	}
}

func shows(t *FormatTab, obj fyne.CanvasObject) bool {
	found := false

	walk(t.box, func(o fyne.CanvasObject) {
		if o == obj {
			found = true
		}
	})

	return found
}

// newStagingTab is a tab without interval support, so nothing is async.
func newStagingTab(t *testing.T) *FormatTab {
	t.Helper()
	newTestEnv(t)

	tab := NewFormatTab(test.NewWindow(nil))
	tab.Lookup = func() string { return "a" }

	active := activeUYVY()
	active.Interval = nil
	tab.SetSnapshot(oneInput, twoFormats, active)

	return tab
}

func TestFormatTabResolutionFollowsPixelFormat(t *testing.T) {
	tab := newStagingTab(t)

	tab.formatSel.SetSelected("MJPG")

	if want := []string{"3840×2160", "1280×720"}; !slices.Equal(tab.sizeSel.Options, want) {
		t.Fatalf("resolutions = %v, want %v", tab.sizeSel.Options, want)
	}

	// The current resolution exists in the new format: keep it.
	if tab.sizeSel.Selected != "1280×720" || tab.VM().Staged().Width != 1280 {
		t.Fatalf("selected %q, staged %+v", tab.sizeSel.Selected, tab.VM().Staged())
	}

	tab.formatSel.SetSelected("YUYV")

	if tab.sizeSel.Selected != "800×600" || tab.VM().Staged().Width != 800 {
		t.Fatalf("selected %q, staged %+v", tab.sizeSel.Selected, tab.VM().Staged())
	}
}

func TestFormatTabSizeFieldsOnlyForFreeSizes(t *testing.T) {
	tab := newStagingTab(t)

	if !shows(tab, tab.sizeSel) || shows(tab, tab.wEntry) || shows(tab, tab.hEntry) {
		t.Fatal("discrete sizes need the picker only")
	}

	tab.formatSel.SetSelected("NV12")

	if shows(tab, tab.sizeSel) || !shows(tab, tab.wEntry) || !shows(tab, tab.hEntry) {
		t.Fatal("free-form sizes need the fields only")
	}

	if tab.wEntry.Text != "1280" || tab.hEntry.Text != "720" {
		t.Fatalf("fields = %s×%s", tab.wEntry.Text, tab.hEntry.Text)
	}

	tab.formatSel.SetSelected("UYVY")

	if !shows(tab, tab.sizeSel) || shows(tab, tab.wEntry) {
		t.Fatal("switching back must restore the picker")
	}
}

// rateRig is a tab whose interval queries are answered by the test.
type rateRig struct {
	tab     *FormatTab
	q       dispatchQueue
	applied chan domain.CaptureConfig

	mu    sync.Mutex
	rates map[uint32][]domain.IntervalCap // keyed by width; absent = failure
}

func discreteRates(dens ...uint32) []domain.IntervalCap {
	var out []domain.FrameInterval

	for _, d := range dens {
		out = append(out, domain.FrameInterval{Num: 1, Den: d})
	}

	return []domain.IntervalCap{{Type: domain.IntervalDiscrete, Discrete: out}}
}

func newRateRig(t *testing.T, rates map[uint32][]domain.IntervalCap) *rateRig {
	t.Helper()
	newTestEnv(t)

	r := &rateRig{
		tab:     NewFormatTab(nil),
		q:       make(dispatchQueue, 16),
		applied: make(chan domain.CaptureConfig, 4),
		rates:   rates,
	}
	r.tab.Dispatch = r.q.dispatch
	r.tab.Lookup = func() string { return "a" }
	r.tab.QueryIntervals = func(_ string, _ domain.FOURCC, w, _ uint32) ([]domain.IntervalCap, error) {
		r.mu.Lock()
		defer r.mu.Unlock()

		caps, ok := r.rates[w]
		if !ok {
			return nil, errors.New("no rates")
		}

		return caps, nil
	}
	r.tab.Apply = func(_ string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
		r.applied <- cfg

		return cfg, nil
	}

	r.tab.SetSnapshot(oneInput, twoFormats, activeUYVY())

	return r
}

func TestFormatTabApplyWaitsForRates(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: discreteRates(60), 640: discreteRates(30)})
	r.q.expect()

	r.tab.sizeSel.SetSelected("640×480")

	if !r.tab.applyBtn.Disabled() {
		t.Fatal("Apply must be disabled while rates load")
	}

	r.q.expect()

	if r.tab.applyBtn.Disabled() {
		t.Fatal("Apply must be enabled once rates loaded")
	}

	// 60 fps does not exist at this size.
	if got := r.tab.VM().Staged().Interval; got == nil || got.Den != 30 {
		t.Fatalf("staged interval = %v, want 1/30", got)
	}

	if !strings.HasPrefix(r.tab.fpsSel.Selected, "30 fps") {
		t.Fatalf("picker = %q", r.tab.fpsSel.Selected)
	}
}

func TestFormatTabApplyWithoutRatesWhenQueryFails(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: discreteRates(60)})
	r.q.expect()

	r.tab.sizeSel.SetSelected("640×480")
	r.q.expect()

	if r.tab.applyBtn.Disabled() {
		t.Fatal("a failed rate query must not block Apply")
	}

	if !strings.Contains(r.tab.status.Text, "driver will choose") {
		t.Fatalf("status = %q", r.tab.status.Text)
	}

	// A long explanation must wrap, not widen the window.
	if w := r.tab.status.MinSize().Width; w > 400 {
		t.Fatalf("status min width = %v", w)
	}

	r.tab.applyBtn.OnTapped()

	if got := <-r.applied; got.Interval != nil {
		t.Fatalf("applied interval = %v, want none", got.Interval)
	}

	r.q.expect()
}

func TestFormatTabExactRateFieldOnlyForRanges(t *testing.T) {
	ranged := []domain.IntervalCap{{
		Type: domain.IntervalContinuous,
		Min:  domain.FrameInterval{Num: 1, Den: 60}, Max: domain.FrameInterval{Num: 1, Den: 5},
	}}
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: discreteRates(60, 30), 640: ranged})
	r.q.expect()

	if r.tab.fpsEntry.Visible() {
		t.Fatal("a discrete list needs no exact field")
	}

	r.tab.sizeSel.SetSelected("640×480")
	r.q.expect()

	if !r.tab.fpsEntry.Visible() {
		t.Fatal("a range needs the exact field")
	}

	r.tab.fpsEntry.OnSubmitted("29.97")

	if got := *r.tab.VM().Staged().Interval; got != (domain.FrameInterval{Num: 1001, Den: 30000}) {
		t.Fatalf("staged %v", got)
	}

	// Out of range: clamped, not left to fail on Apply.
	r.tab.fpsEntry.OnSubmitted("240")

	if got := *r.tab.VM().Staged().Interval; got != (domain.FrameInterval{Num: 1, Den: 60}) {
		t.Fatalf("staged %v, want the fastest supported", got)
	}
}

func TestFormatTabStagedEditsSurviveRefresh(t *testing.T) {
	tab := newStagingTab(t)
	active := tab.VM().Active

	tab.formatSel.SetSelected("MJPG")
	tab.sizeSel.SetSelected("3840×2160")
	tab.SetSnapshot(oneInput, twoFormats, active)

	if tab.formatSel.Selected != "MJPG" || tab.sizeSel.Selected != "3840×2160" || tab.applyBtn.Disabled() {
		t.Fatalf("staged edits lost: %q %q", tab.formatSel.Selected, tab.sizeSel.Selected)
	}

	// Another active format is news: the edits are obsolete.
	changed := active
	changed.Width, changed.Height = 640, 480
	tab.SetSnapshot(oneInput, twoFormats, changed)

	if tab.VM().Dirty() || tab.sizeSel.Selected != "640×480" {
		t.Fatalf("staged = %+v", tab.VM().Staged())
	}

	// Edits never carry over to another device with the same active format.
	tab.formatSel.SetSelected("MJPG")
	tab.Lookup = func() string { return "b" }
	tab.SetSnapshot(oneInput, twoFormats, changed)

	if tab.VM().Dirty() {
		t.Fatalf("device b inherited %+v", tab.VM().Staged())
	}
}

// The device may be switched before the new snapshot arrives: the old
// device's edits must not be applied to the new one.
func TestFormatTabApplyOnlyToSnapshotDevice(t *testing.T) {
	tab := newStagingTab(t)
	applied := make(chan string, 1)
	tab.Apply = func(key string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
		applied <- key

		return cfg, nil
	}

	tab.formatSel.SetSelected("MJPG")
	tab.Lookup = func() string { return "b" }
	tab.applyBtn.OnTapped()

	select {
	case key := <-applied:
		t.Fatalf("applied device a's edits to %q", key)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestFormatTabApplyResultStaysWithItsDevice(t *testing.T) {
	tab := newStagingTab(t)
	q := make(dispatchQueue, 4)
	tab.Dispatch = q.dispatch

	release := make(chan error)
	tab.Apply = func(_ string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
		return cfg, <-release
	}

	active := tab.VM().Active

	tab.formatSel.SetSelected("MJPG")
	tab.applyBtn.OnTapped()

	// Switch to b and stage something there.
	tab.Lookup = func() string { return "b" }
	tab.SetSnapshot(oneInput, twoFormats, active)
	tab.formatSel.SetSelected("YUYV")

	if tab.applyBtn.Disabled() {
		t.Fatal("device a's apply must not block device b")
	}

	before := tab.status.Text

	release <- errors.New("boom")
	q.expect()

	if tab.status.Text != before {
		t.Fatalf("status = %q, want %q", tab.status.Text, before)
	}
}

func TestFormatTabNoSecondApplyWhileApplying(t *testing.T) {
	tab := newStagingTab(t)
	q := make(dispatchQueue, 4)
	tab.Dispatch = q.dispatch

	release := make(chan struct{})
	tab.Apply = func(_ string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
		<-release

		return cfg, nil
	}

	active := tab.VM().Active

	tab.formatSel.SetSelected("MJPG")
	tab.applyBtn.OnTapped()
	tab.SetSnapshot(oneInput, twoFormats, active)

	if !tab.applyBtn.Disabled() {
		t.Fatal("a refresh re-enabled Apply during an apply")
	}

	close(release)
	q.expect()

	if tab.applyBtn.Disabled() {
		t.Fatal("Apply must come back after the apply")
	}
}

// The driver may adjust a request back to what is already active: the tab
// must then show the device, not the request.
func TestFormatTabAdoptsUnchangedApplyResult(t *testing.T) {
	tab := newStagingTab(t)
	q := make(dispatchQueue, 4)
	tab.Dispatch = q.dispatch

	active := tab.VM().Active
	tab.Apply = func(string, domain.CaptureConfig) (domain.CaptureConfig, error) {
		return active, nil
	}

	tab.formatSel.SetSelected("MJPG")
	tab.applyBtn.OnTapped()
	q.expect()

	if tab.VM().Dirty() || tab.formatSel.Selected != "UYVY" || tab.status.Text != "Applied." {
		t.Fatalf("staged %+v, status %q", tab.VM().Staged(), tab.status.Text)
	}
}

// The hook touches UI-owned state, so it runs before the apply goroutine.
func TestFormatTabBeforeApplyRunsOnCaller(t *testing.T) {
	tab := newStagingTab(t)
	q := make(dispatchQueue, 4)
	tab.Dispatch = q.dispatch

	calls := 0
	tab.BeforeApply = func() { calls++ }

	seen := make(chan int, 1)
	tab.Apply = func(_ string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
		seen <- calls

		return cfg, nil
	}

	tab.formatSel.SetSelected("MJPG")
	tab.applyBtn.OnTapped()

	if calls != 1 {
		t.Fatalf("hook calls on return = %d, want 1", calls)
	}

	if got := <-seen; got != 1 {
		t.Fatalf("apply started after %d hook calls", got)
	}

	q.expect()
}

func TestFormatTabClearWithMessageDropsEverything(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: discreteRates(60)})
	r.tab.win = test.NewWindow(r.tab.Object())
	r.q.expect()

	release := make(chan error)
	r.tab.Apply = func(_ string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
		return cfg, <-release
	}
	r.tab.formatSel.SetSelected("MJPG")
	r.q.expect()
	r.tab.applyBtn.OnTapped()

	// A rate query and the apply are both still in flight.
	r.tab.SetSnapshot(oneInput, twoFormats, activeUYVY())
	rateQuery := <-r.q

	r.tab.ClearWithMessage("Loading…")
	rateQuery()

	release <- errors.New("boom")
	r.q.expect()

	var texts []string

	walk(r.tab.box, func(o fyne.CanvasObject) {
		if l, ok := o.(*widget.Label); ok {
			texts = append(texts, l.Text)
		}
	})

	if r.tab.VM() != nil || !slices.Equal(texts, []string{"Loading…"}) {
		t.Fatalf("cleared tab shows %q", texts)
	}

	// The same device coming back starts from the device state.
	r.tab.SetSnapshot(oneInput, twoFormats, activeUYVY())

	if r.tab.VM().Dirty() {
		t.Fatalf("staged edits survived Clear: %+v", r.tab.VM().Staged())
	}
}

func TestFormatTabUnavailableKeepsValuesAcrossRefresh(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: discreteRates(60, 30)})
	r.q.expect()

	tab := r.tab
	tab.formatSel.SetSelected("MJPG")
	r.q.expect()

	disabled := func() bool {
		return tab.inputSel.Disabled() && tab.formatSel.Disabled() && tab.sizeSel.Disabled() &&
			tab.wEntry.Disabled() && tab.hEntry.Disabled() && tab.fpsSel.Disabled() &&
			tab.fpsEntry.Disabled() && tab.applyBtn.Disabled() && tab.revertBtn.Disabled()
	}

	tab.SetAvailable(false)

	if !disabled() || tab.formatSel.Selected != "MJPG" || tab.sizeSel.Selected != "1280×720" {
		t.Fatalf("disabled=%v format=%q size=%q", disabled(), tab.formatSel.Selected, tab.sizeSel.Selected)
	}

	tab.SetSnapshot(oneInput, twoFormats, activeUYVY())

	if !disabled() || tab.formatSel.Selected != "MJPG" {
		t.Fatal("unavailability must survive a refresh")
	}

	// A gone device is not queried.
	select {
	case <-r.q:
		t.Fatal("rates queried on an unavailable device")
	case <-time.After(100 * time.Millisecond):
	}

	tab.SetAvailable(true)
	r.q.expect()

	if tab.formatSel.Disabled() || tab.applyBtn.Disabled() || tab.revertBtn.Disabled() {
		t.Fatal("available again: inputs, Apply and Revert must return")
	}
}

// A refresh reports the device; it never stages a change of its own.
func TestFormatTabRefreshNeverStages(t *testing.T) {
	offList := activeUYVY()
	offList.Width, offList.Height = 1024, 576

	unlisted := activeUYVY()
	unlisted.FourCC = "GREY"

	for _, tc := range []struct {
		name   string
		active domain.CaptureConfig
	}{{"size not listed", offList}, {"format not listed", unlisted}} {
		t.Run(tc.name, func(t *testing.T) {
			tab := newStagingTab(t)
			active := tc.active
			tab.SetSnapshot(oneInput, twoFormats, active)
			tab.SetSnapshot(oneInput, twoFormats, active)

			if tab.VM().Dirty() {
				t.Fatalf("refresh staged %+v", tab.VM().Staged())
			}

			tab.inputSel.OnChanged(tab.inputSel.Selected)

			if tab.VM().Dirty() {
				t.Fatalf("re-picking the input staged %+v", tab.VM().Staged())
			}

			// With a rate staged, the refresh leaves it the only change.
			active.Interval = &domain.FrameInterval{Num: 1, Den: 60}
			tab.SetSnapshot(oneInput, twoFormats, active)

			if err := tab.VM().SelectInterval(domain.FrameInterval{Num: 1, Den: 30}); err != nil {
				t.Fatal(err)
			}

			want := tab.VM().Staged()
			tab.SetSnapshot(oneInput, twoFormats, active)

			if got := tab.VM().Staged(); !got.Equal(want) {
				t.Fatalf("staged %+v, want %+v", got, want)
			}
		})
	}
}

// Switching away and back must not strand "Applying…" or swallow the result.
func TestFormatTabApplyResultAfterReturningToDevice(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		cleared bool
	}{
		{"failure after A-B-A", errors.New("boom"), false},
		{"success after A-B-A", nil, false},
		{"failure after clear", errors.New("boom"), true},
		{"success after clear", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tab := newStagingTab(t)
			q := make(dispatchQueue, 4)
			tab.Dispatch = q.dispatch

			release := make(chan struct{})
			tab.Apply = func(_ string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
				<-release

				return cfg, tc.err
			}

			active := tab.VM().Active

			tab.formatSel.SetSelected("MJPG")
			tab.applyBtn.OnTapped()

			if tc.cleared {
				tab.ClearWithMessage("Loading…")
			} else {
				tab.Lookup = func() string { return "b" }
				tab.SetSnapshot(oneInput, twoFormats, active)
				tab.Lookup = func() string { return "a" }
			}

			tab.SetSnapshot(oneInput, twoFormats, active)

			if tab.status.Text != applyingText {
				t.Fatalf("status while applying = %q", tab.status.Text)
			}

			close(release)
			q.expect()

			switch {
			case tc.err != nil && tab.status.Text != "Apply failed: boom":
				t.Fatalf("status = %q, want the failure", tab.status.Text)
			case tc.err == nil && tab.status.Text != "No staged changes.":
				t.Fatalf("status = %q, want a recomputed one", tab.status.Text)
			}
		})
	}
}

func TestFormatTabFailedRateQueryShowsNoRate(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: discreteRates(60)})
	r.q.expect()

	r.tab.sizeSel.SetSelected("640×480")
	r.q.expect()

	if r.tab.fpsSel.Selected != "" {
		t.Fatalf("picker still shows %q", r.tab.fpsSel.Selected)
	}

	want := "UYVY 640×480 (input 0) — unapplied\nFrame rates unavailable (no rates); the driver will choose."
	if r.tab.status.Text != want {
		t.Fatalf("status = %q, want %q", r.tab.status.Text, want)
	}
}

func rangedRates() []domain.IntervalCap {
	return []domain.IntervalCap{{
		Type: domain.IntervalContinuous,
		Min:  domain.FrameInterval{Num: 1, Den: 60}, Max: domain.FrameInterval{Num: 1, Den: 5},
	}}
}

func TestFormatTabExactRateFieldShowsStagedRate(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: rangedRates()})
	r.tab.win = test.NewWindow(r.tab.Object())
	r.q.expect()

	if got := r.tab.fpsEntry.Text; got != "60" {
		t.Fatalf("field = %q, want the current rate", got)
	}

	for typed, want := range map[string]string{"240": "60", "29.97": "29.97", "1/7": "7", "3/20": "3/20", "1001/60000": "59.94"} {
		r.tab.fpsEntry.SetText(typed)
		r.tab.fpsEntry.OnSubmitted(typed)

		if got := r.tab.fpsEntry.Text; got != want {
			t.Fatalf("typed %q: field = %q, want %q", typed, got, want)
		}
	}
}

func TestFormatTabRefreshKeepsRateBeingTyped(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: rangedRates()})
	r.tab.win = test.NewWindow(r.tab.Object())
	r.q.expect()

	r.tab.win.Canvas().Focus(r.tab.fpsEntry)
	r.tab.fpsEntry.SetText("2")

	r.tab.SetSnapshot(oneInput, twoFormats, activeUYVY())
	r.q.expect()

	if got := r.tab.fpsEntry.Text; got != "2" || !shows(r.tab, r.tab.fpsEntry) {
		t.Fatalf("field = %q while typing", got)
	}

	if r.tab.win.Canvas().Focused() != r.tab.fpsEntry {
		t.Fatal("the refresh took the field away")
	}
}

// The wired hook drops pending control writes before the apply begins.
func TestMainWindowFormatApplyDropsPendingWrites(t *testing.T) {
	f := newUIFixture(t)
	m := f.window
	m.selected = fixtureKey

	const id = 0x00980900

	m.coalescer = viewmodel.NewCoalescer(
		func(context.Context, uint32, domain.ControlValue) (domain.WriteResult, error) {
			return domain.WriteResult{}, nil
		}, nil, time.Hour, nil)

	pending := make(chan bool, 1)
	m.format.Apply = func(_ string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
		pending <- m.coalescer.Pending(id)

		return cfg, nil
	}

	m.format.SetSnapshot(oneInput, twoFormats, activeUYVY())
	f.q.expect() // rate query of the fixture's device
	m.format.formatSel.SetSelected("MJPG")
	f.q.expect()

	m.controlHooks().Offer(id, domain.ControlValue{ID: id, Int: 3})

	if !m.coalescer.Pending(id) {
		t.Fatal("no write pending")
	}

	m.format.applyBtn.OnTapped()

	if <-pending {
		t.Fatal("the apply started with a write still pending")
	}

	f.q.expect()
}

func TestFormatTabClearDropsTypedRate(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: rangedRates()})
	r.tab.win = test.NewWindow(r.tab.Object())
	r.q.expect()

	r.tab.win.Canvas().Focus(r.tab.fpsEntry)
	r.tab.fpsEntry.SetText("2")

	r.tab.ClearWithMessage("Loading…")
	r.tab.SetSnapshot(oneInput, twoFormats, activeUYVY())
	r.q.expect()

	if got := r.tab.fpsEntry.Text; got != "60" {
		t.Fatalf("field = %q after Clear", got)
	}
}

// Reselecting a device waits for its running apply, so a failure normally
// lands before that device's snapshot does.
func TestFormatTabApplyFailureShownOnce(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cleared       bool
		snapshotFirst bool
	}{
		{"result before snapshot, after A-B-A", false, false},
		{"result before snapshot, after clear", true, false},
		{"snapshot before result", false, true},
		{"device still shown", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tab := newStagingTab(t)
			q := make(dispatchQueue, 4)
			tab.Dispatch = q.dispatch

			release := make(chan struct{})
			tab.Apply = func(_ string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
				<-release

				return cfg, errors.New("boom")
			}

			active := tab.VM().Active

			tab.formatSel.SetSelected("MJPG")
			tab.applyBtn.OnTapped()

			switch {
			case tc.cleared:
				tab.ClearWithMessage("Loading…")
			case tc.name != "device still shown":
				tab.Lookup = func() string { return "b" }
				tab.SetSnapshot(oneInput, twoFormats, active)
				tab.Lookup = func() string { return "a" }
			}

			if tc.snapshotFirst {
				tab.SetSnapshot(oneInput, twoFormats, active)
			}

			close(release)
			q.expect()

			if !tc.snapshotFirst {
				tab.SetSnapshot(oneInput, twoFormats, active)
			}

			if n := len(tab.win.Canvas().Overlays().List()); n != 1 {
				t.Fatalf("error dialogs = %d, want 1", n)
			}
		})
	}
}

// A driver may report 0/0 as its current rate, which is none of those offered.
func TestFormatTabUnusableActiveRateIsNotShownAsAnOfferedOne(t *testing.T) {
	r := newRateRig(t, map[uint32][]domain.IntervalCap{1280: discreteRates(60, 30)})
	r.q.expect()

	active := activeUYVY()
	active.Interval = &domain.FrameInterval{}
	r.tab.SetSnapshot(oneInput, twoFormats, active)
	r.q.expect()

	if r.tab.fpsSel.Selected != "" || r.tab.vm.Dirty() {
		t.Fatalf("picker shows %q, dirty %t", r.tab.fpsSel.Selected, r.tab.vm.Dirty())
	}
}
