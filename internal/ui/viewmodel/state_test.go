package viewmodel

import (
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func TestControlState(t *testing.T) {
	cases := []struct {
		name      string
		connected bool
		desc      domain.ControlDescriptor
		enabled   bool
		reason    string
	}{
		{"usable", true, domain.ControlDescriptor{}, true, ""},
		{"disconnected", false, domain.ControlDescriptor{}, false, "the device is disconnected"},
		{"read-only", true, domain.ControlDescriptor{Flags: domain.FlagReadOnly, RawFlags: 0x0004}, false, "read-only"},
		{"disabled", true, domain.ControlDescriptor{RawFlags: 0x0001}, false, "disabled by the driver"},
		{"grabbed", true, domain.ControlDescriptor{CurFlags: domain.FlagGrabbed}, false, "locked while the device is streaming"},
		{
			"inactive", true,
			domain.ControlDescriptor{CurFlags: domain.FlagInactive},
			false, "not available in the current mode (for example, while an automatic mode is on)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enabled, reason := ControlState(tc.connected, tc.desc)
			if enabled != tc.enabled || reason != tc.reason {
				t.Fatalf("got %v %q", enabled, reason)
			}
		})
	}
}
