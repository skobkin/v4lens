package device

import (
	"context"
	"errors"
	"testing"
)

// A queued request can be granted, so a cancelled one must not even be
// queued. The busy worker keeps whatever is sent visible; the send is one of
// two ready select arms, so it takes repeats to show.
func TestBeginMutationRefusesACancelledContext(t *testing.T) {
	s := NewSession(&recordingHandle{}, nil)
	defer s.Stop()

	busy, release := make(chan struct{}), make(chan struct{})
	defer close(release)

	go func() {
		_ = s.Do(context.Background(), func(Handle) error {
			close(busy)
			<-release

			return nil
		})
	}()

	<-busy

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for i := range 100 {
		if _, err := s.BeginMutation(ctx, "cancelled"); !errors.Is(err, context.Canceled) {
			t.Fatalf("attempt %d: err = %v", i, err)
		}

		if len(s.mutQ) != 0 {
			t.Fatalf("attempt %d queued a request", i)
		}
	}
}
