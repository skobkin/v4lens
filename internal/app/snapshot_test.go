package app

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/device/fakebackend"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/platform"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// hookHandle is a fake backend whose calls can be failed or intercepted.
type hookHandle struct {
	*fakebackend.Backend

	mu sync.Mutex

	enumErr   error
	readErr   map[uint32]error
	inputsErr error
	formatErr error
	activeErr error
	configErr error
	// beforeWrite runs before each write, outside mu.
	beforeWrite func(id uint32)
	// afterRead runs after each read, outside mu.
	afterRead func(id uint32)
}

func (h *hookHandle) set(f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()

	f()
}

func (h *hookHandle) get(f func() error) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	return f()
}

func (h *hookHandle) EnumerateControls(ctx context.Context) ([]domain.ControlDescriptor, error) {
	if err := h.get(func() error { return h.enumErr }); err != nil {
		return nil, err
	}

	return h.Backend.EnumerateControls(ctx)
}

func (h *hookHandle) ReadControls(ctx context.Context, ids []uint32) ([]domain.ControlValue, error) {
	for _, id := range ids {
		if err := h.get(func() error { return h.readErr[id] }); err != nil {
			return nil, err
		}
	}

	v, err := h.Backend.ReadControls(ctx, ids)

	h.mu.Lock()
	after := h.afterRead
	h.mu.Unlock()

	if after != nil {
		for _, id := range ids {
			after(id)
		}
	}

	return v, err
}

func (h *hookHandle) WriteControl(ctx context.Context, id uint32, v domain.ControlValue) (domain.WriteResult, error) {
	h.mu.Lock()
	before := h.beforeWrite
	h.mu.Unlock()

	if before != nil {
		before(id)
	}

	return h.Backend.WriteControl(ctx, id, v)
}

func (h *hookHandle) ListInputs(ctx context.Context) ([]domain.InputInfo, error) {
	if err := h.get(func() error { return h.inputsErr }); err != nil {
		return nil, err
	}

	return h.Backend.ListInputs(ctx)
}

func (h *hookHandle) FormatSizes(ctx context.Context) ([]domain.FormatDesc, error) {
	if err := h.get(func() error { return h.formatErr }); err != nil {
		return nil, err
	}

	return h.Backend.FormatSizes(ctx)
}

func (h *hookHandle) ActiveCaptureConfig(ctx context.Context) (domain.CaptureConfig, error) {
	if err := h.get(func() error { return h.activeErr }); err != nil {
		return domain.CaptureConfig{}, err
	}

	return h.Backend.ActiveCaptureConfig(ctx)
}

func (h *hookHandle) ConfigureDetached(ctx context.Context, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
	if err := h.get(func() error { return h.configErr }); err != nil {
		return domain.CaptureConfig{}, err
	}

	return h.Backend.ConfigureDetached(ctx, cfg)
}

// hookApp builds an App with one connected hookHandle camera. setup runs
// before the device appears; the returned events include the appearance.
func hookApp(t *testing.T, setup func(*hookHandle)) (*App, *hookHandle, <-chan Event) {
	t.Helper()

	dir := t.TempDir()
	h := &hookHandle{Backend: fakebackend.New(fakeOptions()), readErr: map[uint32]error{}}

	if setup != nil {
		setup(h)
	}

	a, err := New(Options{
		Config:      config.NewStore(filepath.Join(dir, "config.yaml")),
		Profiles:    profile.NewStore(filepath.Join(dir, "profiles"), nil),
		OpenBackend: func(domain.DeviceIdentity) (device.Handle, error) { return h, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(a.Stop)

	events, _ := a.Bus().Subscribe()

	if !a.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	return a, h, events
}

func lastOf[T Event](events []Event) (T, bool) {
	var out T
	var ok bool

	for _, ev := range events {
		if e, is := ev.(T); is {
			out, ok = e, true
		}
	}

	return out, ok
}

func TestSnapshotSurvivesPartialFailures(t *testing.T) {
	boom := errors.New("boom")

	_, _, events := hookApp(t, func(h *hookHandle) {
		h.readErr[0x00980901] = boom
		h.inputsErr = boom
		h.formatErr = boom
	})
	got := drainExisting(events)

	c, ok := lastOf[ControlsSnapshot](got)
	if !ok {
		t.Fatal("no controls snapshot")
	}

	if _, ok := c.Values[0x00980900]; !ok {
		t.Fatal("readable control missing its value")
	}

	if _, ok := c.Values[0x00980901]; ok {
		t.Fatal("failing control must be skipped")
	}

	if v := c.Values[0x00980913]; v.Int != 3 {
		t.Fatalf("read-only control value = %+v, want 3", v)
	}

	f, ok := lastOf[FormatSnapshot](got)
	if !ok || f.Active.Width != 1280 {
		t.Fatalf("format snapshot missing or wrong: %+v", f)
	}
}

func TestSnapshotPartsPublishIndependently(t *testing.T) {
	boom := errors.New("boom")

	for name, tc := range map[string]struct {
		setup            func(*hookHandle)
		controls, format bool
		failed           []SnapshotPart
	}{
		"controls fail": {
			setup: func(h *hookHandle) { h.enumErr = boom }, format: true,
			failed: []SnapshotPart{SnapshotControls},
		},
		"format fails": {
			setup: func(h *hookHandle) { h.activeErr = boom }, controls: true,
			failed: []SnapshotPart{SnapshotFormat},
		},
		"both fail": {
			setup:  func(h *hookHandle) { h.enumErr, h.activeErr = boom, boom },
			failed: []SnapshotPart{SnapshotControls, SnapshotFormat},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, events := hookApp(t, tc.setup)
			got := drainExisting(events)

			_, controls := lastOf[ControlsSnapshot](got)
			_, format := lastOf[FormatSnapshot](got)
			var failed []SnapshotPart

			for _, ev := range got {
				if f, ok := ev.(SnapshotFailed); ok {
					if f.Key != testKey || !errors.Is(f.Err, boom) {
						t.Fatalf("failure event wrong: %+v", f)
					}

					failed = append(failed, f.Part)
				}
			}

			if controls != tc.controls || format != tc.format || !slices.Equal(failed, tc.failed) {
				t.Fatalf("controls=%v format=%v failed=%v", controls, format, failed)
			}
		})
	}
}

func TestSaveWithoutReadableFormat(t *testing.T) {
	a, _, _ := hookApp(t, func(h *hookHandle) {
		h.activeErr = errors.New("boom")
		h.readErr[0x00980901] = errors.New("boom")
	})

	if _, err := a.SaveProfile(testKey, "NoFormat"); err != nil {
		t.Fatalf("save: %v", err)
	}

	p, err := a.ProfileStore().Load(testKey, "NoFormat")
	if err != nil {
		t.Fatal(err)
	}

	if p.Capture != nil {
		t.Fatalf("capture saved: %+v", p.Capture)
	}

	if len(p.Controls) == 0 {
		t.Fatal("readable controls not saved")
	}
}

func TestApplyResultCarriesRequestedName(t *testing.T) {
	a, _, _ := hookApp(t, nil)

	path, err := a.ProfileStore().Path(testKey, "foo")
	if err != nil {
		t.Fatal(err)
	}

	if err := platform.WriteFileAtomic(path, []byte("name: -foo\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := a.ApplyProfile(testKey, "foo")
	if err != nil {
		t.Fatal(err)
	}

	if res.Profile != "foo" {
		t.Fatalf("result profile = %q, want the requested name", res.Profile)
	}
}

func TestRenameToTrailingDotKeepsProfileAndDefault(t *testing.T) {
	a, _, _ := hookApp(t, nil)

	if _, err := a.SaveProfile(testKey, "foo"); err != nil {
		t.Fatal(err)
	}

	if err := a.SetDefaultProfile(testKey, "foo"); err != nil {
		t.Fatal(err)
	}

	if err := a.RenameProfile(testKey, "foo", "foo."); err != nil {
		t.Fatal(err)
	}

	names, err := a.Profiles(testKey)
	if err != nil || len(names) != 1 || names[0] != "foo." {
		t.Fatalf("profiles = %q, %v", names, err)
	}

	if a.DefaultProfile(testKey) != "foo." || !a.ProfileExists(testKey, "foo.") {
		t.Fatalf("default = %q", a.DefaultProfile(testKey))
	}
}
