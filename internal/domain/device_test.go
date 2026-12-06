package domain

import "testing"

// TestDeviceStatusString: the UI vocabulary comes from the domain — every
// state must render its truthful name, including the explicitly uncertain
// Possibly-in-use (D018), which must stay visibly distinct from Busy.
func TestDeviceStatusString(t *testing.T) {
	cases := map[DeviceStatus]string{
		StatusDisconnected: "Disconnected",
		StatusAvailable:    "Available",
		StatusPreviewing:   "Previewing",
		StatusBusy:         "Busy",
		StatusPossibleUse:  "Possibly in use",
		DeviceStatus(99):   "Unknown",
	}

	for s, want := range cases {
		if got := s.String(); got != want {
			t.Fatalf("String(%d) = %q, want %q", int(s), got, want)
		}
	}
}
