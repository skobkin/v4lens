package ui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func TestFooterMessageTakesTheFreeWidth(t *testing.T) {
	f := newUIFixture(t)
	m := f.window
	m.onEvent(f.deviceEvent())
	m.win.Resize(fyne.NewSize(880, 640))

	before := m.win.Content().MinSize().Width
	m.setError(strings.Repeat("a long message ", 30))

	if w := m.footerMsg.Size().Width; w < 400 {
		t.Fatalf("message width = %v", w)
	}

	if after := m.win.Content().MinSize().Width; after != before {
		t.Fatalf("the message widened the window: %v to %v", before, after)
	}
}

func TestFooterMessagesExpireAndErrorsStay(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.m.msgTTL = 20 * time.Millisecond

	r.m.setMessage("done")
	r.until("the message expires", func() bool { return r.m.footerMsg.Text == "" })

	r.m.setError("broken")
	r.drain(100 * time.Millisecond)

	if r.m.footerMsg.Text != "broken" {
		t.Fatalf("footer = %q, want the error to stay", r.m.footerMsg.Text)
	}

	drag(r.slider(idBright), 60)

	if footerHas(r, "broken") {
		t.Fatalf("footer = %q after the next action", r.m.footerMsg.Text)
	}
}

func TestModifiedWarningIsNotHiddenByAMessage(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.saveDesk()
	drag(r.slider(idBright), 70)
	r.until("the warning shows", func() bool { return r.m.warnText.Visible() })

	r.m.setError("broken")

	if !r.m.warnText.Visible() || !r.m.warnIcon.Visible() || r.m.footerMsg.Text != "broken" {
		t.Fatalf("warning %t, footer %q", r.m.warnText.Visible(), r.m.footerMsg.Text)
	}
}

func TestDisconnectedCameraClaimsNoMatch(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.saveDesk()
	r.unplug(0)
	r.until("the camera is gone", func() bool { return !r.m.connected })
	r.drain(100 * time.Millisecond)

	if got := r.m.profileState.Text; got != "Camera disconnected" || r.m.warnText.Visible() {
		t.Fatalf("state = %q", got)
	}
}

func TestReadFailureNoteGoesAfterReconnect(t *testing.T) {
	f := newUIFixture(t)
	m := f.window
	m.onEvent(f.deviceEvent())
	m.onEvent(controlSnapshot())
	m.onEvent(app.SnapshotFailed{Key: fixtureKey, Part: app.SnapshotControls, Err: errors.New("boom")})

	if !contains(m.footerMsg.Text, "Could not read") {
		t.Fatalf("footer = %q", m.footerMsg.Text)
	}

	m.onEvent(f.deviceEventWith(false, domain.StatusDisconnected, ""))
	m.onEvent(f.deviceEvent())
	m.onEvent(controlSnapshot())

	if contains(m.footerMsg.Text, "Could not read") {
		t.Fatalf("footer = %q after a good read", m.footerMsg.Text)
	}
}

// The dirty check runs on every write; it must not read the file each time.
func TestFooterUsesTheLoadedProfile(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	r.saveDesk()

	if err := r.store.Delete(r.m.selected, "Desk"); err != nil {
		t.Fatal(err)
	}

	r.m.updateFooter()

	if got := r.m.profileState.Text; got != "Profile matches device" || !slices.Contains(r.m.profileSel.Options, "Desk") {
		t.Fatalf("state = %q", got)
	}
}
