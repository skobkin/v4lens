package app

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

const idBrightness = 0x00980900

// await fails the test when ch stays silent.
func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out: %s", what)

		panic("unreachable")
	}
}

func TestRefreshWaitsForTheDeviceRefreshLock(t *testing.T) {
	a, h, events := hookApp(t, nil)
	drainExisting(events)

	read := make(chan struct{}, 1)
	h.set(func() {
		h.afterRead = func(uint32) {
			select {
			case read <- struct{}{}:
			default:
			}
		}
	})

	lock := a.refreshLock(testKey)
	lock.Lock()

	done := make(chan struct{})

	go func() {
		defer close(done)

		a.RefreshControls(testKey)
	}()

	select {
	case <-read:
		t.Error("read while another refresh was still publishing")
	case <-time.After(50 * time.Millisecond):
	}

	lock.Unlock()
	await(t, done, "refresh")

	got := drainExisting(events)
	if countKind[ControlsSnapshot](got) != 1 || countKind[FormatSnapshot](got) != 0 {
		t.Fatalf("RefreshControls events: %+v", got)
	}
}

func TestConcurrentRefreshesPublishInReadOrder(t *testing.T) {
	a, _, events := hookApp(t, nil)
	drainExisting(events)

	var wg sync.WaitGroup

	for range 4 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for range 10 {
				a.RefreshControls(testKey)
			}
		}()
	}

	for i := range int64(40) {
		if _, err := a.WriteControl(context.Background(), testKey, idBrightness, domain.NewIntValue(idBrightness, domain.TypeInteger, i+1)); err != nil {
			t.Fatal(err)
		}
	}

	wg.Wait()

	last := int64(0)

	for _, ev := range drainExisting(events) {
		if e, ok := ev.(ControlsSnapshot); ok {
			if v := e.Values[idBrightness].Int; v < last {
				t.Fatalf("stale snapshot: %d after %d", v, last)
			} else {
				last = v
			}
		}
	}
}

func TestNoSnapshotAfterUnplug(t *testing.T) {
	a, h, events := hookApp(t, nil)
	drainExisting(events)

	h.set(func() {
		h.afterRead = func(uint32) { a.deviceDisappeared(testKey) }
	})

	done := make(chan struct{})

	go func() {
		defer close(done)

		a.Refresh(testKey)
	}()

	await(t, done, "refresh")

	for _, ev := range drainExisting(events) {
		switch ev.(type) {
		case ControlsSnapshot, FormatSnapshot, SnapshotFailed:
			t.Fatalf("published for a gone device: %T", ev)
		}
	}
}

func TestUnplugDuringWrite(t *testing.T) {
	a, h, _ := hookApp(t, nil)

	started, release := make(chan struct{}), make(chan struct{})

	var once sync.Once

	h.set(func() {
		h.beforeWrite = func(uint32) {
			once.Do(func() { close(started) })
			<-release
		}
	})

	write := func() chan error {
		ch := make(chan error, 1)

		go func() {
			_, err := a.WriteControl(context.Background(), testKey, idBrightness, domain.NewIntValue(idBrightness, domain.TypeInteger, 1))
			ch <- err
		}()

		return ch
	}

	running := write()

	await(t, started, "write start")

	queued := write()

	a.deviceDisappeared(testKey)

	if err := await(t, queued, "queued write"); !errors.Is(err, device.ErrSessionClosed) && !errors.Is(err, domain.ErrDisconnected) {
		t.Fatalf("queued write: %v", err)
	}

	close(release)

	if err := await(t, running, "running write"); err != nil {
		t.Fatalf("running write: %v", err)
	}

	if _, err := a.ActiveCapture(context.Background(), testKey); !errors.Is(err, domain.ErrDisconnected) {
		t.Fatalf("after unplug: %v", err)
	}
}

func TestFailedFormatApplyRefreshes(t *testing.T) {
	a, h, events := hookApp(t, nil)
	drainExisting(events)

	h.set(func() { h.configErr = errors.New("boom") })

	if _, err := a.ApplyFormat(testKey, domain.CaptureConfig{FourCC: "UYVY", Width: 640, Height: 480}); err == nil {
		t.Fatal("apply must fail")
	}

	if _, ok := lastOf[FormatSnapshot](drainExisting(events)); !ok {
		t.Fatal("no refresh after a failed apply")
	}
}
