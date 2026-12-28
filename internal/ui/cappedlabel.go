package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// The widest the texts of unbounded length may get.
const (
	statusMaxWidth = 140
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
	c := fyne.CurrentApp().Driver().CanvasForObject(l)
	if c == nil || l.Text == "" {
		return
	}

	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(l)
	full := widget.NewLabel(l.Text)
	full.Wrapping = fyne.TextWrapWord

	popup := widget.NewPopUp(full, c)
	popup.ShowAtPosition(pos.AddXY(0, l.Size().Height))
	// The height a wrapped text needs is known once it has its width.
	popup.Resize(fyne.NewSize(statusPopupWidth, popup.MinSize().Height))
	popup.Resize(fyne.NewSize(statusPopupWidth, popup.MinSize().Height))
}
