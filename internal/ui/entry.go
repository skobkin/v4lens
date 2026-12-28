package ui

import "fyne.io/fyne/v2/widget"

// commitEntry is an Entry that commits on focus loss as well as on Enter, and
// knows whether the user is typing into it: refreshes must not overwrite such
// text. Everything else is widget.Entry.
type commitEntry struct {
	widget.Entry

	focused bool
	// committed is the text last put into the field or committed from it.
	committed string
	// leaving is true while the text is committed by the focus going away.
	leaving bool
	// restore, if set, re-renders the current value after a visit that
	// committed nothing.
	restore func()
}

func newCommitEntry(commit func(text string)) *commitEntry {
	e := &commitEntry{}
	e.ExtendBaseWidget(e)
	e.OnSubmitted = func(s string) {
		e.committed = s
		commit(s)
	}

	return e
}

// show puts a value into the field; it is not the user's text.
func (e *commitEntry) show(text string) {
	e.committed = text
	e.SetText(text)
}

// typing reports text the user has not committed yet.
func (e *commitEntry) typing() bool {
	return e.focused && e.Text != e.committed
}

// FocusGained implements fyne.Focusable.
func (e *commitEntry) FocusGained() {
	e.focused = true
	e.Entry.FocusGained()
}

// FocusLost implements fyne.Focusable.
func (e *commitEntry) FocusLost() {
	e.focused = false
	e.Entry.FocusLost()

	if e.Text != e.committed && !e.Disabled() {
		e.leaving = true
		defer func() { e.leaving = false }()

		e.OnSubmitted(e.Text)

		return
	}

	e.show(e.committed)

	if e.restore != nil {
		e.restore()
	}
}
