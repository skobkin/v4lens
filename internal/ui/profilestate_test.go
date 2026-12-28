package ui

import (
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

func TestDirtyCheckWithoutFormatSnapshot(t *testing.T) {
	f := newUIFixture(t)

	if err := f.store.Save(fixtureKey, &profile.Profile{
		Name: "NoCapture",
		Controls: []profile.ControlSetting{
			{ID: 0x00980900, Value: domain.NewIntValue(0x00980900, domain.TypeInteger, 5)},
		},
	}); err != nil {
		t.Fatal(err)
	}

	snap := controlSnapshot()
	f.window.selected, f.window.profileName, f.window.snap = fixtureKey, "NoCapture", &snap

	if got := f.window.profileDiffs(); got != 0 {
		t.Fatalf("profileDiffs = %d, want 0", got)
	}
}

func TestDirtyCheckIgnoresInactiveControls(t *testing.T) {
	f := newUIFixture(t)

	if err := f.store.Save(fixtureKey, &profile.Profile{
		Name: "Manual",
		Controls: []profile.ControlSetting{
			{ID: 0x00980900, Value: domain.NewIntValue(0x00980900, domain.TypeInteger, 9)},
		},
	}); err != nil {
		t.Fatal(err)
	}

	snap := controlSnapshot()
	snap.Descriptors[0].CurFlags = domain.FlagInactive
	f.window.selected, f.window.profileName, f.window.snap = fixtureKey, "Manual", &snap

	if got := f.window.profileDiffs(); got != 0 {
		t.Fatalf("profileDiffs = %d, want 0", got)
	}
}

// A value that could not be read neither differs nor matches.
func TestDirtyCheckWithUnreadControl(t *testing.T) {
	f := newUIFixture(t)

	if err := f.store.Save(fixtureKey, &profile.Profile{
		Name: "Desk",
		Controls: []profile.ControlSetting{
			{ID: 0x00980900, Value: domain.NewIntValue(0x00980900, domain.TypeInteger, 5)},
		},
	}); err != nil {
		t.Fatal(err)
	}

	snap := controlSnapshot()
	delete(snap.Values, 0x00980900)
	f.window.selected, f.window.profileName, f.window.snap = fixtureKey, "Desk", &snap

	if got := f.window.profileDiffs(); got != -1 {
		t.Fatalf("profileDiffs = %d, want -1", got)
	}
}
