package ui

import (
	"slices"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// focusSink takes the keyboard from a removed field while a dialog is open:
// the canvas only reaches the content's focus by focusing something there.
// It is hidden, so it is never seen or reached with Tab.
type focusSink struct {
	widget.BaseWidget
}

func newFocusSink() *focusSink {
	s := &focusSink{}
	s.ExtendBaseWidget(s)
	s.Hide()

	return s
}

// CreateRenderer implements fyne.Widget.
func (s *focusSink) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(container.NewWithoutLayout())
}

// FocusGained implements fyne.Focusable.
func (s *focusSink) FocusGained() {}

// FocusLost implements fyne.Focusable.
func (s *focusSink) FocusLost() {}

// TypedRune implements fyne.Focusable.
func (s *focusSink) TypedRune(rune) {}

// TypedKey implements fyne.Focusable.
func (s *focusSink) TypedKey(*fyne.KeyEvent) {}

// releaseFocus takes the keyboard away from whichever of the removed widgets
// holds it on canvas; both canvas and sink may be nil.
func releaseFocus(canvas fyne.Canvas, sink *focusSink, gone []fyne.Focusable) {
	if canvas == nil {
		return
	}

	if slices.Contains(gone, canvas.Focused()) {
		canvas.Unfocus()

		return
	}

	// Under a dialog, Focused reports the dialog's focus and the removed
	// field would get the keyboard back when it closes.
	held := slices.ContainsFunc(gone, func(f fyne.Focusable) bool {
		e, ok := f.(*commitEntry)

		return ok && e.focused
	})

	if held && sink != nil {
		sink.Show()
		canvas.Focus(sink)
		sink.Hide()
	}
}
