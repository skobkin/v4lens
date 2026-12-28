package ui

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

// overlayObject finds the first widget of the top dialog that match accepts.
func overlayObject[T fyne.CanvasObject](t *testing.T, m *MainWindow, match func(T) bool) T {
	t.Helper()

	top := m.win.Canvas().Overlays().Top()
	if top != nil {
		for _, o := range test.LaidOutObjects(top) {
			if x, ok := o.(T); ok && x.Visible() && match(x) {
				return x
			}
		}
	}

	var zero T

	t.Fatalf("no such %T in the dialog: %q", zero, overlayText(m))

	return zero
}

func tapButton(t *testing.T, m *MainWindow, text string) {
	t.Helper()
	test.Tap(overlayObject(t, m, func(b *widget.Button) bool { return b.Text == text }))
}

func dialogEntry(t *testing.T, m *MainWindow) *widget.Entry {
	t.Helper()

	return overlayObject(t, m, func(*widget.Entry) bool { return true })
}

// saveAsName goes through the Save As dialog.
func (r *controlRig) saveAsName(name string) {
	r.t.Helper()
	r.m.actions.saveAs()
	dialogEntry(r.t, r.m).SetText(name)
	tapButton(r.t, r.m, "Save")
}

func (r *controlRig) listed(want ...string) func() bool {
	return func() bool { return slices.Equal(r.m.profileSel.Options, want) }
}

func (r *controlRig) storedBrightness(name string) int64 {
	p, err := r.store.Load(r.m.selected, name)
	if err != nil {
		return -1
	}

	for _, c := range p.Controls {
		if c.ID == idBright {
			return c.Value.Int
		}
	}

	return -1
}

func (r *controlRig) trayProfiles() (names []string, checked string) {
	for _, it := range r.m.buildTrayMenu().Items {
		if it.ChildMenu == nil || it.Label != r.m.displayName(r.m.selected) {
			continue
		}

		for _, c := range it.ChildMenu.Items {
			names = append(names, c.Label)

			if c.Checked {
				checked = c.Label
			}
		}
	}

	return names, checked
}

func TestNamesAreKeptAsTyped(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))

	for i, name := range []string{"Video-calls", "Video calls", "Видео звонки", `-draft "2".`} {
		drag(r.slider(idBright), float64(60+i))
		r.settle()
		r.saveAsName("  " + name + " ")
		r.until(name+" is saved and selected", func() bool {
			return r.shows(name) && r.storedBrightness(name) == int64(60+i) && footerHas(r, `Saved "`+name+`"`)
		})
	}

	want := []string{`-draft "2".`, "Video calls", "Video-calls", "Видео звонки"}
	r.until("all are listed", r.listed(want...))

	if names, _ := r.trayProfiles(); !slices.Equal(names, want) {
		t.Fatalf("tray = %q", names)
	}

	for i, name := range []string{"Video-calls", "Video calls", "Видео звонки", `-draft "2".`} {
		r.m.profileSel.SetSelected(name)
		r.until(name+" is applied", func() bool {
			return r.cams[0].value(idBright) == int64(60+i) && footerHas(r, `Profile "`+name+`" applied`)
		})
	}
}

func TestSaveAsAsksBeforeReplacing(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.saveAsName("Desk")
	r.until("Desk is saved", func() bool { return r.storedBrightness("Desk") == 50 })

	drag(r.slider(idBright), 80)
	r.settle()

	r.saveAsName("Desk")
	r.until("it asks", func() bool { return strings.Contains(overlayText(r.m), "already exists") })
	tapButton(t, r.m, "No")
	r.drain(200 * time.Millisecond)

	if got := r.storedBrightness("Desk"); got != 50 {
		t.Fatalf("stored %d after declining", got)
	}

	r.saveAsName("Desk")
	r.until("it asks again", func() bool { return dialogs(r.m) == 1 })
	tapButton(t, r.m, "Yes")
	r.until("Desk is replaced", func() bool { return r.storedBrightness("Desk") == 80 })
}

func TestRenameAndDeleteUpdateSelectorDefaultAndTray(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.saveAsName("foo")
	r.until("foo is selected", func() bool { return r.shows("foo") })
	r.m.actions.setDefault()
	r.until("foo is the default", r.m.defaultMark.Visible)

	rename := func(to string) {
		t.Helper()
		r.m.actions.rename()
		dialogEntry(t, r.m).SetText(to)
		tapButton(t, r.m, "Rename")
	}

	rename("foo.")
	r.until("the new name shows", func() bool { return r.shows("foo.") && r.listed("foo.")() && r.m.defaultMark.Visible() })

	if names, checked := r.trayProfiles(); !slices.Equal(names, []string{"foo."}) || checked != "foo." {
		t.Fatalf("tray = %q, default %q", names, checked)
	}

	r.save(r.m.selected, brightProfile("bar", 1))
	rename("bar")
	r.until("the clash is reported", func() bool { return strings.Contains(overlayText(r.m), "already exists") })

	if got := dialogEntry(t, r.m).Text; got != "bar" {
		t.Fatalf("typed text = %q", got)
	}

	tapButton(t, r.m, "Cancel")

	if !r.shows("foo.") || r.storedBrightness("bar") != 1 {
		t.Fatalf("shows %q, bar = %d", r.m.profileName, r.storedBrightness("bar"))
	}

	r.m.actions.remove()
	tapButton(t, r.m, "Yes")
	r.until("foo. is gone", func() bool {
		return r.m.profileName == "" && r.m.profileSel.Selected == "" && r.listed("bar")() && !r.m.defaultMark.Visible()
	})

	if names, checked := r.trayProfiles(); !slices.Equal(names, []string{"bar"}) || checked != "" {
		t.Fatalf("tray = %q, default %q", names, checked)
	}

	if def := r.a.DefaultProfile(r.m.selected); def != "" {
		t.Fatalf("default = %q", def)
	}
}

func TestSetDefaultTogglesOff(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.saveAsName("Desk")
	r.until("Desk is selected", func() bool { return r.shows("Desk") })

	r.m.actions.setDefault()
	r.until("the default is set", r.m.defaultMark.Visible)

	r.m.actions.setDefault()
	r.until("the default is cleared", func() bool { return !r.m.defaultMark.Visible() })

	if def := r.a.DefaultProfile(r.m.selected); def != "" {
		t.Fatalf("default = %q", def)
	}
}

func TestSaveReadsTheDeviceOffTheUIThread(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.saveAsName("Desk")
	r.until("Desk is selected", func() bool { return r.shows("Desk") })
	r.settle()

	held, release := r.cams[0].holdRead(t)

	start := time.Now()
	r.m.saveBtn.OnTapped()

	if d := time.Since(start); d > time.Second {
		t.Fatalf("Save blocked for %v", d)
	}

	<-held
	release()
	r.until("the save is reported", func() bool { return footerHas(r, `Saved "Desk"`) })
}

func TestSaveAsWaitsForPendingWrites(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	release := r.cams[0].hold(t)

	drag(r.slider(idBright), 90)
	r.saveAsName("Desk")
	r.drain(100 * time.Millisecond)
	release()

	r.until("the written value is saved", func() bool { return r.storedBrightness("Desk") == 90 })
}

func TestSaveNamesWhatCouldNotBeRead(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.cams[0].failReads(nil, errInjected)
	r.saveAsName("Desk")
	r.until("the save is reported", func() bool {
		return footerHas(r, `Saved "Desk"; could not read: capture format (any previous values kept)`)
	})
}

func TestSaveAsBesideAnOldSpellingDoesNotAskToReplace(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	key := r.m.selected
	r.save(key, brightProfile("Video-calls", 70))

	// An earlier version wrote this file name for a name with a space.
	path, err := r.store.Path(key, "Video-calls")
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}

	old := strings.Replace(string(data), "name: Video-calls", "name: Video calls", 1)
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}

	r.saveAsName("Video calls")
	r.until("saved without a question", func() bool { return r.shows("Video calls") })

	if r.storedBrightness("Video calls") != 50 || r.storedBrightness("Video-calls") != 70 {
		t.Fatalf("new %d, old %d", r.storedBrightness("Video calls"), r.storedBrightness("Video-calls"))
	}
}
