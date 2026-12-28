package ui

import (
	"slices"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// enabledItems lists the usable entries of the overflow menu.
func enabledItems(m *MainWindow) []string {
	var out []string

	for _, it := range m.overflowMenu().Items {
		if !it.Disabled {
			out = append(out, it.Label)
		}
	}

	return out
}

func TestOverflowMenuOffersOnlyWhatApplies(t *testing.T) {
	f := newUIFixture(t)
	m := f.window

	always := []string{"Preferences…", "Check for updates…"}
	expect := func(state string, want ...string) {
		t.Helper()

		if got := enabledItems(m); !slices.Equal(got, append(want, always...)) {
			t.Fatalf("%s: enabled %q", state, got)
		}
	}

	expect("no device")

	m.onEvent(f.deviceEvent())
	expect("no profile", "Save profile as…")

	if err := f.store.Save(fixtureKey, matchingProfile("Desk")); err != nil {
		t.Fatal(err)
	}

	m.setProfile("Desk")
	expect("a profile", "Apply selected profile now", "Save profile as…", "Rename profile…",
		"Set selected as default", "Delete profile…")

	if err := f.app.SetDefaultProfile(fixtureKey, "Desk"); err != nil {
		t.Fatal(err)
	}

	m.refreshProfiles()
	expect("the default", "Apply selected profile now", "Save profile as…", "Rename profile…",
		"Clear default", "Delete profile…")

	m.onEvent(f.deviceEventWith(false, domain.StatusDisconnected, ""))
	expect("disconnected", "Rename profile…", "Clear default", "Delete profile…")
}
