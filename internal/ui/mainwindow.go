package ui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/buildinfo"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/platform"
	"git.skobk.in/skobkin/v4lens/internal/preview"
	"git.skobk.in/skobkin/v4lens/internal/profile"
	"git.skobk.in/skobkin/v4lens/internal/resources"
	"git.skobk.in/skobkin/v4lens/internal/ui/viewmodel"
)

// MainWindow is the main application shell: context bar (Camera group —
// device select + status dot + state text; Profile group — profile select
// + default marker; Save/Preview/overflow on the right), the four tabs
// (PTZ / Image / Advanced / Format) and the state footer. Image sits
// directly next to Advanced so related tuning groups (white balance) are
// one tab away. All bus events reach the widgets through dispatched
// functions — device I/O never runs inside Fyne callbacks.
type MainWindow struct {
	fa  fyne.App
	app *app.App
	log *slog.Logger
	win fyne.Window

	// Dispatch defaults to fyne.Do; tests inject a synchronous runner.
	Dispatch func(fn func())

	deviceSel   *widget.Select
	statusDot   *statusDot
	statusText  *widget.Label
	profileSel  *widget.Select
	defaultMark *fyne.Container
	saveBtn     *widget.Button
	previewBtn  *widget.Button
	moreBtn     *widget.Button

	tabs   *container.AppTabs
	imageP *ControlPanel
	ptzP   *ControlPanel
	advP   *ControlPanel
	format *FormatTab

	// Footer state bar (spec §7): profile context on the left, the
	// actionable message or the resting dirty warning on the right.
	footerBar    *fyne.Container
	profileStar  *widget.Icon
	profileTitle *widget.Label
	profileState *widget.Label
	warnIcon     *widget.Icon
	footerMsg    *widget.Label

	actions  *profileActions
	prefsWin *PreferencesWindow
	unsub    func()

	preview    *preview.Manager
	previewWin *PreviewWindow

	tray desktop.App

	// lastTrayIcon is the mark applyTrayIcon last published (UI-goroutine
	// only) — identical marks are not re-sent to the panel.
	lastTrayIcon fyne.Resource

	dirs       platform.Dirs
	background bool // started with --background (main window hidden)

	// windowHidden is true while the main window is hidden (UI goroutine
	// only): set by onClose and a --background start, cleared whenever the
	// window is shown. Unlike background it is never cleared by anything
	// but an actual show, so it tells hidden-window presentation (update
	// notifications) from visible-window presentation (dialogs).
	windowHidden bool

	// upd is the update-check and self-update state (D020).
	upd updateState

	// files runs file work off the UI goroutine; tests run it in place.
	files func(job func())

	// UI state lives only on the dispatch/UI goroutine — no locks.
	devices     []app.DeviceView
	labels      []string
	selected    string
	profileName string
	lib         profileLibrary
	// traySig describes the tray menu last published.
	traySig   string
	snap      *app.ControlsSnapshot
	fmtSnap   *app.FormatSnapshot
	coalescer *viewmodel.Coalescer
	// connected is the selected device's presence at the last update.
	connected bool
	// ctrlErr and fmtErr are why the parts of the selected device's snapshot
	// could not be read.
	ctrlErr, fmtErr error
	lastMsg         string
}

// NewMainWindow builds the window (not yet subscribed to events). dirs
// feeds the tray's autostart integration.
func NewMainWindow(fa fyne.App, a *app.App, dirs platform.Dirs, log *slog.Logger) *MainWindow {
	// The window title leads with the build version so release builds are
	// identifiable at a glance ("V4Lens 0.1.0"; development builds read
	// "V4Lens dev").
	windowTitle := buildinfo.AppName + " " + buildinfo.Version
	m := &MainWindow{fa: fa, app: a, dirs: dirs, log: log, win: fa.NewWindow(windowTitle)}
	m.files = new(fileQueue).add

	m.statusDot = newStatusDot()
	m.statusText = widget.NewLabel("")

	m.deviceSel = widget.NewSelect(nil, m.onDeviceSelected)
	m.deviceSel.PlaceHolder = "No device"

	m.profileSel = widget.NewSelect(nil, m.onProfileSelected)
	m.profileSel.PlaceHolder = "No profile selected"

	// The star lights up only while the selected profile is the device's
	// default; the option list itself stays plain.
	m.defaultMark = container.NewHBox(
		widget.NewIcon(theme.NewWarningThemedResource(resources.StarIcon)),
		widget.NewLabel("Default"),
	)
	m.defaultMark.Hide()

	m.saveBtn = widget.NewButtonWithIcon("Save", theme.DocumentSaveIcon(), nil)
	m.saveBtn.Importance = widget.HighImportance

	m.previewBtn = widget.NewButtonWithIcon("Preview", theme.MediaPlayIcon(), nil)

	// The preview window arrives with the streaming integration.
	m.previewBtn.Disable()
	m.previewBtn.SetText("Preview (soon)")

	m.moreBtn = widget.NewButtonWithIcon("", theme.MoreVerticalIcon(), m.showOverflow)

	m.imageP = NewControlPanel(Hooks{})
	m.ptzP = NewControlPanel(Hooks{})
	m.advP = NewControlPanel(Hooks{})

	m.format = NewFormatTab(m.win)

	for _, p := range m.panels() {
		p.canvas = m.win.Canvas()
	}

	m.tabs = container.NewAppTabs(
		container.NewTabItemWithIcon("PTZ", theme.NewThemedResource(resources.CrosshairIcon), m.ptzP.Object()),
		container.NewTabItemWithIcon("Image", theme.FileImageIcon(), m.imageP.Object()),
		container.NewTabItemWithIcon("Advanced", theme.SettingsIcon(), m.advP.Object()),
		container.NewTabItemWithIcon("Format", theme.DocumentIcon(), m.format.Object()),
	)

	m.profileStar = widget.NewIcon(theme.NewWarningThemedResource(resources.StarIcon))
	m.profileStar.Hide()

	m.profileTitle = widget.NewLabel("")
	m.profileTitle.TextStyle = fyne.TextStyle{Bold: true}

	m.profileState = widget.NewLabel("")
	m.profileState.Importance = widget.LowImportance

	m.warnIcon = widget.NewIcon(theme.WarningIcon())
	m.warnIcon.Hide()

	m.footerMsg = widget.NewLabel("Starting…")
	m.footerMsg.Truncation = fyne.TextTruncateEllipsis

	left := container.NewHBox(m.profileStar, container.NewVBox(m.profileTitle, m.profileState))
	right := container.NewHBox(m.warnIcon, m.footerMsg)

	m.footerBar = container.NewVBox(
		widget.NewSeparator(),
		container.NewHBox(left, layout.NewSpacer(), right),
	)

	// Two captioned groups (Camera / Profile) with a hairline divider
	// between them; the actions pin to the right edge.
	camGroup := container.NewVBox(captionLabel("Camera"),
		container.NewHBox(
			// Fixed width so the camera name is readable instead of clipped
			// to the select's minimum size.
			withFixedWidth(260, m.deviceSel),
			m.statusDot,
			m.statusText,
		))

	profGroup := container.NewVBox(captionLabel("Profile"),
		container.NewHBox(m.profileSel, m.defaultMark))

	// The right cell mirrors the left groups' two-row shape (caption row +
	// control row): buttons keep their natural height and line up with the
	// selects instead of stretching to the full bar height (Border
	// stretches side cells, HBox stretches its children).
	actions := container.NewVBox(captionLabel(""),
		container.NewHBox(m.saveBtn, m.previewBtn, m.moreBtn))

	bar := container.NewBorder(nil, nil,
		container.NewHBox(camGroup, newVRule(), profGroup),
		actions,
	)

	sink := newFocusSink()
	m.format.sink = sink

	for _, p := range m.panels() {
		p.sink = sink
	}

	m.win.SetContent(container.NewStack(container.NewBorder(bar, m.footerBar, nil, nil, m.tabs), sink))
	m.win.Resize(fyne.NewSize(880, 640))

	m.actions = &profileActions{
		app:           a,
		win:           m.win,
		LookupKey:     func() string { return m.selected },
		LookupProfile: func() string { return m.profileName },
		OnChange:      m.onProfilesChanged,
		Dispatch:      m.dispatch,
	}

	m.format.Lookup = func() string { return m.selected }
	// An exclusive mutation is about to change device state under us: stale
	// coalesced writes must never land afterwards.
	m.format.BeforeApply = m.resetCoalescer
	m.format.Apply = a.ApplyFormat
	m.format.QueryIntervals = a.QueryIntervals
	m.format.OnDirty = m.updateFooter

	m.saveBtn.OnTapped = func() { m.afterWrites(m.actions.save) }

	m.win.SetCloseIntercept(m.onClose)
	m.updateActions()

	return m
}

// Show reveals the window.
func (m *MainWindow) Show() {
	m.windowHidden = false
	m.win.Show()
}

// setupUpdates wires update checks and self-update. executable is the
// resolved path of the running binary ("" offers no restart after an
// update). The returned function finishes the startup (retires the version
// replaced by an earlier update, then starts periodic checks); it blocks
// and must run on its own goroutine.
func (m *MainWindow) setupUpdates(executable string) func(ctx context.Context) {
	m.setupUpdateChecker()
	m.setupSelfUpdate(executable)

	return func(ctx context.Context) { m.finishStartup(ctx, cleanupRetryDelay) }
}

// Start subscribes to the app event bus, pumps events into the UI and
// installs the system tray menu. After subscribing it pulls the current
// device list once: the initial discovery may have run (and published its
// DevicesChanged) before this subscription existed, and the scanner only
// publishes on later changes.
func (m *MainWindow) Start() {
	ch, unsub := m.app.Bus().Subscribe()
	m.unsub = unsub

	go func() {
		for ev := range ch {
			ev := ev
			m.dispatch(func() { m.onEvent(ev) })
		}
	}()

	if devs := m.app.Devices(); len(devs) > 0 {
		m.dispatch(func() { m.onDevicesChanged(app.DevicesChanged{Devices: devs}) })
	}

	m.setupTray()
}

func (m *MainWindow) dispatch(fn func()) {
	if m.Dispatch != nil {
		m.Dispatch(fn)

		return
	}

	fyne.Do(fn)
}

// onClose runs when the main window is closed. The application stays
// resident in the tray: the window is hidden and its streaming lanes are
// released, but the process keeps running. Control writes carry on: the
// panels are the same ones after reopening.
func (m *MainWindow) onClose() {
	// Stop every preview pipeline synchronously before anything else
	// touches the device.
	if m.preview != nil {
		m.preview.StopAll()
		m.app.NudgeStatusMonitor()
	}

	// The streams are gone, so the Preview window has nothing left to show:
	// close it too (onClosed drops the reference).
	if m.previewWin != nil {
		m.previewWin.closeWindow()
	}

	m.windowHidden = true
	m.win.Hide()
}

// onQuit is the tray Quit action: it refuses while an update is being
// installed, otherwise tears the whole application down.
func (m *MainWindow) onQuit() {
	if m.refuseWhileInstalling() {
		return
	}

	m.quit()
}

// quit tears the whole application down. A pending update download is
// canceled and a running installation is waited for, so the executable is
// never left half replaced.
func (m *MainWindow) quit() {
	if m.unsub != nil {
		m.unsub()
	}

	m.onClose()
	m.stopCoalescer()

	m.stopUpdateWork()
	m.shutdownSelfUpdate()

	// Stopped while the event loop still runs: an announcement enqueued by
	// the checker's handler is then handled on the UI goroutine instead of
	// running inline after the loop has ended.
	if m.upd.checker != nil {
		m.upd.checker.Stop()
	}

	m.app.Stop()
	m.fa.Quit()
}

// SetPreviewManager wires the streaming lane (the manager doubles as the
// apply engine's StreamOwner) and enables the Preview button.
func (m *MainWindow) SetPreviewManager(mgr *preview.Manager) {
	m.preview = mgr
	m.previewBtn.SetText("Preview")
	m.previewBtn.OnTapped = m.onPreview
	m.updateActions()
}

// onPreview opens (or focuses) the preview window for the selected device.
// The callback itself performs no device I/O — the window's start path
// resolves the capture config on its own goroutine.
func (m *MainWindow) onPreview() {
	m.previewDevice(m.selected)
}

// previewDevice opens (or focuses) the preview window for one device,
// switching the main-window context when necessary.
func (m *MainWindow) previewDevice(key string) {
	if key == "" || m.preview == nil {
		return
	}

	if key != m.selected {
		m.selectDevice(key)
	}

	if m.previewWin != nil {
		if m.previewWin.key == key {
			m.previewWin.retryIfFailed()
			m.previewWin.win.RequestFocus()

			return
		}

		// Different device: tear the old preview down, open fresh.
		m.previewWin.shutdown()
		m.previewWin.win.Close()
	}

	pw := NewPreviewWindow(m.fa, m.preview, m.app.ActiveCapture, m.log)
	pw.Dispatch = m.Dispatch
	pw.onStopped = m.app.NudgeStatusMonitor

	// A closed window cannot be shown again: forget it so the next Preview
	// click builds a fresh one instead of focusing the dead window.
	pw.onClosed = func() {
		if m.previewWin == pw {
			m.previewWin = nil
		}
	}

	m.previewWin = pw
	pw.Show(key)
	m.app.NudgeStatusMonitor()
}

func (m *MainWindow) onEvent(ev app.Event) {
	switch e := ev.(type) {
	case app.DevicesChanged:
		m.onDevicesChanged(e)
	case app.ControlsSnapshot:
		m.onControlsSnapshot(e)
	case app.FormatSnapshot:
		m.onFormatSnapshot(e)
	case app.SnapshotFailed:
		m.onSnapshotFailed(e)
	case app.ApplyFinished:
		m.onApplyFinished(e)
	case app.PrefsChanged:
		m.applyUpdateCheckSetting(e.Prefs.CheckUpdates)
		m.refreshProfiles()
		m.updateFooter()
		m.rebuildTray()
	case app.ActivationRequested:
		// Second-instance activation: the running (possibly background)
		// instance reveals its main window.
		m.showMainWindow()
	case app.PreviewState:
		// Reserved, never published: status and tray display are carried by
		// DevicesChanged (D019).
	}
}

// ---- context bar ----

func (m *MainWindow) onDevicesChanged(ev app.DevicesChanged) {
	m.devices = ev.Devices
	m.labels = deviceLabels(ev.Devices)
	m.deviceSel.Options = m.labels

	// Keep the selection when the device is still present; a vanished
	// selection clears the whole context.
	if m.selected != "" && m.deviceName(m.selected) == "" {
		m.selectDevice("")
	}

	if m.selected == "" && len(m.devices) > 0 {
		// Auto-select the first usable device on first sight.
		m.selectDevice(m.devices[0].Identity.Key)
	}

	m.updateConnection()
	m.syncDeviceSelector()
	m.updateStatusDot()

	// An apply may have finished without its event reaching the window.
	if m.profileName == "" && m.selected != "" {
		m.profileName = m.app.CurrentProfile(m.selected)
	}

	m.refreshProfiles()
	m.rebuildTray()
	m.applyTrayIcon()
}

// deviceName is the label of the device, "" when it is not listed.
func (m *MainWindow) deviceName(key string) string {
	for i, d := range m.devices {
		if d.Identity.Key == key {
			return m.labels[i]
		}
	}

	return ""
}

// syncDeviceSelector shows the selected device. The field is set directly:
// SetSelected would report it as a choice of the user.
func (m *MainWindow) syncDeviceSelector() {
	m.deviceSel.Selected = m.deviceName(m.selected)
	m.deviceSel.Refresh()
}

func (m *MainWindow) onDeviceSelected(label string) {
	for i, l := range m.labels {
		if l == label {
			m.selectDevice(m.devices[i].Identity.Key)

			return
		}
	}
}

// selectDevice switches the whole context to one device ("" = none).
func (m *MainWindow) selectDevice(key string) {
	m.stopCoalescer()

	// A device switch closes the preview — the user re-taps Preview for
	// the new context (no implicit stream start on mere selection).
	if m.previewWin != nil {
		m.previewWin.shutdown()
		m.previewWin.win.Close()
		m.previewWin = nil
		m.app.NudgeStatusMonitor()
	}

	m.selected = key
	m.syncDeviceSelector()
	m.profileName = ""
	if key != "" {
		m.profileName = m.app.CurrentProfile(key)
	}

	m.syncProfileSelector()
	m.snap = nil
	m.fmtSnap = nil
	m.lastMsg = ""
	m.ctrlErr, m.fmtErr = nil, nil

	// Nothing of the previous device may stay usable.
	m.connected = key != "" && m.isConnected(key)
	m.updateConnection()

	if key == "" {
		m.updateStatusDot()
		m.updateFooter()

		return
	}

	m.setupCoalescer()
	m.refreshProfiles()
	m.updateStatusDot()
	m.updateFooter()

	// The device may have connected before we selected it: republish.
	go m.app.Refresh(key)
}

// updateConnection brings the window in line with the presence of the
// selected device.
func (m *MainWindow) updateConnection() {
	connected := m.selected != "" && m.isConnected(m.selected)

	switch {
	case m.connected && !connected:
		// Nothing queued may hit the device when it returns.
		m.resetCoalescer()
	case !m.connected && connected:
		m.ctrlErr, m.fmtErr = nil, nil
	}

	m.connected = connected
	m.showPending()

	for _, p := range m.panels() {
		p.SetConnected(connected)
	}

	// After showPending, which resets the Format tab's availability.
	m.format.SetAvailable(connected || m.selected == "")
	m.updateActions()
}

// updateActions enables what needs a present device.
func (m *MainWindow) updateActions() {
	setEnabled(m.saveBtn, m.connected)
	setEnabled(m.previewBtn, m.connected && m.preview != nil)
	// Profiles of a camera that is away can still be picked and managed.
	setEnabled(m.profileSel, m.connected || (m.selected != "" && len(m.lib.names[m.selected]) > 0))
}

// showPending explains, in every tab that has no snapshot yet, why.
func (m *MainWindow) showPending() {
	controls := m.pendingMessage(m.ctrlErr, controlsPart)
	format := m.pendingMessage(m.fmtErr, formatPart)

	if errors.Is(m.fmtErr, domain.ErrUnsupported) && m.isConnected(m.selected) {
		format = "This device does not report a capture format."
	}

	if m.snap == nil {
		for _, p := range m.panels() {
			p.ShowMessage(controls)
		}
	}

	if m.fmtSnap == nil {
		m.format.ClearWithMessage(format)
	}
}

// pendingMessage explains the absence of one part of the snapshot, given the
// error reading it.
func (m *MainWindow) pendingMessage(err error, part string) string {
	switch {
	case m.selected == "":
		return "No device selected."
	case !m.isConnected(m.selected):
		return "Disconnected"
	case err != nil:
		return fmt.Sprintf("Could not read the %s: %v\nSelect it again or reconnect it to retry.", part, err)
	default:
		return "Loading…"
	}
}

// isConnected reports whether the device list has key as present.
func (m *MainWindow) isConnected(key string) bool {
	return slices.ContainsFunc(m.devices, func(d app.DeviceView) bool {
		return d.Identity.Key == key && d.Connected && d.Status != domain.StatusDisconnected
	})
}

func (m *MainWindow) onSnapshotFailed(ev app.SnapshotFailed) {
	if ev.Key != m.selected {
		return
	}

	shown, part := m.snap != nil, controlsPart

	switch ev.Part {
	case app.SnapshotControls:
		m.ctrlErr = ev.Err
	case app.SnapshotFormat:
		m.fmtErr = ev.Err
		shown, part = m.fmtSnap != nil, formatPart
	}

	// What is already shown stays, and the failure is only worth a message.
	if shown {
		m.lastMsg = readFailure(part, ev.Err)
		m.updateFooter()

		// No read-back will correct a widget left ahead of the device.
		if ev.Part == app.SnapshotControls {
			for _, p := range m.panels() {
				p.Update(m.snap.Descriptors, m.snap.Values, m.isUnsettled, func(uint32) bool { return false })
			}
		}
	}

	m.showPending()
}

// The parts of a snapshot, as messages name them.
const (
	controlsPart = "controls"
	formatPart   = "capture format"
)

func readFailure(part string, err error) string {
	return fmt.Sprintf("Could not read the %s: %v", part, err)
}

// readAgain forgets the failure of a part that now reads, and its note in the
// footer.
func (m *MainWindow) readAgain(failure *error, part string) {
	if *failure != nil && m.lastMsg == readFailure(part, *failure) {
		m.lastMsg = ""
	}

	*failure = nil
}

// updateStatusDot renders the device status as dot color + truthful text
// next to it. Vocabulary: green Available, primary Previewing (V4Lens's own
// preview), amber Busy (confirmed conflict evidence) with the optional
// holder process name, yellow Possibly-in-use (explicitly uncertain passive
// evidence — an external process holds the node open; D019), neutral
// Disconnected (PRODUCT_SPEC §3 — no invented states, never "Idle").
func (m *MainWindow) updateStatusDot() {
	name := theme.ColorNameDisabled
	text := ""

	for _, d := range m.devices {
		if d.Identity.Key != m.selected {
			continue
		}

		switch {
		case !d.Connected || d.Status == domain.StatusDisconnected:
			text = domain.StatusDisconnected.String()
		case d.Status == domain.StatusBusy:
			name, text = theme.ColorNameWarning, holderLabel(d)
		case d.Status == domain.StatusPossibleUse:
			name, text = ColorNamePossibleUse, holderLabel(d)
		case d.Status == domain.StatusPreviewing:
			name = theme.ColorNamePrimary
			text = d.Status.String()
		default:
			name = theme.ColorNameSuccess
			text = d.Status.String()
		}
	}

	m.statusDot.SetColor(name)
	m.statusText.SetText(text)
	m.statusText.Refresh()
}

// holderLabel renders the Busy and Possibly-in-use states with the
// best-effort holder process names (resolved in the app layer — never on
// the UI thread). The names come from a /proc scan of processes with the
// device OPEN: they are explicitly best-effort diagnostic detail — an open
// fd does not prove an active stream, so the wording must not present them
// as attribution of the camera's usage (D019). The state name itself
// carries the evidence level: "Busy" is a confirmed conflict, "Possibly in
// use" is explicitly uncertain. The plain label comes from the domain
// vocabulary, not a UI-local copy.
func holderLabel(d app.DeviceView) string {
	if d.Holder == "" {
		return d.Status.String()
	}

	return d.Status.String() + " · held open by " + d.Holder + " (best-effort)"
}

// onProfilesChanged follows a profile operation. The device is read again,
// so the modified state compares against what it reports now.
func (m *MainWindow) onProfilesChanged() {
	m.refreshProfiles()

	if key := m.selected; key != "" {
		go m.app.RefreshControls(key)
	}
}

// updateDefaultMark shows the star marker only while the selected profile
// is the device's default.
func (m *MainWindow) updateDefaultMark() {
	if m.isDefaultSelected() {
		m.defaultMark.Show()

		return
	}

	m.defaultMark.Hide()
}

// isDefaultSelected reports whether the selected profile is the default.
func (m *MainWindow) isDefaultSelected() bool {
	return m.profileName != "" && m.profileName == m.lib.defaults[m.selected]
}

// onProfileSelected applies the chosen profile (the picker is an action,
// not just state). Programmatic selections are echo-guarded.
func (m *MainWindow) onProfileSelected(option string) {
	if option == "" || m.selected == "" {
		return
	}

	if option == m.profileName {
		return
	}

	m.chooseProfile(option)
}

// showOverflow opens the overflow menu dialog.
// showPreferences opens the preferences window (overflow menu and tray).
func (m *MainWindow) showPreferences() {
	m.prefsWin = NewPreferencesWindow(m.fa, m.app)
	m.prefsWin.Show()
}

// showOverflow opens the profile/preference action menu right under the
// ⋮ button. Tapping an item dismisses the popup automatically.
func (m *MainWindow) showOverflow() {
	apply := fyne.NewMenuItem("Apply selected profile now", func() {
		m.resetCoalescer()
		m.actions.applyNow(m.selected, m.profileName)
	})
	apply.Disabled = !m.connected

	menu := fyne.NewMenu("",
		apply,
		fyne.NewMenuItem("Save profile as…", m.actions.saveAs),
		fyne.NewMenuItem("Rename profile…", m.actions.rename),
		fyne.NewMenuItem("Set selected as default", m.actions.setDefault),
		fyne.NewMenuItem("Delete profile…", m.actions.remove),
		fyne.NewMenuItem("Preferences…", m.showPreferences),
		fyne.NewMenuItem("Check for updates…", m.checkForUpdates),
	)

	popup := widget.NewPopUpMenu(menu, m.win.Canvas())

	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(m.moreBtn)
	popup.ShowAtPosition(pos.Add(fyne.NewPos(0, m.moreBtn.Size().Height)))
}

// ---- snapshots ----

func (m *MainWindow) onControlsSnapshot(ev app.ControlsSnapshot) {
	if ev.Key != m.selected {
		return
	}

	// The snapshot is shared with other subscribers; write results are
	// recorded in our copy.
	ev.Values = maps.Clone(ev.Values)
	if ev.Values == nil {
		ev.Values = map[uint32]domain.ControlValue{}
	}

	previous := m.snap

	// A read made before a later write must not take that write back: keep
	// what is known for the control and leave its widget alone.
	older := func(id uint32) bool {
		return m.coalescer != nil && m.coalescer.LastWrite(id) > ev.Seq
	}

	for _, d := range ev.Descriptors {
		if !older(d.ID) {
			continue
		}

		delete(ev.Values, d.ID)

		if previous != nil {
			if v, ok := previous.Values[d.ID]; ok {
				ev.Values[d.ID] = v
			}
		}
	}

	m.snap = &ev
	m.readAgain(&m.ctrlErr, controlsPart)

	switch {
	case previous != nil && sameLayout(previous.Descriptors, ev.Descriptors):
		for _, p := range m.panels() {
			p.Update(ev.Descriptors, ev.Values, m.isUnsettled, older)
		}
	default:
		if previous != nil {
			m.dropStaleWrites(previous.Descriptors, ev.Descriptors)
		}

		m.rebuildPanels()
		m.showWaitingWrites()
	}

	m.updateFooter()
}

func (m *MainWindow) panels() []*ControlPanel {
	return []*ControlPanel{m.imageP, m.ptzP, m.advP}
}

func (m *MainWindow) isUnsettled(id uint32) bool {
	return m.coalescer != nil && m.coalescer.Unsettled(id)
}

// rebuildPanels builds the control widgets for the current snapshot.
func (m *MainWindow) rebuildPanels() {
	var imageDescs, ptzDescs, advDescs []domain.ControlDescriptor

	for _, d := range m.snap.Descriptors {
		switch viewmodel.Classify(d).Tab { //nolint:exhaustive // everything else is Advanced
		case viewmodel.TabImage:
			imageDescs = append(imageDescs, d)
		case viewmodel.TabPTZ:
			ptzDescs = append(ptzDescs, d)
		default:
			advDescs = append(advDescs, d)
		}
	}

	hooks := m.controlHooks()

	for _, p := range m.panels() {
		p.hooks = hooks
	}

	m.imageP.SetContent(imageDescs, m.snap.Values, false)
	m.ptzP.SetContent(ptzDescs, m.snap.Values, false)
	m.advP.SetContent(advDescs, m.snap.Values, true)
}

func (m *MainWindow) onFormatSnapshot(ev app.FormatSnapshot) {
	if ev.Key != m.selected {
		return
	}

	m.fmtSnap = &ev
	m.readAgain(&m.fmtErr, formatPart)
	m.format.SetSnapshot(ev.Inputs, ev.Formats, ev.Active)

	m.updateFooter()
}

func (m *MainWindow) onApplyFinished(ev app.ApplyFinished) {
	if m.background {
		// Window hidden (--background): apply issues surface as desktop
		// notifications (publication is cooldown-gated upstream); full
		// successes stay silent. No dialogs while nobody watches.
		if ev.Result.Status != profile.StatusFull {
			m.fa.SendNotification(fyne.NewNotification(
				"V4Lens — "+m.displayName(ev.Key),
				applySummary(ev.Result),
			))
		}

		if ev.Key == m.selected {
			m.recordApplyMessage(ev)
			m.updateFooter()
		}

		return
	}

	if ev.Key != m.selected {
		m.refreshProfiles()

		return
	}

	if ev.Result.Status != profile.StatusTotalFailure {
		m.profileName = ev.Result.Profile
		m.syncProfileSelector()
		m.updateDefaultMark()
	}

	switch ev.Result.Status {
	case profile.StatusFull:
		m.lastMsg = fmt.Sprintf("Profile %q applied.", ev.Result.Profile)
	case profile.StatusPartial:
		m.lastMsg = fmt.Sprintf("Profile %q applied with issues.", ev.Result.Profile)
		showApplyResult(ev.Result, m.win)
	default:
		m.lastMsg = fmt.Sprintf("Profile %q apply failed.", ev.Result.Profile)
		showApplyResult(ev.Result, m.win)
	}

	m.refreshProfiles()
	m.updateFooter()
}

// recordApplyMessage updates the footer message from an apply result
// without presenting dialogs.
func (m *MainWindow) recordApplyMessage(ev app.ApplyFinished) {
	switch ev.Result.Status {
	case profile.StatusFull:
		m.lastMsg = fmt.Sprintf("Profile %q applied.", ev.Result.Profile)
	case profile.StatusPartial:
		m.lastMsg = fmt.Sprintf("Profile %q applied with issues.", ev.Result.Profile)
	default:
		m.lastMsg = fmt.Sprintf("Profile %q apply failed.", ev.Result.Profile)
	}
}

// ---- control writes ----

// controlHooks builds the write routing for the control panels: slider
// movement is throttled, discrete edits are committed, presses are all kept.
// Everything goes through the coalescer's worker.
func (m *MainWindow) controlHooks() Hooks {
	return Hooks{
		Offer: func(id uint32, v domain.ControlValue) {
			// An action must not run for every step of a drag.
			if m.coalescer == nil || m.isAction(id) {
				return
			}

			m.coalescer.Offer(id, v)
			m.writeQueued()
		},
		Commit: func(id uint32, v domain.ControlValue) {
			if m.coalescer == nil {
				return
			}

			m.writeQueued()

			d := m.descriptorOf(id)
			layout := d != nil && d.Flags.Has(domain.FlagModifyLayout)

			var err error

			switch {
			case m.isAction(id) && layout:
				err = m.coalescer.PressLayout(id, v, m.layoutWriter(m.selected))
			case m.isAction(id):
				err = m.coalescer.Press(id, v)
			case layout:
				m.coalescer.CommitLayout(id, v, m.layoutWriter(m.selected))
			default:
				m.coalescer.Commit(id, v)
			}

			if err != nil {
				m.lastMsg = fmt.Sprintf("Write failed: %v", err)
			}

			m.updateFooter()
		},
	}
}

// writeQueued drops the previous message in favor of the write progress.
func (m *MainWindow) writeQueued() {
	m.lastMsg = ""
	m.updateFooter()
}

// isAction reports a control whose every write does something.
func (m *MainWindow) isAction(id uint32) bool {
	d := m.descriptorOf(id)

	return d != nil && (d.Type == domain.TypeButton || d.Flags.Has(domain.FlagExecuteOnWrite))
}

// layoutWriter writes a layout-changing control: never an ordinary live
// write, as it can invalidate the buffer layout.
func (m *MainWindow) layoutWriter(key string) viewmodel.WriteFunc {
	return func(ctx context.Context, id uint32, v domain.ControlValue) (domain.WriteResult, error) {
		return m.app.WriteControlExclusive(ctx, key, id, v)
	}
}

// onWriteResult refreshes the renderer from the truthful effective value
// (never from the requested one) and surfaces errors in the footer. Results
// of a coalescer that was replaced belong to another device context.
func (m *MainWindow) onWriteResult(from *viewmodel.Coalescer, id uint32, wr domain.WriteResult, err error) {
	if from == nil || from != m.coalescer {
		return
	}

	if err != nil {
		m.lastMsg = fmt.Sprintf("Write failed: %v", err)
		m.updateFooter()

		return
	}

	// Unsettled is asked first: a write finishing right after is then caught
	// by its number. A result older than the last write says nothing about the
	// device any more.
	unsettled := from.Unsettled(id)
	if wr.Effective != nil && from.LastWrite(id) <= wr.Seq {
		if m.snap != nil {
			m.snap.Values[id] = *wr.Effective
		}

		for _, p := range m.panels() {
			if r := p.Renderer(id); r != nil {
				r.Update(wr.Effective, unsettled)
			}
		}
	}

	m.updateFooter()
}

func (m *MainWindow) descriptorOf(id uint32) *domain.ControlDescriptor {
	if m.snap == nil {
		return nil
	}

	for i := range m.snap.Descriptors {
		if m.snap.Descriptors[i].ID == id {
			return &m.snap.Descriptors[i]
		}
	}

	return nil
}

// ---- coalescer ----

func (m *MainWindow) setupCoalescer() {
	m.stopCoalescer()

	key := m.selected

	if key == "" {
		return
	}

	var c *viewmodel.Coalescer

	c = viewmodel.NewCoalescer(
		func(ctx context.Context, id uint32, v domain.ControlValue) (domain.WriteResult, error) {
			return m.app.WriteControl(ctx, key, id, v)
		},
		func(id uint32, wr domain.WriteResult, err error) {
			m.dispatch(func() { m.onWriteResult(c, id, wr, err) })
		},
		viewmodel.DefaultCoalescePeriod,
		nil,
	)
	// Writes can change other controls' values and state; layout writes can
	// change the formats too.
	c.OnIdle(func(full bool) {
		if full {
			m.app.Refresh(key)
		} else {
			m.app.RefreshControls(key)
		}
	})

	m.coalescer = c
}

func (m *MainWindow) stopCoalescer() {
	if m.coalescer != nil {
		m.coalescer.Stop()
		m.coalescer = nil
	}
}

func (m *MainWindow) resetCoalescer() {
	if m.coalescer != nil {
		m.coalescer.Reset()
		m.updateFooter()
	}
}

// showWaitingWrites puts the values still on their way into rebuilt rows; the
// snapshot they were built from predates them.
func (m *MainWindow) showWaitingWrites() {
	if m.coalescer == nil {
		return
	}

	for _, d := range m.snap.Descriptors {
		v, ok := m.coalescer.Waiting(d.ID)
		if !ok || d.Type == domain.TypeButton {
			continue
		}

		for _, p := range m.panels() {
			if r := p.Renderer(d.ID); r != nil {
				r.SetValue(v)
			}
		}
	}
}

// dropStaleWrites discards the waiting writes of controls that changed with
// the layout; they may not fit the new one.
func (m *MainWindow) dropStaleWrites(before, after []domain.ControlDescriptor) {
	if m.coalescer == nil {
		return
	}

	m.coalescer.Drop(func(id uint32) bool {
		same := func(d domain.ControlDescriptor) bool { return d.ID == id }
		i, j := slices.IndexFunc(before, same), slices.IndexFunc(after, same)

		return i < 0 || j < 0 || !sameControl(before[i], after[j])
	})
}

// unsettledWrites counts the writes still on their way to the device.
func (m *MainWindow) unsettledWrites() int {
	if m.coalescer == nil {
		return 0
	}

	return m.coalescer.UnsettledCount()
}

// afterWrites runs fn once the writes made so far have reached the device, so
// that fn reads their outcome. It does nothing if the device or the profile
// was switched meanwhile.
func (m *MainWindow) afterWrites(fn func()) {
	c, name := m.coalescer, m.profileName
	if m.unsettledWrites() == 0 {
		fn()

		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), saveWaitTimeout)
		defer cancel()

		if err := c.Flush(ctx); err != nil {
			m.log.Warn("saving before the pending writes finished", "err", err)
		}

		m.dispatch(func() {
			if c == m.coalescer && name == m.profileName {
				fn()
			}
		})
	}()
}

// saveWaitTimeout bounds how long Save waits for pending writes.
const saveWaitTimeout = 5 * time.Second

// ---- footer ----

// updateFooter renders the state bar. Left: the profile context — star
// when the profile is the device's default, bold profile name, truthful
// dirty-state subtext. Right: the actionable truth of the moment wins —
// the last apply/write message, then in-flight writes, then the resting
// dirty warning (spec §7).
func (m *MainWindow) updateFooter() {
	switch {
	case m.selected == "":
		m.profileTitle.SetText("No device selected")
		m.profileState.SetText("")
	case m.profileName == "":
		m.profileTitle.SetText(m.displayName(m.selected))
		m.profileState.SetText("No profile selected")
	default:
		m.profileTitle.SetText(m.profileName)

		diffs := m.profileDiffs()

		switch {
		case diffs < 0:
			m.profileState.SetText("Profile state unknown")
		case diffs == 0:
			m.profileState.SetText("Profile matches device")
		default:
			m.profileState.SetText(fmt.Sprintf("%d difference(s) — Save to capture current state", diffs))
		}
	}

	dirty := m.profileName != "" && m.profileDiffs() > 0
	writes := m.unsettledWrites()

	switch {
	case m.lastMsg != "":
		m.footerMsg.SetText(m.lastMsg)
	case writes > 0:
		m.footerMsg.SetText(fmt.Sprintf("%d write(s) in flight", writes))
	case dirty:
		m.footerMsg.SetText("Camera settings differ from saved profile")
	default:
		m.footerMsg.SetText("")
	}

	if dirty && m.lastMsg == "" && writes == 0 {
		m.warnIcon.Show()
	} else {
		m.warnIcon.Hide()
	}

	if m.isDefaultSelected() {
		m.profileStar.Show()
	} else {
		m.profileStar.Hide()
	}
}

// profileDiffs counts the profile-managed differences between the selected
// profile and the effective device state; -1 when not computable yet.
func (m *MainWindow) profileDiffs() int {
	if m.profileName == "" || m.snap == nil {
		return -1
	}

	p := m.currentProfile()
	if p == nil {
		return -1
	}

	snapshot := profile.DeviceSnapshot{Controls: m.snap.Values, Inactive: map[uint32]bool{}}

	for _, d := range m.snap.Descriptors {
		if d.CurFlags.Has(domain.FlagInactive) {
			snapshot.Inactive[d.ID] = true
		}
	}

	// A profile without a capture section needs no format snapshot.
	if p.Capture != nil {
		if m.fmtSnap == nil {
			return -1
		}

		snapshot.Capture = m.fmtSnap.Active
	}

	return len(profile.Dirty(p, snapshot))
}
