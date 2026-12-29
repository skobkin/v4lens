package ui

import (
	"slices"
	"sync"

	"git.skobk.in/skobkin/v4lens/internal/platform"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// fileQueue runs file work off the UI goroutine, one job at a time and in the
// order it was asked for.
type fileQueue struct {
	mu   sync.Mutex
	jobs []func()
	busy bool
}

func (q *fileQueue) add(job func()) {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.jobs = append(q.jobs, job)

	if !q.busy {
		q.busy = true

		go q.run()
	}
}

func (q *fileQueue) run() {
	for {
		q.mu.Lock()

		if len(q.jobs) == 0 {
			q.busy = false
			q.mu.Unlock()

			return
		}

		job := q.jobs[0]
		q.jobs = q.jobs[1:]
		q.mu.Unlock()

		job()
	}
}

// profileData is what the window knows about the stored files, as last read.
type profileData struct {
	names map[string][]string
	// defaults holds each device's default under its listed name.
	defaults map[string]string
	// current is the content of the profile curName of curKey, nil when it
	// cannot be read.
	curKey, curName string
	current         *profile.Profile
	autostart       bool
}

type profileRequest struct {
	gen       int
	keys      []string
	key, name string
}

// profileLibrary reloads profileData. At most one reload waits to be run:
// a newer request replaces its arguments.
type profileLibrary struct {
	mu      sync.Mutex
	request *profileRequest

	// UI goroutine only.
	profileData
	gen                   int
	loading               bool
	loadingKey, loadingAs string
}

// refreshProfiles rereads the profile files; the widgets follow when the
// result arrives.
func (m *MainWindow) refreshProfiles() {
	l := &m.lib
	l.gen++
	l.loading, l.loadingKey, l.loadingAs = true, m.selected, m.profileName

	req := &profileRequest{gen: l.gen, key: m.selected, name: m.profileName}
	for _, d := range m.devices {
		req.keys = append(req.keys, d.Identity.Key)
	}

	if m.selected != "" && !slices.Contains(req.keys, m.selected) {
		req.keys = append(req.keys, m.selected)
	}

	l.mu.Lock()
	queued := l.request != nil
	l.request = req
	l.mu.Unlock()

	if !queued {
		m.files(m.loadProfiles)
	}
}

// loadProfiles runs off the UI goroutine.
func (m *MainWindow) loadProfiles() {
	m.lib.mu.Lock()
	req := m.lib.request
	m.lib.request = nil
	m.lib.mu.Unlock()

	data := profileData{
		names:     map[string][]string{},
		defaults:  map[string]string{},
		curKey:    req.key,
		curName:   req.name,
		autostart: platform.AutostartEnabled(m.dirs),
	}

	// A device whose listing failed stays out of names.
	for _, key := range req.keys {
		names, err := m.app.Profiles(key)
		if err != nil {
			m.log.Warn("profile list failed", "device", key, "err", err)

			continue
		}

		data.names[key] = names

		if def := m.app.DefaultProfile(key); def != "" {
			data.defaults[key] = m.app.ListedName(key, def)
		}
	}

	if req.key != "" && req.name != "" {
		p, err := m.app.ProfileStore().Load(req.key, req.name)
		if err != nil {
			m.log.Debug("profile unreadable", "device", req.key, "profile", req.name, "err", err)
		}

		data.current = p
	}

	m.dispatch(func() {
		if req.gen == m.lib.gen {
			m.onProfilesLoaded(data)
		}
	})
}

func (m *MainWindow) onProfilesLoaded(data profileData) {
	m.lib.profileData = data
	m.lib.loading = false

	if m.prefsWin != nil {
		m.prefsWin.autostartRead(data.autostart)
	}

	// A profile removed behind our back is no longer selected.
	names, listed := data.names[m.selected]
	// One being renamed is left to the rename to settle.
	leaving := m.leaving[profileID{m.selected, m.profileName}] > 0
	if listed && m.profileName != "" && !leaving && !slices.Contains(names, m.profileName) {
		m.profileName = ""
		m.app.SetCurrentProfile(m.selected, "")
	}

	m.syncProfileSelector()
	m.updateActions()
	m.updateDefaultMark()
	m.updateFooter()
	m.rebuildTray()
}

// currentProfile returns the content of the selected profile, asking for it
// when it has not been read yet.
func (m *MainWindow) currentProfile() *profile.Profile {
	if m.selected == "" || m.profileName == "" {
		return nil
	}

	l := &m.lib
	have := func() bool { return l.curKey == m.selected && l.curName == m.profileName }

	if !have() && (!l.loading || l.loadingKey != m.selected || l.loadingAs != m.profileName) {
		m.refreshProfiles()
	}

	if !have() {
		return nil
	}

	return l.current
}

// ---- selection ----

// syncProfileSelector shows the profiles of the selected device and the
// selected one. The field is set directly: SetSelected would apply it.
func (m *MainWindow) syncProfileSelector() {
	m.profileSel.Options = m.lib.names[m.selected]
	m.profileSel.Selected = m.profileName
	m.profileSel.Refresh()
}

// showCurrentProfile takes over the app's current profile of the device.
func (m *MainWindow) showCurrentProfile() {
	m.profileName = m.app.CurrentProfile(m.selected)
	m.syncProfileSelector()
	m.updateDefaultMark()
}

// followCurrentProfile is showCurrentProfile after a rename or delete of the
// selected profile, which the app has followed already. It is not a pick.
func (m *MainWindow) followCurrentProfile() {
	m.showCurrentProfile()
	m.updateActions()
	m.refreshProfiles()
	m.updateFooter()
}

// setProfile selects a profile of the selected device without applying it.
func (m *MainWindow) setProfile(name string) {
	m.profileName = name
	m.app.SetCurrentProfile(m.selected, name)
	m.syncProfileSelector()
	m.updateActions()
	m.updateDefaultMark()
	m.refreshProfiles()
	m.updateFooter()
}

// chooseProfile is the user picking a profile: it is applied, or only
// selected while the camera is away.
func (m *MainWindow) chooseProfile(name string) {
	m.clearMessage()
	m.setProfile(name)

	if !m.connected {
		m.setMessage("Selected " + quoted(name) + "; camera disconnected, nothing applied.")

		return
	}

	// Selection IS application (UI_UX profile picker); pending manual writes
	// are invalidated first.
	m.resetCoalescer()
	m.actions.applyNow(m.selected, name)
}
