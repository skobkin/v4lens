package ui

import (
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// onApplyFinished is the only place an apply's outcome is presented: a dialog
// for a problem with an apply the user asked for and can see, a notification
// while the window is hidden, and always the footer.
func (m *MainWindow) onApplyFinished(ev app.ApplyFinished) {
	res := ev.Result
	selected := ev.Key == m.selected
	message := applyMessage(res)

	if selected {
		// The app knows whether a later pick outranks this outcome.
		m.showCurrentProfile()
	}

	switch {
	case m.windowHidden:
		if ev.Notify {
			m.sendNotification(ev.Key, message)
		}
	case selected && !ev.Automatic && res.Status != profile.StatusFull:
		showApplyResult(res, m.displayName(ev.Key), m.win)
	}

	if !selected {
		message = m.displayName(ev.Key) + ": " + message
	}

	switch {
	case m.windowHidden && !selected:
	case res.Status != profile.StatusFull:
		m.setError(message)
	default:
		// The pick dropped the message before it; an error on show now is news.
		m.setBackground(message)
	}

	m.refreshProfiles()
	m.updateFooter()
}

// applyMessage sums an outcome up in one line.
func applyMessage(res profile.ApplyResult) string {
	message := "Profile " + quoted(res.Profile)

	switch res.Status {
	case profile.StatusFull:
		message += " applied"

		switch n := res.SkippedInactive(); {
		case n == 1:
			message += ", 1 inactive control skipped"
		case n > 1:
			message += fmt.Sprintf(", %d inactive controls skipped", n)
		}

		return message + "."
	case profile.StatusPartial:
		message += " applied with issues"
	default:
		message += " apply failed"
	}

	if res.Capture.Status == profile.StepFailed && res.Capture.Reason != "" {
		return message + ": " + res.Capture.Reason
	}

	return message + "."
}

// quoted shows a name exactly as it is, without escaping.
func quoted(name string) string {
	return `"` + name + `"`
}

func (m *MainWindow) sendNotification(key, text string) {
	title := "V4Lens"
	if key != "" {
		title += " — " + m.displayName(key)
	}

	m.notify(fyne.NewNotification(title, text))
}

// reportError shows a failure where it can be seen: a dialog, or while the
// window is hidden a notification if mayNotify.
func (m *MainWindow) reportError(key string, err error, mayNotify bool) {
	// The notification's title names the camera; here the text has to.
	shown := err
	if key != "" && key != m.selected {
		shown = fmt.Errorf("%s: %w", m.displayName(key), err)
	}

	m.setError(shown.Error())

	switch {
	case !m.windowHidden:
		dialog.ShowError(shown, m.win)
	case mayNotify:
		m.sendNotification(key, err.Error())
	}
}
