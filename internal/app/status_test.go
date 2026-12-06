package app

import (
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/device/fakebackend"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// holderScript is a scriptable Holders lookup.
type holderScript struct {
	mu    sync.Mutex
	names []string
}

func (h *holderScript) holders(node string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.names
}

func (h *holderScript) set(names []string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.names = names
}

// fakeActivity is a scriptable StreamActivity.
type fakeActivity struct {
	mu   sync.Mutex
	keys []string
}

func (f *fakeActivity) StreamingKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.keys
}

func (f *fakeActivity) set(keys []string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.keys = keys
}

// newApp builds a second App over the harness stores with extra options,
// re-subscribing the harness event channel to it.
func (h *harness) newApp(mutate func(*Options)) *App {
	t := h.t

	a, err := New(Options{
		Config:      h.cfg,
		Profiles:    h.stores,
		OpenBackend: h.openBackend,
	})
	if err != nil {
		t.Fatal(err)
	}

	if mutate != nil {
		mutate(&a.opts)
	}

	h.events, _ = a.Bus().Subscribe()

	return a
}

// awaitDeviceStatus drains events until a DevicesChanged reports want for
// the fixture device, returning it.
func (h *harness) awaitDeviceStatus(want domain.DeviceStatus, d time.Duration) DevicesChanged {
	t := h.t

	deadline := time.After(d)

	for {
		select {
		case ev := <-h.events:
			dc, ok := ev.(DevicesChanged)
			if !ok {
				continue
			}

			for _, dv := range dc.Devices {
				if dv.Identity.Key == testKey && dv.Status == want {
					return dc
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for status %v on %s", want, testKey)
		}
	}
}

func TestOpEvidenceStickyBusy(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	// Capture mutations fail like an external owner would: operation
	// evidence alone moves the status.
	h.fakeMutators = map[string]func(*fakebackend.Options){
		testKey: func(o *fakebackend.Options) {
			o.CaptureBusy = errors.New("EBUSY (simulated external owner)")
		},
	}

	h.app = h.newApp(nil)
	h.seedProfile("Busy", nil)

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.awaitDeviceStatus(domain.StatusAvailable, time.Second)

	if _, err := h.app.ApplyProfile(testKey, "Busy"); err != nil {
		t.Fatalf("apply: %v", err)
	}

	dc := h.awaitDeviceStatus(domain.StatusBusy, time.Second)

	if dc.Devices[0].Holder != "" {
		t.Fatalf("holder without Holders func = %q, want empty", dc.Devices[0].Holder)
	}
}

// TestOpBusyHolderGetsPublished: when the busy evidence arrives from an
// operation (no status flip left for the monitor cycle), the resolved
// holder detail must still be published — publishDevices diffs the full
// view, so the holder fill republishes even though the status stays Busy.
func TestOpBusyHolderGetsPublished(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	holders := &holderScript{}

	h.app = h.newApp(func(o *Options) {
		o.Holders = holders.holders
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.awaitDeviceStatus(domain.StatusAvailable, time.Second)

	holders.set([]string{"obs"})

	// Operation evidence, then the nudge: the cycle re-resolves the holder.
	h.app.noteBusy(testKey)
	h.app.NudgeStatusMonitor()

	deadline := time.After(2 * time.Second)

	for {
		select {
		case ev := <-h.events:
			dc, ok := ev.(DevicesChanged)
			if !ok {
				continue
			}

			for _, dv := range dc.Devices {
				if dv.Identity.Key == testKey && dv.Status == domain.StatusBusy && dv.Holder == "obs" {
					return
				}
			}
		case <-deadline:
			t.Fatal("holder detail never published for operation-evidence busy")
		}
	}
}

// TestStickyBusyEndsOnlyByOwnOperation: Busy comes from V4Lens's own
// operations and only one of them can end it — monitor cycles and a
// vanished holder alone never do (inability to prove
// usage is not proof of idleness). A successful own operation proves the
// lane free, but a process that still holds the node open keeps the
// uncertain Possibly-in-use state (D019).
func TestStickyBusyEndsOnlyByOwnOperation(t *testing.T) {
	h := newHarness(t, nil)

	holders := &holderScript{names: []string{"obs"}}

	h.app = h.newApp(func(o *Options) {
		o.Holders = holders.holders
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.app.noteBusy(testKey)
	h.awaitDeviceStatus(domain.StatusBusy, 2*time.Second)

	// Resolution cycles with the holder gone must not clear sticky Busy.
	holders.set(nil)
	h.app.resolveStatuses()

	if got := h.app.Devices()[0].Status; got != domain.StatusBusy {
		t.Fatalf("status after a monitor cycle = %v, want sticky Busy", got)
	}

	// A successful own operation proves the lane free; the holder is back,
	// so the uncertain state stands instead of claiming Available.
	holders.set([]string{"obs"})
	h.app.noteFree(testKey)
	h.app.resolveStatuses()

	if got := h.app.Devices()[0].Status; got != domain.StatusPossibleUse {
		t.Fatalf("status after noteFree with a holder = %v, want PossiblyInUse", got)
	}

	holders.set(nil)
	h.app.resolveStatuses()

	if got := h.app.Devices()[0].Status; got != domain.StatusAvailable {
		t.Fatalf("status after the holder closed = %v, want Available", got)
	}
}

// TestPreviewTransitionPublishes: a preview lifecycle transition that
// completes between monitor cycles must still be published — the monitor
// (and every publisher) diffs against the last published view, not an
// intra-cycle snapshot.
func TestPreviewTransitionPublishes(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	activity := &fakeActivity{}

	h.app = h.newApp(func(o *Options) {
		o.Activity = activity
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.awaitDeviceStatus(domain.StatusAvailable, time.Second)

	// Own stream opens while no cycle is running: Previewing must reach
	// the UI on the next resolution (nudge or periodic tick).
	activity.set([]string{testKey})
	h.app.noteFree(testKey)

	h.awaitDeviceStatus(domain.StatusPreviewing, time.Second)

	// And the reverse transition, resolved by a monitor cycle.
	activity.set(nil)
	h.app.NudgeStatusMonitor()

	h.awaitDeviceStatus(domain.StatusAvailable, time.Second)
}

// TestPossiblyInUsePassiveDetection: the passive /proc holder evidence is
// the usage indication for external applications (D019) — no failed
// operation needed: an external process holding the node open shows the
// explicitly uncertain Possibly-in-use state, which clears again when the
// holder closes the node. It never claims confirmed Busy.
func TestPossiblyInUsePassiveDetection(t *testing.T) {
	h := newHarness(t, nil)

	holders := &holderScript{names: []string{"obs"}}

	h.app = h.newApp(func(o *Options) {
		o.Holders = holders.holders
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.app.NudgeStatusMonitor()

	dc := h.awaitDeviceStatus(domain.StatusPossibleUse, 2*time.Second)

	if dc.Devices[0].Holder != "obs" {
		t.Fatalf("holder = %q, want obs", dc.Devices[0].Holder)
	}

	if dc.Devices[0].Status == domain.StatusBusy {
		t.Fatal("passive holder evidence must never claim confirmed Busy")
	}

	// The holder closing the node returns the device to Available.
	holders.set(nil)
	h.app.NudgeStatusMonitor()

	h.awaitDeviceStatus(domain.StatusAvailable, 2*time.Second)
}

func TestStatusDerivation(t *testing.T) {
	b := fakebackend.New(fakeOptions())

	e := &devEntry{
		identity:  identityFor(testKey),
		sess:      device.NewSession(b, slog.New(slog.DiscardHandler)),
		connected: true,
	}

	streaming := map[string]bool{}

	if got := statusOfLocked(e, streaming); got != domain.StatusAvailable {
		t.Fatalf("fresh entry = %v, want Available", got)
	}

	streaming[testKey] = true

	if got := statusOfLocked(e, streaming); got != domain.StatusPreviewing {
		t.Fatalf("streaming entry = %v, want Previewing", got)
	}

	// V4Lens's own stream outranks every external-evidence state.
	e.busy = true
	e.holder = "obs"

	if got := statusOfLocked(e, streaming); got != domain.StatusPreviewing {
		t.Fatalf("streaming entry with busy+holder = %v, want Previewing", got)
	}

	delete(streaming, testKey)

	// Confirmed Busy evidence outranks the uncertain holder state.
	if got := statusOfLocked(e, streaming); got != domain.StatusBusy {
		t.Fatalf("busy entry with holder = %v, want Busy", got)
	}

	// Passive holder evidence alone yields the explicitly uncertain state.
	e.busy = false

	if got := statusOfLocked(e, streaming); got != domain.StatusPossibleUse {
		t.Fatalf("holder-only entry = %v, want PossiblyInUse", got)
	}

	e.holder = ""
	e.connected = false

	if got := statusOfLocked(e, streaming); got != domain.StatusDisconnected {
		t.Fatalf("disconnected entry = %v, want Disconnected", got)
	}

	if got := statusOfLocked(nil, streaming); got != domain.StatusDisconnected {
		t.Fatalf("nil entry = %v, want Disconnected", got)
	}
}
