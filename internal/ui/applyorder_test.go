package ui

import (
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
)

// threeProfiles stores P1..P3, which set the brightness to 61..63.
func threeProfiles(t *testing.T) *controlRig {
	t.Helper()

	r := newControlRig(t, rigCamera("Cam A"))
	for i, name := range []string{"P1", "P2", "P3"} {
		r.save(r.m.selected, brightProfile(name, int64(61+i)))
	}

	r.m.refreshProfiles()
	r.until("listed", func() bool { return len(r.m.profileSel.Options) == 3 })

	return r
}

func TestEarlierApplyDoesNotUndoALaterPick(t *testing.T) {
	r := threeProfiles(t)
	release := r.cams[0].hold(t)

	r.m.profileSel.SetSelected("P1")
	r.until("P1 writes", func() bool { return r.cams[0].writes(idBright) == 1 })
	r.m.profileSel.SetSelected("P2")

	if got := r.m.profileState.Text; got != "Applying…" {
		t.Errorf("state line %q while applying", got)
	}

	release()
	r.watch("both applies finish", func() {
		if r.m.profileSel.Selected != "P2" {
			t.Fatalf("selector went back to %q", r.m.profileSel.Selected)
		}
	}, func() bool { return r.m.profileState.Text == "Profile matches device" })

	if got := r.a.CurrentProfile(r.m.selected); got != "P2" || r.cams[0].value(idBright) != 62 {
		t.Fatalf("current %q, device %d", got, r.cams[0].value(idBright))
	}
}

func TestQuickPicksEndAtTheLastOne(t *testing.T) {
	r := threeProfiles(t)
	c := r.cams[0]
	first, second := make(chan struct{}), make(chan struct{})
	gate := func(g chan struct{}) {
		c.mu.Lock()
		c.gate = g
		c.mu.Unlock()
	}
	right := func() { r.m.profileSel.TypedKey(&fyne.KeyEvent{Name: fyne.KeyRight}) }

	gate(first)
	right()
	r.until("P1 writes", func() bool { return c.writes(idBright) == 1 })
	right()
	r.drain(50 * time.Millisecond)
	gate(second)
	close(first)
	r.until("P2 writes", func() bool { return c.writes(idBright) == 2 })
	r.drain(50 * time.Millisecond)
	// The third press steps on from the pick, not from the finished apply.
	right()
	gate(nil)
	close(second)
	r.until("the last pick is applied", func() bool { return r.m.profileState.Text == "Profile matches device" })
	r.drain(300 * time.Millisecond)

	if got := r.m.profileSel.Selected; got != "P3" || c.value(idBright) != 63 {
		t.Fatalf("selector %q, device %d", got, c.value(idBright))
	}
}

func TestSaveWaitsForAppliesAndKeepsItsTarget(t *testing.T) {
	r := threeProfiles(t)
	release := r.cams[0].hold(t)

	r.m.profileSel.SetSelected("P1")
	r.until("P1 writes", func() bool { return r.cams[0].writes(idBright) == 1 })
	r.m.profileSel.SetSelected("P2")
	r.m.saveBtn.OnTapped()
	// A pick made after Save must not change what Save reads or writes.
	r.m.profileSel.SetSelected("P3")
	r.drain(50 * time.Millisecond)
	release()
	r.until("saved and applied", func() bool {
		return r.cams[0].value(idBright) == 63 && footerHas(r, `"P2"`, `"P3"`) && r.m.profileState.Text == "Profile matches device"
	})
	r.drain(300 * time.Millisecond)

	for i, name := range []string{"P1", "P2", "P3"} {
		if got := r.storedBrightness(name); got != int64(61+i) {
			t.Errorf("%s stores %d", name, got)
		}
	}

	if got := r.m.profileSel.Selected; got != "P3" {
		t.Errorf("selector %q", got)
	}
}

func TestSaveAsDuringApplyStoresTheAppliedState(t *testing.T) {
	r := threeProfiles(t)
	release := r.cams[0].hold(t)

	r.m.profileSel.SetSelected("P1")
	r.until("P1 writes", func() bool { return r.cams[0].writes(idBright) == 1 })
	r.m.profileSel.SetSelected("P2")
	r.saveAsName("New")
	r.drain(100 * time.Millisecond)

	if r.a.ProfileExists(r.m.selected, "New") {
		t.Fatal("saved before the apply finished")
	}

	release()
	r.until("saved", func() bool { return r.shows("New") })

	r.drain(200 * time.Millisecond)

	if got := r.storedBrightness("New"); got != 62 || r.m.profileSel.Selected != "New" {
		t.Fatalf("stored %d, selector %q", got, r.m.profileSel.Selected)
	}
}

func TestRenameDuringApplyKeepsTheSelection(t *testing.T) {
	r := threeProfiles(t)
	key := r.m.selected
	release := r.cams[0].hold(t)

	r.m.profileSel.SetSelected("P1")
	r.until("P1 writes", func() bool { return r.cams[0].writes(idBright) == 1 })
	r.m.actions.rename()
	dialogEntry(t, r.m).SetText("Work")
	tapButton(t, r.m, "Rename")
	// The rename waits for the apply.
	r.drain(50 * time.Millisecond)
	release()
	r.until("renamed", func() bool { return r.shows("Work") })
	r.drain(400 * time.Millisecond)

	if got := r.m.profileSel.Selected; got != "Work" || r.a.CurrentProfile(key) != "Work" {
		t.Fatalf("selector %q, current %q", got, r.a.CurrentProfile(key))
	}
}

func TestDeleteDuringApplyDoesNotBringTheProfileBack(t *testing.T) {
	r := threeProfiles(t)
	key := r.m.selected
	release := r.cams[0].hold(t)

	r.m.profileSel.SetSelected("P1")
	r.until("P1 writes", func() bool { return r.cams[0].writes(idBright) == 1 })
	r.m.actions.remove()
	tapButton(t, r.m, "Yes")
	r.drain(50 * time.Millisecond)
	release()
	r.until("deleted", r.listed("P2", "P3"))
	r.drain(400 * time.Millisecond)

	if got := r.m.profileSel.Selected; got != "" || r.a.CurrentProfile(key) != "" {
		t.Fatalf("selector %q, current %q", got, r.a.CurrentProfile(key))
	}
}

func (r *controlRig) renameTo(t *testing.T, name string) {
	t.Helper()
	r.m.actions.rename()
	dialogEntry(t, r.m).SetText(name)
	tapButton(t, r.m, "Rename")
}

func (r *controlRig) deleteSelected(t *testing.T) {
	t.Helper()
	r.m.actions.remove()
	tapButton(t, r.m, "Yes")
}

// A save under way must not bring the old profile back.
func TestDeleteAndRenameWaitForARunningSave(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(r *controlRig, t *testing.T)
		want   []string
	}{
		"delete": {change: (*controlRig).deleteSelected, want: []string{"P2", "P3"}},
		"rename": {
			change: func(r *controlRig, t *testing.T) { r.renameTo(t, "Work") },
			want:   []string{"P2", "P3", "Work"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := threeProfiles(t)
			r.m.profileSel.SetSelected("P1")
			r.until("P1 applied", func() bool { return r.m.profileState.Text == "Profile matches device" })
			drag(r.slider(idBright), 75)
			r.settle()

			held, release := r.cams[0].holdRead(t)
			r.m.saveBtn.OnTapped()
			<-held
			tc.change(r, t)
			r.drain(100 * time.Millisecond)
			release()
			r.until("changed", r.listed(tc.want...))
			r.drain(300 * time.Millisecond)

			if !r.listed(tc.want...)() || name == "rename" && (r.storedBrightness("Work") != 75 || !r.shows("Work")) {
				t.Fatalf("options %q, selected %q, Work %d", r.m.profileSel.Options, r.m.profileName, r.storedBrightness("Work"))
			}
		})
	}
}

func TestRenameOfAQueuedApplyRunsTheApplyFirst(t *testing.T) {
	r := threeProfiles(t)
	release := r.cams[0].hold(t)

	r.m.profileSel.SetSelected("P1")
	r.until("P1 writes", func() bool { return r.cams[0].writes(idBright) == 1 })
	r.m.profileSel.SetSelected("P2")
	r.renameTo(t, "Work")

	// Its old name is about to go: saving under it would bring it back.
	r.m.saveBtn.OnTapped()

	if !footerHas(r, `Not saved "P2"`) {
		t.Errorf("footer %q", r.m.footerMsg.Text)
	}

	release()
	r.until("renamed", func() bool { return r.shows("Work") })
	r.drain(300 * time.Millisecond)

	if r.cams[0].value(idBright) != 62 || dialogs(r.m) != 0 || !r.listed("P1", "P3", "Work")() {
		t.Fatalf("device %d, %d dialogs, options %q", r.cams[0].value(idBright), dialogs(r.m), r.m.profileSel.Options)
	}
}

func TestApplyAskedForAfterADeleteSaysItIsGone(t *testing.T) {
	r := threeProfiles(t)
	release := r.cams[0].hold(t)

	r.m.profileSel.SetSelected("P1")
	r.until("P1 writes", func() bool { return r.cams[0].writes(idBright) == 1 })
	r.m.profileSel.SetSelected("P2")
	r.deleteSelected(t)
	// The list still has it until the delete gets its turn.
	r.m.profileSel.SetSelected("P3")
	r.m.profileSel.SetSelected("P2")
	release()
	r.until("it is reported", func() bool { return dialogs(r.m) > 0 })

	if got := overlayText(r.m); !strings.Contains(got, `"P2"`) || !strings.Contains(got, "no longer exists") {
		t.Fatalf("dialog %q", got)
	}
}

// Only the user picking another profile outranks a Save As; a rename or delete
// finishing ahead of it does not.
func TestSaveAsBehindARenameOrDeleteIsSelected(t *testing.T) {
	for name, change := range map[string]func(r *controlRig, t *testing.T){
		"rename": func(r *controlRig, t *testing.T) { r.renameTo(t, "Moved") },
		"delete": (*controlRig).deleteSelected,
	} {
		t.Run(name, func(t *testing.T) {
			r := threeProfiles(t)
			key := r.m.selected
			release := r.cams[0].hold(t)

			r.m.profileSel.SetSelected("P1")
			r.until("P1 writes", func() bool { return r.cams[0].writes(idBright) == 1 })
			change(r, t)
			r.saveAsName("New")
			r.drain(100 * time.Millisecond)
			release()
			r.until("saved", func() bool { return r.a.ProfileExists(key, "New") })
			r.drain(400 * time.Millisecond)

			if !r.shows("New") || r.a.CurrentProfile(key) != "New" {
				t.Fatalf("selector %q, current %q", r.m.profileSel.Selected, r.a.CurrentProfile(key))
			}
		})
	}
}
