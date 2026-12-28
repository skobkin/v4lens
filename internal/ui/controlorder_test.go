package ui

import (
	"testing"
	"time"

	"fyne.io/fyne/v2"
)

func TestReadMadeBeforeALaterWriteDoesNotTakeItBack(t *testing.T) {
	r := newControlRig(t, rigCamera("A"))
	cam, s := r.cams[0], r.slider(idBright)

	drag(s, 60)
	r.settle()

	held, release := cam.holdRead(t)
	before := r.m.snap

	go r.a.RefreshControls(r.m.selected)

	<-held
	drag(s, 70)
	release()

	recorded := false
	check := func() {
		got := r.m.snap.Values[idBright].Int
		if s.Value != 70 || recorded && got != 70 {
			t.Fatalf("went back: slider %v, snapshot %d", s.Value, got)
		}

		recorded = recorded || got == 70
	}

	// Queue both outcomes before running either.
	for cam.value(idBright) != 70 || r.m.unsettledWrites() != 0 {
		time.Sleep(time.Millisecond)
	}

	r.watch("the held snapshot arrives", check, func() bool { return r.m.snap != before && len(r.q) == 0 })
	r.settle()
	check()

	if got := r.m.snap.Values[idBright].Int; got != 70 {
		t.Fatalf("snapshot = %d", got)
	}
}

func TestKeyRepeatOverSlowReadsNeverStepsBack(t *testing.T) {
	r := newControlRig(t, rigCamera("A"))
	cam, s := r.cams[0], r.slider(idBright)
	cam.setReadDelay(8 * time.Millisecond)

	last := s.Value
	check := func() {
		if s.Value < last {
			t.Fatalf("slider went back from %v to %v", last, s.Value)
		}

		last = s.Value
	}

	for range 30 {
		s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyRight})
		check()

		end := time.After(5 * time.Millisecond)
		r.watch("the next press", check, func() bool {
			select {
			case <-end:
				return true
			default:
				return false
			}
		})
	}

	r.watch("the writes settle", check, r.m.coalescer.Idle)
	r.settle()
	check()

	if s.Value != 80 || cam.value(idBright) != 80 {
		t.Fatalf("slider %v, device %d, want 80", s.Value, cam.value(idBright))
	}
}

func TestBurstOfCommitsRefreshesOnce(t *testing.T) {
	r := newControlRig(t, rigCamera("A"))
	s := r.slider(idBright)
	before := r.cams[0].enumerations()

	for i := range 8 {
		drag(s, float64(60+i))
		r.drain(10 * time.Millisecond)
	}

	r.settle()

	if n := r.cams[0].enumerations() - before; n != 1 {
		t.Fatalf("refreshes = %d, want 1", n)
	}
}
