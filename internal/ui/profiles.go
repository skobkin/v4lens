package ui

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/profile"
	"git.skobk.in/skobkin/v4lens/internal/ui/viewmodel"
)

// profileActions implements the profile operations behind the context bar
// and overflow menu: Save (effective state only), Save As, Rename, Set or
// clear default, Delete, Apply, and the structured partial-apply result
// dialog. Device and file work runs off the UI goroutine.
type profileActions struct {
	m *MainWindow
}

// save stores the device's EFFECTIVE read-back state into the profile
// selected now (or asks for a name first when none is selected).
func (p *profileActions) save() {
	key, name := p.m.selected, p.m.profileName

	switch {
	case key == "" || !p.m.connected:
		return
	case name == "":
		p.saveAs()
	case p.m.leaving[profileID{key, name}] > 0:
		// Saving it now would bring the old name back.
		p.m.setError("Not saved " + quoted(name) + ": it is being renamed or deleted.")
	default:
		p.write(key, name, false, p.m.pendingWrites())
	}
}

// began drops the message of the action before.
func (p *profileActions) began() {
	p.m.clearMessage()
	p.m.updateFooter()
}

// saveAs prompts for a new profile name and saves the effective state.
func (p *profileActions) saveAs() {
	m := p.m
	p.began()

	key := m.selected
	if key == "" || !m.connected {
		return
	}

	// The writes to be saved are those made before the dialog.
	pending := m.pendingWrites()

	p.askName("Save profile as…", "Save", "", "", func(name string) {
		m.files(func() {
			exists := m.app.SaveReplaces(key, name)

			m.dispatch(func() {
				write := func() { p.write(key, name, true, pending) }

				if !exists {
					write()

					return
				}

				question := "A profile named " + quoted(name) + " already exists. Replace it?"
				dialog.NewConfirm("Replace profile", question, func(ok bool) {
					if ok {
						write()
					}
				}, m.win).Show()
			})
		})
	})
}

// write saves the effective state as name once the pending writes and the
// applies before it are done; choose makes it the selected profile, unless
// another is picked meanwhile. Nothing is saved unless the pending writes are
// known to have finished.
func (p *profileActions) write(key, name string, choose bool, pending <-chan error) {
	m := p.m
	picks := m.app.Picks(key)
	save, cancel := m.app.BeginSave(key, name)
	end := m.beginWork()

	go func() {
		if pending != nil {
			if err := <-pending; err != nil {
				cancel()
				m.dispatch(func() {
					p.notSaved(key, name, err)
					end()
				})

				return
			}
		}

		unread, err := save()

		m.dispatch(func() {
			p.written(key, name, choose && m.app.Picks(key) == picks, unread, err)
			end()
		})
	}()
}

// notSaved tells why the device is not known to have the last change, so that
// storing its state could have lost it.
func (p *profileActions) notSaved(key, name string, err error) {
	m := p.m

	why := "an apply or a layout change discarded it"

	switch {
	case key != m.selected:
		why = "another camera was selected"
	case !m.connected:
		why = "the camera was disconnected"
	}

	why = "the last change did not reach the camera, because " + why

	switch {
	case errors.Is(err, viewmodel.ErrWriteFailed):
		why = err.Error()
	case !errors.Is(err, viewmodel.ErrDropped):
		// The write is still under way: it may yet arrive.
		why = "the camera did not answer in time"
	}

	m.reportError(key, errors.New("Not saved "+quoted(name)+": "+why+"."), true)
}

func (p *profileActions) written(key, name string, choose bool, unread []string, err error) {
	m := p.m

	if choose && err == nil {
		if key == m.selected {
			m.setProfile(name)
		} else {
			m.app.SetCurrentProfile(key, name)
		}
	}

	m.refreshProfiles()

	if err != nil {
		m.reportError(key, fmt.Errorf("save profile %s: %w", quoted(name), err), true)

		return
	}

	message := "Saved " + quoted(name)
	if len(unread) > 0 {
		message += "; could not read: " + strings.Join(unread, ", ") + " (any previous values kept)"
	}

	if key != m.selected {
		message = m.displayName(key) + ": " + message
	} else if m.connected {
		// The modified state compares against what the device reports now.
		go m.app.Refresh(key)
	}

	switch {
	case len(unread) > 0:
		m.setError(message)
	case key != m.selected:
		m.setBackground(message)
	default:
		m.setMessage(message)
	}
}

// askName asks for a profile name, starting from initial; problem says why
// the previous answer was refused.
func (p *profileActions) askName(title, confirm, initial, problem string, done func(name string)) {
	m := p.m

	entry := widget.NewEntry()
	entry.SetPlaceHolder("profile name")
	entry.Validator = func(s string) error { return m.app.ValidateProfileName(strings.TrimSpace(s)) }
	entry.SetText(initial)

	items := []*widget.FormItem{widget.NewFormItem("Name", entry)}
	if problem != "" {
		why := wrappedLabel(problem)
		why.Resize(fyne.NewSize(formHintWidth, why.MinSize().Height))
		items = append(items, widget.NewFormItem("", withFixedWidth(formHintWidth, why)))
	}

	dialog.NewForm(title, confirm, "Cancel", items, func(ok bool) {
		if ok {
			done(strings.TrimSpace(entry.Text))
		}
	}, m.win).Show()

	m.win.Canvas().Focus(entry)
}

// rename renames the selected profile.
func (p *profileActions) rename() {
	p.began()

	key, old := p.m.selected, p.m.profileName
	if key == "" || old == "" {
		return
	}

	p.askRename(key, old, old, "")
}

func (p *profileActions) askRename(key, old, typed, problem string) {
	m := p.m

	p.askName("Rename profile", "Rename", typed, problem, func(name string) {
		if name == old {
			return
		}

		end := m.beginLeaving(key, old)
		run := m.app.BeginRename(key, old, name)

		// Off the file queue: it waits for what is under way on the camera.
		go func() {
			err := run()

			m.dispatch(func() {
				defer end()

				switch {
				case errors.Is(err, profile.ErrExists):
					p.askRename(key, old, name, "A profile named "+quoted(name)+" already exists.")

					return
				case err != nil:
					m.reportError(key, err, true)
				case key == m.selected && m.profileName == old:
					m.followCurrentProfile()
				}

				m.refreshProfiles()
			})
		}()
	})
}

// setDefault marks the selected profile as this device's default
// (apply-on-start and reconnect reference it), or clears the mark.
func (p *profileActions) setDefault() {
	m := p.m
	p.began()

	key, name := m.selected, m.profileName
	if key == "" || name == "" {
		return
	}

	end := m.beginWork()

	m.files(func() {
		target := name
		if def := m.app.DefaultProfile(key); def != "" && m.app.ListedName(key, def) == name {
			target = ""
		}

		err := m.app.SetDefaultProfile(key, target)

		m.dispatch(func() {
			defer end()

			if err != nil {
				m.reportError(key, err, true)
			}

			m.refreshProfiles()
		})
	})
}

// remove deletes the selected profile after confirmation.
func (p *profileActions) remove() {
	m := p.m
	p.began()

	key, name := m.selected, m.profileName
	if key == "" || name == "" {
		return
	}

	dialog.NewConfirm("Delete profile", "Delete profile "+quoted(name)+"?", func(ok bool) {
		if !ok {
			return
		}

		end := m.beginLeaving(key, name)
		run := m.app.BeginDelete(key, name)

		go func() {
			err := run()

			m.dispatch(func() {
				defer end()

				switch {
				case err != nil:
					m.reportError(key, err, true)
				case key == m.selected && m.profileName == name:
					m.followCurrentProfile()
				}

				m.refreshProfiles()
			})
		}()
	}, m.win).Show()
}

// profileID names a profile of one camera.
type profileID struct{ key, name string }

// beginLeaving is beginWork for a rename or delete, keeping note of the name
// that is about to go.
func (m *MainWindow) beginLeaving(key, name string) (end func()) {
	id := profileID{key, name}
	m.leaving[id]++
	done := m.beginWork()

	return func() {
		if m.leaving[id]--; m.leaving[id] == 0 {
			delete(m.leaving, id)
		}

		done()
	}
}

// applyNow applies a profile. The outcome is presented when ApplyFinished
// arrives; only an apply that never ran is reported from here.
func (p *profileActions) applyNow(key, name string) {
	if key == "" || name == "" {
		return
	}

	m := p.m
	p.began()

	apply := m.app.BeginApply(key, name)
	// The state line says that it is being applied.
	m.updateFooter()

	go func() {
		if _, err := apply(); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				err = errors.New("it no longer exists")
			}

			m.dispatch(func() {
				m.reportError(key, fmt.Errorf("apply profile %s: %w", quoted(name), err), m.app.Prefs().NotifyApplyIssues)
			})
		}
	}()
}

// showApplyResult renders the structured ApplyResult honestly: capture
// outcome plus every failed/skipped control step (applied steps are
// summarized by count).
func showApplyResult(res profile.ApplyResult, camera string, win fyne.Window) {
	head := widget.NewLabel(applySummary(res))
	head.TextStyle = fyne.TextStyle{Bold: true}

	content := container.NewVBox(head, wrappedLabel(camera+" — profile "+quoted(res.Profile)))

	if res.Capture.Attempted || res.Capture.Status == profile.StepFailed {
		line := "Capture: " + res.Capture.Status.String()

		if res.Capture.Reason != "" {
			line += " — " + res.Capture.Reason
		}

		content.Add(wrappedLabel(line))
	}

	var applied int

	for _, s := range res.Steps {
		if s.Status == profile.StepApplied {
			applied++

			continue
		}

		line := s.Name + ": " + s.Status.String()

		if s.Reason != "" {
			line += " — " + s.Reason
		}

		content.Add(wrappedLabel(line))
	}

	if applied > 0 {
		content.Add(widget.NewLabel(fmt.Sprintf("%d control(s) applied.", applied)))
	}

	// The height of wrapped text is known once it has its width.
	content.Resize(fyne.NewSize(applyResultWidth, content.MinSize().Height))
	content.Resize(fyne.NewSize(applyResultWidth, content.MinSize().Height))

	report := applyResultScroll(withFixedWidth(applyResultWidth, content), applyResultMaxHeight)
	dialog.ShowCustom("Profile apply result", "Close", report, win)
}

// The widths long names and reasons wrap at in dialogs.
const (
	applyResultWidth = 480
	formHintWidth    = 360
)

// wrappedLabel is for text of unbounded length, which would otherwise widen
// its dialog past the window.
func wrappedLabel(text string) *widget.Label {
	l := widget.NewLabel(text)
	l.Wrapping = fyne.TextWrapWord

	return l
}

// applyResultMaxHeight bounds the result dialog viewport in theme units;
// longer reports scroll instead of covering the parent window.
const applyResultMaxHeight = 320

// applyResultScroll wraps the dialog content in a scroll sized to fit the
// whole report up to a cap. dialog.ShowCustom takes the dialog size from
// the content's MinSize, and a bare VScroll reports only a ~32 px viewport
// regardless of content height, which clipped the report behind a scrollbar.
func applyResultScroll(content fyne.CanvasObject, maxHeight float32) *container.Scroll {
	sc := container.NewVScroll(content)

	contentMin := content.MinSize()
	sc.SetMinSize(fyne.NewSize(contentMin.Width, fyne.Min(contentMin.Height, maxHeight)))

	return sc
}

func applySummary(res profile.ApplyResult) string {
	switch res.Status {
	case profile.StatusFull:

		return "Profile applied successfully."
	case profile.StatusPartial:

		return "Profile applied with issues (partially applied)."
	default:

		return "Profile apply failed."
	}
}
