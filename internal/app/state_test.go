package app

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/profile"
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

func TestDeleteAndRenameFollowARawNameDefault(t *testing.T) {
	setup := func(t *testing.T) *App {
		t.Helper()

		a, _, _ := hookApp(t, nil)

		// An earlier version kept "-foo" in foo.yaml and as the default.
		if err := a.ProfileStore().Save(testKey, &profile.Profile{Name: "foo"}); err != nil {
			t.Fatal(err)
		}

		path, err := a.ProfileStore().Path(testKey, "foo")
		if err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte("name: -foo\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := a.SetDefaultProfile(testKey, "-foo"); err != nil {
			t.Fatal(err)
		}

		return a
	}

	t.Run("delete", func(t *testing.T) {
		a := setup(t)

		if err := a.DeleteProfile(testKey, "foo"); err != nil {
			t.Fatal(err)
		}

		if got := a.DefaultProfile(testKey); got != "" {
			t.Fatalf("default = %q", got)
		}
	})

	t.Run("save", func(t *testing.T) {
		a := setup(t)

		if _, err := a.SaveProfile(testKey, "foo"); err != nil {
			t.Fatal(err)
		}

		if got := a.DefaultProfile(testKey); got != "foo" || !a.ProfileExists(testKey, got) {
			t.Fatalf("default = %q", got)
		}
	})

	t.Run("rename", func(t *testing.T) {
		a := setup(t)

		if err := a.RenameProfile(testKey, "foo", "bar"); err != nil {
			t.Fatal(err)
		}

		if got := a.DefaultProfile(testKey); got != "bar" {
			t.Fatalf("default = %q", got)
		}
	})
}
