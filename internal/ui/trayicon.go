package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/resources"
)

// trayIconNeutral is the shared neutral themed mark (re-tints on
// color-scheme changes); a single instance keeps applyTrayIcon's dedup
// pointer comparison meaningful.
var trayIconNeutral = theme.NewThemedResource(resources.CameraIcon)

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
		case d.Connected:
			// Presence is connectedness: a device the probe saw vanish is
			// still present until the scanner corroborates (D018), so it
			// keeps the tray green.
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

		return trayIconNeutral
	}
}

// applyTrayIcon publishes the tray mark for the aggregate device state,
// skipping re-publication when the static state mark did not change (every
// DevicesChanged event reaches this path — re-rasterizing an identical
// icon would only churn the panel). The neutral themed mark is always
// re-sent: Fyne rasterizes it in the current scheme's colors, so a
// color-scheme flip needs a fresh SetSystemTrayIcon to re-tint (D016).
// Must run on the UI goroutine (it reads UI state without locks).
func (m *MainWindow) applyTrayIcon() {
	if m.tray == nil {
		return
	}

	icon := trayIconFor(m.devices)

	if icon == m.lastTrayIcon && icon != trayIconNeutral {
		return
	}

	m.lastTrayIcon = icon
	m.tray.SetSystemTrayIcon(icon)
}
