package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"

	"golang.org/x/sys/unix"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// RefreshControls republishes the control snapshot of one device, or why it
// could not be read. It blocks
// on device I/O and on any running mutation: call it from a goroutine, never
// from a UI callback.
func (a *App) RefreshControls(key string) {
	a.refresh(key, false)
}

// refreshSnapshots publishes the control and format snapshots for one
// device. Each part is published when it could be read, and its failure
// otherwise, whatever happened to the other one.
func (a *App) refreshSnapshots(key string) {
	a.refresh(key, true)
}

// refreshLock returns the lock that keeps one device's snapshots in the
// order they were read. It outlives reconnects.
func (a *App) refreshLock(key string) *sync.Mutex {
	a.mu.Lock()
	defer a.mu.Unlock()

	l, ok := a.refreshLocks[key]
	if !ok {
		l = &sync.Mutex{}
		a.refreshLocks[key] = l
	}

	return l
}

// refresh reads and publishes under the device's refresh lock. It must not
// be called while owning a session mutation: the reads wait for it.
func (a *App) refresh(key string, withFormat bool) {
	lock := a.refreshLock(key)
	lock.Lock()
	defer lock.Unlock()

	sess, err := a.sessionFor(key)
	if err != nil {
		return
	}

	ctx := context.Background()

	var (
		controls              ControlsSnapshot
		format                FormatSnapshot
		controlsErr, fmtError error
	)

	var seq uint64

	err = sess.Do(ctx, func(h device.Handle) error {
		seq = a.seq.Add(1)
		controls, controlsErr = a.readControlsSnapshot(ctx, h, key)
		controls.Seq = seq

		if withFormat {
			format, fmtError = a.readFormatSnapshot(ctx, h, key)
		}

		return nil
	})
	if err != nil {
		controlsErr, fmtError = err, err
		seq = a.seq.Add(1)
	}

	// Publishing under mu orders the snapshots before the DevicesChanged of
	// an unplug; a session that is gone publishes nothing.
	a.mu.Lock()
	defer a.mu.Unlock()

	if e := a.devices[key]; e == nil || e.sess != sess {
		return
	}

	// A format that was read goes ahead of the controls: with them the window
	// takes the read-back as whole.
	if withFormat && fmtError == nil {
		a.bus.Publish(format)
	}

	if controlsErr != nil {
		a.log.Warn("control snapshot failed", "device", key, "err", controlsErr)
		a.bus.Publish(SnapshotFailed{Key: key, Part: SnapshotControls, Err: controlsErr, Seq: seq})
	} else {
		a.bus.Publish(controls)
	}

	if withFormat && fmtError != nil {
		a.log.Warn("format snapshot failed", "device", key, "err", fmtError)
		a.bus.Publish(SnapshotFailed{Key: key, Part: SnapshotFormat, Err: fmtError, Seq: seq})
	}
}

func (a *App) readControlsSnapshot(ctx context.Context, h device.Handle, key string) (ControlsSnapshot, error) {
	descs, err := h.EnumerateControls(ctx)
	if err != nil {
		return ControlsSnapshot{}, err
	}

	var ids []uint32

	for _, d := range descs {
		if d.Readable() {
			ids = append(ids, d.ID)
		}
	}

	values, _, err := a.readEach(ctx, h, key, ids)
	if err != nil {
		return ControlsSnapshot{}, err
	}

	snap := ControlsSnapshot{Key: key, Descriptors: descs, Values: make(map[uint32]domain.ControlValue, len(values))}

	for _, v := range values {
		snap.Values[v.ID] = v
	}

	return snap, nil
}

// readEach reads controls one at a time so that a single failing control
// costs only its own value; those are returned in failed. Only losing the
// device aborts.
func (a *App) readEach(ctx context.Context, h device.Handle, key string, ids []uint32) (values []domain.ControlValue, failed []uint32, err error) {
	out := make([]domain.ControlValue, 0, len(ids))

	for _, id := range ids {
		v, err := h.ReadControls(ctx, []uint32{id})
		if deviceGone(err) {
			return nil, nil, err
		}

		if err != nil {
			level := slog.LevelDebug
			if a.firstReadFailure(key, id) {
				level = slog.LevelWarn
			}

			a.log.Log(ctx, level, "control read failed, skipping", "device", key, "control", id, "err", err)
			failed = append(failed, id)

			continue
		}

		out = append(out, v...)
	}

	return out, failed, nil
}

// firstReadFailure reports whether this is the control's first failed read
// since the device connected, so a broken control does not fill the log.
func (a *App) firstReadFailure(key string, id uint32) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	e := a.devices[key]
	if e == nil || e.readFailed[id] {
		return false
	}

	if e.readFailed == nil {
		e.readFailed = map[uint32]bool{}
	}

	e.readFailed[id] = true

	return true
}

// UnreadCaptureFormat is the entry SaveProfile returns for a capture format
// it could not read.
const UnreadCaptureFormat = "capture format"

// readFormatSnapshot needs the effective configuration; missing input or
// format lists only leave those lists empty.
func (a *App) readFormatSnapshot(ctx context.Context, h device.Handle, key string) (FormatSnapshot, error) {
	active, err := h.ActiveCaptureConfig(ctx)
	if err != nil {
		return FormatSnapshot{}, err
	}

	inputs, err := h.ListInputs(ctx)
	if err != nil {
		a.log.Warn("input list failed", "device", key, "err", err)
	}

	formats, err := h.FormatSizes(ctx)
	if err != nil {
		a.log.Warn("format list failed", "device", key, "err", err)
	}

	return FormatSnapshot{Key: key, Inputs: inputs, Formats: formats, Active: active}, nil
}

// deviceGone reports an error meaning the device itself is no longer there,
// or its handle was closed under the caller.
func deviceGone(err error) bool {
	return errors.Is(err, unix.ENODEV) || errors.Is(err, domain.ErrDisconnected) ||
		errors.Is(err, unix.EBADF) || errors.Is(err, os.ErrClosed)
}
