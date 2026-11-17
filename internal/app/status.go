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
// (V4Lens's own stream), Busy (sticky EBUSY evidence), Possibly-in-use
// (passive, explicitly uncertain: an external process holds the node open
// — D020), Available otherwise — the control handle opened successfully
// at appearance, so Available is evidenced.
func statusOfLocked(e *devEntry, streaming map[string]bool) domain.DeviceStatus {
	switch {
	case e == nil || !e.connected || e.sess == nil || e.gone:

		return domain.StatusDisconnected
	case streaming[e.identity.Key]:

		return domain.StatusPreviewing
	case e.busy:

		return domain.StatusBusy
	case e.holder != "":

		return domain.StatusPossibleUse
	default:

		return domain.StatusAvailable
	}
}

// noteCaptureOutcome translates a profile capture outcome into busy/free
// evidence: an attempted-but-skipped capture step is external-owner EBUSY,
// an attempted-and-applied step proves the lane was free. The Attempted
// guard keeps a zero-value outcome (StepApplied is the zero status) from
// silently clearing real evidence.
func (a *App) noteCaptureOutcome(key string, out profile.CaptureOutcome) {
	switch {
	case out.Attempted && out.Status == profile.StepSkipped:
		a.noteBusy(key)
	case out.Attempted && out.Status == profile.StepApplied:
		a.noteFree(key)
	}
}

// startMonitor launches the monitor loop; it halts on App.stopCh.
func (a *App) startMonitor() {
	a.wg.Add(1)

	go func() {
		defer a.wg.Done()
		a.runStatusMonitor()
	}()
}

// publishHeartbeat is how often the monitor republishes the device views
// unconditionally. Diff-based publishing records a view as published the
// moment the bus accepts it — but the bus drops a subscriber's OLDEST
// queued events under backlog, so a delivered-to-nobody DevicesChanged
// would otherwise stay invisible forever. The heartbeat heals a dropped
// publication within one period.
const publishHeartbeat = 15 * time.Second

// runStatusMonitor waits for the cycle timer, a nudge or shutdown, then
// resolves. The timer is rebuilt every iteration so a probe-interval
// preference change applies without ticker resets. Changes are published
// against the last published view (see publishDevices), so a preview
// lifecycle transition that completes between cycles is still published
// by the next cycle that runs.
func (a *App) runStatusMonitor() {
	for {
		timer := time.NewTimer(probeIntervalOf(a.Prefs()))

		select {
		case <-a.stopCh:
			timer.Stop()

			return
		case <-timer.C:
		case <-a.nudge:
			timer.Stop()
		}

		a.resolveStatuses()

		if time.Since(a.lastPublished()) >= publishHeartbeat {
			a.publishDevices(true)
		}
	}
}

// probeTarget is one device to probe this cycle. entry pins the exact
// devEntry the snapshot referred to, so a device that vanished and
// reappeared mid-cycle (fresh entry) is never stamped with a stale probe
// result.
type probeTarget struct {
	key   string
	node  string
	entry *devEntry
}

// resolveStatuses runs one resolution cycle: snapshot targets (every
// connected device with a capture endpoint — the holder scan works on any
// node regardless of planarity), refresh the passive holder evidence,
// probe the targets the policy allows, then publish against the last
// published view set (actual changes only).
func (a *App) resolveStatuses() {
	a.mu.Lock()

	var targets []probeTarget

	for key, e := range a.devices {
		if !e.connected || e.sess == nil {
			continue
		}

		if ep := e.identity.CaptureEndpoint(); ep != nil {
			targets = append(targets, probeTarget{key: key, node: ep.Node, entry: e})
		}
	}

	a.mu.Unlock()

	a.resolveHolders(targets)
	a.probeCandidates(targets)

	a.publishDevices(false)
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

// probeStillValid re-checks one snapshotted candidate around the detached
// probe. The cycle snapshot can be seconds old, and the probe result must
// not become evidence if it overlapped unsuppressed lane activity: a
// capture transaction or an own-stream start that began after the
// snapshot, or a teardown that raced the probe on the same node. The lane
// gate (probeNode) is what actually rules out an interleaving write-back
// with our own format writers; these checks are the residual hygiene for
// the paths the gate does not cover (teardown) plus stale-entry safety.
func (a *App) probeStillValid(t probeTarget) bool {
	// Lock order: activity sets BEFORE a.mu.
	held := a.heldSet()

	a.mu.Lock()
	defer a.mu.Unlock()

	return a.devices[t.key] == t.entry && t.entry.probeCandidate() && !held[t.key]
}

// probeNode runs one active usage probe under the device's lane gate: the
// probe's G_FMT → S_FMT write-back is a mutating sequence, and only mutual
// exclusion — not entry/exit state checks — can keep it from interleaving
// with V4Lens's own stream setup or detached capture transactions on the
// SAME device (D019). Gates are per device (GateSet), so one camera's lane
// activity never delays another camera's probe.
func (a *App) probeNode(key, node string) (err error) {
	if a.opts.Lane == nil {
		return a.opts.ProbeBusy(node)
	}

	a.opts.Lane.For(key).Run(func() { err = a.opts.ProbeBusy(node) })

	return err
}

// probeWanted is the automatic-probe policy (D019/D020): the MUTATING
// probe runs for a device when the user opted in to probing ALL devices
// (config.Prefs.ProbeActive), or — unless the opt-out is set — when the
// device matches an explicitly verified compatible driver/device
// combination (Options.AutoProbeCompatible; unknown hardware never
// qualifies).
func (a *App) probeWanted(c probeTarget) bool {
	if a.Prefs().ProbeActive {
		return true
	}

	return a.Prefs().AutoProbeCompatible() &&
		a.opts.AutoProbeCompatible != nil &&
		a.opts.AutoProbeCompatible(c.entry.driver, c.entry.card)
}

// probeCandidates probes each target the policy allows (probeWanted) and
// applies the classification: free → clear sticky busy, EBUSY → sticky
// busy, vanished node → Disconnected until the scanner corroborates,
// anything else → keep the previous state. A free result deliberately
// does NOT clear the passive holder evidence: a writable format lane
// disproves an active streamer, not that a process holds the node open —
// the uncertain Possibly-in-use state stays until the holder scan says
// otherwise (D020). A disabled or inconclusive probe never clears sticky
// busy (inability to prove usage is not proof of idleness).
func (a *App) probeCandidates(targets []probeTarget) {
	if a.opts.ProbeBusy == nil {
		return
	}

	for _, c := range targets {
		if !a.probeWanted(c) {
			continue
		}

		if !a.probeStillValid(c) {
			continue
		}

		err := a.probeNode(c.key, c.node)

		// Re-check after the probe as well: lane activity that started or
		// tore down while the detached probe was in flight (the gate does
		// not cover teardown) makes the result unsound, so it must not
		// become evidence.
		if !a.probeStillValid(c) {
			continue
		}

		a.mu.Lock()
		e := a.devices[c.key]

		// Re-check presence: the device may have disappeared mid-probe.
		if e != nil && e == c.entry && e.connected {
			switch {
			case err == nil:
				e.busy = false
				e.gone = false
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

// resolveHolders refreshes the passive holder evidence of every connected
// device each cycle: the names are the diagnostic display detail while
// Busy and the sole input of the explicitly uncertain Possibly-in-use
// state (D020 — an open fd neither proves nor disproves streaming).
// Rescanning (instead of filling only empty names) keeps the detail
// current when the holding process changes while the device stays
// continuously busy, and an unresolvable holder (scan returns nothing)
// clears the stale state instead of keeping it forever. publishDevices
// diffs the resulting views, so a changed or cleared holder republishes.
// Runs on the monitor goroutine — never on the UI thread.
func (a *App) resolveHolders(targets []probeTarget) {
	if a.opts.Holders == nil {
		return
	}

	for _, t := range targets {
		names := a.opts.Holders(t.node)

		a.mu.Lock()

		if e := a.devices[t.key]; e != nil && e == t.entry && e.connected {
			e.holder = strings.Join(names, ", ")
		}

		a.mu.Unlock()
	}
}
