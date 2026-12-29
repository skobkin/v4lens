package ui

import (
	"testing"
	"time"

	"fyne.io/fyne/v2"

	"git.skobk.in/skobkin/v4lens/internal/platform"
)

// quitApp records that the application was told to quit.
type quitApp struct {
	fyne.App
	quits int
}

func (a *quitApp) Quit() { a.quits++ }

func TestQuitLetsARunningSaveFinish(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	app := &quitApp{App: r.m.fa}
	r.m.fa = app
	r.saveDesk()
	drag(r.slider(idBright), 70)
	r.settle()

	held, release := r.cams[0].holdRead(t)
	r.m.saveBtn.OnTapped()
	<-held

	// A quit that blocks would not come back before the read is let go.
	time.AfterFunc(300*time.Millisecond, release)

	start := time.Now()

	r.m.quit()

	if took := time.Since(start); took > 200*time.Millisecond {
		t.Fatalf("quit blocked for %v", took)
	}

	r.until("the application quits", func() bool { return app.quits == 1 })

	if got := r.storedBrightness("Desk"); got != 70 {
		t.Fatalf("stored %d", got)
	}
}

func TestQuitDoesNotWaitForeverForAFileChange(t *testing.T) {
	r := newControlRig(t, rigCamera("Cam A"))
	app := &quitApp{App: r.m.fa}
	r.m.fa = app
	r.saveDesk()
	r.m.quitWait = 50 * time.Millisecond
	// The change never gets to run.
	r.m.files = func(func()) {}
	r.m.actions.setDefault()
	r.m.quit()

	if app.quits != 0 {
		t.Fatal("quit without waiting")
	}

	r.until("the application quits", func() bool { return app.quits == 1 })
}

func TestQuitWaitsForAQueuedRename(t *testing.T) {
	r := threeProfiles(t)
	app := &quitApp{App: r.m.fa}
	r.m.fa = app
	release := r.cams[0].hold(t)

	r.m.profileSel.SetSelected("P1")
	r.until("P1 writes", func() bool { return r.cams[0].writes(idBright) == 1 })
	r.renameTo(t, "Work")
	r.m.quit()

	if app.quits != 0 {
		t.Fatal("quit without waiting")
	}

	release()
	r.until("the application quits", func() bool { return app.quits == 1 })

	if !r.a.ProfileExists(r.m.selected, "Work") {
		t.Fatal("not renamed")
	}
}

func TestQuitWaitsForATraySetting(t *testing.T) {
	for name, tc := range map[string]struct {
		toggle func(m *MainWindow)
		saved  func(m *MainWindow) bool
	}{
		"apply on start": {
			(*MainWindow).toggleApplyOnStart,
			func(m *MainWindow) bool { return m.app.Prefs().ApplyOnStart },
		},
		"start with system": {
			(*MainWindow).toggleAutostart,
			func(m *MainWindow) bool { return platform.AutostartEnabled(m.dirs) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newControlRig(t, rigCamera("Cam A"))
			app := &quitApp{App: r.m.fa}
			r.m.fa = app

			var jobs []func()

			before := tc.saved(r.m)
			r.m.files = func(job func()) { jobs = append(jobs, job) }

			tc.toggle(r.m)
			r.m.quit()

			if app.quits != 0 {
				t.Fatal("quit without waiting")
			}

			jobs[0]()
			r.until("the application quits", func() bool { return app.quits == 1 })

			if tc.saved(r.m) == before {
				t.Fatal("the setting was lost")
			}
		})
	}
}
