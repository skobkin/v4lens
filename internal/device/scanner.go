package device

import (
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// DeviceEventKind distinguishes how a device appeared in the scanner.
type DeviceEventKind int8

const (
	// DeviceAddedInitial marks a device present on the FIRST scan — initial
	// discovery, never a reconnect (it does not receive a reconnect
	// application on top of startup's Apply-profile-on-start).
	DeviceAddedInitial DeviceEventKind = iota

	// DeviceReconnected marks a device previously observed connected, later
	// disconnected, and present again in the current process — the genuine
	// reconnect case (one-shot default-profile application).
	DeviceReconnected

	// DeviceRemoved marks a previously present device as gone.
	DeviceRemoved

	// DeviceAccessChanged says the set returned by Scanner.Inaccessible
	// changed; it carries no identity.
	DeviceAccessChanged
)

// DeviceEvent announces one identity transition.
type DeviceEvent struct {
	Kind     DeviceEventKind
	Identity domain.DeviceIdentity

	// appearance numbers the arrivals of one device, so that Retry can tell
	// a stale event from the current one.
	appearance int
}

// Scanner polls sysfs-first discovery on a fixed interval, diffs the result
// against the known set and emits lifecycle events. Reconnect semantics
// (ARCHITECTURE + plan): only connected→disconnected→connected inside the
// current process is a reconnect; first-scan presence is initial discovery.
type Scanner struct {
	roots    Roots
	interval time.Duration
	log      *slog.Logger

	events chan DeviceEvent
	trig   chan struct{}
	stop   chan struct{}

	mu       sync.Mutex
	known    map[string]bool
	everSeen map[string]bool
	arrivals map[string]int
	// retry holds the events to emit again for devices still present.
	retry        map[string]DeviceEventKind
	inaccessible []InaccessibleNode

	// problems are those of the last scan, so each is logged once; only the
	// scan goroutine touches it.
	problems map[string]bool

	stopOnce sync.Once
	wg       sync.WaitGroup
}

// NewScanner builds a scanner; interval <= 0 means the documented 2s poll.
func NewScanner(roots Roots, log *slog.Logger, interval time.Duration) *Scanner {
	if interval <= 0 {
		interval = 2 * time.Second
	}

	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	return &Scanner{
		roots:    roots,
		interval: interval,
		log:      log,
		events:   make(chan DeviceEvent, 32),
		trig:     make(chan struct{}, 1),
		stop:     make(chan struct{}),
		known:    map[string]bool{},
		everSeen: map[string]bool{},
		arrivals: map[string]int{},
		retry:    map[string]DeviceEventKind{},
	}
}

// Events returns the lifecycle event stream.
func (sc *Scanner) Events() <-chan DeviceEvent {
	return sc.events
}

// Retry asks for ev, the arrival of a device that could not be used, to be
// emitted again with the same kind on the next scan that still finds it.
func (sc *Scanner) Retry(ev DeviceEvent) {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	key := ev.Identity.Key
	if sc.known[key] && sc.arrivals[key] == ev.appearance {
		sc.retry[key] = ev.Kind
	}
}

// Inaccessible lists the cameras the last scan was not allowed to open.
func (sc *Scanner) Inaccessible() []InaccessibleNode {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	return slices.Clone(sc.inaccessible)
}

// Start begins polling; the first scan runs immediately.
func (sc *Scanner) Start() {
	sc.wg.Add(1)

	go sc.loop()
}

// Stop ends polling and waits for the goroutine. Idempotent: shutdown
// paths may run twice (explicit quit plus the deferred teardown in main).
func (sc *Scanner) Stop() {
	sc.stopOnce.Do(func() { close(sc.stop) })
	sc.wg.Wait()
}

// TriggerScan requests an out-of-band rescan (window focus, tray open).
// Non-blocking; coalesces with pending triggers.
func (sc *Scanner) TriggerScan() {
	select {
	case sc.trig <- struct{}{}:
	default:
	}
}

func (sc *Scanner) loop() {
	defer sc.wg.Done()

	sc.scan()

	ticker := time.NewTicker(sc.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			sc.scan()
		case <-sc.trig:
			sc.scan()
		case <-sc.stop:

			return
		}
	}
}

func (sc *Scanner) scan() {
	seen := map[string]bool{}
	report := func(msg string, args ...any) {
		id := fmt.Sprint(msg, args)
		if !sc.problems[id] {
			sc.log.Warn(msg, args...)
		}

		seen[id] = true
	}

	identities, inaccessible, err := discover(sc.roots, report)

	defer func() { sc.problems = seen }()

	if err != nil {
		report("device discovery failed", "err", err)

		return
	}

	found := map[string]domain.DeviceIdentity{}

	for _, id := range identities {
		found[id.Key] = id
	}

	sc.mu.Lock()
	defer sc.mu.Unlock()

	if !slices.EqualFunc(sc.inaccessible, inaccessible, sameNode) {
		previous := sc.inaccessible
		sc.inaccessible = inaccessible

		if !sc.emit(DeviceEvent{Kind: DeviceAccessChanged}) {
			sc.inaccessible = previous // announce it on a later scan
		}
	}

	// Newly present devices.
	for key, id := range found {
		if sc.known[key] {
			if kind, ok := sc.retry[key]; ok && sc.emit(DeviceEvent{Kind: kind, Identity: id, appearance: sc.arrivals[key]}) {
				delete(sc.retry, key)
			}

			continue
		}

		kind := DeviceAddedInitial

		if sc.everSeen[key] {
			kind = DeviceReconnected
			sc.log.Info("device reconnected", "key", key, "name", id.DisplayName)
		} else {
			sc.log.Info("device discovered", "key", key, "name", id.DisplayName)
		}

		sc.known[key] = true
		sc.everSeen[key] = true

		sc.arrivals[key]++

		sc.emit(DeviceEvent{Kind: kind, Identity: id, appearance: sc.arrivals[key]})
	}

	// Vanished devices: unmark known but KEEP everSeen so a later
	// reappearance is classified as a reconnect.
	for key := range sc.known {
		if _, ok := found[key]; ok {
			continue
		}

		delete(sc.known, key)
		delete(sc.retry, key)
		sc.log.Info("device disconnected", "key", key)

		sc.emit(DeviceEvent{Kind: DeviceRemoved, Identity: domain.DeviceIdentity{Key: key}})
	}
}

func (sc *Scanner) emit(ev DeviceEvent) bool {
	select {
	case sc.events <- ev:
		return true
	default:
		sc.log.Warn("device event dropped (consumer too slow)", "kind", ev.Kind, "key", ev.Identity.Key)

		return false
	}
}

func sameNode(a, b InaccessibleNode) bool {
	return a.Node == b.Node && a.Name == b.Name
}
