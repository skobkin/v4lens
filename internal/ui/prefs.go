package ui

import (
	"errors"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/platform"
)

// logLevels are the accepted slog level names.
var logLevels = []string{"debug", "info", "warn", "error"}

// setAutostart writes or removes the autostart entry, the one record of
// "Start with system". The tray and the preferences both go through it.
func setAutostart(dirs platform.Dirs, enabled bool) error {
	if enabled {
		return platform.EnableAutostart(dirs)
	}

	return platform.DisableAutostart(dirs)
}

// PreferencesWindow edits the persisted preference set. Changes save on
// Apply.
type PreferencesWindow struct {
	m   *MainWindow
	win fyne.Window

	startWithSystem *widget.Check
	applyOnStart    *widget.Check
	notifyIssues    *widget.Check
	logLevel        *widget.Select
	logToFile       *widget.Check
	checkUpdates    *widget.Check
	applyBtn        *widget.Button
	// autostart is the entry's state as last read.
	autostart bool
}

// NewPreferencesWindow builds (but does not show) the preferences window,
// seeded from the current prefs and the autostart entry.
func NewPreferencesWindow(m *MainWindow) *PreferencesWindow {
	prefs := m.app.Prefs()

	p := &PreferencesWindow{
		m:   m,
		win: m.fa.NewWindow("V4Lens Preferences"),
	}

	// Disabled until the entry has been read.
	p.startWithSystem = widget.NewCheck("Start with system", nil)
	p.startWithSystem.Disable()

	p.applyOnStart = widget.NewCheck("Apply default profiles on start", nil)
	p.applyOnStart.SetChecked(prefs.ApplyOnStart)

	p.notifyIssues = widget.NewCheck("Notify about profile apply issues", nil)
	p.notifyIssues.SetChecked(prefs.NotifyApplyIssues)

	p.logLevel = widget.NewSelect(logLevels, nil)
	p.logLevel.SetSelected(prefs.LogLevel)

	p.logToFile = widget.NewCheck("Write log to file (takes effect after restart)", nil)
	p.logToFile.SetChecked(prefs.LogToFile)

	p.checkUpdates = widget.NewCheck("Check for updates automatically", nil)
	p.checkUpdates.SetChecked(prefs.CheckUpdates)

	p.applyBtn = widget.NewButton("Apply", p.apply)

	form := widget.NewForm(
		widget.NewFormItem("Startup", p.startWithSystem),
		widget.NewFormItem("Startup", p.applyOnStart),
		widget.NewFormItem("Notifications", p.notifyIssues),
		widget.NewFormItem("Logging", p.logLevel),
		widget.NewFormItem("Logging", p.logToFile),
		widget.NewFormItem("Updates", p.checkUpdates),
	)

	p.win.SetContent(container.NewVBox(
		form,
		container.NewHBox(p.applyBtn),
	))

	p.win.Resize(fyne.NewSize(420, 340))

	m.files(func() {
		enabled := platform.AutostartEnabled(m.dirs)

		m.dispatch(func() {
			p.autostart = enabled
			p.startWithSystem.SetChecked(enabled)
			p.startWithSystem.Enable()
		})
	})

	return p
}

// Show reveals the window.
func (p *PreferencesWindow) Show() {
	p.win.Show()
}

// autostartRead follows a change of the entry made elsewhere; a box the user
// has changed stays while the entry does.
func (p *PreferencesWindow) autostartRead(enabled bool) {
	if p.startWithSystem.Disabled() || enabled == p.autostart {
		return
	}

	p.autostart = enabled
	p.startWithSystem.SetChecked(enabled)
}

func (p *PreferencesWindow) apply() {
	m := p.m

	// An entry not yet read is left alone, and so is one whose state the user
	// did not change: it may have been edited by hand.
	wantEntry := p.startWithSystem.Checked
	writeEntry := !p.startWithSystem.Disabled() && wantEntry != p.autostart
	applyOnStart, notify := p.applyOnStart.Checked, p.notifyIssues.Checked
	toFile, checkUpdates := p.logToFile.Checked, p.checkUpdates.Checked
	level := p.logLevel.Selected

	end := m.beginWork()

	m.files(func() {
		var entryErr error
		if writeEntry {
			entryErr = setAutostart(m.dirs, wantEntry)
		}

		enabled := platform.AutostartEnabled(m.dirs)

		saveErr := m.app.ChangePrefs(func(prefs *config.Prefs) {
			prefs.ApplyOnStart = applyOnStart
			prefs.NotifyApplyIssues = notify
			prefs.LogToFile = toFile
			prefs.CheckUpdates = checkUpdates

			if level != "" {
				prefs.LogLevel = level
			}
		})

		m.dispatch(func() {
			defer end()

			if m.setLogLevel != nil && level != "" {
				m.setLogLevel(level)
			}

			m.refreshProfiles()

			if writeEntry {
				p.autostart = enabled
			}

			if saveErr != nil {
				p.applyBtn.Importance = widget.DangerImportance
				p.applyBtn.SetText("Save failed")
			}

			if entryErr != nil {
				p.startWithSystem.SetChecked(enabled)
			}

			if err := errors.Join(entryErr, saveErr); err != nil {
				dialog.ShowError(err, p.win)

				return
			}

			p.win.Close()
		})
	})
}
