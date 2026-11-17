package preview

import (
	"context"
	"log/slog"
	"sync"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// Manager owns one Pipeline per device key and adapts them to the
// profile.StreamOwner contract the apply engine coordinates with.
type Manager struct {
	open Opener
	log  *slog.Logger

	mu        sync.Mutex
	pipelines map[string]*Pipeline
	// stopping holds keys whose pipeline is inside Stop() right now: the
	// stream fd is released partway through Stop, but HeldKeys must keep
	// reporting the key until the fd is actually closed, or a monitor cycle
	// racing the teardown would probe V4Lens's own stream.
	stopping map[string]bool
}

// NewManager builds an empty manager.
func NewManager(open Opener, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	return &Manager{
		open:      open,
		log:       log,
		pipelines: map[string]*Pipeline{},
		stopping:  map[string]bool{},
	}
}

// PipelineFor returns the pipeline for key, creating it on first use. The
// pipeline does not stream until Start is called (a PipelineFor-created
// pipeline with no active stream answers SuspendForReconfigure with
// owned=false, so applies never wait on an idle preview).
func (m *Manager) PipelineFor(key string) *Pipeline {
	m.mu.Lock()
	defer m.mu.Unlock()

	p, ok := m.pipelines[key]
	if !ok {
		p = NewPipeline(key, m.open, m.log)
		m.pipelines[key] = p
	}

	return p
}

// Lookup returns the existing pipeline for key, or nil.
func (m *Manager) Lookup(key string) *Pipeline {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.pipelines[key]
}

// StopKey stops and discards one device's pipeline (window closed, device
// gone, preview switched to another device). The key is marked stopping
// before the stop runs and the pipeline leaves the map only after Stop has
// fully returned, so HeldKeys stays truthful for the whole teardown; a
// pipeline created for the same key while the stop runs (an immediate
// device switch) is not deleted.
func (m *Manager) StopKey(key string) {
	m.mu.Lock()
	p := m.pipelines[key]

	if p == nil {
		m.mu.Unlock()

		return
	}

	m.stopping[key] = true
	m.mu.Unlock()

	p.Stop()

	m.mu.Lock()
	delete(m.stopping, key)

	if m.pipelines[key] == p {
		delete(m.pipelines, key)
	}

	m.mu.Unlock()
}

// StreamingKeys returns the device keys with a live own preview or one
// suspended for a format reconfiguration (StateStreaming, StateFrozen) —
// the set the app layer claims as Previewing. Pipeline state, not the
// active flag, is the source: state is set optimistically before the
// stream fd opens, so an in-flight own-stream setup counts too.
func (m *Manager) StreamingKeys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	var keys []string

	for key, p := range m.pipelines {
		if st, _ := p.State(); st == StateStreaming || st == StateFrozen {
			keys = append(keys, key)
		}
	}

	return keys
}

// HeldKeys returns the device keys whose pipeline still holds the capture
// lane: streaming, frozen (the resume would race a probe), failed or
// unsupported pipelines that actually hold the stream fd (a mid-run failure
// keeps the fd, STREAMON and MMAP buffers until Stop — start-time failures
// hold nothing and must not suppress probing), and pipelines currently
// being torn down by StopKey. The status monitor suppresses node probing
// for these devices — a probe would report EBUSY against V4Lens's own
// stream.
func (m *Manager) HeldKeys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	var keys []string

	for key := range m.stopping {
		keys = append(keys, key)
	}

	for key, p := range m.pipelines {
		if !m.stopping[key] && p.holdsLane() {
			keys = append(keys, key)
		}
	}

	return keys
}

// StopAll stops every pipeline (app shutdown). Keys stay marked stopping
// for the duration so a monitor cycle racing the shutdown cannot probe a
// stream that is still being released.
func (m *Manager) StopAll() {
	m.mu.Lock()
	all := make([]*Pipeline, 0, len(m.pipelines))

	for k, p := range m.pipelines {
		all = append(all, p)
		m.stopping[k] = true
	}

	m.mu.Unlock()

	for _, p := range all {
		p.Stop()
	}

	m.mu.Lock()
	m.pipelines = map[string]*Pipeline{}
	m.stopping = map[string]bool{}
	m.mu.Unlock()
}

// SuspendForReconfigure implements profile.StreamOwner: freeze this
// device's preview (if streaming) so the capture transaction can run on
// the stream lane; the returned resume restarts it with the effective
// configuration.
func (m *Manager) SuspendForReconfigure(ctx context.Context, key string) (
	func(context.Context, domain.CaptureConfig) error, bool, error,
) {
	m.mu.Lock()
	p := m.pipelines[key]
	m.mu.Unlock()

	if p == nil {
		return nil, false, nil
	}

	return p.SuspendForReconfigure(ctx, key)
}
