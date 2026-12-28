package device

import (
	"context"
	"errors"
	"testing"
	"time"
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

// The caller of a running op learns what it did: a cancelled write that had
// already reached the driver was made, and op may still write the caller's
// variables.
func TestDoWaitsForARunningOpAfterCancel(t *testing.T) {
	s := NewSession(&recordingHandle{}, nil)
	defer s.Stop()

	running, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)

	var done bool

	go func() {
		err := s.Do(ctx, func(Handle) error {
			close(running)
			<-release

			done = true

			return nil
		})
		if err == nil && !done {
			err = errors.New("returned before the op finished")
		}

		result <- err
	}()

	<-running
	cancel()

	select {
	case err := <-result:
		t.Fatalf("Do returned %v while the op was running", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(release)

	if err := <-result; err != nil {
		t.Fatalf("err = %v", err)
	}
}

// An op not yet started is withdrawn at once and never run.
func TestDoWithdrawsAWaitingOpAfterCancel(t *testing.T) {
	s := NewSession(&recordingHandle{}, nil)
	defer s.Stop()

	busy, release := make(chan struct{}), make(chan struct{})

	go func() {
		_ = s.Do(context.Background(), func(Handle) error {
			close(busy)
			<-release

			return nil
		})
	}()

	<-busy

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	ran := make(chan struct{}, 1)

	go func() {
		result <- s.Do(ctx, func(Handle) error {
			ran <- struct{}{}

			return nil
		})
	}()

	cancel()

	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}

	close(release)

	if err := s.Do(context.Background(), func(Handle) error { return nil }); err != nil {
		t.Fatal(err)
	}

	if len(ran) != 0 {
		t.Fatal("the withdrawn op ran")
	}
}
