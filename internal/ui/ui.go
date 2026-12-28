package ui

import (
	"context"
	"log/slog"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/buildinfo"
	"git.skobk.in/skobkin/v4lens/internal/platform"
	"git.skobk.in/skobkin/v4lens/internal/preview"
	"git.skobk.in/skobkin/v4lens/internal/resources"
)

// appID is the single application identity: the Wayland app_id hint and
// the D-Bus notification/tray identity.
const appID = "in.skobk.in.v4lens"

// Run builds the Fyne application, wires the main window to the app event
// bus, attaches the preview manager (which also serves as the apply
// engine's StreamOwner), installs the tray and blocks until the app
// quits. The application layer is started here (after the window's bus
// subscription exists, so the initial discovery events are seen) — with
// background=true the main window stays hidden (tray-only start,
// `--background`); activation reveals it.
//
// executable is the resolved path of the running binary, used by the
// self-update (an empty path offers no restart after an update). The
// result reports whether the user chose Restart after an installed update:
// the caller must start the new binary only after releasing the
// single-instance lock.
func Run(
	a *app.App, previews *preview.Manager, dirs platform.Dirs, background bool, executable string, log *slog.Logger,
	setLogLevel func(name string) bool,
) (restart bool) {
	// Nothing injects the metadata from outside the binary — the identity
	// and version come from buildinfo, so they are set here, before app
	// creation; without it Fyne reports placeholder metadata ("0.0.1").
	fyneapp.SetMetadata(fyne.AppMetadata{
		ID:         appID,
		Name:       buildinfo.AppName,
		Version:    buildinfo.Version,
		Migrations: map[string]bool{"fyneDo": true},
	})

	// Stable application identity: the Wayland app_id hint and D-Bus
	// notification/tray identity instead of Fyne's per-launch
	// "missing-id-<timestamp>".
	fa := fyneapp.NewWithID(appID)

	// V4Lens colors for both variants; the variant itself (dark/light)
	// follows the system color scheme and live-updates from the desktop.
	fa.Settings().SetTheme(newTheme())

	// App mark: the driver falls back to it for window title bars and the
	// system tray icon.
	fa.SetIcon(resources.CameraIcon)

	m := NewMainWindow(fa, a, dirs, log)
	m.setLogLevel = setLogLevel

	if previews != nil {
		m.SetPreviewManager(previews)
	}

	if !background {
		m.Show()
	}

	finishStartup := m.setupUpdates(executable)

	m.Start()

	// Tray mark reflecting the aggregate device state (D019): state-colored
	// static variants, or the neutral mark in the active variant's
	// foreground color so it stays visible on light and dark panels alike.
	// Re-applied when the desktop color scheme flips (the listener fires
	// off the main thread, so it goes through the dispatcher).
	m.applyTrayIcon()
	fa.Settings().AddListener(func(fyne.Settings) { m.dispatch(m.applyTrayIcon) })

	// Start discovery only after the bus subscription above: the initial
	// scan publishes its events immediately.
	a.Start()

	// A running event loop is the sign of a healthy start that retiring the
	// version replaced by an earlier update waits for; it blocks, so it gets
	// its own goroutine, canceled when the application exits. No update
	// check starts or runs before it is over.
	startupCtx, cancelStartup := context.WithCancel(context.Background())
	defer cancelStartup()

	fa.Lifecycle().SetOnStarted(func() { go finishStartup(startupCtx) })

	fa.Run()

	cancelStartup()
	m.stopUpdateWork()

	// Not every way to quit passes the quit guard (termination signals do
	// not), so an update in progress is also waited for here.
	m.shutdownSelfUpdate()

	if m.upd.checker != nil {
		m.upd.checker.Stop()
	}

	// fa.Run returned (app quit); the close interceptor already stopped
	// the app layer and the preview pipelines.
	log.Info("ui exited")

	return m.upd.restartRequested.Load()
}
