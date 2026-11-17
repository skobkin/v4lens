package app

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/device/fakebackend"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// probeScript is a scriptable ProbeBusy: one node, one current result, a
// call counter (the fixture device always uses /dev/video0). All fields
// are mutex-guarded: the monitor reads them from its own goroutine and its
// periodic tick can fire at any moment, not only after a test's nudge.
type probeScript struct {
	mu     sync.Mutex
	result error
	calls  int
}

func (p *probeScript) probe(node string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.calls++

	return p.result
}

func (p *probeScript) set(result error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.result = result
}

func (p *probeScript) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.calls
}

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

func (f *fakeActivity) HeldKeys() []string {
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

// busyProbeErr builds the wrapped EBUSY the real probe produces.
func busyProbeErr() error {
	return fmt.Errorf("S_FMT /dev/video0: %w", domain.ErrBusy)
}

// enableActiveProbe turns the probe-ALL-devices opt-in on for the app's
// session (D019: probing every device, verified or not, never runs unless
// explicitly enabled).
func enableActiveProbe(h *harness) {
	h.t.Helper()

	prefs := h.app.Prefs()
	prefs.ProbeActive = true

	if err := h.app.UpdatePrefs(prefs); err != nil {
		h.t.Fatal(err)
	}
}

// allowAutoProbe injects an always-compatible verified-combination policy,
// so the automatic probe path (D020) runs without touching the probe-all
// opt-in. Production wires v4l.ProbeAutoCompatible here.
func allowAutoProbe(o *Options) {
	o.AutoProbeCompatible = func(string, string) bool { return true }
}

func TestProbeAvailableToBusy(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	probe := &probeScript{}
	holders := &holderScript{names: []string{"obs"}}

	h.app = h.newApp(func(o *Options) {
		o.ProbeBusy = probe.probe
		o.Holders = holders.holders
	})

	h.app.Start() // monitor only: no Roots configured
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.awaitDeviceStatus(domain.StatusAvailable, time.Second)

	enableActiveProbe(h)

	probe.set(busyProbeErr())
	h.app.NudgeStatusMonitor()

	dc := h.awaitDeviceStatus(domain.StatusBusy, 2*time.Second)

	if dc.Devices[0].Holder != "obs" {
		t.Fatalf("busy holder = %q, want obs", dc.Devices[0].Holder)
	}

	if probe.callCount() == 0 {
		t.Fatal("probe never ran")
	}
}

func TestBusyRecovery(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	probe := &probeScript{result: busyProbeErr()}
	holders := &holderScript{names: []string{"obs"}}

	h.app = h.newApp(func(o *Options) {
		o.ProbeBusy = probe.probe
		o.Holders = holders.holders
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	enableActiveProbe(h)

	h.app.NudgeStatusMonitor()

	h.awaitDeviceStatus(domain.StatusBusy, 2*time.Second)

	probe.set(nil)
	holders.set(nil)
	h.app.NudgeStatusMonitor()

	dc := h.awaitDeviceStatus(domain.StatusAvailable, 2*time.Second)

	if dc.Devices[0].Holder != "" {
		t.Fatalf("holder after recovery = %q, want empty", dc.Devices[0].Holder)
	}
}

func TestOpEvidenceStickyBusy(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	// Capture mutations fail like an external owner would; no probe is
	// configured at all — operation evidence alone must move the status.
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

	probe := &probeScript{result: busyProbeErr()}
	holders := &holderScript{names: []string{"obs"}}

	h.app = h.newApp(func(o *Options) {
		o.ProbeBusy = probe.probe
		o.Holders = holders.holders
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.awaitDeviceStatus(domain.StatusAvailable, time.Second)

	enableActiveProbe(h)

	// Operation evidence, then the nudge: the cycle re-confirms busy and
	// resolves the holder.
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

// TestUpdatePrefsSanitizesProbeInterval: the live preference path must
// clamp like the file-load path, so a stray value cannot disable usage
// detection for the session.
func TestUpdatePrefsSanitizesProbeInterval(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	if err := h.app.UpdatePrefs(config.Prefs{ProbeIntervalSeconds: 100000}); err != nil {
		t.Fatalf("update prefs: %v", err)
	}

	if got := h.app.Prefs().ProbeIntervalSeconds; got != config.MaxProbeIntervalSeconds {
		t.Fatalf("probe interval = %d, want clamped %d", got, config.MaxProbeIntervalSeconds)
	}
}

func TestPreviewingSuppressesProbe(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	probe := &probeScript{result: busyProbeErr()}
	activity := &fakeActivity{keys: []string{testKey}}

	h.app = h.newApp(func(o *Options) {
		o.ProbeBusy = probe.probe
		o.Activity = activity
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	// The appear publication already derives Previewing from the activity.
	h.awaitDeviceStatus(domain.StatusPreviewing, time.Second)

	enableActiveProbe(h)

	h.app.NudgeStatusMonitor()

	// Give the monitor a bounded window to (wrongly) probe; suppression
	// means no call may land.
	deadline := time.After(200 * time.Millisecond)

	for {
		select {
		case <-deadline:
			if probe.callCount() != 0 {
				t.Fatalf("probe ran %d times while streaming; want suppressed", probe.calls)
			}

			if dv := h.app.Devices(); dv[0].Status != domain.StatusPreviewing {
				t.Fatalf("status = %v, want Previewing", dv[0].Status)
			}

			return
		case <-time.After(50 * time.Millisecond):
			if probe.callCount() != 0 {
				t.Fatalf("probe ran while streaming; want suppressed")
			}
		}
	}
}

// TestProbeDisabledByDefault: probing ALL devices is opt-in (D019) and this
// app has no verified-combination policy — so with the preference off,
// nothing may probe, and nothing else may disprove sticky busy evidence:
// inability to prove usage is not proof of idleness. Recovery to Available
// requires the explicitly enabled probe or a successful operation against
// the lane.
func TestProbeDisabledByDefault(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	probe := &probeScript{result: busyProbeErr()}

	h.app = h.newApp(func(o *Options) {
		o.ProbeBusy = probe.probe
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.awaitDeviceStatus(domain.StatusAvailable, time.Second)

	// A configured probe never fires while the preference is off.
	h.app.NudgeStatusMonitor()

	if got := probe.callCount(); got != 0 {
		t.Fatalf("probe ran %d times while disabled, want 0", got)
	}

	if dv := h.app.Devices(); dv[0].Status != domain.StatusAvailable {
		t.Fatalf("status = %v while probe disabled, want Available", dv[0].Status)
	}

	// Operation evidence marks busy; monitor cycles must NOT clear it
	// while the probe stays disabled.
	h.app.noteBusy(testKey)
	h.awaitDeviceStatus(domain.StatusBusy, time.Second)

	h.app.NudgeStatusMonitor()

	if got := probe.callCount(); got != 0 {
		t.Fatalf("probe ran %d times while disabled, want 0", got)
	}

	if dv := h.app.Devices(); dv[0].Status != domain.StatusBusy {
		t.Fatalf("status = %v without disproving evidence, want Busy", dv[0].Status)
	}

	// Enabling the probe lets a free result disprove the evidence.
	enableActiveProbe(h)

	probe.set(nil)
	h.app.NudgeStatusMonitor()

	h.awaitDeviceStatus(domain.StatusAvailable, 2*time.Second)
}

// TestPossiblyInUsePassiveDetection: the passive /proc holder evidence is
// the out-of-the-box usage indication (D020) — no probe configured, no
// failed operation: an external process holding the node open shows the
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

// TestAutoProbeOnVerifiedCompatible: on an explicitly verified compatible
// combination the mutating probe runs AUTOMATICALLY (D020) — no opt-in
// needed — and EBUSY evidence upgrades the state to confirmed Busy while
// the holder detail stays diagnostic.
func TestAutoProbeOnVerifiedCompatible(t *testing.T) {
	h := newHarness(t, nil)

	probe := &probeScript{result: busyProbeErr()}
	holders := &holderScript{names: []string{"obs"}}

	h.app = h.newApp(func(o *Options) {
		o.ProbeBusy = probe.probe
		o.Holders = holders.holders
		allowAutoProbe(o)
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.app.NudgeStatusMonitor()

	dc := h.awaitDeviceStatus(domain.StatusBusy, 2*time.Second)

	if probe.callCount() == 0 {
		t.Fatal("automatic probe never ran on a verified compatible device")
	}

	if dc.Devices[0].Holder != "obs" {
		t.Fatalf("holder = %q, want obs", dc.Devices[0].Holder)
	}
}

// TestUnverifiedDeviceNeverAutoProbed: hardware outside the verified list
// (here: no policy configured — nothing is verified) must not undergo
// mutating probes automatically; its usage shows only through the passive
// Possibly-in-use evidence (D020).
func TestUnverifiedDeviceNeverAutoProbed(t *testing.T) {
	h := newHarness(t, nil)

	probe := &probeScript{result: busyProbeErr()}
	holders := &holderScript{names: []string{"obs"}}

	h.app = h.newApp(func(o *Options) {
		o.ProbeBusy = probe.probe
		o.Holders = holders.holders
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.app.NudgeStatusMonitor()

	dc := h.awaitDeviceStatus(domain.StatusPossibleUse, 2*time.Second)

	if got := probe.callCount(); got != 0 {
		t.Fatalf("probe ran %d times on unverified hardware, want 0", got)
	}

	if dc.Devices[0].Status == domain.StatusBusy {
		t.Fatal("unverified hardware must not be marked Busy without evidence")
	}
}

// TestAutoProbeOptOutDisablesAutomaticProbing: the user-accessible opt-out
// (config.Prefs.ProbeKnownCompatible = false) stops automatic probing even
// on verified compatible devices; passive evidence remains (D020).
func TestAutoProbeOptOutDisablesAutomaticProbing(t *testing.T) {
	h := newHarness(t, nil)

	probe := &probeScript{result: busyProbeErr()}
	holders := &holderScript{names: []string{"obs"}}

	h.app = h.newApp(func(o *Options) {
		o.ProbeBusy = probe.probe
		o.Holders = holders.holders
		allowAutoProbe(o)
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	prefs := h.app.Prefs()

	off := false
	prefs.ProbeKnownCompatible = &off

	if err := h.app.UpdatePrefs(prefs); err != nil {
		t.Fatal(err)
	}

	h.app.NudgeStatusMonitor()

	dc := h.awaitDeviceStatus(domain.StatusPossibleUse, 2*time.Second)

	if got := probe.callCount(); got != 0 {
		t.Fatalf("probe ran %d times after opt-out, want 0", got)
	}

	if dc.Devices[0].Holder != "obs" {
		t.Fatalf("holder = %q, want obs (passive evidence stands)", dc.Devices[0].Holder)
	}
}

// TestProbeFreeKeepsPossibleUse: a free probe result proves the format lane
// writable — it does NOT disprove that a process still holds the node open,
// so the uncertain Possibly-in-use state stands (D020) instead of claiming
// Available.
func TestProbeFreeKeepsPossibleUse(t *testing.T) {
	h := newHarness(t, nil)

	probe := &probeScript{} // probes free
	holders := &holderScript{names: []string{"obs"}}

	h.app = h.newApp(func(o *Options) {
		o.ProbeBusy = probe.probe
		o.Holders = holders.holders
		allowAutoProbe(o)
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.app.NudgeStatusMonitor()

	h.awaitDeviceStatus(domain.StatusPossibleUse, 2*time.Second)

	if dv := h.app.Devices(); dv[0].Status != domain.StatusPossibleUse {
		t.Fatalf("status = %v after a free probe with a holder, want PossiblyInUse", dv[0].Status)
	}
}

func TestProbeDisconnected(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	probe := &probeScript{
		result: fmt.Errorf("open /dev/video0: %w", domain.ErrDisconnected),
	}

	h.app = h.newApp(func(o *Options) {
		o.ProbeBusy = probe.probe
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.awaitDeviceStatus(domain.StatusAvailable, time.Second)

	enableActiveProbe(h)

	h.app.NudgeStatusMonitor()

	dc := h.awaitDeviceStatus(domain.StatusDisconnected, 2*time.Second)

	// The scanner still considers the device connected; only the probe has
	// seen the node vanish. Honest state until corroboration.
	if !dc.Devices[0].Connected {
		t.Fatal("Connected must stay true until the scanner corroborates")
	}
}

func TestStatusDerivationAndCandidates(t *testing.T) {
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

	delete(streaming, testKey)
	e.busy = true

	if got := statusOfLocked(e, streaming); got != domain.StatusBusy {
		t.Fatalf("busy entry = %v, want Busy", got)
	}

	// Passive holder evidence yields the explicitly uncertain state — and
	// confirmed Busy evidence still outranks it.
	e.holder = "obs"

	if got := statusOfLocked(e, streaming); got != domain.StatusBusy {
		t.Fatalf("busy entry with holder = %v, want Busy", got)
	}

	e.busy = false

	if got := statusOfLocked(e, streaming); got != domain.StatusPossibleUse {
		t.Fatalf("holder-only entry = %v, want PossiblyInUse", got)
	}

	e.holder = ""
	e.gone = true

	if got := statusOfLocked(e, streaming); got != domain.StatusDisconnected {
		t.Fatalf("gone entry = %v, want Disconnected", got)
	}

	e.gone = false
	e.busy = false
	e.connected = false

	if got := statusOfLocked(e, streaming); got != domain.StatusDisconnected {
		t.Fatalf("disconnected entry = %v, want Disconnected", got)
	}

	if got := statusOfLocked(nil, streaming); got != domain.StatusDisconnected {
		t.Fatalf("nil entry = %v, want Disconnected", got)
	}

	// Candidate gating: present + session + no txn + single-planar.
	if e.probeCandidate() {
		t.Fatal("disconnected entry must not be a candidate")
	}

	e.connected = true

	if !e.probeCandidate() {
		t.Fatal("present single-planar entry must be a candidate")
	}

	e.txns = 1

	if e.probeCandidate() {
		t.Fatal("in-transaction entry must not be a candidate")
	}

	e.txns = 0
	e.identity = domain.DeviceIdentity{
		Key: testKey,
		Endpoints: []domain.EndpointInfo{{
			Node: "/dev/video0", Index: 0, Role: domain.RoleCapture,
			CaptureCaps: domain.CaptureCaps{MPlane: true},
		}},
	}

	if e.probeCandidate() {
		t.Fatal("MPLANE-only entry must not be a candidate")
	}
}

func TestProbeIntervalOf(t *testing.T) {
	if got := probeIntervalOf(config.Prefs{}); got != DefaultProbeInterval {
		t.Fatalf("zero prefs interval = %v, want %v", got, DefaultProbeInterval)
	}

	if got := probeIntervalOf(config.Prefs{ProbeIntervalSeconds: 10}); got != 10*time.Second {
		t.Fatalf("10 s prefs interval = %v, want 10s", got)
	}
}
