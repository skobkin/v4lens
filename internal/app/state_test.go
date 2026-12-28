package app

import (
	"fmt"
	"slices"
	"testing"
)

func TestPrefsDefaultsAreNotShared(t *testing.T) {
	a, _, events := hookApp(t, nil)

	in := a.Prefs()
	in.Defaults = map[string]string{"k": "mine"}

	drainExisting(events)

	if err := a.UpdatePrefs(in); err != nil {
		t.Fatal(err)
	}

	in.Defaults["k"] = "changed after update"
	a.Prefs().Defaults["k"] = "changed on a snapshot"

	published, ok := lastOf[PrefsChanged](drainExisting(events))
	if !ok {
		t.Fatal("no PrefsChanged")
	}

	published.Prefs.Defaults["k"] = "changed on an event"

	if got := a.DefaultProfile("k"); got != "mine" {
		t.Fatalf("default = %q, want mine", got)
	}
}

func TestHeartbeatPublishesSorted(t *testing.T) {
	a, _, events := hookApp(t, nil)

	for i := range 8 {
		a.deviceAppeared(identityFor(fmt.Sprintf("k%d", i)))
	}

	drainExisting(events)

	for range 10 {
		a.publishDevices(true)

		ev, ok := lastOf[DevicesChanged](drainExisting(events))
		if !ok {
			t.Fatal("no heartbeat")
		}

		var keys []string
		for _, d := range ev.Devices {
			keys = append(keys, d.Identity.Key)
		}

		if !slices.IsSorted(keys) {
			t.Fatalf("unsorted heartbeat: %v", keys)
		}
	}
}

func TestDeletingTheDefaultProfileClearsDefault(t *testing.T) {
	a, _, _ := hookApp(t, nil)

	for _, n := range []string{"Desk", "Other"} {
		if _, err := a.SaveProfile(testKey, n); err != nil {
			t.Fatal(err)
		}
	}

	if err := a.SetDefaultProfile(testKey, "Desk"); err != nil {
		t.Fatal(err)
	}

	if err := a.DeleteProfile(testKey, "Other"); err != nil {
		t.Fatal(err)
	}

	if a.DefaultProfile(testKey) != "Desk" {
		t.Fatal("deleting another profile cleared the default")
	}

	if err := a.DeleteProfile(testKey, "Desk"); err != nil {
		t.Fatal(err)
	}

	if got := a.DefaultProfile(testKey); got != "" {
		t.Fatalf("default = %q after delete", got)
	}
}
