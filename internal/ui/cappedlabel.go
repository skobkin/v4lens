package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// The widest the texts of unbounded length may get.
const (
	statusMaxWidth = 124
	titleMaxWidth  = 260
	// statusPopupWidth is where the full status text wraps.
	statusPopupWidth = 360
)

// cappedLabel is as wide as its text up to max, and cut with an ellipsis
// beyond that. A truncating label alone has no width of its own in an HBox.
type cappedLabel struct {
	widget.Label
	max float32
}

func newCappedLabel(maxWidth float32) *cappedLabel {
	l := &cappedLabel{max: maxWidth}
	l.Truncation = fyne.TextTruncateEllipsis
	l.ExtendBaseWidget(l)

	return l
}

// MinSize implements fyne.Widget.
func (l *cappedLabel) MinSize() fyne.Size {
	size := l.Label.MinSize()
	// The extra pixel keeps rounding from cutting a text that fits.
	text := fyne.MeasureText(l.Text, l.Theme().Size(theme.SizeNameText), l.TextStyle).Width + 1
	size.Width = fyne.Min(text+2*l.Theme().Size(theme.SizeNameInnerPadding), l.max)

	return size
}

// statusLabel is a capped label that shows its whole text when tapped.
type statusLabel struct {
	cappedLabel
}

func newStatusLabel() *statusLabel {
	l := &statusLabel{cappedLabel{max: statusMaxWidth}}
	l.Truncation = fyne.TextTruncateEllipsis
	l.ExtendBaseWidget(l)

	return l
}

// Tapped implements fyne.Tappable.
func (l *statusLabel) Tapped(*fyne.PointEvent) {
	showFullText(l, l.Text)
}

// messageLabel takes the width it is given, cuts what does not fit and shows
// a cut text in full when tapped.
type messageLabel struct {
	widget.Label
}

func newMessageLabel() *messageLabel {
	l := &messageLabel{}
	l.Truncation = fyne.TextTruncateEllipsis
	l.Alignment = fyne.TextAlignTrailing
	l.ExtendBaseWidget(l)

	return l
}

// Tapped implements fyne.Tappable.
func (l *messageLabel) Tapped(*fyne.PointEvent) {
	text := fyne.MeasureText(l.Text, l.Theme().Size(theme.SizeNameText), l.TextStyle).Width
	if text+2*l.Theme().Size(theme.SizeNameInnerPadding) > l.Size().Width {
		showFullText(l, l.Text)
	}
}

// showFullText pops the text up, wrapped, at the widget it was cut in.
func showFullText(o fyne.Widget, text string) {
	c := fyne.CurrentApp().Driver().CanvasForObject(o)
	if c == nil || text == "" {
		return
	}

	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(o)
	full := widget.NewLabel(text)
	full.Wrapping = fyne.TextWrapWord

	popup := widget.NewPopUp(full, c)
	popup.ShowAtPosition(pos.AddXY(0, o.Size().Height))

	// The height a wrapped text needs is known once it has its width.
	area := c.Size()
	width := fyne.Min(statusPopupWidth, area.Width)
	popup.Resize(fyne.NewSize(width, popup.MinSize().Height))
	popup.Resize(fyne.NewSize(width, popup.MinSize().Height))

	// Below the cut text, or above it where there is no room, as in the footer.
	height := popup.MinSize().Height

	y := pos.Y + o.Size().Height
	if y+height > area.Height {
		y = fyne.Max(pos.Y-height, 0)
	}

	popup.Move(fyne.NewPos(fyne.Max(fyne.Min(pos.X, area.Width-width), 0), y))
}
