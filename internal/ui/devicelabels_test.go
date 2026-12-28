package ui

import (
	"slices"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func deviceView(key, name string, connected bool) app.DeviceView {
	return app.DeviceView{Identity: domain.DeviceIdentity{Key: key, DisplayName: name}, Connected: connected}
}

func TestDeviceLabelsAreUnique(t *testing.T) {
	got := deviceLabels([]app.DeviceView{
		deviceView("a", "Cam", true),
		deviceView("b", "Cam (2)", true),
		deviceView("c", "Cam", true),
		deviceView("d", "Cam", false),
		deviceView("e", "Other", false),
	})
	want := []string{"Cam", "Cam (2)", "Cam (3)", "Cam (4) (disconnected)", "Other (disconnected)"}

	if !slices.Equal(got, want) {
		t.Fatalf("labels = %q, want %q", got, want)
	}
}

func TestSecondCameraOfTheSameNameCanBeSelected(t *testing.T) {
	r := newControlRig(t, rigCamera("HD Webcam"), rigCamera("HD Webcam"))

	if want := []string{"HD Webcam", "HD Webcam (2)"}; !slices.Equal(r.m.deviceSel.Options, want) {
		t.Fatalf("options = %q, want %q", r.m.deviceSel.Options, want)
	}

	r.m.deviceSel.SetSelectedIndex(1)

	if r.m.selected != r.keyOf(1) {
		t.Fatalf("selected %q, want the second camera", r.m.selected)
	}

	preview := r.m.buildTrayMenu().Items[1]
	if preview.ChildMenu == nil || preview.ChildMenu.Items[1].Label != "HD Webcam (2)" {
		t.Fatalf("tray preview submenu = %+v", preview.ChildMenu)
	}
}

func TestSelectorFollowsEveryDeviceSwitch(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))
	other := r.keyOf(1)

	r.m.selectDevice(other)

	if got, want := r.m.deviceSel.Selected, r.m.labels[1]; got != want {
		t.Fatalf("selector = %q, want %q", got, want)
	}
}

func TestSelectorKeepsTheDeviceWhenItsLabelChanges(t *testing.T) {
	f := newUIFixture(t)
	m := f.window

	m.onEvent(f.deviceEvent())
	m.onEvent(f.deviceEventWith(false, domain.StatusDisconnected, ""))

	if got, want := m.deviceSel.Selected, "Synthetic Cam 4K (disconnected)"; got != want || m.selected != fixtureKey {
		t.Fatalf("selector = %q (device %q), want %q", got, m.selected, want)
	}
}
