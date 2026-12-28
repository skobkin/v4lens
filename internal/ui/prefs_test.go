package ui

import (
	"os"
	"path/filepath"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/platform"
)

func preferenceWindows(f *uiFixture) int {
	n := 0

	for _, w := range f.window.fa.Driver().AllWindows() {
		if w.Title() == "V4Lens Preferences" {
			n++
		}
	}

	return n
}

func TestPreferencesIsASingleWindow(t *testing.T) {
	f := newUIFixture(t)
	m := f.window
	start := preferenceWindows(f)

	m.showPreferences()
	first := m.prefsWin
	m.showPreferences()

	if m.prefsWin != first || preferenceWindows(f) != start+1 {
		t.Fatalf("%d preference windows", preferenceWindows(f)-start)
	}

	first.win.Close()
	m.showPreferences()

	if m.prefsWin == first {
		t.Fatal("the closed window was reused")
	}
}

func TestPreferencesStartWithSystemWritesTheEntry(t *testing.T) {
	f := newUIFixture(t)
	m := f.window

	m.showPreferences()
	p := m.prefsWin
	p.startWithSystem.SetChecked(true)
	p.apply()

	if !platform.AutostartEnabled(m.dirs) {
		t.Fatal("no autostart entry")
	}

	// The entry is the truth, not a stored flag.
	m.showPreferences()

	if !m.prefsWin.startWithSystem.Checked {
		t.Fatal("the checkbox does not show the entry")
	}

	// The tray writes the same entry, and an open window follows.
	m.toggleAutostart()

	if platform.AutostartEnabled(m.dirs) || m.prefsWin.startWithSystem.Checked {
		t.Fatalf("entry %t, checkbox %t", platform.AutostartEnabled(m.dirs), m.prefsWin.startWithSystem.Checked)
	}
}

func TestPreferencesReportsAnAutostartFailure(t *testing.T) {
	f := newUIFixture(t)
	m := f.window

	// A file where the directory belongs makes the write fail.
	if err := os.MkdirAll(filepath.Dir(m.dirs.AutostartDir()), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(m.dirs.AutostartDir(), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	m.showPreferences()
	p := m.prefsWin
	p.startWithSystem.SetChecked(true)
	p.apply()

	if p.startWithSystem.Checked || len(p.win.Canvas().Overlays().List()) != 1 || m.prefsWin != p {
		t.Fatalf("checked %t, %d dialogs", p.startWithSystem.Checked, len(p.win.Canvas().Overlays().List()))
	}
}

func TestPreferencesLogLevelAppliesAtOnce(t *testing.T) {
	f := newUIFixture(t)
	m := f.window

	var level string

	m.setLogLevel = func(name string) bool {
		level = name

		return true
	}

	m.showPreferences()
	m.prefsWin.logLevel.SetSelected("debug")
	m.prefsWin.apply()

	if level != "debug" || f.app.Prefs().LogLevel != "debug" {
		t.Fatalf("level = %q, stored %q", level, f.app.Prefs().LogLevel)
	}
}
