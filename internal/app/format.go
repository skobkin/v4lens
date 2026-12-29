package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// sessionFor returns the live session of one device.
func (a *App) sessionFor(key string) (*device.Session, error) {
	sess, _, err := a.entryFor(key)

	return sess, err
}

// entryFor returns the live session and identity of one device, read under
// the lock that unplugging writes them under.
func (a *App) entryFor(key string) (*device.Session, domain.DeviceIdentity, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	e := a.devices[key]
	if e == nil || e.sess == nil {
		return nil, domain.DeviceIdentity{}, fmt.Errorf("%w: %s", domain.ErrDisconnected, key)
	}

	return e.sess, e.identity, nil
}

// Refresh republishes the control and format snapshots for one device
// (used when the UI selects a device that connected earlier). Like
// RefreshControls it blocks: call it from a goroutine.
func (a *App) Refresh(key string) {
	a.refreshSnapshots(key)
}

// ApplyFormat applies a staged capture configuration (input + format +
// size + optional exact interval) as ONE transaction inside an exclusive
// mutation — the same engine path profile capture applies use, including
// StreamOwner suspend/resume. EBUSY from an external owner surfaces as a
// wrapped domain.ErrBusy. The UI refreshes from the published snapshots
// afterwards, never from the staged intent. It takes its turn among the
// device's profile applies and saves (see queue.go).
func (a *App) ApplyFormat(key string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
	wait, done := a.reserve(key)

	leave := sync.OnceFunc(done)
	defer leave()

	wait()

	sess, err := a.sessionFor(key)
	if err != nil {
		return domain.CaptureConfig{}, err
	}

	ctx := context.Background()

	mut, err := sess.BeginMutation(ctx, "apply-format")
	if err != nil {
		return domain.CaptureConfig{}, err
	}

	defer mut.Cancel()

	effective, out := profile.ApplyCapture(ctx, mut, key, cfg, a.opts.StreamOwner)

	a.noteCaptureOutcome(key, out)

	mut.Finish(nil)
	leave()

	// Refresh even after a failure: the transaction may have got part way.
	a.refreshSnapshots(key)

	switch {
	case out.Status == profile.StepFailed:
		return effective, errors.New(out.Reason)
	case out.Attempted && out.Status == profile.StepSkipped:
		return effective, fmt.Errorf("%w: %s", domain.ErrBusy, out.Reason)
	}

	return effective, nil
}

// WriteControl performs one manual control write as a session short op.
// Canceling ctx withdraws a write that has not reached the device yet.
func (a *App) WriteControl(ctx context.Context, key string, id uint32, v domain.ControlValue) (domain.WriteResult, error) {
	sess, err := a.sessionFor(key)
	if err != nil {
		return domain.WriteResult{}, err
	}

	var wr domain.WriteResult

	err = sess.Do(ctx, func(h device.Handle) error {
		res, err := h.WriteControl(ctx, id, v)
		if err != nil {
			return err
		}

		wr = res
		wr.Seq = a.seq.Add(1)

		return nil
	})
	if err != nil {
		return domain.WriteResult{}, err
	}

	return wr, nil
}

// WriteControlExclusive routes a control write through an exclusive
// mutation. MODIFY_LAYOUT controls MUST use this path: the write can
// invalidate buffer layout, so it may never run as an ordinary live write
// next to an active stream. The layout change may alter formats too: the
// caller follows up with Refresh.
func (a *App) WriteControlExclusive(ctx context.Context, key string, id uint32, v domain.ControlValue) (domain.WriteResult, error) {
	sess, err := a.sessionFor(key)
	if err != nil {
		return domain.WriteResult{}, err
	}

	mut, err := sess.BeginMutation(ctx, "write-modify-layout")
	if err != nil {
		return domain.WriteResult{}, err
	}

	defer mut.Cancel()

	var wr domain.WriteResult

	err = mut.Do(func(h device.Handle) error {
		// The grant may have raced the cancellation.
		if err := ctx.Err(); err != nil {
			return err
		}

		res, werr := h.WriteControl(ctx, id, v)
		if werr != nil {
			return werr
		}

		wr = res
		wr.Seq = a.seq.Add(1)

		return nil
	})

	mut.Finish(err)

	if err != nil {
		return domain.WriteResult{}, err
	}

	return wr, nil
}

// QueryIntervals lazily enumerates frame-interval capabilities for one
// concrete FOURCC+W+H (ENUM_FRAMEINTERVALS requires the concrete triple).
func (a *App) QueryIntervals(key string, cc domain.FOURCC, w, h uint32) ([]domain.IntervalCap, error) {
	sess, err := a.sessionFor(key)
	if err != nil {
		return nil, err
	}

	ctx := context.Background()

	var caps []domain.IntervalCap

	err = sess.Do(ctx, func(dh device.Handle) error {
		cs, err := dh.FrameIntervals(ctx, cc, w, h)
		if err != nil {
			return err
		}

		caps = cs

		return nil
	})
	if err != nil {
		return nil, err
	}

	return caps, nil
}

// TryCaptureConfig validates a staged configuration with TRY_FMT and
// returns the driver-normalized shape (panel-mode validation only — the
// control fd never mutates capture config).
func (a *App) TryCaptureConfig(key string, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
	sess, err := a.sessionFor(key)
	if err != nil {
		return domain.CaptureConfig{}, err
	}

	ctx := context.Background()

	var resolved domain.CaptureConfig

	err = sess.Do(ctx, func(h device.Handle) error {
		r, err := h.TryCaptureConfig(ctx, cfg)
		if err != nil {
			return err
		}

		resolved = r

		return nil
	})
	if err != nil {
		return domain.CaptureConfig{}, err
	}

	return resolved, nil
}

// DeleteProfile removes a stored profile, and the default pointing at it.
func (a *App) DeleteProfile(key, name string) error {
	return a.BeginDelete(key, name)()
}

func (a *App) deleteProfile(key, name string) error {
	// Asked before deleting: afterwards neither name leads to a file.
	wasDefault := a.isDefault(key, name)

	current := a.CurrentProfile(key)
	wasCurrent := a.isSame(key, current, name)

	if err := a.opts.Profiles.Delete(key, name); err != nil {
		return err
	}

	if wasCurrent {
		a.followCurrent(key, current, "")
	}

	if !wasDefault {
		return nil
	}

	return a.SetDefaultProfile(key, "")
}

// RenameProfile renames a stored profile and updates the default reference
// so the default survives the rename.
func (a *App) RenameProfile(key, oldName, newName string) error {
	return a.BeginRename(key, oldName, newName)()
}

func (a *App) renameProfile(key, oldName, newName string) error {
	wasDefault := a.isDefault(key, oldName)

	current := a.CurrentProfile(key)
	wasCurrent := a.isSame(key, current, oldName)

	if err := a.opts.Profiles.Rename(key, oldName, newName); err != nil {
		return err
	}

	if wasCurrent {
		a.followCurrent(key, current, newName)
	}

	if !wasDefault {
		return nil
	}

	return a.SetDefaultProfile(key, newName)
}

// isDefault reports whether the device default leads to the same file as
// name; an earlier version may have recorded it under another spelling.
func (a *App) isDefault(key, name string) bool {
	return a.isSame(key, a.DefaultProfile(key), name)
}

// isSame reports whether current is set and leads to the same file as name.
func (a *App) isSame(key, current, name string) bool {
	return current != "" && a.opts.Profiles.SameProfile(key, current, name)
}

// ListedName returns the name under which Profiles lists the file name leads
// to, and name itself when there is none.
func (a *App) ListedName(key, name string) string {
	names, err := a.opts.Profiles.List(key)
	if err != nil || slices.Contains(names, name) {
		return name
	}

	for _, listed := range names {
		if a.opts.Profiles.SameProfile(key, listed, name) {
			return listed
		}
	}

	return name
}

// ProfileExists reports whether the device has a profile of this name.
func (a *App) ProfileExists(key, name string) bool {
	return a.opts.Profiles.Exists(key, name)
}

// SaveReplaces reports whether saving name would overwrite a stored profile.
func (a *App) SaveReplaces(key, name string) bool {
	return a.opts.Profiles.Replaces(key, name)
}

// ValidateProfileName tells why name cannot be used for a new profile, for
// immediate feedback; errors wrap profile.ErrInvalidName.
func (a *App) ValidateProfileName(name string) error {
	return profile.ValidateName(name)
}

// ProfileStore exposes the profile store for read-only UI queries that do
// not warrant an App method (e.g. loading a profile for the dirty diff).
func (a *App) ProfileStore() *profile.Store {
	return a.opts.Profiles
}
