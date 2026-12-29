package app

import "git.skobk.in/skobkin/v4lens/internal/profile"

// Applies (of profiles and formats), saves, renames and deletes of one device
// run in the order they were asked for: a save reads what the earlier applies
// left, no later apply changes it meanwhile, and a profile file is not moved or
// removed under any of them. Each takes its place in the line when it is asked
// for, so the caller's goroutines cannot reorder them.

// reserve takes the next place in the device's line. wait returns when the
// places before it are left, or when the app stops.
func (a *App) reserve(key string) (wait, leave func()) {
	done := make(chan struct{})

	a.mu.Lock()
	prev := a.line[key]
	a.line[key] = done
	a.mu.Unlock()

	wait = func() {
		if prev == nil {
			return
		}

		select {
		case <-prev:
		case <-a.stopCh:
		}
	}

	return wait, func() { close(done) }
}

// applyTicket is one apply's place in line.
type applyTicket struct {
	wait, leave func()
	// picks is the device's pick count when the apply was asked for.
	picks uint64
}

func (a *App) reserveApply(key string) applyTicket {
	wait, leave := a.reserve(key)

	a.mu.Lock()
	defer a.mu.Unlock()

	a.applying[key]++

	return applyTicket{wait: wait, picks: a.picks[key], leave: func() {
		a.mu.Lock()
		a.applying[key]--
		a.mu.Unlock()

		leave()
	}}
}

// noteApplyEnd numbers the end of an apply among the device's reads and
// writes, before the apply stops counting as running.
func (a *App) noteApplyEnd(key string) {
	seq := a.seq.Add(1)

	a.mu.Lock()
	defer a.mu.Unlock()

	a.applied[key] = seq
}

// AppliedSeq compares with ControlsSnapshot.Seq: a snapshot with a lower
// number was read before the latest apply finished.
func (a *App) AppliedSeq(key string) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.applied[key]
}

// Applying reports whether an apply of the device is running or waiting.
func (a *App) Applying(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.applying[key] > 0
}

// Picks counts the profiles chosen for the device (see SetCurrentProfile).
func (a *App) Picks(key string) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.picks[key]
}

// BeginApply queues an apply of a stored profile; run performs it and must be
// called.
func (a *App) BeginApply(key, name string) (run func() (profile.ApplyResult, error)) {
	t := a.reserveApply(key)

	return func() (profile.ApplyResult, error) { return a.applyInTurn(t, key, name) }
}

// BeginSave queues a SaveProfile. Exactly one of run, which performs it, and
// cancel, which gives up its place, must be called.
func (a *App) BeginSave(key, name string) (run func() (unread []string, err error), cancel func()) {
	wait, leave := a.reserve(key)

	run = func() ([]string, error) {
		defer leave()

		wait()

		return a.saveEffective(key, name)
	}
	// Those behind still wait for those ahead.
	cancel = func() {
		go func() {
			wait()
			leave()
		}()
	}

	return run, cancel
}

// BeginRename queues a RenameProfile; run performs it and must be called.
func (a *App) BeginRename(key, oldName, newName string) (run func() error) {
	wait, leave := a.reserve(key)

	return func() error {
		defer leave()

		wait()

		return a.renameProfile(key, oldName, newName)
	}
}

// BeginDelete queues a DeleteProfile; run performs it and must be called.
func (a *App) BeginDelete(key, name string) (run func() error) {
	wait, leave := a.reserve(key)

	return func() error {
		defer leave()

		wait()

		return a.deleteProfile(key, name)
	}
}
