//go:build no_selfupdate

package ui

import (
	"context"
	"testing"
)

func TestSetupSelfUpdateDisabledBuild(t *testing.T) {
	f, _, _ := newUpdateFixture(t)
	m := f.window

	m.setupSelfUpdate("/opt/v4lens")

	if !m.upd.selfUpdate.Disabled || m.upd.selfUpdate.DisabledReason == "" {
		t.Fatalf("self-update = %+v, want it disabled with a reason", m.upd.selfUpdate)
	}

	if m.upd.selfUpdate.Updater != nil || m.upd.selfUpdate.Restart != nil || m.upd.guard != nil {
		t.Fatalf("self-update = %+v, want no updater wiring", m.upd.selfUpdate)
	}

	if err := m.upd.cleanup(context.Background()); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
}
