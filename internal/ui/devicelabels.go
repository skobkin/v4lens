package ui

import (
	"fmt"

	"git.skobk.in/skobkin/v4lens/internal/app"
)

// deviceLabels returns the name of every device as the selector, tray,
// dialogs and notifications show it, in the order of devices. Cameras of one
// name are numbered in that order, which is by stable key.
func deviceLabels(devices []app.DeviceView) []string {
	labels := make([]string, len(devices))
	used := map[string]bool{}

	for i, d := range devices {
		name := d.Identity.DisplayName

		for n := 2; used[name]; n++ {
			name = fmt.Sprintf("%s (%d)", d.Identity.DisplayName, n)
		}

		used[name] = true

		if !d.Connected {
			name += " (disconnected)"
		}

		labels[i] = name
	}

	return labels
}
