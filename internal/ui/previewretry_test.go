package ui

import (
	"context"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/preview"
)

// idleStream is an open stream that never delivers anything.
type idleStream struct {
	frames chan domain.Frame
	errs   chan error
}

func (idleStream) Stop() error                   { return nil }
func (s idleStream) Frames() <-chan domain.Frame { return s.frames }
func (s idleStream) Err() <-chan error           { return s.errs }

// retryRig is a preview window whose first open(s) fail.
type retryRig struct {
	q      dispatchQueue
	opened chan struct{}

	mu  sync.Mutex
	err error
}

func newRetryRig(err error) (*retryRig, *preview.Manager) {
	r := &retryRig{q: make(dispatchQueue, 64), opened: make(chan struct{}, 16), err: err}

	mgr := preview.NewManager(func(context.Context, string, device.StreamConfig) (device.Stream, error) {
		r.mu.Lock()
		defer r.mu.Unlock()

		r.opened <- struct{}{}

		if r.err != nil {
			return nil, r.err
		}

		return idleStream{frames: make(chan domain.Frame), errs: make(chan error)}, nil
	}, discardLogger())

	return r, mgr
}

func (r *retryRig) heal() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.err = nil
}

// until drains UI dispatches until cond holds.
func (r *retryRig) until(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.After(3 * time.Second)

	for !cond() {
		select {
		case fn := <-r.q:
			fn()
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (r *retryRig) waitOpen(t *testing.T) {
	t.Helper()

	select {
	case <-r.opened:
	case <-time.After(3 * time.Second):
		t.Fatal("the stream was not opened")
	}
}

func uyvyActive(context.Context, string) (domain.CaptureConfig, error) {
	return domain.CaptureConfig{FourCC: "UYVY", Width: 4, Height: 2}, nil
}

func TestPreviewTryAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"busy", domain.ErrBusy},
		{"error", context.DeadlineExceeded},
		{"unsupported", domain.ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newTestEnv(t)

			r, mgr := newRetryRig(tc.err)
			t.Cleanup(mgr.StopAll)

			w := NewPreviewWindow(test.NewApp(), mgr, uyvyActive, discardLogger())
			w.Dispatch = r.q.dispatch

			w.Show(fixtureKey)
			r.waitOpen(t)
			r.until(t, "the Try again button", w.retryBtn.Visible)

			// No retry happens by itself.
			select {
			case <-r.opened:
				t.Fatal("the preview reopened on its own")
			case <-time.After(100 * time.Millisecond):
			}

			old := mgr.Lookup(fixtureKey)
			r.heal()
			test.Tap(w.retryBtn)

			if w.retryBtn.Visible() || w.overlay.Visible() {
				t.Fatal("restarting must clear the failure overlay")
			}

			r.waitOpen(t)

			if p := mgr.Lookup(fixtureKey); p == nil || p == old {
				t.Fatal("retry must build a fresh pipeline")
			}
		})
	}
}

// Events still queued from the replaced pipeline must not repaint the
// restarted preview.
func TestPreviewRetryIgnoresOldPipelineEvents(t *testing.T) {
	newTestEnv(t)

	r, mgr := newRetryRig(domain.ErrBusy)
	t.Cleanup(mgr.StopAll)

	w := NewPreviewWindow(test.NewApp(), mgr, uyvyActive, discardLogger())
	w.Dispatch = r.q.dispatch

	w.Show(fixtureKey)
	r.until(t, "the Try again button", w.retryBtn.Visible)
	r.heal()
	test.Tap(w.retryBtn)

	// The old pipeline's Stopped event arrives after the restart.
	settle := time.After(300 * time.Millisecond)

	for done := false; !done; {
		select {
		case fn := <-r.q:
			fn()
		case <-settle:
			done = true
		}
	}

	if got := w.statusState.Text; got != "Starting…" {
		t.Fatalf("status = %q, want the restarted preview's state", got)
	}
}

// A failure before any pipeline exists is retryable too.
func TestPreviewTryAgainAfterStartupFailure(t *testing.T) {
	newTestEnv(t)

	r, mgr := newRetryRig(nil)
	t.Cleanup(mgr.StopAll)

	var mu sync.Mutex

	fail := true
	active := func(ctx context.Context, key string) (domain.CaptureConfig, error) {
		mu.Lock()
		defer mu.Unlock()

		if fail {
			fail = false

			return domain.CaptureConfig{}, domain.ErrDisconnected
		}

		return uyvyActive(ctx, key)
	}

	w := NewPreviewWindow(test.NewApp(), mgr, active, discardLogger())
	w.Dispatch = r.q.dispatch

	w.Show(fixtureKey)
	r.until(t, "the Try again button", w.retryBtn.Visible)
	test.Tap(w.retryBtn)
	r.waitOpen(t)
}

// Pressing Preview again restarts a failed preview in place.
func TestPreviewPressedAgainRestartsFailedPreview(t *testing.T) {
	f := newPreviewFixture(t)
	m := f.window

	r, mgr := newRetryRig(domain.ErrBusy)
	t.Cleanup(mgr.StopAll)
	m.SetPreviewManager(mgr)
	m.Dispatch = r.q.dispatch

	m.previewDevice(fixtureKey)

	pw := m.previewWin

	// The first start used the fixture's app, which knows no device.
	r.until(t, "the failure", pw.retryBtn.Visible)
	pw.active = uyvyActive
	m.previewDevice(fixtureKey)
	r.waitOpen(t)

	if m.previewWin != pw {
		t.Fatal("pressing Preview again must reuse the window")
	}

	r.until(t, "the Busy state", pw.retryBtn.Visible)
	r.heal()
	m.previewDevice(fixtureKey)
	r.waitOpen(t)
}

// slowStop holds the release of a stream until the test lets it go.
type slowStop struct {
	idleStream
	release chan struct{}
}

func (s slowStop) Stop() error {
	<-s.release

	return nil
}

// The capture config is only meaningful once our previous stream is gone: an
// apply meanwhile finds no pipeline to suspend.
func TestPreviewReadsConfigAfterOldStreamReleased(t *testing.T) {
	newTestEnv(t)

	release, opened := make(chan struct{}), make(chan struct{}, 4)
	mgr := preview.NewManager(func(context.Context, string, device.StreamConfig) (device.Stream, error) {
		opened <- struct{}{}

		return slowStop{idleStream{frames: make(chan domain.Frame), errs: make(chan error)}, release}, nil
	}, discardLogger())
	t.Cleanup(mgr.StopAll)

	if err := mgr.PipelineFor(fixtureKey).Start(context.Background(), domain.CaptureConfig{FourCC: "UYVY", Width: 4, Height: 2}); err != nil {
		t.Fatal(err)
	}

	<-opened
	mgr.StopKeyAsync(fixtureKey)

	read := make(chan struct{}, 1)
	w := NewPreviewWindow(test.NewApp(), mgr, func(ctx context.Context, key string) (domain.CaptureConfig, error) {
		read <- struct{}{}

		return uyvyActive(ctx, key)
	}, discardLogger())
	w.Dispatch = func(func()) {}

	w.Show(fixtureKey)

	select {
	case <-read:
		t.Error("config read while the old stream was still being released")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)

	select {
	case <-opened:
	case <-time.After(3 * time.Second):
		t.Fatal("the new stream was not opened")
	}
}
