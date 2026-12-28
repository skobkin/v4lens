package ui

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/app"
)

// fits checks that the top dialog shows the whole of long inside the window.
func fits(t *testing.T, m *MainWindow, long string) {
	t.Helper()

	found := false

	for _, o := range test.LaidOutObjects(m.win.Canvas().Overlays().Top()) {
		l, ok := o.(*widget.Label)
		if !ok || !l.Visible() || !strings.Contains(l.Text, long) {
			continue
		}

		found = true
		pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(l)
		line := fyne.MeasureText("A", 14, fyne.TextStyle{}).Height

		if pos.X < 0 || pos.X+l.Size().Width > defaultWidth {
			t.Fatalf("label runs from %v to %v", pos.X, pos.X+l.Size().Width)
		}

		if l.Size().Height < 2*line || l.Size().Height < l.MinSize().Height {
			t.Fatalf("label %v high, needs %v", l.Size().Height, l.MinSize().Height)
		}
	}

	if !found {
		t.Fatalf("no label with %q", long)
	}
}

func TestLongNamesDoNotWidenTheDialogs(t *testing.T) {
	name := strings.Repeat("Видеозвонки ", 8) + "1"

	t.Run("rename clash", func(t *testing.T) {
		f := newUIFixture(t)
		m := f.window
		m.fa.Settings().SetTheme(newTheme())
		m.win.Resize(fyne.NewSize(defaultWidth, 640))
		m.onEvent(f.deviceEvent())
		m.actions.askRename(fixtureKey, "a", name, "A profile named "+quoted(name)+" already exists.")
		fits(t, m, "already exists")
	})

	t.Run("result", func(t *testing.T) {
		f := newUIFixture(t)
		m := f.window
		m.fa.Settings().SetTheme(newTheme())
		m.win.Resize(fyne.NewSize(defaultWidth, 640))
		m.onEvent(f.deviceEvent())

		res := failedResult()
		res.Profile = name
		res.Capture.Reason = `profile "` + name + `" could not be read: open /home/user/.config/v4lens/profiles/x/y.yaml: permission denied`
		m.onEvent(app.ApplyFinished{Key: fixtureKey, Result: res})
		fits(t, m, "permission denied")
		fits(t, m, "— profile")
	})
}
