package ui

import (
	"bytes"
	"os"
	"slices"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// brightProfile sets only the brightness, so that each apply of it is one
// write the fake camera counts.
func brightProfile(name string, v int64) *profile.Profile {
	return &profile.Profile{
		Name: name,
		Controls: []profile.ControlSetting{
			{ID: idBright, Name: "Brightness", Value: domain.NewIntValue(idBright, domain.TypeInteger, v)},
		},
	}
}

func (r *controlRig) save(key string, p *profile.Profile) {
	r.t.Helper()

	if err := r.store.Save(key, p); err != nil {
		r.t.Fatal(err)
	}
}

// shows reports whether the picker and the window agree on the profile.
func (r *controlRig) shows(name string) bool {
	return r.m.profileName == name && r.m.profileSel.Selected == name
}

func TestStartupDefaultIsShownAsSelected(t *testing.T) {
	r := newControlRigWith(t, func(r *controlRig, key string) {
		r.save(key, brightProfile("Desk", 70))

		if err := r.a.SetDefaultProfile(key, "Desk"); err != nil {
			t.Fatal(err)
		}
	}, rigCamera("Cam A"))

	r.until("the default is shown", func() bool { return r.shows("Desk") && r.m.defaultMark.Visible() })
	r.drain(100 * time.Millisecond)

	if n := r.cams[0].writes(idBright); n != 1 {
		t.Fatalf("the profile was applied %d times", n)
	}
}

func TestWindowOpenedLaterShowsTheAppliedProfile(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	key := r.m.selected
	r.save(key, brightProfile("Desk", 70))

	if _, err := r.a.ApplyProfile(key, "Desk"); err != nil {
		t.Fatal(err)
	}

	late := NewMainWindow(r.m.fa, r.a, r.m.dirs, discardLogger())
	late.Dispatch = r.m.Dispatch
	late.format.Dispatch = r.m.Dispatch
	late.Start()
	t.Cleanup(late.stopCoalescer)

	r.until("the late window shows it", func() bool {
		return late.profileName == "Desk" && late.profileSel.Selected == "Desk"
	})

	if n := r.cams[0].writes(idBright); n != 1 {
		t.Fatalf("the profile was applied %d times", n)
	}
}

func TestSwitchingDevicesKeepsEachProfileWithoutApplying(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))
	a, b := r.keyOf(0), r.keyOf(1)

	r.save(a, brightProfile("Desk", 61))
	r.save(b, brightProfile("Night", 62))
	r.m.refreshProfiles()
	r.until("A's profiles are listed", func() bool { return slices.Contains(r.m.profileSel.Options, "Desk") })

	r.m.profileSel.SetSelected("Desk")
	r.until("A is set", func() bool { return r.cams[0].value(idBright) == 61 })

	r.m.applyProfileFromTray(b, "Night")
	r.until("the tray choice is shown", func() bool {
		return r.m.selected == b && r.shows("Night") && r.cams[1].value(idBright) == 62
	})

	for _, key := range []string{a, b, a} {
		r.m.selectDevice(key)
		r.drain(100 * time.Millisecond)

		if want := map[string]string{a: "Desk", b: "Night"}[key]; !r.shows(want) {
			t.Fatalf("device %s shows %q/%q, want %q", key, r.m.profileName, r.m.profileSel.Selected, want)
		}
	}

	if na, nb := r.cams[0].writes(idBright), r.cams[1].writes(idBright); na != 1 || nb != 1 {
		t.Fatalf("applies: A %d, B %d, want one each", na, nb)
	}
}

func TestDisconnectedCameraProfileIsOnlySelected(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	key := r.m.selected
	r.save(key, brightProfile("Desk", 70))
	r.unplug(0)
	r.until("the camera is gone", func() bool { return !r.m.connected })
	r.until("its profiles stay listed", func() bool {
		return slices.Contains(r.m.profileSel.Options, "Desk") && !r.m.profileSel.Disabled()
	})

	r.m.profileSel.SetSelected("Desk")
	r.drain(100 * time.Millisecond)

	if !r.shows("Desk") || r.cams[0].writes(idBright) != 0 {
		t.Fatalf("shown %q, %d writes", r.m.profileSel.Selected, r.cams[0].writes(idBright))
	}

	if !footerHas(r, "nothing applied") {
		t.Fatalf("footer = %q", r.m.footerMsg.Text)
	}

	if !r.m.saveBtn.Disabled() || !r.m.previewBtn.Disabled() {
		t.Fatal("Save and Preview need the camera")
	}

	if len(r.m.win.Canvas().Overlays().List()) != 0 {
		t.Fatal("selecting opened a dialog")
	}
}

// fakeTray records what the tray was given.
type fakeTray struct {
	desktop.App
	menus []*fyne.Menu
}

func (f *fakeTray) SetSystemTrayMenu(m *fyne.Menu)  { f.menus = append(f.menus, m) }
func (f *fakeTray) SetSystemTrayIcon(fyne.Resource) {}

func TestTrayIsRebuiltOnlyForChanges(t *testing.T) {
	f := newUIFixture(t)
	m := f.window
	tray := &fakeTray{}
	m.tray = tray

	m.onEvent(f.deviceEvent())
	built := len(tray.menus)

	m.onEvent(f.deviceEvent())
	m.onEvent(f.deviceEvent())

	if built == 0 || len(tray.menus) != built {
		t.Fatalf("menus set: %d after the first event, %d after heartbeats", built, len(tray.menus))
	}

	if err := f.store.Save(fixtureKey, matchingProfile("day")); err != nil {
		t.Fatal(err)
	}

	m.onEvent(f.deviceEvent())

	if len(tray.menus) != built+1 {
		t.Fatalf("a new profile set %d menus, want one more", len(tray.menus)-built)
	}

	children := tray.menus[len(tray.menus)-1].Items[3].ChildMenu.Items
	if len(children) != 1 || children[0].Label != "day" {
		t.Fatalf("tray profiles = %+v", children)
	}

	// Another camera under the same label must not keep the old actions.
	other := app.DevicesChanged{Devices: []app.DeviceView{{
		Identity:  domain.DeviceIdentity{Key: "other", DisplayName: "Synthetic Cam 4K"},
		Status:    domain.StatusAvailable,
		Connected: true,
	}}}
	n := len(tray.menus)
	m.onEvent(other)

	if len(tray.menus) == n {
		t.Fatal("another camera did not rebuild the tray")
	}
}

// Once the tray is up Fyne publishes the first menu it was given again, which
// may be after the cameras were found.
func TestFirstTrayMenuFollowsLaterOnes(t *testing.T) {
	f := newUIFixture(t)
	tray := &fakeTray{}
	f.window.tray = tray

	f.window.rebuildTray()
	f.window.onEvent(f.deviceEvent())

	first := tray.menus[0]
	if !slices.ContainsFunc(first.Items, func(it *fyne.MenuItem) bool { return it.Label == "Synthetic Cam 4K" }) {
		t.Fatalf("the first menu lacks the camera: %+v", first.Items)
	}
}

// Older versions recorded names with leading or trailing "-" and "." that the
// file name lost.
func TestOldNameOfADefaultShowsAsListed(t *testing.T) {
	r := newControlRigWith(t, func(r *controlRig, key string) {
		r.save(key, brightProfile("foo", 70))

		path, err := r.store.Path(key, "foo")
		if err != nil {
			t.Fatal(err)
		}

		data, err := os.ReadFile(path) //nolint:gosec // test file
		if err != nil {
			t.Fatal(err)
		}

		data = bytes.Replace(data, []byte("name: foo"), []byte("name: -foo."), 1)
		if err := os.WriteFile(path, data, 0o600); err != nil { //nolint:gosec // test file
			t.Fatal(err)
		}

		if err := r.a.SetDefaultProfile(key, "-foo."); err != nil {
			t.Fatal(err)
		}
	}, rigCamera("Cam A"))

	r.until("it shows under its listed name", func() bool {
		return r.shows("foo") && r.m.defaultMark.Visible()
	})
}

func TestADroppedApplyOutcomeIsHealed(t *testing.T) {
	f := newUIFixture(t)
	m := f.window
	for _, name := range []string{"Old", "New"} {
		if err := f.store.Save(fixtureKey, brightProfile(name, 1)); err != nil {
			t.Fatal(err)
		}
	}

	m.onEvent(f.deviceEvent())
	m.setProfile("Old")

	// The event telling of a later apply never arrived.
	f.app.SetCurrentProfile(fixtureKey, "New")
	m.onEvent(f.deviceEvent())

	if m.profileName != "New" || m.profileSel.Selected != "New" {
		t.Fatalf("selected %q, shown %q", m.profileName, m.profileSel.Selected)
	}
}

func TestAPickThatMatchesNoCameraResyncsTheSelector(t *testing.T) {
	f := newUIFixture(t)
	m := f.window
	m.onEvent(f.deviceEvent())
	want := m.deviceSel.Selected

	// An open popup can still offer a label the camera no longer has.
	m.deviceSel.Selected = "Gone camera"
	m.deviceSel.OnChanged("Gone camera")

	if m.deviceSel.Selected != want {
		t.Fatalf("selector %q, want %q", m.deviceSel.Selected, want)
	}
}

// Tray hosts read a single underscore as a mnemonic marker and drop it.
func TestTrayNamesKeepTheirUnderscores(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam_A"), rigCamera("Cam_B"))
	r.save(r.m.selected, brightProfile("a_b", 61))
	r.m.refreshProfiles()
	r.until("listed", func() bool { return len(r.m.profileSel.Options) == 1 })

	var labels []string

	var walk func(*fyne.Menu)

	walk = func(m *fyne.Menu) {
		for _, it := range m.Items {
			labels = append(labels, it.Label)

			if it.ChildMenu != nil {
				walk(it.ChildMenu)
			}
		}
	}
	walk(r.m.buildTrayMenu())

	for _, want := range []string{"Cam__A", "Cam__B", "a__b"} {
		if !slices.Contains(labels, want) {
			t.Errorf("no %q in %q", want, labels)
		}
	}

	if slices.Contains(labels, "Cam_A") || r.m.deviceSel.Selected != "Cam_A" {
		t.Errorf("labels %q, selector %q", labels, r.m.deviceSel.Selected)
	}
}
