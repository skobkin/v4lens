package ui

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"log/slog"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/preview"
)

// PreviewWindow is the streaming preview for one device: canvas image at
// FillModeContain, a truthful status line, and a translucent overlay while
// our own stream is frozen for a format reconfiguration. The window
// consumes the pipeline's event channel; all widget updates are dispatched
// with fyne.Do.
type PreviewWindow struct {
	fa     fyne.App
	mgr    *preview.Manager
	active func(ctx context.Context, key string) (domain.CaptureConfig, error)
	log    *slog.Logger

	// onStopped, when set, runs once a pipeline of this window has been
	// detached from the manager (closing, or switching to another device):
	// the app layer re-resolves device status immediately instead of
	// waiting for the next monitor cycle. It must not block.
	onStopped func()

	// Dispatch defaults to fyne.Do; tests inject a synchronous runner.
	Dispatch func(fn func())

	// onClosed is called on the UI goroutine after the user closed the
	// window, so the owner can drop its reference to the dead window.
	onClosed func()

	win fyne.Window
	key string

	// mu makes "window closed" and "pipeline registered" atomic with respect
	// to each other: it guards pipe and the close of done. Without it a
	// window closed while start is still resolving the capture config would
	// find no pipeline to stop, and start would then create one nobody owns.
	mu      sync.Mutex
	pipe    *preview.Pipeline
	done    chan struct{}
	stopped sync.Once

	image       *canvas.Image
	statusDot   *statusDot
	statusState *widget.Label
	statusInfo  *widget.Label
	overlay     *fyne.Container
	pill        *pillWidget
	pillCenter  *fyne.Container
	overIcon    *widget.Icon
	overTxt     *widget.Label
	retryBtn    *widget.Button

	// failed says the window shows a state only a restart leaves (UI
	// goroutine only).
	failed bool

	// fps measurement window (UI goroutine only).
	frames   int
	fpsStart time.Time
	lastFPS  float64
	fpsKnown bool
}

// dispatch runs fn on the UI goroutine.
func (w *PreviewWindow) dispatch(fn func()) {
	if w.Dispatch != nil {
		w.Dispatch(fn)

		return
	}

	fyne.Do(fn)
}

// NewPreviewWindow builds (but does not show) the preview window for key.
func NewPreviewWindow(fa fyne.App, mgr *preview.Manager,
	active func(ctx context.Context, key string) (domain.CaptureConfig, error), log *slog.Logger,
) *PreviewWindow {
	w := &PreviewWindow{
		fa:     fa,
		mgr:    mgr,
		active: active,
		log:    log,
		done:   make(chan struct{}),
	}

	w.image = canvas.NewImageFromImage(nil)
	w.image.FillMode = canvas.ImageFillContain

	w.statusDot = newStatusDot()
	w.statusState = widget.NewLabel("Starting…")
	w.statusState.TextStyle = fyne.TextStyle{Bold: true}

	w.statusInfo = widget.NewLabel("")
	w.statusInfo.Importance = widget.LowImportance

	statusBar := container.NewHBox(w.statusDot, w.statusState, w.statusInfo)

	w.overIcon = widget.NewIcon(theme.SettingsIcon())

	w.overTxt = widget.NewLabel("")
	w.overTxt.TextStyle = fyne.TextStyle{Italic: true}

	w.pill = newPill(container.NewHBox(w.overIcon, w.overTxt))
	w.retryBtn = widget.NewButtonWithIcon("Try again", theme.ViewRefreshIcon(), w.retryIfFailed)
	w.retryBtn.Hide()
	w.pillCenter = container.NewCenter(container.NewVBox(w.pill, container.NewCenter(w.retryBtn)))

	shade := canvas.NewRectangle(shadeColor())
	w.overlay = container.NewStack(shade, w.pillCenter)
	w.overlay.Hide()

	w.win = fa.NewWindow("V4Lens — Preview")
	w.win.SetContent(container.NewBorder(nil, statusBar, nil, nil, container.NewStack(w.image, w.overlay)))
	w.win.Resize(fyne.NewSize(800, 560))
	w.win.SetCloseIntercept(w.closeWindow)

	return w
}

// shadeColor is the translucent overlay backdrop (kept subtle over video).
func shadeColor() color.NRGBA {
	return color.NRGBA{A: 0x50}
}

// Show reveals the window and starts streaming key's effective capture
// configuration. Device I/O runs off the UI goroutine; events flow back
// through fyne.Do.
func (w *PreviewWindow) Show(key string) {
	hasPipe := w.currentPipe() != nil

	if w.key == key && hasPipe {
		w.win.RequestFocus()

		return
	}

	if hasPipe {
		w.restartFor(key)

		return
	}

	w.key = key
	w.win.Show()

	go w.start(key)
}

// restartFor replaces the pipeline with a fresh one for key (another device,
// or a retry of the same one). The old pipeline is detached at once and torn
// down in the background; start waits for it before reopening its device.
func (w *PreviewWindow) restartFor(key string) {
	oldKey := w.key

	w.mu.Lock()
	w.pipe = nil
	w.mu.Unlock()

	w.mgr.StopKeyAsync(oldKey)

	// The old device no longer streams: let the status monitor drop its
	// Previewing state now, not on its next cycle.
	if w.onStopped != nil {
		w.onStopped()
	}

	w.key = key
	w.setStarting()
	w.setImage(nil)

	go w.start(key)
}

// retryIfFailed restarts a preview that shows a failure. Never automatic.
func (w *PreviewWindow) retryIfFailed() {
	if w.failed {
		w.restartFor(w.key)
	}
}

// start resolves the effective capture config and starts the pipeline.
// Runs on its own goroutine (never the UI thread).
func (w *PreviewWindow) start(key string) {
	// A previous window for this device may still be releasing the stream
	// (closed moments ago): opening it now would report our own leftover as
	// "Device busy", and a format apply meanwhile finds nothing to suspend,
	// so the config is only read afterwards.
	w.mgr.WaitStopped(key)

	cfg, err := w.active(context.Background(), key)
	if err != nil {
		w.dispatch(func() { w.setFailure(err) })

		return
	}

	p, err := w.startPipeline(key, cfg)
	if err != nil {
		w.dispatch(func() { w.setFailure(err) })

		return
	}

	if p != nil {
		go w.consume(p)
	}
}

// startPipeline registers and starts the pipeline for key unless the window
// was closed in the meantime, in which case it returns (nil, nil) and no
// device I/O is started. Pipeline.Start only launches the stream lane, so
// holding mu across it is cheap.
func (w *PreviewWindow) startPipeline(key string, cfg domain.CaptureConfig) (*preview.Pipeline, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	select {
	case <-w.done:
		return nil, nil
	default:
	}

	p := w.mgr.PipelineFor(key)

	if err := p.Start(context.Background(), cfg); err != nil {
		return nil, err
	}

	w.pipe = p

	return p, nil
}

// currentPipe returns the running pipeline, or nil before start finished.
func (w *PreviewWindow) currentPipe() *preview.Pipeline {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.pipe
}

// setFailure renders a startup error.
func (w *PreviewWindow) setFailure(err error) {
	w.setOverlay(theme.ErrorIcon(), err.Error())
	w.offerRetry(true)
	w.statusDot.SetColor(theme.ColorNameError)
	w.statusState.SetText("Error")
	w.statusInfo.SetText(err.Error())
	w.statusInfo.Refresh()
}

// consume forwards pipeline events to the UI goroutine until the window is
// closed or the pipeline is stopped.
func (w *PreviewWindow) consume(p *preview.Pipeline) {
	events := p.Events()

	for {
		select {
		case <-w.done:

			return
		case ev, ok := <-events:
			if !ok {
				return
			}

			w.dispatchEvent(p, ev)

			if ev.State == preview.StateStopped {
				return
			}
		}
	}
}

func (w *PreviewWindow) dispatchEvent(p *preview.Pipeline, ev preview.Event) {
	w.dispatch(func() {
		// Events of a replaced pipeline may still be queued.
		if w.currentPipe() == p {
			w.applyEvent(ev)
		}
	})
}

// applyEvent updates all widgets from one pipeline event (UI goroutine).
func (w *PreviewWindow) applyEvent(ev preview.Event) {
	switch ev.State {
	case preview.StateStreaming:
		w.setImage(ev.Img)
		w.offerRetry(false)
		w.overlay.Hide()
		w.tickFPS()
		w.setStatus(ev)

	case preview.StateFrozen:
		if ev.Img != nil {
			w.setImage(ev.Img)
		}

		w.offerRetry(false)
		w.setOverlay(theme.SettingsIcon(), "Reconfiguring format…")
		w.setStatus(ev)
		w.resetFPS()

	case preview.StateUnsupported, preview.StateBusy, preview.StateError:
		icon := theme.WarningIcon()
		if ev.State == preview.StateError {
			icon = theme.ErrorIcon()
		}

		w.setOverlay(icon, ev.Detail)
		w.offerRetry(true)
		w.setStatus(ev)
		w.resetFPS()

	case preview.StateStopped:
		w.setStatus(ev)
		w.resetFPS()
	}
}

// setStatus renders the segmented state bar: dot color, state name and
// the details segment.
func (w *PreviewWindow) setStatus(ev preview.Event) {
	w.statusDot.SetColor(previewStateColor(ev))
	w.statusState.SetText(previewStateLabel(ev))
	w.statusInfo.SetText(previewDetails(ev, w.lastFPS, w.fpsKnown))
	w.statusInfo.Refresh()
}

// offerRetry shows or hides the manual restart.
func (w *PreviewWindow) offerRetry(failed bool) {
	w.failed = failed

	if failed {
		w.retryBtn.Show()
	} else {
		w.retryBtn.Hide()
	}

	w.pillCenter.Refresh()
}

// setStarting resets the window to the neutral starting state.
func (w *PreviewWindow) setStarting() {
	w.offerRetry(false)
	w.overlay.Hide()
	w.statusDot.SetColor(theme.ColorNameDisabled)
	w.statusState.SetText("Starting…")
	w.statusInfo.SetText("")
	w.statusInfo.Refresh()
}

// setOverlay configures and shows the status overlay. The CENTER container
// is refreshed explicitly: a child's min-size change never re-runs an
// ancestor's layout, so without this the capsule keeps the size it had
// around the empty label.
func (w *PreviewWindow) setOverlay(icon fyne.Resource, text string) {
	w.overIcon.SetResource(icon)
	w.overTxt.SetText(text)
	w.pillCenter.Refresh()
	w.overlay.Show()
}

// tickFPS accumulates rendered frames over a one-second window (UI
// goroutine only); the status line reports the measured rate.
func (w *PreviewWindow) tickFPS() {
	now := time.Now()

	if w.fpsStart.IsZero() {
		w.fpsStart = now
	}

	w.frames++

	if elapsed := now.Sub(w.fpsStart); elapsed >= time.Second {
		w.lastFPS = float64(w.frames) / elapsed.Seconds()
		w.fpsKnown = true

		w.frames = 0
		w.fpsStart = now
	}
}

func (w *PreviewWindow) resetFPS() {
	w.frames = 0
	w.fpsStart = time.Time{}
}

func (w *PreviewWindow) setImage(img image.Image) {
	w.image.Image = img
	w.image.Refresh()
}

// closeWindow is the window close intercept and the owner's way to close
// the window: stop the event consumer and tear the pipeline down
// asynchronously (the UI never waits on device teardown), then let the owner
// forget this window.
func (w *PreviewWindow) closeWindow() {
	w.shutdown()
	w.win.Close()

	if w.onClosed != nil {
		w.onClosed()
	}
}

// shutdown stops the consumer and the pipeline exactly once.
func (w *PreviewWindow) shutdown() {
	w.stopped.Do(func() {
		w.mu.Lock()
		close(w.done)
		w.mu.Unlock()

		// Detaches the pipeline now and releases the device in the
		// background; a window opened right after this one waits for the
		// release in start.
		w.mgr.StopKeyAsync(w.key)

		// The pipeline is out of the manager already, so the status
		// monitor drops Previewing on this nudge instead of its next cycle.
		if w.onStopped != nil {
			w.onStopped()
		}
	})
}

// previewStateLabel names the state truthfully.
func previewStateLabel(ev preview.Event) string {
	switch ev.State {
	case preview.StateStreaming:

		return "Previewing"
	case preview.StateFrozen:

		return "Frozen"
	case preview.StateBusy:

		return "Device busy"
	case preview.StateUnsupported:

		return "Unsupported"
	case preview.StateError:

		return "Error"
	default:

		return "Stopped"
	}
}

// previewStateColor maps a state to its indicator color.
func previewStateColor(ev preview.Event) fyne.ThemeColorName {
	switch ev.State {
	case preview.StateStreaming:

		return theme.ColorNameSuccess
	case preview.StateFrozen, preview.StateBusy:

		return theme.ColorNameWarning
	case preview.StateUnsupported, preview.StateError:

		return theme.ColorNameError
	default:

		return theme.ColorNameDisabled
	}
}

// previewDetails renders the secondary segment: layout + measured rate
// while streaming, the reconfigure note while frozen, the pipeline detail
// otherwise. fps values are the MEASURED render rate (no driver promise).
func previewDetails(ev preview.Event, fps float64, fpsKnown bool) string {
	switch ev.State {
	case preview.StateStreaming:
		s := fmt.Sprintf("%s · %d × %d", ev.Layout.FourCC, ev.Layout.Width, ev.Layout.Height)

		if fpsKnown {
			s += fmt.Sprintf(" · %.0f fps", fps)
		}

		return s
	case preview.StateFrozen:

		return "Reconfiguring format…"
	default:

		return ev.Detail
	}
}
