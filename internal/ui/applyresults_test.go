package ui

import (
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// notifications records what the window would send to the desktop.
func notifications(m *MainWindow) *[]*fyne.Notification {
	var sent []*fyne.Notification

	m.notify = func(n *fyne.Notification) { sent = append(sent, n) }

	return &sent
}

func dialogs(m *MainWindow) int { return len(m.win.Canvas().Overlays().List()) }

// overlayText joins the labels of the top dialog.
func overlayText(m *MainWindow) string {
	var out []string

	for _, o := range m.win.Canvas().Overlays().List() {
		for _, c := range test.LaidOutObjects(o) {
			if l, ok := c.(*widget.Label); ok && l.Visible() {
				out = append(out, l.Text)
			}
		}
	}

	return strings.Join(out, "\n")
}

func failingCamera(r *controlRig) {
	r.cams[0].mu.Lock()
	r.cams[0].refused = 70
	r.cams[0].mu.Unlock()
}

// pickDesk selects a profile whose apply the camera refuses.
func (r *controlRig) pickDesk() {
	r.t.Helper()

	failingCamera(r)
	r.save(r.m.selected, brightProfile("Desk", 70))
	r.m.refreshProfiles()
	r.until("the profile is listed", func() bool { return len(r.m.profileSel.Options) == 1 })
}

func TestManualApplyProblemOpensOneDialog(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	sent := notifications(r.m)
	r.pickDesk()

	r.m.profileSel.SetSelected("Desk")
	r.until("the result shows", func() bool { return dialogs(r.m) > 0 })
	r.drain(200 * time.Millisecond)

	if dialogs(r.m) != 1 || len(*sent) != 0 {
		t.Fatalf("%d dialogs, %d notifications", dialogs(r.m), len(*sent))
	}
}

func TestProblemsWhileHiddenAreNotified(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	sent := notifications(r.m)
	r.pickDesk()
	r.m.onClose()

	r.m.applyProfileFromTray(r.m.selected, "Desk")
	r.until("a notification is sent", func() bool { return len(*sent) > 0 })
	r.drain(200 * time.Millisecond)

	if dialogs(r.m) != 0 || len(*sent) != 1 {
		t.Fatalf("%d dialogs, %d notifications", dialogs(r.m), len(*sent))
	}

	if n := (*sent)[0]; n.Title != "V4Lens — Cam A" || !strings.Contains(n.Content, `"Desk"`) {
		t.Fatalf("notification = %q / %q", n.Title, n.Content)
	}
}

func TestAWindowNeverShownCountsAsHidden(t *testing.T) {
	f := newUIFixture(t)

	m := NewMainWindow(f.window.fa, f.app, f.window.dirs, discardLogger())
	m.Dispatch, m.files = f.window.Dispatch, f.window.files
	sent := notifications(m)

	m.onEvent(f.deviceEvent())
	m.onEvent(app.ApplyFinished{Key: fixtureKey, Result: failedResult(), Notify: true})

	if dialogs(m) != 0 || len(*sent) != 1 {
		t.Fatalf("%d dialogs, %d notifications", dialogs(m), len(*sent))
	}
}

func failedResult() profile.ApplyResult {
	return profile.ApplyResult{
		Key: fixtureKey, Profile: "Desk",
		Capture: profile.CaptureOutcome{Status: profile.StepFailed, Reason: `profile "Desk" no longer exists`},
		Status:  profile.StatusTotalFailure,
	}
}

func TestAutomaticApplyProblemNeverOpensADialog(t *testing.T) {
	for name, tc := range map[string]struct {
		hidden, notify bool
		sent           int
	}{
		"visible":       {notify: true},
		"hidden":        {hidden: true, notify: true, sent: 1},
		"hidden, muted": {hidden: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUIFixture(t)
			m := f.window
			sent := notifications(m)
			m.windowHidden = tc.hidden

			m.onEvent(f.deviceEvent())
			m.onEvent(app.ApplyFinished{Key: fixtureKey, Result: failedResult(), Automatic: true, Notify: tc.notify})

			if dialogs(m) != 0 || len(*sent) != tc.sent {
				t.Fatalf("%d dialogs, %d notifications", dialogs(m), len(*sent))
			}

			if !strings.Contains(m.footerMsg.Text, "no longer exists") {
				t.Fatalf("footer = %q", m.footerMsg.Text)
			}

			// Nothing was applied, so nothing became the selected profile.
			if m.profileName != "" {
				t.Fatalf("selected %q", m.profileName)
			}
		})
	}
}

func TestManualDialogShowsAnUnattemptedCaptureFailure(t *testing.T) {
	f := newUIFixture(t)
	m := f.window
	m.onEvent(f.deviceEvent())
	m.onEvent(app.ApplyFinished{Key: fixtureKey, Result: failedResult()})

	if text := overlayText(m); !strings.Contains(text, "no longer exists") || !strings.Contains(text, "Synthetic Cam 4K") {
		t.Fatalf("dialog = %q", text)
	}
}

func TestFooterReportsSkippedInactiveControls(t *testing.T) {
	f := newUIFixture(t)
	m := f.window
	m.onEvent(f.deviceEvent())

	inactive := profile.StepOutcome{Status: profile.StepSkipped, Inactive: true}
	m.onEvent(app.ApplyFinished{Key: fixtureKey, Result: profile.ApplyResult{
		Key: fixtureKey, Profile: `Стол "1"`, Steps: []profile.StepOutcome{inactive, inactive},
	}})

	if want := `Profile "Стол "1"" applied, 2 inactive controls skipped.`; m.footerMsg.Text != want || dialogs(m) != 0 {
		t.Fatalf("footer = %q, want %q", m.footerMsg.Text, want)
	}
}

func TestResultOfAnotherCameraNamesIt(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))
	sent := notifications(r.m)

	r.m.onEvent(app.ApplyFinished{Key: r.keyOf(1), Result: failedResult()})

	if !footerHas(r, "Cam B: ") || dialogs(r.m) != 0 || len(*sent) != 0 {
		t.Fatalf("footer %q, %d dialogs, %d notifications", r.m.footerMsg.Text, dialogs(r.m), len(*sent))
	}
}

func TestApplyErrorFollowsTheManualRule(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	sent := notifications(r.m)

	r.m.actions.applyNow(r.m.selected, "Gone")
	r.until("the error shows", func() bool { return dialogs(r.m) == 1 })
	r.m.win.Canvas().Overlays().Remove(r.m.win.Canvas().Overlays().Top())

	if dialogs(r.m) != 0 {
		t.Fatalf("%d overlays left after closing the dialog", dialogs(r.m))
	}

	r.m.onClose()
	r.m.applyProfileFromTray(r.m.selected, "Gone")
	r.until("a notification is sent", func() bool { return len(*sent) == 1 })

	if dialogs(r.m) != 0 {
		t.Fatal("a dialog opened on the hidden window")
	}
}

func TestAnUnreadErrorOutlastsBackgroundSuccesses(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))
	success := func(i int, automatic bool) {
		key := r.keyOf(i)
		r.m.onEvent(app.ApplyFinished{Key: key, Result: profile.ApplyResult{Key: key, Profile: "Night"}, Automatic: automatic})
	}
	failed := failedResult()
	failed.Key = r.keyOf(0)
	r.m.onEvent(app.ApplyFinished{Key: failed.Key, Result: failed, Automatic: true})
	want := r.m.footerMsg.Text

	success(0, true)
	success(1, false)
	success(1, true)

	if got := r.m.footerMsg.Text; got != want {
		t.Fatalf("footer = %q, want the error %q", got, want)
	}

	// A newer error does replace it.
	other := failedResult()
	other.Key = r.keyOf(1)
	r.m.onEvent(app.ApplyFinished{Key: other.Key, Result: other, Automatic: true})

	if !footerHas(r, "Cam B: ") {
		t.Fatalf("footer = %q", r.m.footerMsg.Text)
	}

	r.m.clearMessage()
	success(1, true)

	if !footerHas(r, "applied") {
		t.Fatalf("footer = %q after the error was dismissed", r.m.footerMsg.Text)
	}
}

func TestAFormatApplyFailureWhileHiddenIsNotified(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	sent := notifications(r.m)
	r.m.format.Apply = func(string, domain.CaptureConfig) (domain.CaptureConfig, error) {
		return domain.CaptureConfig{}, errInjected
	}

	r.m.onClose()
	r.m.format.onApply()
	r.until("a notification is sent", func() bool { return len(*sent) > 0 })

	if dialogs(r.m) != 0 || !strings.Contains((*sent)[0].Content, errInjected.Error()) {
		t.Fatalf("%d dialogs, %q", dialogs(r.m), (*sent)[0].Content)
	}
}

func TestAReportedErrorNamesAnotherCamera(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))

	r.m.reportError(r.keyOf(1), errInjected, false)

	want := "Cam B: " + errInjected.Error()
	if r.m.footerMsg.Text != want || !strings.Contains(strings.ToLower(overlayText(r.m)), strings.ToLower(want)) {
		t.Fatalf("footer %q, dialog %q", r.m.footerMsg.Text, overlayText(r.m))
	}

	r.m.reportError(r.keyOf(0), errInjected, false)

	if got := r.m.footerMsg.Text; got != errInjected.Error() {
		t.Fatalf("footer %q for the selected camera", got)
	}
}

// With notifications off or cooling down, the footer is the only trace of a
// failed automatic apply.
func TestAProblemOfAnotherCameraWhileHiddenReachesTheFooter(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))
	sent := notifications(r.m)
	r.m.onClose()

	failed := failedResult()
	failed.Key = r.keyOf(1)
	r.m.onEvent(app.ApplyFinished{Key: failed.Key, Result: failed, Automatic: true})

	if len(*sent) != 0 || dialogs(r.m) != 0 {
		t.Fatalf("%d notifications, %d dialogs", len(*sent), dialogs(r.m))
	}

	r.m.showMainWindow()

	if !footerHas(r, "Cam B: ") || !footerHas(r, "no longer exists") {
		t.Fatalf("footer = %q", r.m.footerMsg.Text)
	}
}

// The user asked for the apply, so leaving the camera must not hide its failure.
func TestAFormatApplyFailureIsShownAfterACameraSwitch(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))
	release := make(chan struct{})
	r.m.format.Apply = func(string, domain.CaptureConfig) (domain.CaptureConfig, error) {
		<-release

		return domain.CaptureConfig{}, errInjected
	}

	r.m.format.onApply()
	r.m.selectDevice(r.keyOf(1))
	close(release)
	r.until("the failure is shown", func() bool { return dialogs(r.m) == 1 })

	if got := r.m.footerMsg.Text; !strings.HasPrefix(got, "Cam A: ") || !strings.Contains(got, errInjected.Error()) {
		t.Fatalf("footer = %q", got)
	}
}
