package ui

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/platform"
	"git.skobk.in/skobkin/v4lens/internal/resources"
)

// Tray integration: a flat menu (two levels max, no app-name header)
// rebuilt on device/preference events via SetSystemTrayMenu. Profile items
// carry the checkmark on the device's DEFAULT profile (the durable state
// V4Lens can truthfully reconstruct); tapping a profile applies it.
func (m *MainWindow) setupTray() {
	desk, ok := m.fa.(desktop.App)
	if !ok {
		m.log.Debug("system tray unavailable (app does not implement desktop.App)")

		return
	}

	m.tray = desk
	m.rebuildTray()
}

// rebuildTray re-renders the tray menu from current UI state. Must run on
// the UI goroutine (it reads UI state without locks).
func (m *MainWindow) rebuildTray() {
	if m.tray == nil {
		return
	}

	// Publishing a menu can close the open one, so only changes are sent. The
	// signature includes the camera keys: actions are bound to them.
	menu := m.buildTrayMenu()

	var sig strings.Builder

	sig.WriteString(strings.Join(m.connectedDeviceKeys(), "\x00"))
	writeMenuSignature(&sig, menu)

	if sig.String() == m.traySig {
		return
	}

	m.traySig = sig.String()

	// Always the same menu: once the tray is up, Fyne publishes the first one
	// it was given again, which may be after later ones.
	if m.trayMenu == nil {
		m.trayMenu = menu
	} else {
		m.trayMenu.Items = menu.Items
	}

	m.tray.SetSystemTrayMenu(m.trayMenu)
}

func writeMenuSignature(b *strings.Builder, menu *fyne.Menu) {
	for _, it := range menu.Items {
		fmt.Fprintf(b, "\n%q %t %t %t", it.Label, it.IsSeparator, it.Disabled, it.Checked)

		if it.ChildMenu != nil {
			b.WriteString(" {")
			writeMenuSignature(b, it.ChildMenu)
			b.WriteString("}")
		}
	}
}

// buildTrayMenu assembles the menu from the current device list and
// preferences. Pure with respect to device state — no device I/O.
func (m *MainWindow) buildTrayMenu() *fyne.Menu {
	open := fyne.NewMenuItemWithIcon("Open", theme.FolderOpenIcon(), m.showMainWindow)

	items := []*fyne.MenuItem{
		open,
		m.buildTrayPreviewItem(),
		fyne.NewMenuItemSeparator(),
	}

	for _, d := range m.devices {
		if !d.Connected {
			continue
		}

		items = append(items, m.buildTrayDeviceItem(d))
	}

	items = append(items,
		fyne.NewMenuItemSeparator(),
		m.buildTrayAutostartItem(),
		m.buildTrayApplyOnStartItem(),
		m.buildTrayUpdateItem(),
		fyne.NewMenuItemWithIcon("Preferences…", theme.SettingsIcon(), m.showPreferences),
		m.buildTrayQuitItem(),
	)

	return fyne.NewMenu("", items...)
}

// buildTrayUpdateItem is the manual update check, or the announcement of an
// update found while the window was hidden. It is disabled while a manual
// check is in flight (the menu is republished when that changes).
func (m *MainWindow) buildTrayUpdateItem() *fyne.MenuItem {
	item := fyne.NewMenuItemWithIcon(m.updateItemLabel(), theme.DownloadIcon(), m.onUpdateItem)
	item.Disabled = m.upd.checking.Load()

	return item
}

// buildTrayQuitItem is the guarded Quit entry. IsQuit is set explicitly:
// without it Fyne appends its own Quit item (its label match is
// locale-dependent), which would bypass the install guard.
func (m *MainWindow) buildTrayQuitItem() *fyne.MenuItem {
	item := fyne.NewMenuItemWithIcon("Quit", theme.NewThemedResource(resources.PowerIcon), m.onQuit)
	item.IsQuit = true

	return item
}

// buildTrayPreviewItem is a direct action with exactly one usable device,
// a submenu with several, disabled with none.
func (m *MainWindow) buildTrayPreviewItem() *fyne.MenuItem {
	connected := m.connectedDeviceKeys()

	item := fyne.NewMenuItemWithIcon("Preview", theme.MediaPlayIcon(), nil)

	switch len(connected) {
	case 0:
		item.Disabled = true
	case 1:
		key := connected[0]
		item.Action = func() { m.previewDevice(key) }
	default:
		children := make([]*fyne.MenuItem, 0, len(connected))

		for _, key := range connected {
			k := key

			children = append(children, fyne.NewMenuItem(trayLabel(m.displayName(k)), func() { m.previewDevice(k) }))
		}

		item.ChildMenu = fyne.NewMenu("", children...)
	}

	return item
}

// buildTrayDeviceItem builds one device's profile submenu; the default
// profile (per preferences) carries the checkmark.
func (m *MainWindow) buildTrayDeviceItem(d app.DeviceView) *fyne.MenuItem {
	key := d.Identity.Key

	item := fyne.NewMenuItemWithIcon(trayLabel(m.displayName(key)), theme.NewThemedResource(resources.CameraIcon), nil)

	names := m.lib.names[key]

	if len(names) == 0 {
		empty := fyne.NewMenuItem("(no profiles)", nil)
		empty.Disabled = true
		item.ChildMenu = fyne.NewMenu("", empty)

		return item
	}

	def := m.lib.defaults[key]

	children := make([]*fyne.MenuItem, 0, len(names))

	for _, name := range names {
		n := name

		child := fyne.NewMenuItem(trayLabel(n), func() { m.applyProfileFromTray(key, n) })
		child.Checked = def == n

		children = append(children, child)
	}

	item.ChildMenu = fyne.NewMenu("", children...)

	return item
}

func (m *MainWindow) buildTrayAutostartItem() *fyne.MenuItem {
	item := fyne.NewMenuItem("Start with system", m.toggleAutostart)
	item.Checked = m.lib.autostart

	return item
}

func (m *MainWindow) buildTrayApplyOnStartItem() *fyne.MenuItem {
	item := fyne.NewMenuItem("Apply profile on start", m.toggleApplyOnStart)
	item.Checked = m.app.Prefs().ApplyOnStart

	return item
}

// ---- tray actions ----

// showMainWindow raises the main window (tray Open, second-instance
// activation).
func (m *MainWindow) showMainWindow() {
	m.windowHidden = false
	m.win.Show()
	m.win.RequestFocus()
}

func (m *MainWindow) toggleAutostart() {
	m.clearMessage()
	m.updateFooter()

	end := m.beginWork()

	m.files(func() {
		err := setAutostart(m.dirs, !platform.AutostartEnabled(m.dirs))

		m.dispatch(func() {
			defer end()

			if err != nil {
				m.reportError("", err, true)
			}

			m.refreshProfiles()
		})
	})
}

func (m *MainWindow) toggleApplyOnStart() {
	m.clearMessage()
	m.updateFooter()

	end := m.beginWork()

	m.files(func() {
		err := m.app.ChangePrefs(func(prefs *config.Prefs) { prefs.ApplyOnStart = !prefs.ApplyOnStart })

		m.dispatch(func() {
			defer end()

			if err != nil {
				m.reportError("", err, true)
			}

			m.rebuildTray()
		})
	})
}

// applyProfileFromTray applies a profile from the tray: the device becomes
// the selected context, then the standard apply path runs.
func (m *MainWindow) applyProfileFromTray(key, name string) {
	if key == "" || name == "" {
		return
	}

	if key != m.selected {
		m.selectDevice(key)
	}

	m.chooseProfile(name)
}

// ---- small state helpers (UI goroutine) ----

func (m *MainWindow) connectedDeviceKeys() []string {
	keys := make([]string, 0, len(m.devices))

	for _, d := range m.devices {
		if d.Connected {
			keys = append(keys, d.Identity.Key)
		}
	}

	return keys
}

// trayLabel keeps a name as typed in a D-Bus menu, where a single underscore
// marks the next letter as a mnemonic and is not shown. Neither Fyne nor the
// tray library escapes it.
func trayLabel(name string) string {
	return strings.ReplaceAll(name, "_", "__")
}

// displayName is deviceName, falling back to the key.
func (m *MainWindow) displayName(key string) string {
	if name := m.deviceName(key); name != "" {
		return name
	}

	return key
}
