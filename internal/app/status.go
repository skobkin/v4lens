package app

import (
	"errors"
	"strings"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// probeIntervalOf resolves the effective probe period from preferences.
// The monitor re-reads it every cycle, so preference changes apply live.
func probeIntervalOf(p config.Prefs) time.Duration {
	if p.ProbeIntervalSeconds <= 0 {
		return DefaultProbeInterval
	}

	return time.Duration(p.ProbeIntervalSeconds) * time.Second
}

// statusOfLocked derives the truthful status of one device entry.
// streaming must be fetched BEFORE locking (see App.Devices). Order:
// Disconnected (absent, or the probe saw the node vanish), Previewing
// (V4Lens's own stream), Busy (sticky evidence), Available otherwise —
// the control handle opened successfully at appearance, so Available is
// evidenced.
func statusOfLocked(e *devEntry, streaming map[string]bool) domain.DeviceStatus {
	switch {
	case e == nil || !e.connected || e.sess == nil || e.gone:

		return domain.StatusDisconnected
	case streaming[e.identity.Key]:

		return domain.StatusPreviewing
	case e.busy:

		return domain.StatusBusy
	default:

		return domain.StatusAvailable
	}
}

// noteCaptureOutcome translates a profile capture outcome into busy/free
// evidence: an attempted-but-skipped capture step is external-owner EBUSY,
// an applied step proves the lane was free.
func (a *App) noteCaptureOutcome(key string, out profile.CaptureOutcome) {
	switch {
	case out.Attempted && out.Status == profile.StepSkipped:
		a.noteBusy(key)
	case out.Status == profile.StepApplied:
		a.noteFree(key)
	}
}

// statusMonitor periodically resolves device statuses and publishes
// DevicesChanged when one changes. It probes connected, non-previewing
// devices with no in-flight capture transaction and a single-planar capture
// node, using the verified no-op probe (G_FMT → identical S_FMT, D013/
// D014); probing our own streaming or reconfiguring devices would EBUSY
// against ourselves.
type statusMonitor struct {
	nudge chan struct{}
}

// newStatusMonitor builds the monitor (not yet running).
func newStatusMonitor() *statusMonitor {
	return &statusMonitor{nudge: make(chan struct{}, 1)}
}

// startMonitor launches the monitor loop; it halts on App.stopCh.
func (a *App) startMonitor() {
	a.wg.Add(1)

	go func() {
		defer a.wg.Done()
		a.runStatusMonitor()
	}()
}

// runStatusMonitor waits for the cycle timer, a nudge or shutdown, then
// resolves. The timer is rebuilt every iteration so a probe-interval
// preference change applies without ticker resets.
func (a *App) runStatusMonitor() {
	for {
		timer := time.NewTimer(probeIntervalOf(a.Prefs()))

		select {
		case <-a.stopCh:
			timer.Stop()

			return
		case <-timer.C:
		case <-a.monitor.nudge:
			timer.Stop()
		}

		a.resolveStatuses()
	}
}

// probeTarget is one device to probe this cycle.
type probeTarget struct {
	key  string
	node string
}

// resolveStatuses runs one resolution cycle: snapshot candidates, probe
// them sequentially, resolve holder names, publish actual changes only.
func (a *App) resolveStatuses() {
	// Lock order: streaming keys BEFORE a.mu.
	streaming := a.streamingSet()

	a.mu.Lock()

	before := make(map[string]domain.DeviceStatus, len(a.devices))

	var candidates []probeTarget

	for key, e := range a.devices {
		before[key] = statusOfLocked(e, streaming)

		if !e.probeCandidate() || streaming[key] {
			continue
		}

		if ep := e.identity.CaptureEndpoint(); ep != nil {
			candidates = append(candidates, probeTarget{key: key, node: ep.Node})
		}
	}

	a.mu.Unlock()

	a.probeCandidates(candidates)
	a.resolveHolders()

	// Re-fetch the streaming set: the preview lifecycle may have moved
	// while probing.
	streaming = a.streamingSet()

	a.mu.Lock()

	var changed []string

	views := make([]DeviceView, 0, len(a.devices))

	for key, e := range a.devices {
		status := statusOfLocked(e, streaming)

		if status != before[key] {
			changed = append(changed, key)

			a.log.Info("device state changed", "device", key, "status", status.String())
		}

		views = append(views, DeviceView{
			Identity:   e.identity,
			Status:     status,
			Connected:  e.connected,
			BusyHolder: e.holder,
		})
	}

	a.mu.Unlock()

	if len(changed) > 0 {
		a.bus.Publish(DevicesChanged{Devices: views})
	}
}

// probeCandidate reports whether this entry should be probed this cycle:
// present with an open session, outside capture transactions, capture
// capable and single-planar (the probe's ioctl shape).
func (e *devEntry) probeCandidate() bool {
	if !e.connected || e.sess == nil || e.txns > 0 {
		return false
	}

	ep := e.identity.CaptureEndpoint()

	return ep != nil && ep.CaptureCaps.SinglePlanar
}

// probeCandidates probes each candidate and applies the classification:
// free → clear evidence, EBUSY → sticky busy, vanished node → Disconnected
// until the scanner corroborates, anything else → keep the previous state.
func (a *App) probeCandidates(candidates []probeTarget) {
	if a.opts.ProbeBusy == nil {
		return
	}

	for _, c := range candidates {
		err := a.opts.ProbeBusy(c.node)

		a.mu.Lock()
		e := a.devices[c.key]

		// Re-check presence: the device may have disappeared mid-cycle.
		if e != nil && e.connected {
			switch {
			case err == nil:
				e.busy = false
				e.gone = false
				e.holder = ""
			case errors.Is(err, domain.ErrBusy):
				e.busy = true
				e.gone = false
			case errors.Is(err, domain.ErrDisconnected):
				e.gone = true
				e.busy = false
				e.holder = ""
			default:
				a.log.Debug("probe failed; keeping previous state", "device", c.key, "err", err)
			}
		}

		a.mu.Unlock()
	}
}

// resolveHolders fills in missing holder process names for busy devices.
// Runs on the monitor goroutine — never on the UI thread.
func (a *App) resolveHolders() {
	if a.opts.Holders == nil {
		return
	}

	a.mu.Lock()

	nodes := make(map[string]string)

	for key, e := range a.devices {
		if e.connected && e.sess != nil && e.busy && e.holder == "" {
			if ep := e.identity.CaptureEndpoint(); ep != nil {
				nodes[key] = ep.Node
			}
		}
	}

	a.mu.Unlock()

	for key, node := range nodes {
		names := a.opts.Holders(node)
		if len(names) == 0 {
			continue
		}

		a.mu.Lock()

		if e := a.devices[key]; e != nil && e.busy {
			e.holder = strings.Join(names, ", ")
		}

		a.mu.Unlock()
	}
}
