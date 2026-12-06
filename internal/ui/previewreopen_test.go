package ui

import (
	"context"
	"errors"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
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
	first.closeWindow()

	m.previewDevice(fixtureKey)

	if m.previewWin == nil || m.previewWin == first {
		t.Fatal("Preview after closing the window must open a new window, not reuse the closed one")
	}
}

// Closing the main window stops every preview stream, so the Preview window
// must close with it instead of lingering on screen with a dead stream; the
// next Preview click then opens a fresh window.
func TestMainWindowCloseClosesPreviewWindow(t *testing.T) {
	f := newPreviewFixture(t)
	m := f.window

	m.previewDevice(fixtureKey)

	first := m.previewWin
	if first == nil {
		t.Fatal("previewDevice did not create a preview window")
	}

	m.onClose()

	if m.previewWin != nil {
		t.Fatal("main window close must drop the preview window reference")
	}

	select {
	case <-first.done:
	default:
		t.Fatal("main window close must shut the preview window down")
	}

	m.previewDevice(fixtureKey)

	if m.previewWin == nil || m.previewWin == first {
		t.Fatal("Preview after the main window was closed must open a new window")
	}
}

// Closing the window detaches its pipeline from the manager before the
// close handler returns, so an immediate reopen can never be handed the
// pipeline that is still being torn down.
func TestPreviewCloseDetachesPipelineSynchronously(t *testing.T) {
	f := newPreviewFixture(t)
	m := f.window

	m.previewDevice(fixtureKey)

	pw := m.previewWin
	if pw == nil {
		t.Fatal("previewDevice did not create a preview window")
	}

	// Stand-in for the pipeline the window's start goroutine would create.
	m.preview.PipelineFor(fixtureKey)

	pw.closeWindow()

	if m.preview.Lookup(fixtureKey) != nil {
		t.Fatal("closing the window must detach its pipeline synchronously")
	}
}

// A window closed while its start goroutine is still resolving the capture
// config must not start a pipeline afterwards: nobody would own that stream.
func TestPreviewClosedBeforeStartNeverOpensDevice(t *testing.T) {
	for _, tc := range []struct {
		name       string
		closeFirst bool
	}{
		{"control: window left open starts the stream", false},
		{"window closed during config lookup", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newTestEnv(t)

			release := make(chan struct{})
			lookupEntered := make(chan struct{})
			opened := make(chan struct{}, 1)

			active := func(context.Context, string) (domain.CaptureConfig, error) {
				close(lookupEntered)
				<-release

				return domain.CaptureConfig{FourCC: "UYVY", Width: 4, Height: 2}, nil
			}

			mgr := preview.NewManager(func(context.Context, string, device.StreamConfig) (device.Stream, error) {
				opened <- struct{}{}

				return nil, errors.New("not used")
			}, discardLogger())

			w := NewPreviewWindow(test.NewApp(), mgr, active, discardLogger())
			w.Dispatch = func(func()) {}

			w.Show(fixtureKey)

			select {
			case <-lookupEntered:
			case <-time.After(3 * time.Second):
				t.Fatal("start never reached the capture config lookup")
			}

			if tc.closeFirst {
				w.closeWindow()
			}

			close(release)

			select {
			case <-opened:
				if tc.closeFirst {
					t.Fatal("a closed preview window opened the device")
				}
			case <-time.After(500 * time.Millisecond):
				if !tc.closeFirst {
					t.Fatal("control: the open window never started its stream")
				}
			}

			if tc.closeFirst && mgr.Lookup(fixtureKey) != nil {
				t.Fatal("a closed preview window left a pipeline registered")
			}

			t.Cleanup(func() { mgr.StopAll() })
		})
	}
}
