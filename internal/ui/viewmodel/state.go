package viewmodel

import "git.skobk.in/skobkin/v4lens/internal/domain"

// rawFlagDisabled is V4L2_CTRL_FLAG_DISABLED, which has no normalized form.
const rawFlagDisabled = 0x0001

// ControlState tells whether a control can be operated and, if not, why.
func ControlState(connected bool, d domain.ControlDescriptor) (enabled bool, reason string) {
	switch {
	case !connected:
		return false, "the device is disconnected"
	case d.Flags.Has(domain.FlagReadOnly):
		return false, "read-only"
	case (d.RawFlags|d.RawCurFlg)&rawFlagDisabled != 0:
		return false, "disabled by the driver"
	case d.CurFlags.Has(domain.FlagGrabbed):
		return false, "locked while the device is streaming"
	case d.CurFlags.Has(domain.FlagInactive):
		return false, "not available in the current mode (for example, while an automatic mode is on)"
	default:
		return true, ""
	}
}
