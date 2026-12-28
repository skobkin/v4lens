package ui

import (
	"testing"
	"time"

	"fyne.io/fyne/v2"

	"git.skobk.in/skobkin/v4lens/internal/ui/viewmodel"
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

// twoQueuedResults makes two writes of the brightness, to 51 and 52, and
// returns once both results wait for the UI.
func twoQueuedResults(t *testing.T, r *controlRig) {
	t.Helper()

	cam, s := r.cams[0], r.slider(idBright)
	r.drain(2 * viewmodel.RefreshDebounce)

	release := cam.hold(t)

	s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyRight})
	r.until("the first write starts", func() bool { return cam.writes(idBright) == 1 })
	s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyRight})
	release()

	// Nothing runs the queue meanwhile.
	deadline := time.Now().Add(3 * time.Second)
	for r.m.unsettledWrites() != 0 || len(r.q) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("the results did not queue up")
		}

		time.Sleep(time.Millisecond)
	}
}

func TestLateResultDoesNotTakeBackALaterWrite(t *testing.T) {
	r := newControlRig(t, rigCamera("A"))
	s := r.slider(idBright)
	twoQueuedResults(t, r)

	(<-r.q)()

	if s.Value != 52 || r.m.snap.Values[idBright].Int == 51 {
		t.Fatalf("slider %v, snapshot %d after the first result", s.Value, r.m.snap.Values[idBright].Int)
	}

	s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyRight})
	r.until("the third step is written", func() bool { return r.cams[0].value(idBright) == 53 })
	r.settle()

	if s.Value != 53 {
		t.Fatalf("slider = %v", s.Value)
	}
}

// A later write that failed leaves the earlier one as the device's value.
func TestResultBeforeAFailedWriteStands(t *testing.T) {
	r := newControlRig(t, rigCamera("A"))
	r.cams[0].refused = 52
	s := r.slider(idBright)
	twoQueuedResults(t, r)

	(<-r.q)()
	(<-r.q)()

	if s.Value != 51 || r.m.snap.Values[idBright].Int != 51 || !footerHas(r, "Write failed") {
		t.Fatalf("slider %v, snapshot %d, footer %q", s.Value, r.m.snap.Values[idBright].Int, r.m.footerMsg.Text)
	}
}
