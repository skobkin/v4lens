package domain

import "testing"

// TestDeviceStatusString: the UI vocabulary comes from the domain — every
// state must render its truthful name, including the explicitly uncertain
// Possibly-in-use (D019), which must stay visibly distinct from Busy.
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

func TestControlReadable(t *testing.T) {
	for name, tc := range map[string]struct {
		d    ControlDescriptor
		want bool
	}{
		"integer":     {ControlDescriptor{Type: TypeInteger}, true},
		"read-only":   {ControlDescriptor{Type: TypeInteger, Flags: FlagReadOnly}, true},
		"inactive":    {ControlDescriptor{Type: TypeInteger, CurFlags: FlagInactive}, true},
		"write-only":  {ControlDescriptor{Type: TypeInteger, Flags: FlagWriteOnly}, false},
		"button":      {ControlDescriptor{Type: TypeButton}, false},
		"array":       {ControlDescriptor{Type: TypeU8, Elems: 4}, false},
		"unsupported": {ControlDescriptor{Type: TypeUnsupported}, false},
	} {
		if got := tc.d.Readable(); got != tc.want {
			t.Errorf("%s: Readable() = %v, want %v", name, got, tc.want)
		}
	}
}
