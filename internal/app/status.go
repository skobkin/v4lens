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

// resolveStatuses runs one resolution cycle: snapshot candidates, probe
// them, refresh holder names, then publish against the last published
// view set (actual changes only).
func (a *App) resolveStatuses() {
	// Lock order: activity sets BEFORE a.mu.
	held := a.heldSet()

	a.mu.Lock()

	var candidates []probeTarget

	for key, e := range a.devices {
		// A pipeline that still holds the lane (including a failed one
		// that never released its fd) must not be probed.
		if !e.probeCandidate() || held[key] {
			continue
		}

		if ep := e.identity.CaptureEndpoint(); ep != nil {
			candidates = append(candidates, probeTarget{key: key, node: ep.Node, entry: e})
		}
	}

	a.mu.Unlock()

	a.probeCandidates(candidates)
	a.resolveHolders()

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

// probeCandidates probes each candidate and applies the classification:
// free → clear evidence, EBUSY → sticky busy, vanished node → Disconnected
// until the scanner corroborates, anything else → keep the previous state.
// Probing only runs when explicitly enabled (config.Prefs.ProbeActive,
// D019): the probe is a mutating ioctl pair with driver-dependent
// semantics, so default detection relies on passive evidence — V4Lens's
// own operation results and preview lifecycle. A free probe result clears
// sticky busy; a disabled or inconclusive probe never does (inability to
// prove usage is not proof of idleness).
func (a *App) probeCandidates(candidates []probeTarget) {
	if a.opts.ProbeBusy == nil || !a.Prefs().ProbeActive {
		return
	}

	for _, c := range candidates {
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

// resolveHolders refreshes the diagnostic holder process names of ALL
// busy devices every cycle. Rescanning (instead of filling only empty
// names) keeps the displayed holder current when the holding process
// changes while the device stays continuously busy, and an unresolvable
// holder (scan returns nothing) clears the stale name instead of keeping
// it forever. publishDevices diffs the resulting views, so a changed or
// cleared name is republished. Runs on the monitor goroutine — never on
// the UI thread.
func (a *App) resolveHolders() {
	if a.opts.Holders == nil {
		return
	}

	a.mu.Lock()

	nodes := make(map[string]string)

	for key, e := range a.devices {
		if e.connected && e.sess != nil && e.busy {
			if ep := e.identity.CaptureEndpoint(); ep != nil {
				nodes[key] = ep.Node
			}
		}
	}

	a.mu.Unlock()

	for key, node := range nodes {
		names := a.opts.Holders(node)

		a.mu.Lock()

		if e := a.devices[key]; e != nil && e.busy {
			e.holder = strings.Join(names, ", ")
		}

		a.mu.Unlock()
	}
}
