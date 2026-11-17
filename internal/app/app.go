package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// DefaultScanInterval is the sysfs hotplug poll period for the MVP.
const DefaultScanInterval = 2 * time.Second

// DefaultProbeInterval is the device usage probe period used when the
// preference is unset. Derived from the config default so the two cannot
// drift.
const DefaultProbeInterval = config.DefaultProbeIntervalSeconds * time.Second

// DefaultNotifyCooldown is the per-device minimum spacing between repeated
// apply-issue publications, so persistent failures cannot spam.
const DefaultNotifyCooldown = time.Minute

// StreamActivity reports which device keys V4Lens's preview pipelines
// occupy. Production: preview.Manager.
type StreamActivity interface {
	// StreamingKeys reports keys with a live own preview (or one suspended
	// for reconfiguration) — the set the app layer claims as Previewing.
	StreamingKeys() []string

	// HeldKeys reports keys whose pipeline still holds the capture lane:
	// live or suspended previews, mid-run failures that keep the stream fd,
	// and pipelines currently being torn down. Start-time failures (no
	// decoder, failed open) hold nothing and must NOT be reported — probe
	// suppression for them would hide a real external owner forever. The
	// status monitor suppresses node probing for these keys — a probe
	// would EBUSY against our own stream.
	HeldKeys() []string
}

// Options builds the App.
type Options struct {
	Config   *config.Store
	Profiles *profile.Store
	Log      *slog.Logger

	// OpenBackend creates the device handle for a discovered identity.
	// Production opens the capture endpoint node; tests inject fakes.
	OpenBackend func(identity domain.DeviceIdentity) (device.Handle, error)

	// Roots optionally enables the sysfs hotplug scanner (zero Roots or
	// nil Classify leaves hotplug off — tests drive lifecycle directly).
	Roots        device.Roots
	ScanInterval time.Duration

	// StreamOwner coordinates applies with our own preview (nil until the
	// preview integration exists).
	StreamOwner profile.StreamOwner

	// ProbeBusy runs the ACTIVE usage probe for one device node (D019;
	// production: the v4l G_FMT→S_FMT probe — a MUTATING ioctl pair).
	// It only runs when the probe policy allows it: the probe-all
	// preference (config.Prefs.ProbeActive) is enabled, or the device
	// matches an explicitly verified compatible combination while
	// config.Prefs.AutoProbeCompatible is unset (D020). Nil disables node
	// probing entirely.
	ProbeBusy func(node string) error

	// AutoProbeCompatible is the verified-combination policy for the
	// automatic probe (D020): production is v4l.ProbeAutoCompatible
	// (uvcvideo + AVerMedia PW513, D013/D014 — never generalized). It
	// receives the QUERYCAP driver and card from the device's
	// ChipInfoProvider. Nil (or a false result) means the device is never
	// probed automatically; passive indications still apply.
	AutoProbeCompatible func(driver, card string) bool

	// Lane serializes the probe against V4Lens's own mutating capture-lane
	// sequences per device: production wraps the device handle with
	// GateHandle using the SAME per-device gate from this set, so the
	// probe's format write-back can never interleave with that device's
	// stream setup or detached capture transaction. Different devices use
	// different gates and never block one another. Nil (tests) runs the
	// probe ungated.
	Lane *GateSet

	// Holders resolves diagnostic holder process names for a busy node
	// (production: the /proc scan). Nil disables the detail.
	Holders func(node string) []string

	// Activity reports our own streaming keys (production: preview
	// manager). Nil means V4Lens never streams.
	Activity StreamActivity
}

// App is the application orchestrator.
type App struct {
	opts    Options
	log     *slog.Logger
	bus     *Bus
	prefs   config.Prefs
	applier *profile.Applier
	scanner *device.Scanner

	notifyCooldown time.Duration

	// nudge wakes the status monitor for an immediate re-resolution.
	nudge chan struct{}

	// lastViews is the most recently PUBLISHED view per device key. Every
	// publisher diffs against it (not against an intra-cycle snapshot), so
	// transitions that complete between monitor cycles are still published.
	lastViews map[string]DeviceView
	// published is when a DevicesChanged last went out on the bus; the
	// monitor heartbeat uses it to heal a dropped publication.
	published time.Time

	mu      sync.Mutex
	devices map[string]*devEntry
	notify  map[string]time.Time
	stopCh  chan struct{}
	stopOne sync.Once
	wg      sync.WaitGroup
}

type devEntry struct {
	identity  domain.DeviceIdentity
	sess      *device.Session
	connected bool

	// busy is sticky evidence: an operation or the probe saw
	// domain.ErrBusy and nothing has disproven it yet.
	busy bool

	// holder is the best-effort holder process detail while busy and the
	// passive determinant of the uncertain Possibly-in-use state (D020).
	// Refreshed from the /proc scan every monitor cycle.
	holder string

	// driver and card are the capture endpoint's QUERYCAP strings, read
	// once at appearance via device.ChipInfoProvider. Inputs to the
	// verified-compatibility probe policy (D020), never identity. Both
	// empty when the backend cannot surface QUERYCAP.
	driver string
	card   string

	// txns counts in-flight capture transactions (profile applies, format
	// applies) — probes skip these devices.
	txns int

	// gone is set when the probe saw the node vanish (ENOENT/ENODEV);
	// Disconnected until the scanner corroborates or the node returns.
	gone bool
}

// New builds the App, loading preferences (falling back to defaults with a
// warning when the config file is malformed).
func New(opts Options) (*App, error) {
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}

	if opts.Config == nil {
		return nil, errors.New("app: config store is required")
	}

	if opts.Profiles == nil {
		return nil, errors.New("app: profile store is required")
	}

	if opts.OpenBackend == nil {
		return nil, errors.New("app: backend opener is required")
	}

	prefs, err := opts.Config.Load()
	if err != nil {
		opts.Log.Warn("config malformed, using defaults", "err", err)
		prefs = config.Default()
	}

	if opts.ScanInterval <= 0 {
		opts.ScanInterval = DefaultScanInterval
	}

	return &App{
		opts:           opts,
		log:            opts.Log,
		bus:            NewBus(),
		prefs:          prefs,
		applier:        profile.NewApplier(opts.Log),
		devices:        map[string]*devEntry{},
		notify:         map[string]time.Time{},
		notifyCooldown: DefaultNotifyCooldown,
		nudge:          make(chan struct{}, 1),
		lastViews:      map[string]DeviceView{},
		stopCh:         make(chan struct{}),
	}, nil
}

// Bus exposes the typed event bus.
func (a *App) Bus() *Bus {
	return a.bus
}

// Prefs returns the current preferences snapshot.
func (a *App) Prefs() config.Prefs {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.prefs
}

// Start launches the status monitor and hotplug scanning (when Roots are
// configured). Initial discovery devices receive apply-on-start; reconnects
// receive exactly one default-profile application per reappearance.
func (a *App) Start() {
	a.startMonitor()

	if a.opts.Roots.Classify == nil || a.opts.Roots.SysClassV4L == "" {
		a.log.Debug("hotplug scanning disabled (no roots configured)")

		return
	}

	a.scanner = device.NewScanner(a.opts.Roots, a.log, a.opts.ScanInterval)
	events := a.scanner.Events()
	a.scanner.Start()

	a.wg.Add(1)

	go func() {
		defer a.wg.Done()

		for {
			select {
			case ev, ok := <-events:
				if !ok {
					return
				}

				a.onScanEvent(ev)
			case <-a.stopCh:

				return
			}
		}
	}()
}

// Stop shuts the app down: scanner, all device sessions and handles.
func (a *App) Stop() {
	a.stopOne.Do(func() {
		close(a.stopCh)
	})

	a.wg.Wait()

	if a.scanner != nil {
		a.scanner.Stop()
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	for key, e := range a.devices {
		if e.sess != nil {
			_ = e.sess.Handle().Close()
			e.sess.Stop()
		}

		e.sess = nil
		e.connected = false

		a.log.Debug("device session closed", "device", key)
	}
}

func (a *App) onScanEvent(ev device.DeviceEvent) {
	switch ev.Kind {
	case device.DeviceAddedInitial:
		if a.deviceAppeared(ev.Identity) && a.Prefs().ApplyOnStart {
			a.applyDefaultProfile(ev.Identity.Key, "apply-on-start")
		}

	case device.DeviceReconnected:
		// Genuine reconnect: exactly one identity-matched default-profile
		// attempt, regardless of the apply-on-start preference.
		if a.deviceAppeared(ev.Identity) {
			a.applyDefaultProfile(ev.Identity.Key, "reconnect")
		}

	case device.DeviceRemoved:
		a.deviceDisappeared(ev.Identity.Key)
	}
}

// deviceAppeared opens a session for a present device. It is a no-op when
// the device already has an open session. Returns false when the device
// could not be opened.
func (a *App) deviceAppeared(identity domain.DeviceIdentity) bool {
	key := identity.Key

	a.mu.Lock()

	if e, ok := a.devices[key]; ok && e.sess != nil {
		// Already up: the scanner re-corroborated a present device, so
		// probe-only vanish evidence ends here (D018 — Disconnected until
		// the scanner corroborates).
		corroborated := e.gone
		e.gone = false

		a.mu.Unlock()

		if corroborated {
			a.publishDevices(false)
		}

		return true // already up
	}

	a.mu.Unlock()

	ep := identity.CaptureEndpoint()
	if ep == nil {
		a.log.Warn("device has no capture endpoint, ignoring", "device", key)

		return false
	}

	h, err := a.opts.OpenBackend(identity)
	if err != nil {
		a.log.Warn("backend open failed", "device", key, "node", ep.Node, "err", err)

		return false
	}

	e := &devEntry{identity: identity, sess: device.NewSession(h, a.log), connected: true}

	// QUERYCAP driver/card for the verified-compatibility probe policy
	// (D020). Non-mutating and safe on a busy node; failure (or a backend
	// without the capability) leaves both empty, i.e. never auto-probed.
	if ci, ok := h.(device.ChipInfoProvider); ok {
		if drv, card, err := ci.ChipInfo(context.Background()); err != nil {
			a.log.Debug("chip info unavailable", "device", key, "err", err)
		} else {
			e.driver, e.card = drv, card
		}
	}

	a.mu.Lock()
	a.devices[key] = e
	a.mu.Unlock()

	a.log.Info("device connected", "device", key, "node", h.Node())

	a.publishDevices(false)
	a.refreshSnapshots(key)

	return true
}

func (a *App) deviceDisappeared(key string) {
	a.mu.Lock()

	e, ok := a.devices[key]

	if !ok || e.sess == nil {
		a.mu.Unlock()

		return
	}

	_ = e.sess.Handle().Close()
	e.sess.Stop()
	e.sess = nil
	e.connected = false
	a.mu.Unlock()

	a.log.Info("device disconnected", "device", key)

	a.publishDevices(false)
}

// publishDevices derives the current device views and publishes
// DevicesChanged only when the published view set actually differs from
// the last one (status, holder detail or connectedness per key), unless
// force is set (the monitor heartbeat heals an event dropped by subscriber
// backlog). All DevicesChanged publishers go through here, so a transition
// that completes between two monitor cycles is still published by the
// cycle that first observes it.
func (a *App) publishDevices(force bool) {
	// Lock order: the streaming set must be fetched BEFORE a.mu — never
	// nest the activity source's mutex inside the app's.
	streaming := a.streamingSet()

	a.mu.Lock()

	views := make([]DeviceView, 0, len(a.devices))
	dirty := len(a.devices) != len(a.lastViews)

	for _, e := range a.devices {
		v := deviceViewOf(e, streaming)
		views = append(views, v)

		if old, ok := a.lastViews[v.Identity.Key]; !ok ||
			old.Status != v.Status || old.Connected != v.Connected || old.Holder != v.Holder {
			dirty = true

			if old.Status != v.Status {
				a.log.Info("device state changed", "device", v.Identity.Key, "status", v.Status.String())
			}
		}
	}

	if !dirty && !force {
		a.mu.Unlock()

		return
	}

	if dirty {
		last := make(map[string]DeviceView, len(views))

		for _, v := range views {
			last[v.Identity.Key] = v
		}

		sortViews(views)
		a.lastViews = last
	}

	a.published = time.Now()
	a.mu.Unlock()

	a.bus.Publish(DevicesChanged{Devices: views})
}

// lastPublished reports when a DevicesChanged last went out on the bus.
func (a *App) lastPublished() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.published
}

// Devices returns the current device views (identity + state).
func (a *App) Devices() []DeviceView {
	// Lock order: the streaming set must be fetched BEFORE a.mu — never
	// nest the activity source's mutex inside the app's.
	streaming := a.streamingSet()

	a.mu.Lock()
	defer a.mu.Unlock()

	out := make([]DeviceView, 0, len(a.devices))

	for _, e := range a.devices {
		out = append(out, deviceViewOf(e, streaming))
	}

	sortViews(out)

	return out
}

// deviceViewOf builds one published view from a locked entry.
func deviceViewOf(e *devEntry, streaming map[string]bool) DeviceView {
	return DeviceView{
		Identity:  e.identity,
		Status:    statusOfLocked(e, streaming),
		Connected: e.connected,
		Holder:    e.holder,
	}
}

// activityKeys snapshots one key set from the activity source (nil-safe).
// Both callers MUST be invoked BEFORE taking a.mu (see Devices) — never
// nest the activity source's mutex inside the app's.
func (a *App) activityKeys(fetch func(StreamActivity) []string) map[string]bool {
	set := map[string]bool{}

	if a.opts.Activity == nil {
		return set
	}

	for _, k := range fetch(a.opts.Activity) {
		set[k] = true
	}

	return set
}

// streamingSet snapshots which device keys V4Lens itself currently streams
// (the Previewing claim).
func (a *App) streamingSet() map[string]bool {
	return a.activityKeys(StreamActivity.StreamingKeys)
}

// heldSet snapshots which device keys V4Lens's pipelines still hold the
// capture lane for (probe suppression).
func (a *App) heldSet() map[string]bool {
	return a.activityKeys(StreamActivity.HeldKeys)
}

// sortViews orders device views deterministically by stable device key, so
// repeated publications never reshuffle the UI lists.
func sortViews(views []DeviceView) {
	sort.Slice(views, func(i, j int) bool {
		return views[i].Identity.Key < views[j].Identity.Key
	})
}

// noteBusy records EBUSY evidence for one device and republishes the
// device list (operation results are the Busy authority, ARCHITECTURE §9).
// The holder detail is re-resolved by the status monitor, which is nudged
// when the evidence changed.
func (a *App) noteBusy(key string) {
	a.mu.Lock()
	e := a.devices[key]

	if e == nil {
		a.mu.Unlock()

		return
	}

	changed := !e.busy
	e.busy = true
	e.gone = false

	if changed {
		e.holder = "" // the monitor re-resolves the holder name
	}

	a.mu.Unlock()

	a.publishDevices(false)

	if changed {
		a.NudgeStatusMonitor()
	}
}

// noteFree records that an operation succeeded against the capture lane
// (an applied S_FMT proves no external streamer was active) and clears
// stale busy/gone evidence. The holder scan result is NOT cleared: a free
// lane does not disprove that a process still holds the node open, which
// keeps the uncertain Possibly-in-use state until the next monitor cycle
// re-derives it (D020).
func (a *App) noteFree(key string) {
	a.mu.Lock()
	e := a.devices[key]

	if e == nil {
		a.mu.Unlock()

		return
	}

	e.busy = false
	e.gone = false
	a.mu.Unlock()

	a.publishDevices(false)
}

// txnBegin marks a capture transaction in flight on one device (probes are
// suppressed for its duration).
func (a *App) txnBegin(key string) {
	a.mu.Lock()

	if e := a.devices[key]; e != nil {
		e.txns++
	}

	a.mu.Unlock()
}

// txnEnd closes a capture transaction and nudges the monitor so the fresh
// state is probed promptly.
func (a *App) txnEnd(key string) {
	a.mu.Lock()

	if e := a.devices[key]; e != nil && e.txns > 0 {
		e.txns--
	}

	a.mu.Unlock()

	a.NudgeStatusMonitor()
}

// NudgeStatusMonitor requests an immediate status re-resolution (preview
// lifecycle changes, finished transactions). Non-blocking; safe before
// Start and after Stop.
func (a *App) NudgeStatusMonitor() {
	select {
	case a.nudge <- struct{}{}:
	default:
	}
}

// refreshSnapshots publishes the control and format snapshots for one
// device through the session (short ops).
func (a *App) refreshSnapshots(key string) {
	a.mu.Lock()
	e := a.devices[key]
	a.mu.Unlock()

	if e == nil || e.sess == nil {
		return
	}

	ctx := context.Background()

	var descs []domain.ControlDescriptor
	var values map[uint32]domain.ControlValue
	var inputs []domain.InputInfo
	var formats []domain.FormatDesc
	var active domain.CaptureConfig

	err := e.sess.Do(ctx, func(h device.Handle) error {
		ds, err := h.EnumerateControls(ctx)
		if err != nil {
			return err
		}

		descs = ds
		values = map[uint32]domain.ControlValue{}

		ids := make([]uint32, 0, len(ds))

		for _, d := range ds {
			if d.Editable() {
				ids = append(ids, d.ID)
			}
		}

		vs, err := h.ReadControls(ctx, ids)
		if err != nil {
			return err
		}

		for _, v := range vs {
			values[v.ID] = v
		}

		if inputs, err = h.ListInputs(ctx); err != nil {
			return err
		}

		if formats, err = h.FormatSizes(ctx); err != nil {
			return err
		}

		active, err = h.ActiveCaptureConfig(ctx)

		return err
	})
	if err != nil {
		a.log.Warn("snapshot failed", "device", key, "err", err)

		return
	}

	a.bus.Publish(ControlsSnapshot{Key: key, Descriptors: descs, Values: values})
	a.bus.Publish(FormatSnapshot{Key: key, Inputs: inputs, Formats: formats, Active: active})
}

// ApplyProfile applies one stored profile to its device in an exclusive
// mutation and publishes ApplyFinished.
func (a *App) ApplyProfile(key, name string) (profile.ApplyResult, error) {
	p, err := a.opts.Profiles.Load(key, name)
	if err != nil {
		return profile.ApplyResult{}, err
	}

	a.mu.Lock()
	e := a.devices[key]
	a.mu.Unlock()

	if e == nil || e.sess == nil {
		return profile.ApplyResult{}, fmt.Errorf("%w: %s", domain.ErrDisconnected, key)
	}

	a.txnBegin(key)

	res := a.applier.Apply(context.Background(), e.sess, key, p, a.opts.StreamOwner)

	a.txnEnd(key)
	a.noteCaptureOutcome(key, res.Capture)

	a.bus.Publish(ApplyFinished{Key: key, Result: res})
	a.refreshSnapshots(key)

	return res, nil
}

// applyDefaultProfile runs the one-shot default-profile application used by
// both startup (apply-on-start) and reconnects. Failures surface through
// ApplyFinished gated by the notification preference and the per-key
// cooldown.
func (a *App) applyDefaultProfile(key, cause string) {
	name, ok := a.Prefs().Defaults[key]
	if !ok || name == "" {
		a.log.Info("no default profile, skipping", "device", key, "cause", cause)

		return
	}

	a.mu.Lock()
	e := a.devices[key]
	a.mu.Unlock()

	if e == nil || e.sess == nil {
		return
	}

	p, err := a.opts.Profiles.Load(key, name)
	if err != nil {
		a.log.Warn("default profile unreadable", "device", key, "profile", name, "err", err)

		return
	}

	a.txnBegin(key)

	res := a.applier.Apply(context.Background(), e.sess, key, p, a.opts.StreamOwner)

	a.txnEnd(key)
	a.noteCaptureOutcome(key, res.Capture)

	a.log.Log(context.Background(), levelFor(res), "default profile applied",
		"device", key, "profile", name, "cause", cause, "status", res.Status.String())

	if res.Status == profile.StatusFull {
		a.bus.Publish(ApplyFinished{Key: key, Result: res})
		a.refreshSnapshots(key)

		return
	}

	// Issues: publish through the notification path only when enabled and
	// outside the cooldown; otherwise log only (no spam on flap loops).
	if !a.Prefs().NotifyApplyIssues || !a.notifyAllowed(key) {
		return
	}

	a.bus.Publish(ApplyFinished{Key: key, Result: res})
	a.refreshSnapshots(key)
}

func (a *App) notifyAllowed(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	now := time.Now()

	if last, ok := a.notify[key]; ok && now.Sub(last) < a.notifyCooldown {
		return false
	}

	a.notify[key] = now

	return true
}

// SaveProfile captures the device's EFFECTIVE state into a profile
// (UI_UX_SPEC: Save stores read-back state, never unconfirmed intent).
// Only the profile-managed control set is persisted.
func (a *App) SaveProfile(key, name string) error {
	a.mu.Lock()
	e := a.devices[key]
	a.mu.Unlock()

	if e == nil || e.sess == nil {
		return fmt.Errorf("%w: %s", domain.ErrDisconnected, key)
	}

	ctx := context.Background()

	var (
		active   domain.CaptureConfig
		settings []profile.ControlSetting
	)

	err := e.sess.Do(ctx, func(h device.Handle) error {
		cfg, err := h.ActiveCaptureConfig(ctx)
		if err != nil {
			return err
		}

		active = cfg

		descs, err := h.EnumerateControls(ctx)
		if err != nil {
			return err
		}

		var ids []uint32
		keep := map[uint32]string{}

		for _, d := range descs {
			if d.Persistable() {
				ids = append(ids, d.ID)
				keep[d.ID] = d.Name
			}
		}

		values, err := h.ReadControls(ctx, ids)
		if err != nil {
			return err
		}

		settings = make([]profile.ControlSetting, 0, len(values))

		for _, v := range values {
			settings = append(settings, profile.ControlSetting{ID: v.ID, Name: keep[v.ID], Value: v})
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("read effective state: %w", err)
	}

	// The interval rides along only when the device actually reports one
	// (no timeperframe capability -> ActiveCaptureConfig returns nil).
	capture := active

	p := &profile.Profile{
		Name:     name,
		Match:    matchOf(e.identity),
		Capture:  &capture,
		Controls: settings,
	}

	if err := a.opts.Profiles.Save(key, p); err != nil {
		return err
	}

	a.log.Info("profile saved", "device", key, "profile", name)

	return nil
}

// Profiles lists stored profile names for one device.
func (a *App) Profiles(key string) ([]string, error) {
	return a.opts.Profiles.List(key)
}

// DefaultProfile returns the device's default profile name ("" = none).
func (a *App) DefaultProfile(key string) string {
	return a.Prefs().Defaults[key]
}

// SetDefaultProfile sets (or clears with "") the device default and
// persists the preference.
func (a *App) SetDefaultProfile(key, name string) error {
	a.mu.Lock()

	if a.prefs.Defaults == nil {
		a.prefs.Defaults = map[string]string{}
	}

	if name == "" {
		delete(a.prefs.Defaults, key)
	} else {
		a.prefs.Defaults[key] = name
	}

	prefs := a.prefs
	a.mu.Unlock()

	if err := a.opts.Config.Save(prefs); err != nil {
		return err
	}

	a.bus.Publish(PrefsChanged{Prefs: prefs})

	return nil
}

// UpdatePrefs replaces the preferences and persists them.
func (a *App) UpdatePrefs(prefs config.Prefs) error {
	prefs = prefs.Sanitized()

	a.mu.Lock()
	a.prefs = prefs
	a.mu.Unlock()

	if err := a.opts.Config.Save(prefs); err != nil {
		return err
	}

	a.bus.Publish(PrefsChanged{Prefs: prefs})

	// The monitor rebuilds its timer only when a cycle fires; nudge so a
	// changed probe interval (e.g. 300 s → 1 s) applies without waiting out
	// the old period.
	a.NudgeStatusMonitor()

	return nil
}

func matchOf(id domain.DeviceIdentity) profile.Match {
	return profile.Match{
		Key:         id.Key,
		DisplayName: id.DisplayName,
		Serial:      id.Serial,
		USBVendor:   id.USBVendor,
		USBProduct:  id.USBProduct,
		ByID:        id.ByID,
		ByPath:      id.ByPath,
		Fingerprint: id.Fingerprint,
	}
}

func levelFor(res profile.ApplyResult) slog.Level {
	switch res.Status {
	case profile.StatusFull:

		return slog.LevelInfo
	case profile.StatusPartial:

		return slog.LevelWarn
	default:

		return slog.LevelError
	}
}
