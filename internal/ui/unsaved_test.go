package ui

import (
	"strings"
	"testing"
	"time"
)

// slowDrag holds a first write in the driver and leaves the last value of the
// drag waiting behind it.
func (r *controlRig) slowDrag() (release func()) {
	r.t.Helper()

	release = r.cams[0].hold(r.t)
	s := r.slider(idBright)
	drag(s, 80)
	r.until("the first write starts", func() bool { return r.cams[0].writes(idBright) > 0 && r.lastWritten(idBright) == 80 })
	drag(s, 90)
	r.drain(20 * time.Millisecond)

	return release
}

func (r *controlRig) lastWritten(id uint32) int64 {
	v := r.cams[0].values(id)
	if len(v) == 0 {
		return -1
	}

	return v[len(v)-1]
}

// pickedP1 is a rig of two cameras with P1 applied to the first.
func pickedP1(t *testing.T) *controlRig {
	t.Helper()

	r := newControlRig(t, rigCamera("Cam A"), rigCamera("Cam B"))
	for i, name := range []string{"P1", "P2"} {
		r.save(r.m.selected, brightProfile(name, int64(61+i)))
	}

	r.m.refreshProfiles()
	r.until("listed", func() bool { return len(r.m.profileSel.Options) == 2 })
	r.m.profileSel.SetSelected("P1")
	r.until("P1 applied", func() bool { return r.m.profileState.Text == "Profile matches device" })
	r.settle()

	return r
}

func TestSaveStoresNothingWhenTheLastEditIsDropped(t *testing.T) {
	for name, tc := range map[string]struct {
		interrupt func(r *controlRig)
		saveAs    bool
	}{
		"pick":          {interrupt: func(r *controlRig) { r.m.profileSel.SetSelected("P2") }},
		"camera switch": {interrupt: func(r *controlRig) { r.m.selectDevice(r.keyOf(1)) }},
		"disconnect": {interrupt: func(r *controlRig) {
			r.unplug(0)
			r.until("the camera is gone", func() bool { return !r.m.connected })
		}},
		"save as, then camera switch": {saveAs: true, interrupt: func(r *controlRig) { r.m.selectDevice(r.keyOf(1)) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := pickedP1(t)
			key := r.m.selected
			release := r.slowDrag()
			target, want := "P1", int64(61)

			if tc.saveAs {
				target, want = "New", -1
				r.saveAsName(target)
				r.drain(50 * time.Millisecond)
			} else {
				r.m.saveBtn.OnTapped()
			}

			tc.interrupt(r)
			r.drain(50 * time.Millisecond)
			release()
			r.until("the footer tells", func() bool { return footerHas(r, `Not saved "`+target+`"`) })
			r.drain(400 * time.Millisecond)

			p, err := r.store.Load(key, target)

			got := int64(-1)
			if err == nil {
				got = p.Controls[0].Value.Int
			}

			if got != want || !footerHas(r, `Not saved "`+target+`"`) {
				t.Fatalf("stored %d, want %d; footer %q", got, want, r.m.footerMsg.Text)
			}
		})
	}
}

// A reset that drops nothing the save waits for leaves it alone.
func TestSaveSurvivesALaterPick(t *testing.T) {
	r := pickedP1(t)
	drag(r.slider(idBright), 90)
	r.settle()
	held, release := r.cams[0].holdRead(t)
	r.m.saveBtn.OnTapped()
	<-held
	r.m.profileSel.SetSelected("P2")
	release()
	r.until("saved and applied", func() bool {
		return r.storedBrightness("P1") == 90 && r.cams[0].value(idBright) == 62
	})
}

// A write already in the driver lands whatever is picked afterwards.
func TestSaveStoresAnEditThatReachedTheCamera(t *testing.T) {
	r := pickedP1(t)
	release := r.cams[0].hold(t)
	drag(r.slider(idBright), 80)
	r.until("the write is in the driver", func() bool { return r.lastWritten(idBright) == 80 })
	r.m.saveBtn.OnTapped()
	r.m.profileSel.SetSelected("P2")
	r.drain(50 * time.Millisecond)
	release()
	r.until("saved and applied", func() bool {
		return r.storedBrightness("P1") == 80 && r.cams[0].value(idBright) == 62
	})
	r.drain(200 * time.Millisecond)

	if footerHas(r, "Not saved") || dialogs(r.m) != 0 {
		t.Fatalf("footer %q, %d dialogs", r.m.footerMsg.Text, dialogs(r.m))
	}
}

func TestSaveStoresNothingWhenTheCameraDoesNotAnswer(t *testing.T) {
	r := pickedP1(t)
	r.m.saveWait = 50 * time.Millisecond
	release := r.slowDrag()
	r.m.saveBtn.OnTapped()
	r.until("the footer tells", func() bool { return footerHas(r, `Not saved "P1": the camera did not answer in time`) })
	release()
	r.settle()

	if got := r.storedBrightness("P1"); got != 61 {
		t.Fatalf("stored %d", got)
	}

	// The place given up does not hold back what follows.
	r.m.saveBtn.OnTapped()
	r.until("saved", func() bool { return r.storedBrightness("P1") == 90 })
}

// Save must not pass the old value off as the change the camera refused.
func TestSaveStoresNothingWhenTheCameraRefusesTheLastEdit(t *testing.T) {
	r := pickedP1(t)
	failingCamera(r)
	release := r.cams[0].hold(t)
	drag(r.slider(idBright), 70)
	r.until("the write is in the driver", func() bool { return r.lastWritten(idBright) == 70 })
	r.m.saveBtn.OnTapped()
	release()
	r.until("the user is told", func() bool { return dialogs(r.m) > 0 })
	r.settle()

	if text := overlayText(r.m); !strings.Contains(text, `Not saved "P1": the last change failed`) {
		t.Fatalf("dialog %q", text)
	}

	if footerHas(r, "Saved") {
		t.Fatalf("footer %q", r.m.footerMsg.Text)
	}

	// The refusal is known now: a new Save stores what the camera has.
	r.m.saveBtn.OnTapped()
	r.until("saved", func() bool { return footerHas(r, `Saved "P1"`) })
}
