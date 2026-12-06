package ui

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2/dialog"

	updates "github.com/skobkin/go4updates"
	fyneupdate "github.com/skobkin/go4updates/ui/fyne/update"
)

const (
	// cleanupAttempts and cleanupRetryDelay cover a just-restarted
	// application: the previous process may still be exiting while the
	// backup of the replaced executable is being retired.
	cleanupAttempts   = 5
	cleanupRetryDelay = 2 * time.Second
)

// installGuard lets one update run at a time, as several update dialogs
// can be open, offers nothing more once one is installed, and keeps the
// application from exiting halfway through replacing its executable.
type installGuard struct {
	fyneupdate.Updater

	installing atomic.Bool
	installed  atomic.Bool

	mu sync.Mutex
	// cancel stops the running Apply and done is closed once it returns;
	// both are nil while none runs.
	cancel context.CancelFunc
	done   chan struct{}
	// closed is set once the application is shutting down.
	closed bool
}

// Check implements fyneupdate.Updater.
func (g *installGuard) Check(ctx context.Context, result updates.Result) (string, error) {
	if g.installed.Load() {
		// The library would only find the backup and advise recovery.
		return "", errUpdateInstalled()
	}

	return g.Updater.Check(ctx, result)
}

// Apply implements fyneupdate.Updater.
func (g *installGuard) Apply(
	ctx context.Context, result updates.Result, onProgress func(fyneupdate.Progress),
) (fyneupdate.Applied, error) {
	ctx, finish, err := g.begin(ctx)
	if err != nil {
		return fyneupdate.Applied{}, err
	}

	defer finish()

	applied, err := g.Updater.Apply(ctx, result, func(p fyneupdate.Progress) {
		if p.Stage == fyneupdate.StageInstalling {
			g.markInstalling()
		}

		if onProgress != nil {
			onProgress(p)
		}
	})
	if err == nil {
		g.installed.Store(true)
	}

	return applied, err
}

// begin claims the single Apply slot. The returned function releases it.
func (g *installGuard) begin(ctx context.Context) (context.Context, func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	switch {
	case g.closed:
		return nil, nil, context.Canceled
	case g.installed.Load():
		return nil, nil, errUpdateInstalled()
	case g.done != nil:
		return nil, nil, &fyneupdate.Error{
			Summary:   "Another update attempt is still running; try again in a moment",
			Retryable: true,
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	g.cancel, g.done = cancel, done

	return ctx, func() {
		cancel()

		g.mu.Lock()
		defer g.mu.Unlock()

		g.installing.Store(false)

		g.cancel, g.done = nil, nil

		close(done)
	}, nil
}

// markInstalling records that the executable is about to be replaced.
// During a shutdown the run is already canceled, which the installer
// honors.
func (g *installGuard) markInstalling() {
	g.mu.Lock()
	defer g.mu.Unlock()

	if !g.closed {
		g.installing.Store(true)
	}
}

// shutdown cancels an update that is not installing yet, waits for the
// running one to return, and refuses later ones.
func (g *installGuard) shutdown() {
	g.mu.Lock()
	g.closed = true

	if g.cancel != nil && !g.installing.Load() {
		g.cancel()
	}

	done := g.done
	g.mu.Unlock()

	if done != nil {
		<-done
	}
}

func errUpdateInstalled() error {
	return &fyneupdate.Error{Summary: "An update is already installed; restart the application to use it"}
}

// setupSelfUpdate builds the dialog's self-update options for this build.
// Failures leave the update action disabled and never stop startup.
func (m *MainWindow) setupSelfUpdate(executable string) {
	selfUpdate, cleanup, err := newSelfUpdate(executable)
	if err != nil {
		m.log.Warn("set up self-update", "err", err)
	}

	m.upd.executable = executable

	if selfUpdate.Updater != nil {
		m.upd.guard = &installGuard{Updater: selfUpdate.Updater}
		selfUpdate.Updater = m.upd.guard
		selfUpdate.OnApplied = func(applied fyneupdate.Applied, err error) {
			logUpdateOutcome(m.log, applied, err)
		}

		if executable != "" {
			selfUpdate.Restart = m.requestRestart
		}
	}

	m.upd.selfUpdate = selfUpdate
	m.upd.cleanup = cleanup
	m.upd.ready = make(chan struct{})
}

// finishStartup retires the version replaced by an earlier update and then
// starts periodic checks. No update may be offered before the cleanup is
// over, as it retires whatever backup it finds. Runs outside the UI
// goroutine.
func (m *MainWindow) finishStartup(ctx context.Context, retryDelay time.Duration) {
	if m.upd.cleanup != nil {
		err := retryCleanup(ctx, m.upd.cleanup, cleanupAttempts, retryDelay)
		if err != nil && ctx.Err() == nil {
			m.log.Warn("clean up after an earlier update", "err", err)
		}
	}

	if m.upd.ready != nil {
		close(m.upd.ready)
	}

	if ctx.Err() != nil {
		return
	}

	m.dispatchUpdate(m.startUpdateChecks)
}

// retryCleanup runs cleanup until it succeeds, attempts run out, or ctx
// ends.
func retryCleanup(
	ctx context.Context, cleanup func(context.Context) error, attempts int, delay time.Duration,
) error {
	var err error

	for attempt := 1; ; attempt++ {
		if err = cleanup(ctx); err == nil || attempt >= attempts {
			return err
		}

		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(delay):
		}
	}
}

// selfUpdateSettled reports whether the startup cleanup is over.
func (m *MainWindow) selfUpdateSettled() bool {
	if m.upd.ready == nil {
		return true
	}

	select {
	case <-m.upd.ready:
		return true
	default:
		return false
	}
}

// waitSelfUpdate blocks until the startup cleanup is over.
func (m *MainWindow) waitSelfUpdate() {
	if m.upd.ready != nil {
		<-m.upd.ready
	}
}

func logUpdateOutcome(logger *slog.Logger, applied fyneupdate.Applied, err error) {
	// A canceled run that may have changed the executable is still a
	// failure.
	if errors.Is(err, context.Canceled) && applied.Path == "" {
		logger.Info("self-update canceled")

		return
	}

	if err != nil {
		// The paths are set only when the executable may have changed.
		logger.Warn("self-update failed", "err", err, "path", applied.Path, "backup", applied.Backup)

		return
	}

	logger.Info("update installed", "version", applied.Version, "path", applied.Path, "backup", applied.Backup)
}

// requestRestart quits and has the caller of Run start the new version
// once the single-instance lock is released; starting it here would only
// find this instance still running. Runs on the UI goroutine.
func (m *MainWindow) requestRestart() error {
	if m.installing() {
		return errors.New("an update is still being installed")
	}

	m.upd.restartRequested.Store(true)
	m.quit()

	return nil
}

func (m *MainWindow) installing() bool {
	return m.upd.guard != nil && m.upd.guard.installing.Load()
}

// refuseWhileInstalling reports whether an update is being installed,
// telling the user why the application stays open.
func (m *MainWindow) refuseWhileInstalling() bool {
	if !m.installing() {
		return false
	}

	m.showMainWindow()
	dialog.ShowInformation("Update in progress",
		"An update is being installed. Quit once it has finished.", m.win)

	return true
}

// shutdownSelfUpdate stops accepting updates and waits for a running one.
func (m *MainWindow) shutdownSelfUpdate() {
	if m.upd.guard != nil {
		m.upd.guard.shutdown()
	}
}
