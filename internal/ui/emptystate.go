package ui

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/app"
)

// emptyState takes the place of the tabs while there is no camera.
type emptyState struct {
	object      fyne.CanvasObject
	title, text *widget.Label
}

func newEmptyState() *emptyState {
	e := &emptyState{title: widget.NewLabel(""), text: widget.NewLabel("")}
	e.title.TextStyle = fyne.TextStyle{Bold: true}
	e.title.Alignment = fyne.TextAlignCenter
	e.text.Alignment = fyne.TextAlignCenter
	e.text.Wrapping = fyne.TextWrapWord

	// The spacers center the text; a long one scrolls.
	e.object = container.NewVScroll(container.NewVBox(widget.NewLabel(""), e.title, e.text))
	e.show(nil)

	return e
}

// show explains the absence of a camera.
func (e *emptyState) show(inaccessible []app.InaccessibleCamera) {
	if len(inaccessible) == 0 {
		e.title.SetText("No camera found")
		e.text.SetText("Connect a camera; it appears here automatically.")

		return
	}

	e.title.SetText("Camera cannot be opened")
	e.text.SetText(accessDetails(inaccessible))
}

// accessDetails names the cameras that cannot be opened and what to do.
func accessDetails(cameras []app.InaccessibleCamera) string {
	parts := make([]string, 0, len(cameras))

	for _, c := range cameras {
		part := c.Name + " (" + c.Node + ")"
		if c.Reason != "" {
			part += ": " + c.Reason
		}

		switch {
		case c.Permission:
			part += "\nAdd your user to the video group and log in again."
		case c.Busy:
			part += "\nIt is in use by another program."
		}

		parts = append(parts, part)
	}

	return strings.Join(parts, "\n\n")
}

// showAccess brings the empty state and the footer hint in line with the
// cameras found.
func (m *MainWindow) showAccess() {
	if len(m.devices) == 0 {
		m.empty.show(m.inaccessible)
		m.tabs.Hide()
		m.empty.object.Show()
		m.accessHint.Hide()

		return
	}

	m.empty.object.Hide()
	m.tabs.Show()

	switch n := len(m.inaccessible); n {
	case 0:
		m.accessHint.Hide()

		return
	case 1:
		m.accessHint.SetText("1 camera cannot be opened")
	default:
		m.accessHint.SetText(fmt.Sprintf("%d cameras cannot be opened", n))
	}

	m.accessHint.Show()
}

// showAccessDetails is the footer hint's action.
func (m *MainWindow) showAccessDetails() {
	text := widget.NewLabel(accessDetails(m.inaccessible))
	text.Wrapping = fyne.TextWrapWord

	d := dialog.NewCustom("Cameras that cannot be opened", "Close", container.NewVScroll(text), m.win)
	d.Resize(fyne.NewSize(520, 300))
	d.Show()
}
