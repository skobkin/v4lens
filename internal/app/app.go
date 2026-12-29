package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// DefaultScanInterval is the sysfs hotplug poll period for the MVP.
const DefaultScanInterval = 2 * time.Second

// DefaultStatusInterval is the status monitor's cycle period: how often the
// passive holder evidence is refreshed. It is a constant, not a preference —
// the monitor performs no device I/O, only a /proc scan.
const DefaultStatusInterval = 2 * time.Second

// DefaultNotifyCooldown is the per-device minimum spacing between allowed
// apply-issue notifications, so persistent failures cannot spam.
const DefaultNotifyCooldown = time.Minute

// StreamActivity reports which device keys V4Lens's preview pipelines
// occupy. Production: preview.Manager.
type StreamActivity interface {
	// StreamingKeys reports keys with a live own preview (or one suspended
	// for reconfiguration) — the set the app layer claims as Previewing.
	StreamingKeys() []string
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
	// AutomaticStreamOwner does so for applies nobody asked for, which must not
	// restart a failed preview (nil = StreamOwner).
	AutomaticStreamOwner profile.StreamOwner

	// Holders resolves the best-effort names of the external processes
	// that hold a capture node open (production: the /proc scan,
	// device.HolderNames). It is the sole input of the uncertain
	// Possibly-in-use state and the display detail of Busy (D019). Nil
	// disables the passive holder evidence.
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
	// pubMu serializes publishDevices end to end (derive + record + bus
	// publish) so two concurrent publishers cannot deliver an older view
	// set after a newer one. Lock order: pubMu, then the activity source,
	// then mu.
	pubMu sync.Mutex

	// refreshLocks holds one lock per device key (see refresh). Lock order:
	// a refresh lock, then the session, then mu, then the bus.
	refreshLocks map[string]*sync.Mutex
	// seq numbers control reads and writes (see WriteResult.Seq). One
	// counter for all sessions, so a reconnect never goes back.
	seq atomic.Uint64

	// prefsMu serializes preference changes from reading to storing them, so
	// that none is lost and the file ends with the latest. Lock order: prefsMu,
	// then mu.
	prefsMu sync.Mutex

	mu      sync.Mutex
	devices map[string]*devEntry
	// openFailed (by device key) and unclassified (from the scanner) are
	// the two sources of Inaccessible.
	openFailed       map[string]InaccessibleCamera
	unclassified     []InaccessibleCamera
	lastInaccessible []InaccessibleCamera
	notify           map[string]time.Time
	// current is the profile last applied or chosen, per device. It lives
	// here so that a window created later still learns of it.
	current map[string]string
	// picks, line and applying order applies and saves (see queue.go).
	picks    map[string]uint64
	line     map[string]chan struct{}
	applying map[string]int
	// applied holds the number each device's latest apply ended at.
	applied map[string]uint64
	stopCh  chan struct{}
	stopOne sync.Once
	wg      sync.WaitGroup
}

type devEntry struct {
	identity  domain.DeviceIdentity
	sess      *device.Session
	connected bool

	// busy is sticky evidence: one of V4Lens's own operations saw
	// domain.ErrBusy and no later operation of ours has disproven it.
	busy bool

	// holder is the best-effort holder process detail while busy and the
	// passive determinant of the uncertain Possibly-in-use state (D019).
	// Refreshed from the /proc scan every monitor cycle.
	holder string

	// readFailed holds the controls whose read failure was already logged.
	readFailed map[uint32]bool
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
		openFailed:     map[string]InaccessibleCamera{},
		refreshLocks:   map[string]*sync.Mutex{},
		notify:         map[string]time.Time{},
		current:        map[string]string{},
		picks:          map[string]uint64{},
		line:           map[string]chan struct{}{},
		applying:       map[string]int{},
		applied:        map[string]uint64{},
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

	return clonePrefs(a.prefs)
}

// clonePrefs copies the map, so that no two owners share it.
func clonePrefs(p config.Prefs) config.Prefs {
	p.Defaults = maps.Clone(p.Defaults)

	return p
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
			e.sess.Stop()
			_ = e.sess.Handle().Close()
		}

		e.sess = nil
		e.connected = false

		a.log.Debug("device session closed", "device", key)
	}
}

// appear opens an arriving device. A failed open is asked for again, as the
// same kind of event, so the startup or reconnect rule applies on success.
func (a *App) appear(ev device.DeviceEvent) bool {
	if a.deviceAppeared(ev.Identity) {
		return true
	}

	a.mu.Lock()
	_, failed := a.openFailed[ev.Identity.Key]
	a.mu.Unlock()

	if failed && a.scanner != nil {
		a.scanner.Retry(ev)
	}

	return false
}

// accessChanged takes over the scanner's list of cameras it may not open.
func (a *App) accessChanged() {
	if a.scanner == nil {
		return
	}

	var cameras []InaccessibleCamera

	for _, n := range a.scanner.Inaccessible() {
		cameras = append(cameras, inaccessibleCamera(n.Name, n.Node, n.Err))
	}

	a.mu.Lock()
	a.unclassified = cameras
	a.mu.Unlock()

	a.publishDevices(false)
}

func inaccessibleCamera(name, node string, err error) InaccessibleCamera {
	return InaccessibleCamera{
		Name:       name,
		Node:       node,
		Reason:     err.Error(),
		Permission: errors.Is(err, os.ErrPermission),
		Busy:       errors.Is(err, domain.ErrBusy),
	}
}

// Inaccessible returns the cameras found but not usable, ordered by node.
func (a *App) Inaccessible() []InaccessibleCamera {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.inaccessibleLocked()
}

func (a *App) inaccessibleLocked() []InaccessibleCamera {
	out := slices.Clone(a.unclassified)

	for _, c := range a.openFailed {
		out = append(out, c)
	}

	slices.SortFunc(out, func(x, y InaccessibleCamera) int { return strings.Compare(x.Node, y.Node) })

	return out
}

func (a *App) onScanEvent(ev device.DeviceEvent) {
	switch ev.Kind {
	case device.DeviceAccessChanged:
		a.accessChanged()

	case device.DeviceAddedInitial:
		if a.appear(ev) && a.Prefs().ApplyOnStart {
			a.applyDefaultProfile(ev.Identity.Key, "apply-on-start")
		}

	case device.DeviceReconnected:
		// Genuine reconnect: exactly one identity-matched default-profile
		// attempt, regardless of the apply-on-start preference.
		if a.appear(ev) {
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
		a.mu.Unlock()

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
		a.mu.Lock()
		_, repeated := a.openFailed[key]
		a.openFailed[key] = inaccessibleCamera(identity.DisplayName, ep.Node, err)
		a.mu.Unlock()

		if !repeated {
			a.log.Warn("backend open failed", "device", key, "node", ep.Node, "err", err)
		}

		a.publishDevices(false)

		return false
	}

	e := &devEntry{identity: identity, sess: device.NewSession(h, a.log), connected: true}

	a.mu.Lock()
	a.devices[key] = e
	delete(a.openFailed, key)
	a.mu.Unlock()

	a.log.Info("device connected", "device", key, "node", h.Node())

	a.publishDevices(false)
	a.refreshSnapshots(key)

	return true
}

func (a *App) deviceDisappeared(key string) {
	a.mu.Lock()

	e, ok := a.devices[key]

	delete(a.openFailed, key)

	if !ok || e.sess == nil {
		a.mu.Unlock()
		a.publishDevices(false) // it may only have been inaccessible

		return
	}

	// Stop first, so no further op starts on the handle being closed.
	e.sess.Stop()
	_ = e.sess.Handle().Close()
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
	a.pubMu.Lock()
	defer a.pubMu.Unlock()

	// Lock order: the streaming set must be fetched BEFORE a.mu — never
	// nest the activity source's mutex inside the app's.
	streaming := a.streamingSet()

	a.mu.Lock()

	views := make([]DeviceView, 0, len(a.devices))
	dirty := len(a.devices) != len(a.lastViews)

	inaccessible := a.inaccessibleLocked()
	if !slices.Equal(inaccessible, a.lastInaccessible) {
		a.lastInaccessible = inaccessible
		dirty = true
	}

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

		a.lastViews = last
	}

	sortViews(views)

	a.published = time.Now()
	a.mu.Unlock()

	a.bus.Publish(DevicesChanged{Devices: views, Inaccessible: inaccessible})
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

// streamingSet snapshots which device keys V4Lens itself currently streams
// (the Previewing claim; nil-safe). It MUST be called BEFORE taking a.mu
// (see Devices) — never nest the activity source's mutex inside the app's.
func (a *App) streamingSet() map[string]bool {
	set := map[string]bool{}

	if a.opts.Activity == nil {
		return set
	}

	for _, k := range a.opts.Activity.StreamingKeys() {
		set[k] = true
	}

	return set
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

	if changed {
		e.holder = "" // the monitor re-resolves the holder name
	}

	a.mu.Unlock()

	a.publishDevices(false)

	if changed {
		a.NudgeStatusMonitor()
	}
}

// noteFree records that one of our own operations succeeded against the
// capture lane (an applied S_FMT or an opened stream proves no external
// streamer was active) and clears stale busy evidence. This is the only way
// sticky Busy ends short of the device reappearing. The holder scan result
// is NOT cleared: a free lane does not disprove that a process still holds
// the node open, which keeps the uncertain Possibly-in-use state until the
// next monitor cycle re-derives it (D019).
func (a *App) noteFree(key string) {
	a.mu.Lock()
	e := a.devices[key]

	if e == nil {
		a.mu.Unlock()

		return
	}

	e.busy = false
	a.mu.Unlock()

	a.publishDevices(false)
}

// NudgeStatusMonitor requests an immediate status re-resolution (a stopped
// preview, fresh busy evidence). Non-blocking; safe before Start and after
// Stop.
func (a *App) NudgeStatusMonitor() {
	select {
	case a.nudge <- struct{}{}:
	default:
	}
}

// ApplyProfile applies one stored profile to its device in an exclusive
// mutation and publishes ApplyFinished.
func (a *App) ApplyProfile(key, name string) (profile.ApplyResult, error) {
	return a.BeginApply(key, name)()
}

func (a *App) applyInTurn(t applyTicket, key, name string) (profile.ApplyResult, error) {
	leave := sync.OnceFunc(t.leave)
	defer leave()

	t.wait()

	p, err := a.opts.Profiles.Load(key, name)
	if err != nil {
		return profile.ApplyResult{}, err
	}

	sess, err := a.sessionFor(key)
	if err != nil {
		return profile.ApplyResult{}, err
	}

	res := a.applier.Apply(context.Background(), sess, key, p, a.opts.StreamOwner)
	// The stored name can differ from the one the file is listed under.
	res.Profile = name

	a.noteCaptureOutcome(key, res.Capture)
	a.noteApplied(res, t.picks)
	a.noteApplyEnd(key)
	// Whoever hears of the outcome must not find the apply still running.
	leave()

	a.bus.Publish(ApplyFinished{Key: key, Result: res, Notify: a.issuesNotifiable(res)})
	a.refreshSnapshots(key)

	return res, nil
}

// applyDefaultProfile runs the one-shot default-profile application used by
// both startup (apply-on-start) and reconnects. The outcome is published as
// ApplyFinished, marked automatic.
func (a *App) applyDefaultProfile(key, cause string) {
	if a.Prefs().Defaults[key] == "" {
		a.log.Info("no default profile, skipping", "device", key, "cause", cause)

		return
	}

	t := a.reserveApply(key)

	leave := sync.OnceFunc(t.leave)
	defer leave()

	t.wait()

	sess, err := a.sessionFor(key)
	if err != nil {
		return
	}

	// Read in turn: a rename or delete ahead in the line changes it.
	name := a.Prefs().Defaults[key]
	if name == "" {
		leave()
		// Nothing to report, but the window waits to hear the apply is over.
		a.refreshSnapshots(key)

		return
	}

	p, err := a.opts.Profiles.Load(key, name)
	if err != nil {
		leave()

		a.log.Warn("default profile unreadable", "device", key, "profile", name, "err", err)
		a.publishAutomatic(unloadedResult(key, name, err))

		return
	}

	res := a.applier.Apply(context.Background(), sess, key, p, a.automaticOwner())
	res.Profile = a.ListedName(key, name)

	a.noteCaptureOutcome(key, res.Capture)
	a.noteApplied(res, t.picks)
	a.noteApplyEnd(key)
	leave()

	a.log.Log(context.Background(), levelFor(res), "default profile applied",
		"device", key, "profile", name, "cause", cause, "status", res.Status.String())

	a.publishAutomatic(res)
}

// automaticOwner is the stream owner for applies nobody asked for.
func (a *App) automaticOwner() profile.StreamOwner {
	if a.opts.AutomaticStreamOwner != nil {
		return a.opts.AutomaticStreamOwner
	}

	return a.opts.StreamOwner
}

// unloadedResult is the outcome of an apply whose profile could not be read.
func unloadedResult(key, name string, err error) profile.ApplyResult {
	reason := fmt.Sprintf("profile %q could not be read: %v", name, err)
	if errors.Is(err, os.ErrNotExist) {
		reason = fmt.Sprintf("profile %q no longer exists", name)
	}

	return profile.ApplyResult{
		Key:     key,
		Profile: name,
		Capture: profile.CaptureOutcome{Status: profile.StepFailed, Reason: reason},
		Status:  profile.StatusTotalFailure,
	}
}

// publishAutomatic publishes the outcome of an automatic apply and refreshes
// the device. It is always published, so the UI reflects what happened; only
// the notification is gated (no spam on flap loops).
func (a *App) publishAutomatic(res profile.ApplyResult) {
	notify := a.issuesNotifiable(res) && a.notifyAllowed(res.Key)

	a.bus.Publish(ApplyFinished{Key: res.Key, Result: res, Automatic: true, Notify: notify})
	a.refreshSnapshots(res.Key)
}

// CurrentProfile returns the profile last applied to or chosen for the
// device, "" when there is none.
func (a *App) CurrentProfile(key string) string {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.current[key]
}

// SetCurrentProfile records the profile chosen for the device ("" = none).
func (a *App) SetCurrentProfile(key, name string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.current[key] = name
	a.picks[key]++
}

// followCurrent moves the current profile from was to now after a rename or
// delete, unless another became current meanwhile. Unlike SetCurrentProfile
// this is no pick: what was asked for before still becomes current.
func (a *App) followCurrent(key, was, now string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.current[key] == was {
		a.current[key] = now
	}
}

// noteApplied records an apply that reached the device, unless a profile was
// chosen since the apply was asked for.
func (a *App) noteApplied(res profile.ApplyResult, picks uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if res.Status != profile.StatusTotalFailure && a.picks[res.Key] == picks {
		a.current[res.Key] = res.Profile
	}
}

// issuesNotifiable reports whether the user wants to hear about res.
func (a *App) issuesNotifiable(res profile.ApplyResult) bool {
	return res.Status != profile.StatusFull && a.Prefs().NotifyApplyIssues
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
//
// unread names what could not be read: controls, and UnreadCaptureFormat.
// Each keeps its value from the existing profile of this name, if there is
// one. Save fails when the device is gone or none of the controls can be
// read.
func (a *App) SaveProfile(key, name string) (unread []string, err error) {
	run, _ := a.BeginSave(key, name)

	return run()
}

func (a *App) saveEffective(key, name string) (unread []string, err error) {
	sess, identity, err := a.entryFor(key)
	if err != nil {
		return nil, err
	}

	ctx := context.Background()

	var (
		// The interval rides along only when the device actually reports
		// one (no timeperframe capability -> it is nil).
		capture *domain.CaptureConfig
		ids     []uint32
		values  []domain.ControlValue
		failed  []uint32
		keep    = map[uint32]string{}

		formatErr error
	)

	err = sess.Do(ctx, func(h device.Handle) error {
		cfg, err := h.ActiveCaptureConfig(ctx)

		switch {
		case err == nil:
			capture = &cfg
		case deviceGone(err):
			return err
		default:
			formatErr = err
		}

		descs, err := h.EnumerateControls(ctx)
		if err != nil {
			return err
		}

		for _, d := range descs {
			if d.Persistable() {
				ids = append(ids, d.ID)
				keep[d.ID] = d.Name
			}
		}

		values, failed, err = a.readEach(ctx, h, key, ids)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read effective state: %w", err)
	}

	if len(ids) > 0 && len(values) == 0 {
		return nil, errors.New("read effective state: no control could be read")
	}

	// An unplug during the reads must not overwrite a good profile.
	if current, err := a.sessionFor(key); err != nil || current != sess {
		return nil, fmt.Errorf("%w: %s", domain.ErrDisconnected, key)
	}

	settings := make([]profile.ControlSetting, 0, len(ids))

	for _, v := range values {
		settings = append(settings, profile.ControlSetting{ID: v.ID, Name: keep[v.ID], Value: v})
	}

	var previous *profile.Profile
	if formatErr != nil || len(failed) > 0 {
		previous = a.previousProfile(key, name)
	}

	if formatErr != nil {
		if previous != nil {
			capture = previous.Capture
		}

		// A device that cannot report a format is not worth mentioning.
		if !errors.Is(formatErr, domain.ErrUnsupported) {
			a.log.Warn("capture format unreadable", "device", key, "err", formatErr)
			unread = append(unread, UnreadCaptureFormat)
		}
	}

	if len(failed) > 0 {
		settings = append(settings, settingsOf(previous, failed)...)
		order := func(s profile.ControlSetting) int { return slices.Index(ids, s.ID) }
		slices.SortFunc(settings, func(x, y profile.ControlSetting) int { return order(x) - order(y) })

		for _, id := range failed {
			unread = append(unread, keep[id])
		}
	}

	p := &profile.Profile{
		Name:     name,
		Match:    matchOf(identity),
		Capture:  capture,
		Controls: settings,
	}

	// Asked before writing: the write replaces the stored name that an old
	// spelling of the default is matched against.
	wasDefault := a.isDefault(key, name)

	if err := a.opts.Profiles.Save(key, p); err != nil {
		return nil, err
	}

	if wasDefault && a.DefaultProfile(key) != name {
		if err := a.SetDefaultProfile(key, name); err != nil {
			return unread, err
		}
	}

	a.log.Info("profile saved", "device", key, "profile", name)

	return unread, nil
}

// previousProfile returns the stored profile of this name, nil when there is
// none that can be read.
func (a *App) previousProfile(key, name string) *profile.Profile {
	old, err := a.opts.Profiles.Load(key, name)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			a.log.Warn("previous profile unreadable", "device", key, "profile", name, "err", err)
		}

		return nil
	}

	return old
}

// settingsOf returns what p, which may be nil, holds for the given controls.
func settingsOf(p *profile.Profile, ids []uint32) []profile.ControlSetting {
	if p == nil {
		return nil
	}

	var out []profile.ControlSetting

	for _, s := range p.Controls {
		if slices.Contains(ids, s.ID) {
			out = append(out, s)
		}
	}

	return out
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
	return a.ChangePrefs(func(prefs *config.Prefs) {
		if prefs.Defaults == nil {
			prefs.Defaults = map[string]string{}
		}

		if name == "" {
			delete(prefs.Defaults, key)
		} else {
			prefs.Defaults[key] = name
		}
	})
}

// UpdatePrefs replaces the preferences and persists them.
func (a *App) UpdatePrefs(prefs config.Prefs) error {
	return a.ChangePrefs(func(p *config.Prefs) { *p = clonePrefs(prefs) })
}

// ChangePrefs edits the preferences and persists them. Changes made at the
// same time from several goroutines are applied one after the other.
func (a *App) ChangePrefs(change func(prefs *config.Prefs)) error {
	a.prefsMu.Lock()
	defer a.prefsMu.Unlock()

	prefs := a.Prefs()
	change(&prefs)

	a.mu.Lock()
	a.prefs = clonePrefs(prefs)
	a.mu.Unlock()

	if err := a.opts.Config.Save(prefs); err != nil {
		return err
	}

	a.bus.Publish(PrefsChanged{Prefs: prefs})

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
