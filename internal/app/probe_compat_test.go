package app

import (
	"context"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/device/fakebackend"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/v4l"
)

// chipInfoBackend is a fakebackend that surfaces QUERYCAP info like
// v4l.Handle does — the production backend shape for the composition tests
// below (regression coverage for the D020 blocker: a GateHandle wrapper
// that hid ChipInfoProvider silently disabled automatic probing entirely).
type chipInfoBackend struct {
	*fakebackend.Backend

	driver string
	card   string
}

func (b *chipInfoBackend) ChipInfo(context.Context) (string, string, error) {
	return b.driver, b.card, nil
}

// TestGateHandleChipInfoDrivesAutoProbe covers the ACTUAL production
// composition end to end: a QUERYCAP-capable backend -> GateHandle wrapper
// -> app.deviceAppeared -> driver/card discovery -> the REAL
// v4l.ProbeAutoCompatible policy -> automatic probe. A wrapped
// verified-compatible device (AVerMedia PW513/uvcvideo) must be auto-probed
// (no opt-in) and its EBUSY result must land as confirmed Busy.
func TestGateHandleChipInfoDrivesAutoProbe(t *testing.T) {
	h := newHarness(t, nil)

	probe := &probeScript{result: busyProbeErr()}
	holders := &holderScript{names: []string{"obs"}}
	set := NewGateSet()

	h.app = h.newApp(func(o *Options) {
		o.OpenBackend = func(domain.DeviceIdentity) (device.Handle, error) {
			inner := &chipInfoBackend{
				Backend: fakebackend.New(fakeOptions()),
				driver:  "uvcvideo",
				card:    "PW513: PW513",
			}

			return GateHandle(inner, set.For(testKey)), nil
		}
		o.ProbeBusy = probe.probe
		o.Holders = holders.holders
		o.AutoProbeCompatible = v4l.ProbeAutoCompatible
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	// Driver/card must have been discovered THROUGH the wrapper: the
	// embedded device.Handle interface does not expose ChipInfo, so this
	// fails if GateHandle ever hides the optional interface again.
	h.app.mu.Lock()
	e := h.app.devices[testKey]
	drv, card := e.driver, e.card
	h.app.mu.Unlock()

	if drv != "uvcvideo" || card != "PW513: PW513" {
		t.Fatalf("driver/card through GateHandle = %q/%q, want discovered QUERYCAP values", drv, card)
	}

	h.app.NudgeStatusMonitor()

	dc := h.awaitDeviceStatus(domain.StatusBusy, 2*time.Second)

	if probe.callCount() == 0 {
		t.Fatal("wrapped verified-compatible device was never auto-probed")
	}

	if dc.Devices[0].Holder != "obs" {
		t.Fatalf("holder = %q, want obs", dc.Devices[0].Holder)
	}
}

// TestGateHandleUnknownDeviceNotAutoProbed: the same production composition
// with an UNVERIFIED device (other uvcvideo camera) must not run the
// mutating probe automatically — the real policy rejects it and only the
// passive Possibly-in-use evidence remains (D020).
func TestGateHandleUnknownDeviceNotAutoProbed(t *testing.T) {
	h := newHarness(t, nil)

	probe := &probeScript{result: busyProbeErr()}
	holders := &holderScript{names: []string{"obs"}}
	set := NewGateSet()

	h.app = h.newApp(func(o *Options) {
		o.OpenBackend = func(domain.DeviceIdentity) (device.Handle, error) {
			inner := &chipInfoBackend{
				Backend: fakebackend.New(fakeOptions()),
				driver:  "uvcvideo",
				card:    "Logitech Webcam C920",
			}

			return GateHandle(inner, set.For(testKey)), nil
		}
		o.ProbeBusy = probe.probe
		o.Holders = holders.holders
		o.AutoProbeCompatible = v4l.ProbeAutoCompatible
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	h.app.NudgeStatusMonitor()

	dc := h.awaitDeviceStatus(domain.StatusPossibleUse, 2*time.Second)

	if got := probe.callCount(); got != 0 {
		t.Fatalf("probe ran %d times on an unverified device, want 0", got)
	}

	if dc.Devices[0].Status == domain.StatusBusy {
		t.Fatal("unverified device must not be marked Busy without evidence")
	}
}

// TestGateHandleOptOutStillWorks: the user-accessible opt-out
// (config.Prefs.ProbeKnownCompatible = false) must stop automatic probing
// through the wrapper even on a verified-compatible device.
func TestGateHandleOptOutStillWorks(t *testing.T) {
	h := newHarness(t, nil)

	probe := &probeScript{result: busyProbeErr()}
	holders := &holderScript{names: []string{"obs"}}
	set := NewGateSet()

	h.app = h.newApp(func(o *Options) {
		o.OpenBackend = func(domain.DeviceIdentity) (device.Handle, error) {
			inner := &chipInfoBackend{
				Backend: fakebackend.New(fakeOptions()),
				driver:  "uvcvideo",
				card:    "PW513: PW513",
			}

			return GateHandle(inner, set.For(testKey)), nil
		}
		o.ProbeBusy = probe.probe
		o.Holders = holders.holders
		o.AutoProbeCompatible = v4l.ProbeAutoCompatible
	})

	h.app.Start()
	defer h.app.Stop()

	if !h.app.deviceAppeared(identityFor(testKey)) {
		t.Fatal("device did not appear")
	}

	prefs := h.app.Prefs()

	off := false
	prefs.ProbeKnownCompatible = &off

	if err := h.app.UpdatePrefs(prefs); err != nil {
		t.Fatal(err)
	}

	h.app.NudgeStatusMonitor()

	dc := h.awaitDeviceStatus(domain.StatusPossibleUse, 2*time.Second)

	if got := probe.callCount(); got != 0 {
		t.Fatalf("probe ran %d times after opt-out, want 0", got)
	}

	if dc.Devices[0].Holder != "obs" {
		t.Fatalf("holder = %q, want obs (passive evidence stands)", dc.Devices[0].Holder)
	}
}
