package app

import (
	"bytes"
	"io/fs"
	"os"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

func TestCurrentProfileFollowsOperations(t *testing.T) {
	a, _, _ := hookApp(t, nil)

	current := func(want string) {
		t.Helper()

		if got := a.CurrentProfile(testKey); got != want {
			t.Fatalf("current profile = %q, want %q", got, want)
		}
	}

	current("")

	if _, err := a.SaveProfile(testKey, "Desk"); err != nil {
		t.Fatal(err)
	}

	if _, err := a.ApplyProfile(testKey, "Desk"); err != nil {
		t.Fatal(err)
	}

	current("Desk")

	// An apply that did nothing changes nothing.
	if err := a.SetDefaultProfile(testKey, "Gone"); err != nil {
		t.Fatal(err)
	}

	a.applyDefaultProfile(testKey, "reconnect")
	current("Desk")

	if err := a.RenameProfile(testKey, "Desk", "Стол"); err != nil {
		t.Fatal(err)
	}

	current("Стол")

	if err := a.DeleteProfile(testKey, "Стол"); err != nil {
		t.Fatal(err)
	}

	current("")

	a.SetCurrentProfile(testKey, "Chosen")
	current("Chosen")
}

// A default recorded by an older version can spell the name differently from
// the list.
func TestAutomaticApplyReportsTheListedName(t *testing.T) {
	a, _, events := hookApp(t, nil)

	if _, err := a.SaveProfile(testKey, "foo"); err != nil {
		t.Fatal(err)
	}

	path, err := a.ProfileStore().Path(testKey, "foo")
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}

	data = bytes.Replace(data, []byte("name: foo"), []byte("name: -foo"), 1)

	if err := os.WriteFile(path, data, 0o600); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}

	if err := a.SetDefaultProfile(testKey, "-foo"); err != nil {
		t.Fatal(err)
	}

	if got := a.ListedName(testKey, "-foo"); got != "foo" {
		t.Fatalf("listed name = %q", got)
	}

	drainExisting(events)
	a.applyDefaultProfile(testKey, "reconnect")

	ev, ok := lastOf[ApplyFinished](drainExisting(events))
	if !ok || ev.Result.Status == profile.StatusTotalFailure || ev.Result.Profile != "foo" {
		t.Fatalf("apply = %+v", ev.Result)
	}

	if got := a.CurrentProfile(testKey); got != "foo" {
		t.Fatalf("current = %q", got)
	}
}

func TestInaccessibleCameraSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		err              error
		permission, busy bool
	}{
		"permission": {err: fs.ErrPermission, permission: true},
		"busy":       {err: domain.ErrBusy, busy: true},
		"other":      {err: fs.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			a := h.newApp(func(o *Options) {
				o.OpenBackend = func(domain.DeviceIdentity) (device.Handle, error) { return nil, tc.err }
			})

			defer a.Stop()

			a.deviceAppeared(identityFor(testKey))

			got := a.Inaccessible()
			if len(got) != 1 || got[0].Permission != tc.permission || got[0].Busy != tc.busy {
				t.Fatalf("inaccessible = %+v", got)
			}
		})
	}
}
