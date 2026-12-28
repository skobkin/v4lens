package ui

import (
	"slices"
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
