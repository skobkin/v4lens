package ui

import (
	"slices"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// stateFlags change with the values of other controls or the streaming
// state; they do not change what a control looks like.
const stateFlags = domain.FlagInactive | domain.FlagGrabbed

// sameLayout reports whether two control lists call for the same widgets, so
// that a refresh only has to update values and enabled state.
func sameLayout(a, b []domain.ControlDescriptor) bool {
	return slices.EqualFunc(a, b, func(x, y domain.ControlDescriptor) bool {
		return x.ID == y.ID && x.Name == y.Name && x.Type == y.Type && x.ClassName == y.ClassName &&
			x.Min == y.Min && x.Max == y.Max && x.Step == y.Step && x.Elems == y.Elems &&
			x.Flags&^stateFlags == y.Flags&^stateFlags &&
			slices.Equal(x.MenuItems, y.MenuItems)
	})
}
