package ui

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/app"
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

	// The popup wraps the text instead of running out of the window.
	top := m.win.Canvas().Overlays().Top()
	for _, o := range test.LaidOutObjects(top) {
		if l, ok := o.(*widget.Label); ok {
			if w := l.Size().Width; w > defaultWidth/2 || w < 100 {
				t.Fatalf("popup text width = %v", w)
			}
		}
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

	if err := f.app.SetDefaultProfile(fixtureKey, name); err != nil {
		t.Fatal(err)
	}

	// The worst case: the default mark, the longest status, a long title, the
	// warning, the hint and the button as it reads in the application.
	m.previewBtn.SetText("Preview")
	ev := f.deviceEventWith(true, domain.StatusPossibleUse, strings.Repeat("firefox ", 20))
	ev.Inaccessible = []app.InaccessibleCamera{{Name: "Cam B", Node: "/dev/video2"}}
	m.onEvent(ev)
	m.setProfile(name)
	m.onEvent(controlSnapshot())
	m.onEvent(formatSnapshot())
	f.q.expect()

	snap := controlSnapshot()
	snap.Values[idBright] = domain.NewIntValue(idBright, domain.TypeInteger, 9)
	m.onEvent(snap)

	if !m.warnText.Visible() || !m.accessHint.Visible() || !m.defaultMark.Visible() {
		t.Fatalf("warning %t, hint %t, default mark %t", m.warnText.Visible(), m.accessHint.Visible(), m.defaultMark.Visible())
	}

	// Some room is left for fonts and themes wider than the test one.
	if w := m.win.Content().MinSize().Width; w > defaultWidth-20 {
		t.Fatalf("window min width = %v", w)
	}

	m.win.Resize(fyne.NewSize(defaultWidth, 640))

	m.win.Content().Refresh()

	if need := m.defaultMark.MinSize().Width; m.defaultMark.Size().Width < need {
		t.Fatalf("default mark %v wide, needs %v", m.defaultMark.Size().Width, need)
	}
}

func TestFooterMessagesFitBesideTheWarning(t *testing.T) {
	f := newUIFixture(t)
	f.window.fa.Settings().SetTheme(newTheme())
	m := f.window
	m.win.Resize(fyne.NewSize(defaultWidth, 640))

	if err := f.store.Save(fixtureKey, matchingProfile("Desk")); err != nil {
		t.Fatal(err)
	}

	m.onEvent(f.deviceEvent())
	m.setProfile("Desk")
	m.onEvent(controlSnapshot())
	m.onEvent(formatSnapshot())
	f.q.expect()

	snap := controlSnapshot()
	snap.Values[idBright] = domain.NewIntValue(idBright, domain.TypeInteger, 9)
	m.onEvent(snap)

	if !m.warnText.Visible() {
		t.Fatal("no warning")
	}

	height := m.footerBar.MinSize().Height
	uncut := func() bool {
		need := fyne.MeasureText(m.footerMsg.Text, 14, fyne.TextStyle{}).Width + 2*theme.InnerPadding()

		return m.footerMsg.Size().Width >= need
	}

	for _, msg := range []string{
		"Write failed: device or resource busy",
		`Profile "Desk" applied; 2 inactive controls skipped.`,
	} {
		m.setError(msg)
		m.footerBar.Refresh()

		if !uncut() {
			t.Fatalf("%q is cut to %v", msg, m.footerMsg.Size().Width)
		}

		test.Tap(m.footerMsg)

		if dialogs(m) != 0 {
			t.Fatal("a message that fits opens a popup")
		}
	}

	m.setError(strings.Repeat("a very long reason ", 20))
	m.footerBar.Refresh()
	test.Tap(m.footerMsg)

	if uncut() || !strings.Contains(overlayText(m), m.footerMsg.Text) {
		t.Fatalf("popup text = %q", overlayText(m))
	}

	if got := m.footerBar.MinSize().Height; got != height {
		t.Fatalf("footer height %v, was %v", got, height)
	}
}

func TestFullTextPopupsStayInsideTheWindow(t *testing.T) {
	f := newUIFixture(t)
	f.window.fa.Settings().SetTheme(newTheme())
	m := f.window
	m.onEvent(f.deviceEventWith(true, domain.StatusPossibleUse, strings.Repeat("firefox, ", 40)))
	m.win.Resize(fyne.NewSize(defaultWidth, 640))
	m.setError(strings.Repeat("device or resource busy, ", 12))

	for name, target := range map[string]fyne.Tappable{"footer message": m.footerMsg, "status": m.statusText} {
		test.Tap(target)

		top := m.win.Canvas().Overlays().Top()
		if top == nil {
			t.Fatalf("%s: no popup", name)
		}

		canvas := m.win.Canvas().Size()

		for _, o := range test.LaidOutObjects(top) {
			l, ok := o.(*widget.Label)
			if !ok {
				continue
			}

			pos, size := fyne.CurrentApp().Driver().AbsolutePositionForObject(l), l.Size()
			if pos.X < 0 || pos.Y < 0 || pos.X+size.Width > canvas.Width || pos.Y+size.Height > canvas.Height {
				t.Errorf("%s: popup text at %v, %v in a window of %v", name, pos, size, canvas)
			}

			if size.Height < l.MinSize().Height {
				t.Errorf("%s: text %v high, needs %v", name, size.Height, l.MinSize().Height)
			}
		}

		m.win.Canvas().Overlays().Remove(top)
	}
}
