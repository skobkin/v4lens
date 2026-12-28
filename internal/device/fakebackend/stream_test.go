package fakebackend

import (
	"context"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// Stopping races the producer's send; repeated to hit that window.
func TestStreamStopWhileProducing(t *testing.T) {
	b := New(Options{
		Caps:          domain.CaptureCaps{SinglePlanar: true},
		Formats:       []FormatSpec{{FourCC: "UYVY", Sizes: []domain.FrameSize{{Width: 2, Height: 2}}}},
		FrameInterval: time.Microsecond,
	})

	cfg := device.StreamConfig{Capture: domain.CaptureConfig{FourCC: "UYVY", Width: 2, Height: 2}}

	for range 300 {
		s, err := b.OpenStream(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}

		<-s.Frames()

		done := make(chan struct{})

		// Keeps the queue from filling up, so the producer keeps sending.
		go func() {
			defer close(done)

			for f := range s.Frames() {
				_ = f
			}
		}()

		if err := s.Stop(); err != nil {
			t.Fatal(err)
		}

		<-done
	}
}
