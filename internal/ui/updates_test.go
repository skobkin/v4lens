package ui

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"

	updates "github.com/skobkin/go4updates"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/buildinfo"
)

// stubUpdateChecker records lifecycle calls and serves a scripted CheckNow.
type stubUpdateChecker struct {
	mu       sync.Mutex
	running  bool
	started  int
	stopped  int
	checkNow func(context.Context) (updates.Result, error)
}

func (s *stubUpdateChecker) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.running
}

func (s *stubUpdateChecker) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.started++
	s.running = true
}

func (s *stubUpdateChecker) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.stopped++
	s.running = false
}

func (s *stubUpdateChecker) CheckNow(ctx context.Context) (updates.Result, error) {
	s.mu.Lock()
	check := s.checkNow
	s.mu.Unlock()

	if check == nil {
		return updates.Result{}, nil
	}

	return check(ctx)
}

func (s *stubUpdateChecker) counts() (started, stopped int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.started, s.stopped
}

// notifyRecorder counts desktop notifications instead of sending them.
type notifyRecorder struct {
	fyne.App

	notes []*fyne.Notification
}

func (n *notifyRecorder) SendNotification(note *fyne.Notification) {
	n.notes = append(n.notes, note)
}

// withVersion sets the build version for one test.
func withVersion(t *testing.T, version string) {
	t.Helper()

	original := buildinfo.Version
	buildinfo.Version = version

	t.Cleanup(func() { buildinfo.Version = original })
}

// newUpdateFixture is a main window with a stub update checker, a release
// build version and a recording notification sender.
func newUpdateFixture(t *testing.T) (*uiFixture, *stubUpdateChecker, *notifyRecorder) {
	t.Helper()

	withVersion(t, "0.1.0")

	f := newUIFixture(t)
	stub := &stubUpdateChecker{}
	rec := &notifyRecorder{App: f.window.fa}

	f.window.upd.checker = stub
	f.window.fa = rec

	return f, stub, rec
}

func availableResult(version string) updates.Result {
	return updates.Result{
		Status: updates.StatusUpdateAvailable,
		Latest: &updates.Release{Version: version},
	}
}

func hasOverlay(m *MainWindow) bool {
	return m.win.Canvas().Overlays().Top() != nil
}

// trayItem finds a tray entry by its label prefix.
func trayItem(t *testing.T, m *MainWindow, label string) *fyne.MenuItem {
	t.Helper()

	for _, it := range m.buildTrayMenu().Items {
		if it.Label == label {
			return it
		}
	}

	t.Fatalf("tray item %q missing", label)

	return nil
}

func TestStartUpdateChecksGuards(t *testing.T) {
	tests := []struct {
		name       string
		version    string
		configured bool
		wantStarts int
	}{
		{name: "release build and enabled", version: "0.1.0", configured: true, wantStarts: 1},
		{name: "disabled by preference", version: "0.1.0", configured: false, wantStarts: 0},
		{name: "development build never checks", version: buildinfo.DevVersion, configured: true, wantStarts: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, stub, _ := newUpdateFixture(t)
			withVersion(t, tc.version)

			var buf bytes.Buffer

			f.window.log = slog.New(slog.NewTextHandler(&buf, nil))

			prefs := f.app.Prefs()
			prefs.CheckUpdates = tc.configured

			if err := f.app.UpdatePrefs(prefs); err != nil {
				t.Fatal(err)
			}

			f.window.startUpdateChecks()

			if started, _ := stub.counts(); started != tc.wantStarts {
				t.Fatalf("starts = %d, want %d", started, tc.wantStarts)
			}

			// The skipped paths must say so at info level.
			if tc.wantStarts == 0 && !bytes.Contains(buf.Bytes(), []byte("automatic update checks disabled")) {
				t.Fatalf("log = %q, want the disabled notice", buf.String())
			}
		})
	}
}

func TestApplyUpdateCheckSetting(t *testing.T) {
	tests := []struct {
		name       string
		version    string
		enabled    bool
		running    bool
		wantStarts int
		wantStops  int
	}{
		{name: "enable from stopped", version: "0.1.0", enabled: true, wantStarts: 1},
		{name: "disable from running", version: "0.1.0", running: true, wantStops: 1},
		{name: "enable while running is a no-op", version: "0.1.0", enabled: true, running: true},
		{name: "disable while stopped is a no-op", version: "0.1.0"},
		{name: "development build never toggles", version: buildinfo.DevVersion, enabled: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, stub, _ := newUpdateFixture(t)
			withVersion(t, tc.version)

			stub.running = tc.running

			f.window.applyUpdateCheckSetting(tc.enabled)

			started, stopped := stub.counts()
			if started != tc.wantStarts || stopped != tc.wantStops {
				t.Fatalf("starts = %d (want %d), stops = %d (want %d)",
					started, tc.wantStarts, stopped, tc.wantStops)
			}
		})
	}
}

func TestPrefsChangedAppliesUpdateCheckSetting(t *testing.T) {
	f, stub, _ := newUpdateFixture(t)

	prefs := f.app.Prefs()
	prefs.CheckUpdates = true

	f.window.onEvent(app.PrefsChanged{Prefs: prefs})

	if started, _ := stub.counts(); started != 1 {
		t.Fatalf("starts = %d, want 1 after the preference was enabled", started)
	}

	prefs.CheckUpdates = false

	f.window.onEvent(app.PrefsChanged{Prefs: prefs})

	if _, stopped := stub.counts(); stopped != 1 {
		t.Fatalf("stops = %d, want 1 after the preference was disabled", stopped)
	}
}

// Until the startup cleanup is over a preference change must not start
// checks: finishStartup does it, following the saved preference.
func TestApplyUpdateCheckSettingWaitsForCleanup(t *testing.T) {
	f, stub, _ := newUpdateFixture(t)
	f.window.upd.ready = make(chan struct{})

	f.window.applyUpdateCheckSetting(true)

	if started, _ := stub.counts(); started != 0 {
		t.Fatalf("starts = %d, want 0 before the cleanup finished", started)
	}
}

// A hidden window is never forced open: one notification, the tray item
// announces the version, and no dialog is shown.
func TestAutoUpdateWhileHiddenNotifiesOnce(t *testing.T) {
	f, _, rec := newUpdateFixture(t)
	m := f.window

	m.onClose()

	if !m.windowHidden {
		t.Fatal("onClose must mark the window hidden")
	}

	m.onAutoUpdateAvailable(availableResult("0.2.0"))

	if len(rec.notes) != 1 {
		t.Fatalf("notifications = %d, want exactly 1", len(rec.notes))
	}

	if got := rec.notes[0].Content; got != "Version 0.2.0 is available" {
		t.Fatalf("notification content = %q", got)
	}

	if hasOverlay(m) {
		t.Fatal("no dialog may open on a hidden window")
	}

	if !m.windowHidden {
		t.Fatal("an automatic result must not reveal the window")
	}

	item := trayItem(t, m, "Update available: 0.2.0…")
	if item.Action == nil || item.Disabled {
		t.Fatal("announced update item must be an enabled action")
	}

	// Opening the announced update reveals the window, shows the dialog and
	// reverts the tray item.
	item.Action()

	if m.windowHidden || !hasOverlay(m) {
		t.Fatalf("windowHidden = %v, overlay = %v; want a visible window with a dialog", m.windowHidden, hasOverlay(m))
	}

	if m.upd.pending != nil {
		t.Fatal("pending update must be cleared once the dialog opened")
	}

	trayItem(t, m, "Check for updates…")
}

func TestAutoUpdateWhileVisibleOpensDialog(t *testing.T) {
	f, _, rec := newUpdateFixture(t)
	m := f.window

	m.Show()
	m.onAutoUpdateAvailable(availableResult("0.2.0"))

	if !hasOverlay(m) {
		t.Fatal("expected the release dialog on a visible window")
	}

	if len(rec.notes) != 0 {
		t.Fatalf("notifications = %d, want none for a visible window", len(rec.notes))
	}

	if m.upd.pending != nil {
		t.Fatal("nothing may be left pending after the dialog opened")
	}
}

// --background keeps the window hidden until activation reveals it.
func TestWindowHiddenTracksVisibility(t *testing.T) {
	f, _, _ := newUpdateFixture(t)
	m := f.window

	m.windowHidden = true
	m.showMainWindow()

	if m.windowHidden {
		t.Fatal("showMainWindow must clear windowHidden")
	}

	m.onClose()

	if !m.windowHidden {
		t.Fatal("onClose must set windowHidden")
	}

	m.Show()

	if m.windowHidden {
		t.Fatal("Show must clear windowHidden")
	}
}

func TestManualCheckRevealsHiddenWindowAndShowsDialog(t *testing.T) {
	f, stub, _ := newUpdateFixture(t)
	m := f.window

	stub.checkNow = func(context.Context) (updates.Result, error) {
		return updates.Result{Status: updates.StatusUpToDate}, nil
	}

	q := dispatchQueue(make(chan func()))
	m.Dispatch = q.dispatch
	m.windowHidden = true

	m.checkForUpdates()
	q.expect() // result, back on the UI goroutine

	if m.windowHidden || !hasOverlay(m) {
		t.Fatalf("windowHidden = %v, overlay = %v; want the window revealed with the result", m.windowHidden, hasOverlay(m))
	}

	if m.upd.checking.Load() {
		t.Fatal("busy flag must clear after the check")
	}
}

func TestManualCheckErrorIsShown(t *testing.T) {
	f, stub, _ := newUpdateFixture(t)
	m := f.window

	stub.checkNow = func(context.Context) (updates.Result, error) {
		return updates.Result{}, errors.New("boom")
	}

	q := dispatchQueue(make(chan func()))
	m.Dispatch = q.dispatch

	m.checkForUpdates()
	q.expect()

	if !hasOverlay(m) {
		t.Fatal("expected an error dialog")
	}
}

func TestManualCheckWithoutCheckerShowsError(t *testing.T) {
	f, _, _ := newUpdateFixture(t)
	m := f.window

	m.upd.checker = nil
	m.windowHidden = true

	m.checkForUpdates()

	if m.windowHidden || !hasOverlay(m) {
		t.Fatal("expected the window revealed with an unavailable error")
	}
}

// A second manual check while one is in flight is a no-op, and the tray
// item is disabled meanwhile.
func TestManualCheckBusyGuard(t *testing.T) {
	f, stub, _ := newUpdateFixture(t)
	m := f.window

	release := make(chan struct{})

	var checks atomic.Int64

	stub.checkNow = func(context.Context) (updates.Result, error) {
		checks.Add(1)
		<-release

		return updates.Result{Status: updates.StatusUpToDate}, nil
	}

	q := dispatchQueue(make(chan func()))
	m.Dispatch = q.dispatch

	m.checkForUpdates()

	if !trayItem(t, m, "Check for updates…").Disabled {
		t.Fatal("tray item must be disabled while a check is in flight")
	}

	m.checkForUpdates() // busy: ignored

	close(release)
	q.expect()

	if got := checks.Load(); got != 1 {
		t.Fatalf("CheckNow calls = %d, want 1", got)
	}

	if trayItem(t, m, "Check for updates…").Disabled {
		t.Fatal("tray item must be enabled again after the check")
	}
}

func TestManualCheckWaitsForStartupCleanup(t *testing.T) {
	f, stub, _ := newUpdateFixture(t)
	m := f.window

	checked := make(chan struct{})

	stub.checkNow = func(context.Context) (updates.Result, error) {
		close(checked)

		return updates.Result{Status: updates.StatusUpToDate}, nil
	}

	q := dispatchQueue(make(chan func()))
	m.Dispatch = q.dispatch
	m.upd.ready = make(chan struct{})

	m.checkForUpdates()

	select {
	case <-checked:
		t.Fatal("the check ran before the startup cleanup finished")
	case <-time.After(50 * time.Millisecond):
	}

	close(m.upd.ready)

	select {
	case <-checked:
	case <-time.After(5 * time.Second):
		t.Fatal("the check did not run after the cleanup finished")
	}

	q.expect()
}

func TestPreferencesWindowCheckUpdates(t *testing.T) {
	f, _, _ := newUpdateFixture(t)

	prefs := f.app.Prefs()
	prefs.CheckUpdates = true

	if err := f.app.UpdatePrefs(prefs); err != nil {
		t.Fatal(err)
	}

	p := NewPreferencesWindow(f.window.fa, f.app)

	if !p.checkUpdates.Checked {
		t.Fatal("the check must be seeded from the preference")
	}

	p.checkUpdates.SetChecked(false)
	p.apply()

	if f.app.Prefs().CheckUpdates {
		t.Fatal("the preference must be saved from the check")
	}
}

func TestUpdateChecksEnabled(t *testing.T) {
	if !updateChecksEnabled(true, "0.1.0") {
		t.Fatal("expected enabled checks for a release build")
	}

	if updateChecksEnabled(true, buildinfo.DevVersion) {
		t.Fatal("expected dev builds to disable automatic checks")
	}

	if updateChecksEnabled(false, "0.1.0") {
		t.Fatal("expected the preference to disable automatic checks")
	}
}

// Update work finishing after the shutdown began must not touch the UI: once
// the event loop has ended Fyne runs dispatched functions inline.
func TestUpdateWorkIsDroppedAfterShutdown(t *testing.T) {
	f, stub, rec := newUpdateFixture(t)
	m := f.window

	m.upd.lifetime, m.upd.stop = context.WithCancel(context.Background())
	m.onClose()

	m.stopUpdateWork()

	if m.updateContext().Err() == nil {
		t.Fatal("stopUpdateWork must cancel the context of manual checks")
	}

	m.onAutoUpdateAvailable(availableResult("0.2.0"))
	m.dispatchUpdate(m.startUpdateChecks)

	if len(rec.notes) != 0 || m.upd.pending != nil {
		t.Fatalf("notifications = %d, pending = %v; want the automatic result dropped", len(rec.notes), m.upd.pending)
	}

	if started, _ := stub.counts(); started != 0 {
		t.Fatalf("checks started after shutdown = %d, want 0", started)
	}
}
