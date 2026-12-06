package ui

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// trayDevice builds one device view with the given status.
func trayDevice(status domain.DeviceStatus, connected bool) app.DeviceView {
	return app.DeviceView{Identity: syntheticIdentity(), Status: status, Connected: connected}
}

// TestTrayIconAggregate: the single tray mark aggregates all devices by
// their EFFECTIVE status — any busy wins, then any previewing, then any
// available; a device whose resolved status is Disconnected never
// contributes green, even while the scanner still lists it as connected;
// no usable device keeps the neutral themed mark (D018).
func TestTrayIconAggregate(t *testing.T) {
	cases := []struct {
		name     string
		devices  []app.DeviceView
		wantName string // expected static resource name ("" = themed neutral)
		themed   bool
	}{
		{"no devices", nil, "", true},
		{"disconnected only", []app.DeviceView{trayDevice(domain.StatusDisconnected, false)}, "", true},
		// Disconnected is judged from the effective status, not from
		// Connected: a Disconnected status must not turn the tray green
		// even when the Connected flag is still set.
		{"disconnected status but Connected flag set", []app.DeviceView{trayDevice(domain.StatusDisconnected, true)}, "", true},
		{"available", []app.DeviceView{trayDevice(domain.StatusAvailable, true)}, "camera-available.svg", false},
		{"disconnected status beside available", []app.DeviceView{
			trayDevice(domain.StatusDisconnected, true),
			trayDevice(domain.StatusAvailable, true),
		}, "camera-available.svg", false},
		{"previewing", []app.DeviceView{trayDevice(domain.StatusPreviewing, true)}, "camera-previewing.svg", false},
		// The explicitly uncertain Possibly-in-use state (D018) has its own
		// mark and ranks below confirmed Busy but above our own Previewing.
		{"possibly in use", []app.DeviceView{trayDevice(domain.StatusPossibleUse, true)}, "camera-possible.svg", false},
		{"busy wins over possibly in use", []app.DeviceView{
			trayDevice(domain.StatusPossibleUse, true),
			trayDevice(domain.StatusBusy, true),
		}, "camera-busy.svg", false},
		{"possibly in use wins over previewing", []app.DeviceView{
			trayDevice(domain.StatusPreviewing, true),
			trayDevice(domain.StatusPossibleUse, true),
		}, "camera-possible.svg", false},
		{"busy wins over previewing", []app.DeviceView{
			trayDevice(domain.StatusPreviewing, true),
			trayDevice(domain.StatusBusy, true),
		}, "camera-busy.svg", false},
		{"previewing wins over available", []app.DeviceView{
			trayDevice(domain.StatusAvailable, true),
			trayDevice(domain.StatusPreviewing, true),
		}, "camera-previewing.svg", false},
		{"disconnected ignored beside busy", []app.DeviceView{
			trayDevice(domain.StatusDisconnected, false),
			trayDevice(domain.StatusBusy, true),
		}, "camera-busy.svg", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := trayIconFor(tc.devices)

			if tc.themed {
				if _, ok := r.(*theme.ThemedResource); !ok {
					t.Fatalf("resource %T, want themed neutral mark", r)
				}

				return
			}

			if r.Name() != tc.wantName {
				t.Fatalf("icon = %q, want %q", r.Name(), tc.wantName)
			}

			// State icons must keep their explicit fill: a themed-wrapped
			// variant would recolor the state away at render time.
			if _, ok := r.(*fyne.StaticResource); !ok {
				t.Fatalf("state icon %q must be a static resource, got %T", r.Name(), r)
			}
		})
	}
}
