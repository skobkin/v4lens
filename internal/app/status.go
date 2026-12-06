package app

import (
	"strings"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// statusOfLocked derives the truthful status of one device entry.
// streaming must be fetched BEFORE locking (see App.Devices). Order:
// Disconnected (absent), Previewing (V4Lens's own stream), Busy (sticky
// EBUSY evidence from V4Lens's own operations), Possibly-in-use (passive,
// explicitly uncertain: an external process holds the node open — D019),
// Available otherwise — the control handle opened successfully at
// appearance, so Available is evidenced.
func statusOfLocked(e *devEntry, streaming map[string]bool) domain.DeviceStatus {
	switch {
	case e == nil || !e.connected || e.sess == nil:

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
// resolves. Changes are published against the last published view (see
// publishDevices), so a preview lifecycle transition that completes
// between cycles is still published by the next cycle that runs.
func (a *App) runStatusMonitor() {
	for {
		timer := time.NewTimer(DefaultStatusInterval)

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

// holderTarget is one device whose capture node is scanned this cycle.
// entry pins the exact devEntry the snapshot referred to, so a device that
// vanished and reappeared mid-cycle (fresh entry) is never stamped with a
// stale scan result.
type holderTarget struct {
	key   string
	node  string
	entry *devEntry
}

// resolveStatuses runs one resolution cycle: snapshot targets (every
// connected device with a capture endpoint), refresh the passive holder
// evidence, then publish against the last published view set (actual
// changes only). The cycle performs no device I/O.
func (a *App) resolveStatuses() {
	a.mu.Lock()

	var targets []holderTarget

	for key, e := range a.devices {
		if !e.connected || e.sess == nil {
			continue
		}

		if ep := e.identity.CaptureEndpoint(); ep != nil {
			targets = append(targets, holderTarget{key: key, node: ep.Node, entry: e})
		}
	}

	a.mu.Unlock()

	a.resolveHolders(targets)

	a.publishDevices(false)
}

// resolveHolders refreshes the passive holder evidence of every connected
// device each cycle: the names are the diagnostic display detail while
// Busy and the sole input of the explicitly uncertain Possibly-in-use
// state (D019 — an open fd neither proves nor disproves streaming).
// Rescanning (instead of filling only empty names) keeps the detail
// current when the holding process changes while the device stays
// continuously busy, and an unresolvable holder (scan returns nothing)
// clears the stale state instead of keeping it forever. publishDevices
// diffs the resulting views, so a changed or cleared holder republishes.
// Runs on the monitor goroutine — never on the UI thread.
func (a *App) resolveHolders(targets []holderTarget) {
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
