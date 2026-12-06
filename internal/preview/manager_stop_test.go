package preview

import (
	"context"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// slowStream models a camera that takes a while to release: Stop blocks
// until the test releases it.
type slowStream struct {
	*fakeStream
	release chan struct{}
}

func (s *slowStream) Stop() error {
	<-s.release

	return s.fakeStream.Stop()
}

// StopKeyAsync must detach the pipeline synchronously (a window opened right
// after a close gets a fresh pipeline, never the one being torn down) while
// WaitStopped lets that window hold off opening the device until the old
// stream is actually released.
func TestManagerStopKeyAsyncAndWaitStopped(t *testing.T) {
	release := make(chan struct{})
	opened := make(chan struct{}, 1)

	m := NewManager(func(context.Context, string, device.StreamConfig) (device.Stream, error) {
		opened <- struct{}{}

		return &slowStream{fakeStream: newFakeStream(), release: release}, nil
	}, nil)

	// Nothing stopping: WaitStopped returns immediately.
	waitReturns(t, m, "dev-key", true)

	p := m.PipelineFor("dev-key")
	if err := p.Start(context.Background(), domain.CaptureConfig{FourCC: "UYVY", Width: 4, Height: 2}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-opened:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for the stream to open")
	}

	m.StopKeyAsync("dev-key")

	if m.Lookup("dev-key") != nil {
		t.Fatal("StopKeyAsync must detach the pipeline before returning")
	}

	if m.PipelineFor("dev-key") == p {
		t.Fatal("a pipeline requested after StopKeyAsync must be a fresh one")
	}

	// The old stream is still being released: WaitStopped must block.
	waitReturns(t, m, "dev-key", false)

	close(release)

	waitReturns(t, m, "dev-key", true)
}

// waitReturns asserts whether WaitStopped returns within a short window.
func waitReturns(t *testing.T, m *Manager, key string, want bool) {
	t.Helper()

	done := make(chan struct{})

	go func() {
		m.WaitStopped(key)
		close(done)
	}()

	timeout := 3 * time.Second
	if !want {
		timeout = 100 * time.Millisecond
	}

	select {
	case <-done:
		if !want {
			t.Fatal("WaitStopped returned while the old stream was still being released")
		}
	case <-time.After(timeout):
		if want {
			t.Fatal("WaitStopped did not return")
		}
	}
}
