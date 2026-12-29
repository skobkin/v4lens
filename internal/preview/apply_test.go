package preview_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/device/fakebackend"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/preview"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// lockedBackend serializes the capture state the fake reads unguarded, as the
// kernel would for a real device.
type lockedBackend struct {
	*fakebackend.Backend
	mu sync.Mutex
}

func (b *lockedBackend) ActiveCaptureConfig(ctx context.Context) (domain.CaptureConfig, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.Backend.ActiveCaptureConfig(ctx)
}

func (b *lockedBackend) OpenStream(ctx context.Context, cfg device.StreamConfig) (device.Stream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.Backend.OpenStream(ctx, cfg)
}

// A format applied while our preview is still opening must wait for it
// instead of racing it for the device.
func TestApplyCaptureWhilePreviewOpens(t *testing.T) {
	sizes := []domain.FrameSize{
		{Type: domain.FrameSizeDiscrete, Width: 1280, Height: 720},
		{Type: domain.FrameSizeDiscrete, Width: 640, Height: 480},
	}
	start := domain.CaptureConfig{FourCC: "UYVY", Width: 1280, Height: 720}
	b := &lockedBackend{Backend: fakebackend.New(fakebackend.Options{
		Caps:    domain.CaptureCaps{SinglePlanar: true},
		Formats: []fakebackend.FormatSpec{{FourCC: "UYVY", Sizes: sizes}},
		Active:  start,
	})}

	sess := device.NewSession(b, nil)
	entered, release := make(chan struct{}, 4), make(chan struct{})

	m := preview.NewManager(func(ctx context.Context, _ string, cfg device.StreamConfig) (device.Stream, error) {
		entered <- struct{}{}
		<-release

		return b.OpenStream(ctx, cfg)
	}, nil)
	defer m.StopAll()

	if err := m.PipelineFor("cam").Start(context.Background(), start); err != nil {
		t.Fatal(err)
	}

	<-entered

	mut, err := sess.BeginMutation(context.Background(), "apply")
	if err != nil {
		t.Fatal(err)
	}

	defer mut.Cancel()

	done := make(chan profile.CaptureOutcome, 1)
	want := domain.CaptureConfig{FourCC: "UYVY", Width: 640, Height: 480}

	go func() {
		_, out := profile.ApplyCapture(context.Background(), mut, "cam", want, m)
		done <- out
	}()

	time.Sleep(50 * time.Millisecond) // let the apply reach the suspend
	close(release)

	select {
	case out := <-done:
		if out.Status != profile.StepApplied || out.Reason != "" {
			t.Fatalf("outcome = %+v", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("apply did not finish")
	}

	mut.Finish(nil)

	// The opening stream must not land after the apply and undo it.
	time.Sleep(50 * time.Millisecond)

	got, err := b.ActiveCaptureConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if got.Width != want.Width || got.Height != want.Height {
		t.Fatalf("active = %dx%d, want %dx%d", got.Width, got.Height, want.Width, want.Height)
	}
}

// Applying by hand restarts a failed preview even when the camera already has
// the wanted format; an automatic apply leaves it alone.
func TestApplyOfMatchingCaptureRestartsFailedPreview(t *testing.T) {
	cfg := domain.CaptureConfig{FourCC: "UYVY", Width: 640, Height: 480}

	for name, manual := range map[string]bool{"manual": true, "automatic": false} {
		t.Run(name, func(t *testing.T) {
			b := &lockedBackend{Backend: fakebackend.New(fakebackend.Options{
				Caps: domain.CaptureCaps{SinglePlanar: true},
				Formats: []fakebackend.FormatSpec{{FourCC: "UYVY", Sizes: []domain.FrameSize{
					{Type: domain.FrameSizeDiscrete, Width: 640, Height: 480},
				}}},
				Active: cfg,
			})}

			sess := device.NewSession(b, nil)
			defer sess.Stop()

			var busy atomic.Bool

			busy.Store(true)

			m := preview.NewManager(func(ctx context.Context, _ string, sc device.StreamConfig) (device.Stream, error) {
				if busy.Load() {
					return nil, domain.ErrBusy
				}

				return b.OpenStream(ctx, sc)
			}, nil)
			defer m.StopAll()

			p := m.PipelineFor("cam")
			if err := p.Start(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}

			waitState(t, p, preview.StateBusy)
			busy.Store(false) // the other application is gone

			mut, err := sess.BeginMutation(context.Background(), "apply")
			if err != nil {
				t.Fatal(err)
			}

			defer mut.Cancel()

			var owner profile.StreamOwner = m
			if !manual {
				owner = m.RunningOnly()
			}

			_, out := profile.ApplyCapture(context.Background(), mut, "cam", cfg, owner)
			if out.Attempted || out.Status != profile.StepSkipped {
				t.Fatalf("outcome = %+v", out)
			}

			if manual {
				waitState(t, p, preview.StateStreaming)

				return
			}

			if st, _ := p.State(); st != preview.StateBusy {
				t.Fatalf("state = %v, want it left busy", st)
			}
		})
	}
}

func waitState(t *testing.T, p *preview.Pipeline, want preview.State) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)

	for {
		st, detail := p.State()
		if st == want {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("state = %v (%s), want %v", st, detail, want)
		}

		time.Sleep(5 * time.Millisecond)
	}
}
