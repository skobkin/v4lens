package app

import (
	"context"
	"errors"

	"golang.org/x/sys/unix"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// refreshSnapshots publishes the control and format snapshots for one
// device. Each part is published when it could be read, whatever happened
// to the other one.
func (a *App) refreshSnapshots(key string) {
	a.mu.Lock()
	e := a.devices[key]
	a.mu.Unlock()

	if e == nil || e.sess == nil {
		return
	}

	ctx := context.Background()

	var (
		controls              ControlsSnapshot
		format                FormatSnapshot
		controlsErr, fmtError error
	)

	err := e.sess.Do(ctx, func(h device.Handle) error {
		controls, controlsErr = a.readControlsSnapshot(ctx, h, key)
		format, fmtError = a.readFormatSnapshot(ctx, h, key)

		return nil
	})
	if err != nil {
		controlsErr, fmtError = err, err
	}

	if controlsErr != nil {
		a.log.Warn("control snapshot failed", "device", key, "err", controlsErr)
	} else {
		a.bus.Publish(controls)
	}

	if fmtError != nil {
		a.log.Warn("format snapshot failed", "device", key, "err", fmtError)
	} else {
		a.bus.Publish(format)
	}

	if controlsErr != nil && fmtError != nil {
		a.bus.Publish(SnapshotFailed{Key: key, Err: errors.Join(controlsErr, fmtError)})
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

	values, err := a.readEach(ctx, h, key, ids)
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
// costs only its own value. Only losing the device aborts.
func (a *App) readEach(ctx context.Context, h device.Handle, key string, ids []uint32) ([]domain.ControlValue, error) {
	out := make([]domain.ControlValue, 0, len(ids))

	for _, id := range ids {
		v, err := h.ReadControls(ctx, []uint32{id})
		if deviceGone(err) {
			return nil, err
		}

		if err != nil {
			a.log.Warn("control read failed, skipping", "device", key, "control", id, "err", err)

			continue
		}

		out = append(out, v...)
	}

	return out, nil
}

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

// deviceGone reports an error meaning the device itself is no longer there.
func deviceGone(err error) bool {
	return errors.Is(err, unix.ENODEV) || errors.Is(err, domain.ErrDisconnected)
}
