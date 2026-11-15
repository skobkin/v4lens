package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/resources"
)

// Tray icon state colors: the aggregate device usage is visible without
// opening anything. The state icons are static SVGs with explicit fills
// (a themed resource would re-tint the state color away); the neutral mark
// stays themed and re-tints on color-scheme changes (D016, D018).
//
//	trayIconFor(devices):
//	  any busy        → amber
//	  else any preview→ blue
//	  else any present→ green
//	  none present    → neutral themed mark
func trayIconFor(devices []app.DeviceView) fyne.Resource {
	anyBusy, anyPreview, anyPresent := false, false, false

	for _, d := range devices {
		switch {
		case d.Status == domain.StatusBusy:
			anyBusy = true
		case d.Status == domain.StatusPreviewing:
			anyPreview = true
		case d.Connected && d.Status != domain.StatusDisconnected:
			anyPresent = true
		}
	}

	switch {
	case anyBusy:

		return resources.CameraIconBusy
	case anyPreview:

		return resources.CameraIconPreviewing
	case anyPresent:

		return resources.CameraIconAvailable
	default:

		return theme.NewThemedResource(resources.CameraIcon)
	}
}

// applyTrayIcon publishes the tray mark for the aggregate device state.
// Must run on the UI goroutine (it reads UI state without locks).
func (m *MainWindow) applyTrayIcon() {
	if m.tray == nil {
		return
	}

	m.tray.SetSystemTrayIcon(trayIconFor(m.devices))
}
