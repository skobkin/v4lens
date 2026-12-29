package app

import (
	"bytes"
	"io/fs"
	"os"
	"testing"
	"time"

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

// behindHeldLine runs a default apply queued behind change, both held up by an
// earlier place in the device's line.
func behindHeldLine(t *testing.T, a *App, begin func() func() error) {
	t.Helper()

	_, release := a.BeginSave(testKey, "held")
	change := begin()
	changed, applied := make(chan error, 1), make(chan struct{})

	go func() { changed <- change() }()

	go func() {
		defer close(applied)

		a.applyDefaultProfile(testKey, "reconnect")
	}()

	deadline := time.Now().Add(5 * time.Second)
	for !a.Applying(testKey) {
		if time.Now().After(deadline) {
			t.Fatal("the apply did not queue")
		}

		time.Sleep(time.Millisecond)
	}

	release()

	if err := <-changed; err != nil {
		t.Fatal(err)
	}

	<-applied
}

func TestDefaultApplyFollowsARenameAheadOfIt(t *testing.T) {
	a, _, events := hookApp(t, nil)

	if _, err := a.SaveProfile(testKey, "Desk"); err != nil {
		t.Fatal(err)
	}

	if err := a.SetDefaultProfile(testKey, "Desk"); err != nil {
		t.Fatal(err)
	}

	drainExisting(events)
	behindHeldLine(t, a, func() func() error { return a.BeginRename(testKey, "Desk", "Work") })

	ev, ok := lastOf[ApplyFinished](drainExisting(events))
	if !ok || ev.Result.Status == profile.StatusTotalFailure || ev.Result.Profile != "Work" {
		t.Fatalf("apply = %+v", ev.Result)
	}
}

// Nothing is applied after all, but the window must still hear that the wait
// is over.
func TestDefaultApplyAfterADeleteAheadOfItOnlyRefreshes(t *testing.T) {
	a, _, events := hookApp(t, nil)

	if _, err := a.SaveProfile(testKey, "Desk"); err != nil {
		t.Fatal(err)
	}

	if err := a.SetDefaultProfile(testKey, "Desk"); err != nil {
		t.Fatal(err)
	}

	drainExisting(events)
	behindHeldLine(t, a, func() func() error { return a.BeginDelete(testKey, "Desk") })

	got := drainExisting(events)
	if ev, ok := lastOf[ApplyFinished](got); ok {
		t.Fatalf("apply = %+v", ev.Result)
	}

	if _, ok := lastOf[ControlsSnapshot](got); !ok || a.Applying(testKey) {
		t.Fatalf("applying %t, events %v", a.Applying(testKey), got)
	}
}

// Following a renamed or deleted profile is not a pick of the user, so it must
// not outrank an apply asked for before it.
func TestDefaultApplyBehindARenameOrDeleteBecomesCurrent(t *testing.T) {
	for name, begin := range map[string]func(a *App) func() error{
		"rename": func(a *App) func() error { return a.BeginRename(testKey, "Desk", "Work") },
		"delete": func(a *App) func() error { return a.BeginDelete(testKey, "Desk") },
	} {
		t.Run(name, func(t *testing.T) {
			a, _, _ := hookApp(t, nil)

			for _, p := range []string{"Desk", "Night"} {
				if _, err := a.SaveProfile(testKey, p); err != nil {
					t.Fatal(err)
				}
			}

			if err := a.SetDefaultProfile(testKey, "Night"); err != nil {
				t.Fatal(err)
			}

			a.SetCurrentProfile(testKey, "Desk")

			// The ticket is taken before the change runs, as for a default apply
			// reserved while the change waits.
			change := begin(a)
			apply := a.BeginApply(testKey, "Night")

			if err := change(); err != nil {
				t.Fatal(err)
			}

			if _, err := apply(); err != nil {
				t.Fatal(err)
			}

			if got := a.CurrentProfile(testKey); got != "Night" {
				t.Fatalf("current = %q", got)
			}
		})
	}
}

// A profile picked while the rename or delete ran stays current.
func TestFollowingARenameKeepsALaterPick(t *testing.T) {
	a, _, _ := hookApp(t, nil)

	a.SetCurrentProfile(testKey, "Desk")
	a.followCurrent(testKey, "Desk", "Work")

	if got := a.CurrentProfile(testKey); got != "Work" {
		t.Fatalf("current = %q, want the new name", got)
	}

	a.SetCurrentProfile(testKey, "Night")
	a.followCurrent(testKey, "Work", "Office")

	if got := a.CurrentProfile(testKey); got != "Night" {
		t.Fatalf("current = %q, want the later pick", got)
	}
}
