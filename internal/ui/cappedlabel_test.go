package ui

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// defaultWidth is the width the main window opens with.
const defaultWidth = 880

func TestStatusTextDoesNotWidenTheWindow(t *testing.T) {
	f := newUIFixture(t)
	f.window.fa.Settings().SetTheme(newTheme())
	m := f.window
	m.win.Resize(fyne.NewSize(defaultWidth, 640))

	holder := func(h string) float32 {
		m.onEvent(f.deviceEventWith(true, domain.StatusPossibleUse, h))

		return m.win.Content().MinSize().Width
	}

	m.onEvent(f.deviceEvent())

	m.win.Content().Refresh()

	if w, text := m.statusText.Size().Width, fyne.MeasureText("Available", 14, fyne.TextStyle{}); w < text.Width {
		t.Fatalf("short status is cut: %v", w)
	}

	long := holder("pipewire, wireplumber, firefox")
	longer := holder(strings.Repeat("pipewire, wireplumber, firefox, ", 10))
	t.Logf("window min width %v", long)

	if long != longer || long > defaultWidth {
		t.Fatalf("window min width %v, then %v with a longer text", long, longer)
	}

	test.Tap(m.statusText)

	if !strings.Contains(overlayText(m), m.statusText.Text) || !strings.Contains(m.statusText.Text, "wireplumber") {
		t.Fatalf("full text = %q", overlayText(m))
	}
}

func TestLongProfileNameDoesNotWidenTheWindow(t *testing.T) {
	f := newUIFixture(t)
	f.window.fa.Settings().SetTheme(newTheme())
	m := f.window
	name := strings.Repeat("Видеозвонки ", 8) + "1"

	if err := f.store.Save(fixtureKey, matchingProfile(name)); err != nil {
		t.Fatal(err)
	}

	m.onEvent(f.deviceEventWith(true, domain.StatusPossibleUse, strings.Repeat("firefox ", 20)))
	m.setProfile(name)
	m.onEvent(controlSnapshot())
	m.onEvent(formatSnapshot())
	f.q.expect()

	snap := controlSnapshot()
	snap.Values[idBright] = domain.NewIntValue(idBright, domain.TypeInteger, 9)
	m.onEvent(snap)

	if w := m.win.Content().MinSize().Width; w > defaultWidth {
		t.Fatalf("window min width = %v", w)
	}
}
