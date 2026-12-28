package ui

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"fyne.io/fyne/v2"

	"git.skobk.in/skobkin/v4lens/internal/domain"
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

	tab := NewFormatTab(nil)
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
