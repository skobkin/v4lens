package ui

import (
	"fmt"
	"slices"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// messageTTL is how long a footer message that is no error stays.
const messageTTL = 8 * time.Second

// newFooter builds the state bar in two rows: the message has what the profile
// title leaves of the first, the warning shares the second with the state text.
func (m *MainWindow) newFooter() *fyne.Container {
	m.footerMsg = newMessageLabel()

	m.warnIcon = widget.NewIcon(theme.WarningIcon())
	m.warnIcon.Hide()

	m.warnText = widget.NewLabel("Camera settings differ from saved profile")
	m.warnText.Hide()

	warning := container.NewHBox(m.warnIcon, m.warnText)
	rows := container.NewVBox(
		container.NewBorder(nil, nil, m.profileTitle, nil, m.footerMsg),
		container.NewBorder(nil, nil, m.profileState, warning),
	)

	// The hint has its own row: beside the warning it would widen the window.
	return container.NewVBox(
		widget.NewSeparator(),
		container.NewBorder(nil, nil, nil, m.accessHint),
		container.NewBorder(nil, nil, m.profileStar, nil, rows),
	)
}

// setMessage shows a footer message until it expires or the next action.
func (m *MainWindow) setMessage(text string) {
	m.clearMessage()
	m.lastMsg = text

	gen := m.msgGen
	m.msgTimer = time.AfterFunc(m.msgTTL, func() {
		m.dispatch(func() {
			if gen == m.msgGen {
				m.lastMsg = ""
				m.updateFooter()
			}
		})
	})

	m.updateFooter()
}

// setBackground is setMessage for news the user did not ask for just now: an
// error still on show keeps its place.
func (m *MainWindow) setBackground(text string) {
	if !m.msgIsError {
		m.setMessage(text)
	}
}

// setError shows a footer message that stays until the next action.
func (m *MainWindow) setError(text string) {
	m.clearMessage()
	m.lastMsg, m.msgIsError = text, true
	m.updateFooter()
}

// clearMessage drops the message; the footer follows with the next update.
func (m *MainWindow) clearMessage() {
	m.stopMessageTimer()
	m.msgGen++
	m.lastMsg, m.msgIsError = "", false
}

func (m *MainWindow) stopMessageTimer() {
	if m.msgTimer != nil {
		m.msgTimer.Stop()
		m.msgTimer = nil
	}
}

// updateFooter renders the state bar. Left: the profile context — star
// when the profile is the device's default, bold profile name, truthful
// dirty-state subtext. Middle: the last apply/write message, else the
// writes in flight. Right: the dirty warning (spec §7).
func (m *MainWindow) updateFooter() {
	// Asked once: an apply can end while the footer is being drawn.
	applying := m.applying()

	switch {
	case m.selected == "":
		m.profileTitle.SetText("No device selected")
		m.profileState.SetText("")
	case m.profileName == "":
		m.profileTitle.SetText(m.displayName(m.selected))
		m.profileState.SetText("No profile selected")
	default:
		m.profileTitle.SetText(m.profileName)

		switch diffs := m.profileDiffs(); {
		case !m.connected:
			m.profileState.SetText("Camera disconnected")
		case applying:
			m.profileState.SetText("Applying…")
		case diffs < 0:
			m.profileState.SetText("Profile state unknown")
		case diffs == 0:
			m.profileState.SetText("Profile matches device")
		default:
			m.profileState.SetText(fmt.Sprintf("%d difference(s) — Save to capture current state", diffs))
		}
	}

	switch writes := m.unsettledWrites(); {
	case m.lastMsg != "":
		m.footerMsg.SetText(m.lastMsg)
	case writes > 0:
		m.footerMsg.SetText(fmt.Sprintf("%d write(s) in flight", writes))
	default:
		m.footerMsg.SetText("")
	}

	// Differences from a profile still on its way would mislead.
	if m.connected && m.profileName != "" && !applying && m.profileDiffs() > 0 {
		m.warnIcon.Show()
		m.warnText.Show()
	} else {
		m.warnIcon.Hide()
		m.warnText.Hide()
	}

	if m.isDefaultSelected() {
		m.profileStar.Show()
	} else {
		m.profileStar.Hide()
	}
}

// applying reports an apply of the selected device that is under way, or
// finished without the values on show having been read since.
func (m *MainWindow) applying() bool {
	return m.app.Applying(m.selected) || (m.snap != nil && m.app.AppliedSeq(m.selected) > m.readSeq)
}

// profileDiffs counts the profile-managed differences between the selected
// profile and the effective device state; -1 when not computable yet.
func (m *MainWindow) profileDiffs() int {
	if m.profileName == "" || m.snap == nil {
		return -1
	}

	p := m.currentProfile()
	if p == nil {
		return -1
	}

	snapshot := profile.DeviceSnapshot{
		Controls: m.snap.Values, Inactive: map[uint32]bool{}, Unread: map[uint32]bool{},
	}

	for _, d := range m.snap.Descriptors {
		if d.CurFlags.Has(domain.FlagInactive) {
			snapshot.Inactive[d.ID] = true
		} else if _, ok := m.snap.Values[d.ID]; !ok {
			snapshot.Unread[d.ID] = true
		}
	}

	// A profile without a capture section needs no format snapshot.
	if p.Capture != nil {
		if m.fmtSnap == nil {
			return -1
		}

		snapshot.Capture = m.fmtSnap.Active
	}

	diffs := len(profile.Dirty(p, snapshot))

	// Without its value a control cannot be said to match either.
	if diffs == 0 && slices.ContainsFunc(p.Controls, func(s profile.ControlSetting) bool { return snapshot.Unread[s.ID] }) {
		return -1
	}

	return diffs
}
