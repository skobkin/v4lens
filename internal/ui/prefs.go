package ui

import (
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/app"
)

// boolPtr is the literal helper for the pointer preference fields.
func boolPtr(v bool) *bool {
	return &v
}

// logLevels are the accepted slog level names.
var logLevels = []string{"debug", "info", "warn", "error"}

// probeIntervalChoices are the fixed device-usage probe periods offered in
// Preferences (seconds).
var probeIntervalChoices = []string{"1 s", "2 s", "5 s", "10 s", "30 s"}

// probeIntervalLabel renders a stored seconds value as a choice label ("" =
// not among the choices — kept as-is on apply, mirroring LogLevel).
func probeIntervalLabel(sec int) string {
	for _, c := range probeIntervalChoices {
		if probeIntervalSeconds(c) == sec {
			return c
		}
	}

	return ""
}

// probeIntervalSeconds parses a choice label into seconds (-1 = unset).
func probeIntervalSeconds(label string) int {
	sec, err := strconv.Atoi(strings.TrimSuffix(label, " s"))
	if err != nil {
		return -1
	}

	return sec
}

// PreferencesWindow edits the persisted preference set. Changes save on
// Apply; the autostart .desktop sync for "Start with system" is owned by
// the platform integration (it applies whenever the pref changes).
type PreferencesWindow struct {
	app *app.App
	win fyne.Window

	startWithSystem *widget.Check
	applyOnStart    *widget.Check
	notifyIssues    *widget.Check
	logLevel        *widget.Select
	logToFile       *widget.Check
	probeInterval   *widget.Select
	probeKnown      *widget.Check
	probeActive     *widget.Check
	applyBtn        *widget.Button
}

// NewPreferencesWindow builds (but does not show) the preferences window,
// seeded from the current prefs.
func NewPreferencesWindow(fa fyne.App, a *app.App) *PreferencesWindow {
	prefs := a.Prefs()

	p := &PreferencesWindow{
		app: a,
		win: fa.NewWindow("V4Lens Preferences"),
	}

	p.startWithSystem = widget.NewCheck("Start with system", nil)
	p.startWithSystem.SetChecked(prefs.StartWithSystem)

	p.applyOnStart = widget.NewCheck("Apply default profiles on start", nil)
	p.applyOnStart.SetChecked(prefs.ApplyOnStart)

	p.notifyIssues = widget.NewCheck("Notify about profile apply issues", nil)
	p.notifyIssues.SetChecked(prefs.NotifyApplyIssues)

	p.logLevel = widget.NewSelect(logLevels, nil)
	p.logLevel.SetSelected(prefs.LogLevel)

	p.logToFile = widget.NewCheck("Write log to file (XDG state)", nil)
	p.logToFile.SetChecked(prefs.LogToFile)

	// The status monitor re-reads prefs every cycle, so a changed interval
	// applies live — no extra wiring.
	p.probeInterval = widget.NewSelect(probeIntervalChoices, nil)
	p.probeInterval.PlaceHolder = "(custom)"
	p.probeInterval.SetSelected(probeIntervalLabel(prefs.ProbeIntervalSeconds))

	// Automatic probing of VERIFIED compatible devices is on by default
	// (D020) — this checkbox is the user-accessible opt-out. It covers
	// only the explicitly verified driver/device list; unknown hardware
	// is never probed automatically regardless.
	p.probeKnown = widget.NewCheck("Auto-probe verified-compatible devices (known-safe list)", nil)
	p.probeKnown.SetChecked(prefs.AutoProbeCompatible())

	// Probing ALL devices regardless of the verified list stays opt-in
	// (D019): it is a mutating ioctl pair with driver-dependent behavior,
	// so the label names the risk.
	p.probeActive = widget.NewCheck("Actively probe all devices (driver-dependent; performs a format write-back)", nil)
	p.probeActive.SetChecked(prefs.ProbeActive)

	p.applyBtn = widget.NewButton("Apply", p.apply)

	form := widget.NewForm(
		widget.NewFormItem("Startup", p.startWithSystem),
		widget.NewFormItem("Startup", p.applyOnStart),
		widget.NewFormItem("Notifications", p.notifyIssues),
		widget.NewFormItem("Logging", p.logLevel),
		widget.NewFormItem("Logging", p.logToFile),
		widget.NewFormItem("Device status", p.probeKnown),
		widget.NewFormItem("Device status", p.probeActive),
		widget.NewFormItem("Device status", p.probeInterval),
	)

	p.win.SetContent(container.NewVBox(
		form,
		container.NewHBox(p.applyBtn),
	))

	p.win.Resize(fyne.NewSize(420, 380))

	return p
}

// Show reveals the window.
func (p *PreferencesWindow) Show() {
	p.win.Show()
}

func (p *PreferencesWindow) apply() {
	prefs := p.app.Prefs()
	prefs.StartWithSystem = p.startWithSystem.Checked
	prefs.ApplyOnStart = p.applyOnStart.Checked
	prefs.NotifyApplyIssues = p.notifyIssues.Checked
	prefs.LogToFile = p.logToFile.Checked
	prefs.ProbeActive = p.probeActive.Checked
	prefs.ProbeKnownCompatible = boolPtr(p.probeKnown.Checked)

	if p.logLevel.Selected != "" {
		prefs.LogLevel = p.logLevel.Selected
	}

	// An unselected (custom) interval keeps the stored value, mirroring
	// LogLevel above.
	if sec := probeIntervalSeconds(p.probeInterval.Selected); sec > 0 {
		prefs.ProbeIntervalSeconds = sec
	}

	if err := p.app.UpdatePrefs(prefs); err != nil {
		p.applyBtn.Importance = widget.DangerImportance
		p.applyBtn.SetText("Save failed")

		return
	}

	p.win.Close()
}
