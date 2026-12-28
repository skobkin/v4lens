package ui

import (
	"slices"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// stateFlags change with the values of other controls or the streaming
// state; they do not change what a control looks like. Automatic modes mark
// the controls they drive as volatile.
const stateFlags = domain.FlagInactive | domain.FlagGrabbed | domain.FlagVolatile

// sameLayout reports whether two control lists call for the same widgets, so
// that a refresh only has to update values and enabled state.
func sameLayout(a, b []domain.ControlDescriptor) bool {
	return slices.EqualFunc(a, b, sameControl)
}

// sameControl reports whether a write made for one descriptor still fits the
// other.
func sameControl(x, y domain.ControlDescriptor) bool {
	return x.ID == y.ID && x.Name == y.Name && x.Type == y.Type && x.ClassName == y.ClassName &&
		x.Min == y.Min && x.Max == y.Max && x.Step == y.Step && x.Elems == y.Elems &&
		x.Flags&^stateFlags == y.Flags&^stateFlags &&
		slices.Equal(x.MenuItems, y.MenuItems)
}
