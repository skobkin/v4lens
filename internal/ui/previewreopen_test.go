package ui

import (
	"context"
	"errors"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/preview"
)

// newPreviewFixture wires a preview manager whose streams never open: the
// window lifecycle is under test, not capture.
func newPreviewFixture(t *testing.T) *uiFixture {
	t.Helper()

	f := newUIFixture(t)

	open := func(context.Context, string, device.StreamConfig) (device.Stream, error) {
		return nil, errors.New("not used")
	}

	f.window.SetPreviewManager(preview.NewManager(open, discardLogger()))
	f.window.selected = fixtureKey

	// The Fyne test driver runs fyne.Do inline on the calling goroutine,
	// which would race the preview window's background start against the
	// test. Drop its UI updates; only the window lifecycle matters here.
	f.window.Dispatch = func(func()) {}

	return f
}

// Closing the Preview window with the system close button must not leave a
// dead window behind: the next Preview click opens a fresh one.
func TestPreviewReopensAfterWindowClose(t *testing.T) {
	f := newPreviewFixture(t)
	m := f.window

	m.previewDevice(fixtureKey)

	first := m.previewWin
	if first == nil {
		t.Fatal("previewDevice did not create a preview window")
	}

	// The close button runs the window's close intercept.
	first.closeRequested()

	m.previewDevice(fixtureKey)

	if m.previewWin == nil || m.previewWin == first {
		t.Fatal("Preview after closing the window must open a new window, not reuse the closed one")
	}
}
