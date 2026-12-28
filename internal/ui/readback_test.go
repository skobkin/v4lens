package ui

import (
	"errors"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// Between an apply and the read-back the window still holds the old values.
func TestCleanApplyNeverShowsTheModifiedWarning(t *testing.T) {
	for name, capture := range map[string]bool{"controls": false, "with capture": true} {
		t.Run(name, func(t *testing.T) {
			cam := rigCamera("Cam A")
			cam.Formats[0].Sizes = append(cam.Formats[0].Sizes, domain.FrameSize{Width: 640, Height: 480})
			r := newControlRig(t, cam)

			p := brightProfile("P1", 61)
			if capture {
				p.Capture = &domain.CaptureConfig{FourCC: cam.Active.FourCC, Width: 640, Height: 480}
			}

			r.save(r.m.selected, p)
			r.m.refreshProfiles()
			r.until("listed", r.listed("P1"))
			r.cams[0].setReadDelay(30 * time.Millisecond)

			r.m.profileSel.SetSelected("P1")
			r.watch("the read-back", func() {
				if r.m.warnText.Visible() {
					t.Fatalf("warning with state %q", r.m.profileState.Text)
				}
			}, func() bool { return r.m.profileState.Text == "Profile matches device" })
			r.drain(200 * time.Millisecond)

			if r.m.warnText.Visible() || r.m.profileState.Text != "Profile matches device" {
				t.Fatalf("warning %t, state %q", r.m.warnText.Visible(), r.m.profileState.Text)
			}
		})
	}
}

func TestApplyingAlwaysEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		during func(r *controlRig)
		want   string
	}{
		"read-back fails": {
			during: func(r *controlRig) { r.cams[0].failReads(errors.New("ioctl broke"), nil) },
		},
		"disconnect": {
			during: func(r *controlRig) {
				r.unplug(0)
				r.until("gone", func() bool { return !r.m.connected })
			},
			want: "Camera disconnected",
		},
		"camera switch and back": {
			during: func(r *controlRig) {
				a := r.m.selected
				r.m.selectDevice(r.keyOf(1))
				r.m.selectDevice(a)
			},
			want: "Profile matches device",
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := pickedP1(t)
			release := r.cams[0].hold(t)
			r.m.profileSel.SetSelected("P2")
			r.until("P2 writes", func() bool { return r.cams[0].value(idBright) == 61 && r.cams[0].writes(idBright) > 1 })
			tc.during(r)
			release()
			r.until("the state settles", func() bool {
				state := r.m.profileState.Text

				return state != "Applying…" && !r.a.Applying(r.m.selected) && (tc.want == "" || state == tc.want)
			})
			r.drain(200 * time.Millisecond)

			if got := r.m.profileState.Text; got == "Applying…" {
				t.Fatal("stuck")
			}
		})
	}
}
