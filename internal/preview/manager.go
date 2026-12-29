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

	// stopping holds, per device key, a channel closed once the latest
	// asynchronous teardown of that key's pipeline has released the device.
	stopping map[string]chan struct{}
}

// NewManager builds an empty manager.
func NewManager(open Opener, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	return &Manager{open: open, log: log, pipelines: map[string]*Pipeline{}, stopping: map[string]chan struct{}{}}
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
// gone).
func (m *Manager) StopKey(key string) {
	m.mu.Lock()
	p := m.pipelines[key]
	delete(m.pipelines, key)
	m.mu.Unlock()

	if p != nil {
		p.Stop()
	}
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

// StopKeyAsync detaches one device's pipeline immediately and stops it in
// the background, so the UI never waits on device teardown. Because the
// pipeline is removed before returning, a PipelineFor call made afterwards
// builds a fresh pipeline instead of reusing the one being torn down. Use
// WaitStopped to hold off reopening the device until the old stream is
// released.
func (m *Manager) StopKeyAsync(key string) {
	m.mu.Lock()
	p := m.pipelines[key]
	delete(m.pipelines, key)

	if p == nil {
		m.mu.Unlock()

		return
	}

	prev := m.stopping[key]
	done := make(chan struct{})
	m.stopping[key] = done
	m.mu.Unlock()

	go func() {
		defer close(done)

		// Teardowns of one key are chained so that "done" always means the
		// device is free of every earlier stream as well.
		if prev != nil {
			<-prev
		}

		p.Stop()

		m.log.Debug("preview stopped", "device", key)

		m.mu.Lock()
		defer m.mu.Unlock()

		if m.stopping[key] == done {
			delete(m.stopping, key)
		}
	}()
}

// WaitStopped blocks until every StopKeyAsync teardown requested for key so
// far has finished (returns immediately when none is in flight). Call it off
// the UI goroutine before opening the device again.
func (m *Manager) WaitStopped(key string) {
	m.mu.Lock()
	done := m.stopping[key]
	m.mu.Unlock()

	if done != nil {
		<-done
	}
}

// StopAll stops every pipeline (app shutdown).
func (m *Manager) StopAll() {
	m.mu.Lock()
	all := make([]*Pipeline, 0, len(m.pipelines))

	for k, p := range m.pipelines {
		all = append(all, p)
		delete(m.pipelines, k)
	}

	m.mu.Unlock()

	for _, p := range all {
		p.Stop()
	}
}

// SuspendForReconfigure implements profile.StreamOwner: freeze this
// device's preview (if streaming) so the capture transaction can run on
// the stream lane; the returned resume restarts it with the effective
// configuration.
func (m *Manager) SuspendForReconfigure(ctx context.Context, key string) (
	func(context.Context, domain.CaptureConfig) error, bool, error,
) {
	return m.suspend(ctx, key, true)
}

// RestartFailed implements profile.FailedPreviewRestarter: it restarts the
// device's preview with cfg if that preview has failed. RunningOwner leaves it
// out on purpose.
func (m *Manager) RestartFailed(ctx context.Context, key string, cfg domain.CaptureConfig) error {
	p := m.Lookup(key)
	if p == nil {
		return nil
	}

	return p.restartFailed(ctx, cfg)
}

// RunningOnly is the manager as the stream owner for applies nobody asked for:
// it leaves a failed preview alone, since that one is restarted by hand only.
func (m *Manager) RunningOnly() RunningOwner {
	return RunningOwner{m}
}

// RunningOwner suspends previews that are running or opening.
type RunningOwner struct{ m *Manager }

// SuspendForReconfigure implements profile.StreamOwner.
func (o RunningOwner) SuspendForReconfigure(ctx context.Context, key string) (
	func(context.Context, domain.CaptureConfig) error, bool, error,
) {
	return o.m.suspend(ctx, key, false)
}

func (m *Manager) suspend(ctx context.Context, key string, failedToo bool) (
	func(context.Context, domain.CaptureConfig) error, bool, error,
) {
	m.mu.Lock()
	p := m.pipelines[key]
	m.mu.Unlock()

	if p == nil {
		return nil, false, nil
	}

	return p.suspend(ctx, key, failedToo)
}
