package preview

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

var testConfig = domain.CaptureConfig{FourCC: "UYVY", Width: 4, Height: 2}

// gatedOpener holds every open until the test releases it.
type gatedOpener struct {
	*fakeOpener
	entered chan struct{}
	release chan struct{}
	unblock func()
}

func newGatedOpener() *gatedOpener {
	o := &gatedOpener{
		fakeOpener: newFakeOpener(),
		entered:    make(chan struct{}, 16),
		release:    make(chan struct{}),
	}
	o.unblock = sync.OnceFunc(func() { close(o.release) })

	return o
}

func (o *gatedOpener) open(ctx context.Context, key string, cfg device.StreamConfig) (device.Stream, error) {
	o.entered <- struct{}{}
	<-o.release

	return o.fakeOpener.open(ctx, key, cfg)
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

type suspendResult struct {
	resume func(context.Context, domain.CaptureConfig) error
	owned  bool
	err    error
}

func suspendAsync(ctx context.Context, p *Pipeline) <-chan suspendResult {
	out := make(chan suspendResult, 1)

	go func() {
		resume, owned, err := p.SuspendForReconfigure(ctx, p.key)
		out <- suspendResult{resume, owned, err}
	}()

	return out
}

func waitSuspend(t *testing.T, ch <-chan suspendResult) suspendResult {
	t.Helper()

	select {
	case r := <-ch:
		return r
	case <-time.After(3 * time.Second):
		t.Fatal("suspend did not return")

		return suspendResult{}
	}
}

// A format transaction must not run next to a stream that is half open.
func TestSuspendWaitsForOpeningStream(t *testing.T) {
	op := newGatedOpener()
	p := NewPipeline("dev-key", op.open, nil)
	defer p.Stop()
	defer op.unblock()

	if err := p.Start(context.Background(), testConfig); err != nil {
		t.Fatal(err)
	}

	waitSignal(t, op.entered, "the open")

	done := suspendAsync(context.Background(), p)

	select {
	case r := <-done:
		t.Fatalf("suspend returned while the stream was opening: owned=%v err=%v", r.owned, r.err)
	case <-time.After(100 * time.Millisecond):
	}

	op.unblock()

	r := waitSuspend(t, done)
	if !r.owned || r.resume == nil || r.err != nil {
		t.Fatalf("suspend: owned=%v err=%v", r.owned, r.err)
	}

	if !op.waitOpened(t).stopped.Load() {
		t.Fatal("suspend must release the stream that was opening")
	}

	if st, _ := p.State(); st != StateFrozen {
		t.Fatalf("state = %v, want Frozen", st)
	}
}

func TestRunningOnlyOwnerWaitsForAnOpeningStream(t *testing.T) {
	op := newGatedOpener()
	defer op.unblock()

	m := NewManager(op.open, nil)
	defer m.StopAll()

	if err := m.PipelineFor("dev-key").Start(context.Background(), testConfig); err != nil {
		t.Fatal(err)
	}

	waitSignal(t, op.entered, "the open")

	done := make(chan suspendResult, 1)

	go func() {
		resume, owned, err := m.RunningOnly().SuspendForReconfigure(context.Background(), "dev-key")
		done <- suspendResult{resume, owned, err}
	}()

	select {
	case r := <-done:
		t.Fatalf("suspend returned while the stream was opening: owned=%v err=%v", r.owned, r.err)
	case <-time.After(100 * time.Millisecond):
	}

	op.unblock()

	if r := waitSuspend(t, done); !r.owned || r.err != nil {
		t.Fatalf("suspend: owned=%v err=%v", r.owned, r.err)
	}
}

func TestSuspendGivesUpWithContext(t *testing.T) {
	op := newGatedOpener()
	p := NewPipeline("dev-key", op.open, nil)
	defer p.Stop()
	defer op.unblock()

	if err := p.Start(context.Background(), testConfig); err != nil {
		t.Fatal(err)
	}

	waitSignal(t, op.entered, "the open")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	r := waitSuspend(t, suspendAsync(ctx, p))
	if r.owned || !errors.Is(r.err, context.Canceled) {
		t.Fatalf("suspend: owned=%v err=%v", r.owned, r.err)
	}
}

func TestStopWhileSuspendWaitsForOpen(t *testing.T) {
	op := newGatedOpener()
	p := NewPipeline("dev-key", op.open, nil)
	defer op.unblock()

	if err := p.Start(context.Background(), testConfig); err != nil {
		t.Fatal(err)
	}

	waitSignal(t, op.entered, "the open")

	done := suspendAsync(context.Background(), p)
	stopped := make(chan struct{})

	go func() {
		p.Stop()
		close(stopped)
	}()

	time.Sleep(20 * time.Millisecond)
	op.unblock()

	waitSignal(t, stopped, "Stop")

	if r := waitSuspend(t, done); r.owned || r.err != nil {
		t.Fatalf("suspend of a stopped pipeline: owned=%v err=%v", r.owned, r.err)
	}

	if !op.waitOpened(t).stopped.Load() {
		t.Fatal("the late stream must be released")
	}

	if st, _ := p.State(); st != StateStopped {
		t.Fatalf("state = %v, want Stopped", st)
	}
}

// Resuming into a format without a decoder must not open a hidden stream.
func TestResumeWithoutDecoderNeverOpensStream(t *testing.T) {
	p, op, _ := startUYVYPipeline(t)
	defer p.Stop()

	r := waitSuspend(t, suspendAsync(context.Background(), p))
	if !r.owned {
		t.Fatalf("suspend: owned=%v err=%v", r.owned, r.err)
	}

	if err := r.resume(context.Background(), domain.CaptureConfig{FourCC: "H264", Width: 4, Height: 2}); err != nil {
		t.Fatal(err)
	}

	waitState(t, p, StateUnsupported)

	if n := op.count(); n != 1 {
		t.Fatalf("opened %d streams, want only the initial one", n)
	}
}

// A preview that shows a failure holds no frame to freeze: it must still be
// restartable with the new format, without counting as previewing meanwhile.
func TestSuspendOfFailedPreviewResumesWithoutFrozen(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  domain.CaptureConfig
		err  error
		want State
	}{
		{"no decoder", domain.CaptureConfig{FourCC: "H264", Width: 4, Height: 2}, nil, StateUnsupported},
		{"busy", testConfig, domain.ErrBusy, StateBusy},
		{"error", testConfig, errors.New("boom"), StateError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := newFakeOpener()
			op.err = tc.err

			m := NewManager(op.open, nil)
			defer m.StopAll()

			p := m.PipelineFor("dev-key")

			if err := p.Start(context.Background(), tc.cfg); err != nil {
				t.Fatal(err)
			}

			waitState(t, p, tc.want)

			// Nobody asked for an automatic apply, so it restarts nothing.
			if _, owned, err := m.RunningOnly().SuspendForReconfigure(context.Background(), "dev-key"); owned || err != nil {
				t.Fatalf("running only: owned=%v err=%v", owned, err)
			}

			r := waitSuspend(t, suspendAsync(context.Background(), p))
			if !r.owned || r.resume == nil || r.err != nil {
				t.Fatalf("suspend: owned=%v err=%v", r.owned, r.err)
			}

			if st, _ := p.State(); st != tc.want {
				t.Fatalf("state = %v, want %v", st, tc.want)
			}

			if keys := m.StreamingKeys(); keys != nil {
				t.Fatalf("streaming keys = %v, want none", keys)
			}

			op.mu.Lock()
			op.err = nil
			op.mu.Unlock()

			if err := r.resume(context.Background(), testConfig); err != nil {
				t.Fatalf("resume: %v", err)
			}

			op.waitOpened(t).sendFrame(uyvyFrame(4, 2, 0))
			waitState(t, p, StateStreaming)
		})
	}
}

// A stream that died is released by the suspend and reopened by the resume.
func TestSuspendAfterStreamFailure(t *testing.T) {
	p, op, s := startUYVYPipeline(t)
	defer p.Stop()

	s.errCh <- errors.New("unplugged")
	waitState(t, p, StateError)

	s.endStream()

	r := waitSuspend(t, suspendAsync(context.Background(), p))
	if !r.owned {
		t.Fatalf("suspend: owned=%v err=%v", r.owned, r.err)
	}

	if !s.stopped.Load() {
		t.Fatal("suspend must release the dead stream")
	}

	if st, detail := p.State(); st != StateError || detail != "unplugged" {
		t.Fatalf("state = %v %q, want the first error", st, detail)
	}

	if err := r.resume(context.Background(), testConfig); err != nil {
		t.Fatal(err)
	}

	op.waitOpened(t)
}

// Stop and suspend retire a generation under the lock before they close its
// channel; a stream that opens in between has no owner left.
func TestStreamOpenedForRetiredGenerationIsReleased(t *testing.T) {
	op := newFakeOpener()
	p := NewPipeline("dev-key", op.open, nil)
	stop := make(chan struct{})

	defer p.wg.Wait()
	defer close(stop)

	p.gen = 1 // generation 1, no longer active

	p.run(context.Background(), 1, stop, testConfig)

	if !op.waitOpened(t).stopped.Load() {
		t.Fatal("the unowned stream was not released")
	}

	if p.stream != nil {
		t.Fatal("the pipeline adopted a stream of a retired generation")
	}
}

// Closing the preview during an apply leaves nothing to restart, which is not
// a failure of the apply.
func TestResumeAfterStopIsNoFailure(t *testing.T) {
	p, op, _ := startUYVYPipeline(t)

	r := waitSuspend(t, suspendAsync(context.Background(), p))
	if !r.owned {
		t.Fatalf("suspend: owned=%v err=%v", r.owned, r.err)
	}

	p.Stop()

	if err := r.resume(context.Background(), testConfig); err != nil {
		t.Fatalf("resume after Stop: %v", err)
	}

	if st, _ := p.State(); st != StateStopped || op.count() != 1 {
		t.Fatalf("state = %v, streams = %d", st, op.count())
	}

	if err := p.Start(context.Background(), testConfig); err == nil {
		t.Fatal("Start on a stopped pipeline must fail")
	}
}
