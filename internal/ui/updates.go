package ui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"

	updates "github.com/skobkin/go4updates"
	"github.com/skobkin/go4updates/releasefmt"
	fyneupdate "github.com/skobkin/go4updates/ui/fyne/update"

	"git.skobk.in/skobkin/v4lens/internal/buildinfo"
	appupdates "git.skobk.in/skobkin/v4lens/internal/updates"
)

// updateChecker is the seam between the UI and the update manager; the
// production implementation is *appupdates.Manager and tests substitute a
// stub.
type updateChecker interface {
	Running() bool
	Start()
	Stop()
	CheckNow(ctx context.Context) (updates.Result, error)
}

// newUpdateChecker builds the production update manager; kept as a variable
// so tests can stub construction without a Forgejo server.
var newUpdateChecker = func(logger *slog.Logger, onAvailable func(updates.Result)) (updateChecker, error) {
	return appupdates.New(appupdates.Options{
		CurrentVersion:    buildinfo.Version,
		Logger:            logger,
		OnUpdateAvailable: onAvailable,
	})
}

// updateState is the update-check and self-update state of the main
// window. Fields marked "UI goroutine" are touched only from the dispatch
// goroutine; the atomics and channels are safe from any goroutine.
type updateState struct {
	checker updateChecker

	// checking is set while a manual check is in flight (busy guard and
	// the disabled tray item).
	checking atomic.Bool

	// pending is the update announced while the window was hidden and not
	// shown in a dialog yet (UI goroutine).
	pending *updates.Result

	// selfUpdate configures the Update action of the release dialog.
	selfUpdate fyneupdate.SelfUpdate
	// guard serializes installs and blocks exiting mid-install; nil when
	// the build has no self-update.
	guard *installGuard
	// cleanup retires the version replaced by an earlier update.
	cleanup func(context.Context) error
	// ready is closed once the startup cleanup is over; nil means no
	// cleanup is pending.
	ready chan struct{}

	// lifetime bounds manual checks to the application's life; stop cancels
	// it. nil (tests that skip setup) means unbounded.
	lifetime context.Context
	stop     context.CancelFunc
	// quitting is set once the application shuts down: update work that
	// finishes afterwards must not touch the UI, as Fyne runs fyne.Do
	// functions inline on the calling goroutine once the loop has ended.
	quitting atomic.Bool

	// executable is the resolved path of the running binary; empty means
	// no restart can be offered.
	executable string
	// restartRequested is set when the user chose Restart in the dialog.
	restartRequested atomic.Bool
}

// setupUpdateChecker creates the update manager. A nil checker is valid:
// every entry point degrades to a diagnostic dialog or a log line.
func (m *MainWindow) setupUpdateChecker() {
	m.upd.lifetime, m.upd.stop = context.WithCancel(context.Background())

	checker, err := newUpdateChecker(m.log.With("component", "updates"), m.onAutoUpdateAvailable)
	if err != nil {
		m.log.Warn("initialize update checker", "err", err)

		return
	}

	m.upd.checker = checker
}

// startUpdateChecks enables periodic checks per preferences; development
// builds and a disabled preference skip them. Manual checks remain
// available either way. Runs on the UI goroutine.
func (m *MainWindow) startUpdateChecks() {
	if m.upd.checker == nil {
		return
	}

	enabled := m.app.Prefs().CheckUpdates

	if !updateChecksEnabled(enabled, buildinfo.Version) {
		// Info, not debug: at the default level this is the only evidence
		// that update checking exists, and it explains the silence on dev
		// builds and user-disabled preferences alike.
		m.log.Info("automatic update checks disabled",
			"version", buildinfo.Version, "configured", enabled)

		return
	}

	m.upd.checker.Start()
}

// updateChecksEnabled reports whether automatic checks should run for this
// preference and build: never on development builds, otherwise per
// preference.
func updateChecksEnabled(configured bool, version string) bool {
	if version == buildinfo.DevVersion {
		return false
	}

	return configured
}

// applyUpdateCheckSetting stops or (re)starts periodic checks after a
// preferences save. Runs on the UI goroutine.
func (m *MainWindow) applyUpdateCheckSetting(enabled bool) {
	if m.upd.checker == nil || buildinfo.Version == buildinfo.DevVersion {
		return
	}

	// Until the startup cleanup is over, finishStartup is yet to start the
	// checks, following the saved preference.
	if !m.selfUpdateSettled() {
		return
	}

	if enabled == m.upd.checker.Running() {
		return
	}

	if enabled {
		// Start performs an immediate first check; the manager suppresses
		// a repeated prompt for an already-announced version.
		m.upd.checker.Start()

		return
	}

	m.upd.checker.Stop()
}

// onAutoUpdateAvailable bridges from a Manager goroutine to the UI
// goroutine. It only enqueues and never blocks the manager.
func (m *MainWindow) onAutoUpdateAvailable(result updates.Result) {
	m.dispatchUpdate(func() { m.presentAutoUpdate(result) })
}

// dispatchUpdate is dispatch for update work: the function is dropped when
// the application is already shutting down.
func (m *MainWindow) dispatchUpdate(fn func()) {
	m.dispatch(func() {
		if m.upd.quitting.Load() {
			return
		}

		fn()
	})
}

// stopUpdateWork marks the shutdown and cancels in-flight manual checks.
// Safe to call more than once.
func (m *MainWindow) stopUpdateWork() {
	m.upd.quitting.Store(true)

	if m.upd.stop != nil {
		m.upd.stop()
	}
}

// updateContext is the context of manual checks.
func (m *MainWindow) updateContext() context.Context {
	if m.upd.lifetime == nil {
		return context.Background()
	}

	return m.upd.lifetime
}

// presentAutoUpdate surfaces an automatic result; the manager already
// deduplicated, so this runs at most once per version. A visible window
// gets the release dialog directly. A hidden one is never forced open: one
// desktop notification is sent and the tray item announces the version.
func (m *MainWindow) presentAutoUpdate(result updates.Result) {
	if !m.windowHidden {
		m.showUpdateDialog(result)

		return
	}

	m.upd.pending = &result

	m.fa.SendNotification(fyne.NewNotification(
		buildinfo.AppName,
		"Version "+latestVersion(result)+" is available",
	))
	m.rebuildTray()
}

// latestVersion is the version of the newest release in the result.
func latestVersion(result updates.Result) string {
	if result.Latest == nil {
		return "unknown"
	}

	return result.Latest.Version
}

// onUpdateItem is the shared action of the tray and overflow entries: it
// opens the dialog of an announced update, or runs a manual check.
func (m *MainWindow) onUpdateItem() {
	if m.upd.pending != nil {
		result := *m.upd.pending

		m.revealMainWindowIfHidden()
		m.showUpdateDialog(result)

		return
	}

	m.checkForUpdates()
}

// checkForUpdates runs one manual update check and presents the outcome.
// Runs on the UI goroutine; the network round-trip happens in a goroutine.
func (m *MainWindow) checkForUpdates() {
	if m.upd.checker == nil {
		m.revealMainWindowIfHidden()
		dialog.ShowError(errors.New("update checking is unavailable"), m.win)

		return
	}

	if !m.upd.checking.CompareAndSwap(false, true) {
		return
	}

	m.rebuildTray()

	go func() {
		m.waitSelfUpdate()

		result, err := m.upd.checker.CheckNow(m.updateContext())

		m.dispatchUpdate(func() {
			m.upd.checking.Store(false)
			m.rebuildTray()
			m.presentManualCheckResult(result, err)
		})
	}()
}

// presentManualCheckResult shows the manual-check outcome: unlike the
// automatic path, every result is surfaced, including failures, because
// the user explicitly asked.
func (m *MainWindow) presentManualCheckResult(result updates.Result, err error) {
	m.revealMainWindowIfHidden()

	if err != nil {
		m.log.Warn("manual update check failed", "err", err)
		dialog.ShowError(fmt.Errorf("check for updates failed:\n%w", err), m.win)

		return
	}

	m.showUpdateDialog(result)
}

// revealMainWindowIfHidden makes the main window visible before a dialog
// is attached to it: a dialog on a hidden (tray-only) window is invisible.
func (m *MainWindow) revealMainWindowIfHidden() {
	if m.windowHidden {
		m.showMainWindow()
	}
}

// showUpdateDialog renders the go4updates release dialog for the result.
// Opening it settles any announced update, so the tray item reverts to the
// plain action. Must run on the UI goroutine.
func (m *MainWindow) showUpdateDialog(result updates.Result) {
	if m.upd.pending != nil {
		m.upd.pending = nil
		m.rebuildTray()
	}

	fyneupdate.ShowDialog(m.win, result, fyneupdate.Options{
		Format: releasefmt.Options{
			// The linker requires an absolute repository URL; the feed's
			// value is derived from the configured server.
			Linker:         releasefmt.ForgejoLinker(result.Feed.RepositoryURL),
			ShortCommitSHA: true,
		},
		// Markdown options stay zero: remote release-note images are not
		// fetched.
		SelfUpdate: m.upd.selfUpdate,
	})
}

// updateItemLabel is the tray/overflow label of the update entry.
func (m *MainWindow) updateItemLabel() string {
	if m.upd.pending != nil {
		return "Update available: " + latestVersion(*m.upd.pending) + "…"
	}

	return "Check for updates…"
}
