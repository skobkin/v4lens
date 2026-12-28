package app

import (
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/device/fakebackend"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// oneCamera is a synthetic sysfs tree holding a single capture node.
func oneCamera(t *testing.T) device.Roots {
	t.Helper()

	root := t.TempDir()
	class := filepath.Join(root, "class")
	dev := filepath.Join(root, "devices", "cam")

	for _, d := range []string{dev, filepath.Join(class, "video0")} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}

	for name, v := range map[string]string{"idVendor": "0000", "idProduct": "0001", "serial": "TEST-0"} {
		if err := os.WriteFile(filepath.Join(dev, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink(dev, filepath.Join(class, "video0", "device")); err != nil {
		t.Fatal(err)
	}

	return device.Roots{
		SysClassV4L: class,
		DevDir:      filepath.Join(root, "dev"),
		CheckNode:   func(string, string) bool { return true },
		Classify: func(string) (device.NodeClass, error) {
			return device.NodeClass{Card: "Cam", SinglePlanar: true}, nil
		},
	}
}

func TestFailedOpenIsRetriedWithStartupApply(t *testing.T) {
	roots := oneCamera(t)

	identities, err := device.Discover(roots, slog.New(slog.DiscardHandler))
	if err != nil || len(identities) != 1 {
		t.Fatalf("fixture: %v %v", identities, err)
	}

	key := identities[0].Key
	h := newHarness(t, map[string]string{key: "Default"})

	if err := h.stores.Save(key, &profile.Profile{Name: "Default"}); err != nil {
		t.Fatal(err)
	}

	var allow atomic.Bool

	a := h.newApp(func(o *Options) {
		o.Roots = roots
		o.ScanInterval = 10 * time.Millisecond
		o.OpenBackend = func(domain.DeviceIdentity) (device.Handle, error) {
			if !allow.Load() {
				return nil, fs.ErrPermission
			}

			return fakebackend.New(fakeOptions()), nil
		}
	})

	defer a.Stop()

	a.Start()

	// until reads events up to the first one the predicate accepts.
	until := func(what string, ok func(Event) bool) {
		t.Helper()

		deadline := time.After(2 * time.Second)

		for {
			select {
			case ev := <-h.events:
				if ok(ev) {
					return
				}
			case <-deadline:
				t.Fatalf("no %s", what)
			}
		}
	}

	until("inaccessible camera", func(ev Event) bool {
		d, ok := ev.(DevicesChanged)

		return ok && len(d.Inaccessible) == 1 && d.Inaccessible[0].Node == identities[0].Endpoints[0].Node
	})

	if len(a.Inaccessible()) != 1 {
		t.Fatalf("Inaccessible() = %+v", a.Inaccessible())
	}

	allow.Store(true)

	until("startup apply", func(ev Event) bool {
		f, ok := ev.(ApplyFinished)

		return ok && f.Automatic && f.Key == key
	})

	if len(a.Inaccessible()) != 0 {
		t.Fatalf("still inaccessible: %+v", a.Inaccessible())
	}
}
