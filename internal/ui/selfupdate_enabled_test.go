//go:build !no_selfupdate

package ui

import (
	"path/filepath"
	"testing"

	"github.com/skobkin/go4updates/selfupdate"

	"git.skobk.in/skobkin/v4lens/internal/buildinfo"
)

func TestSetupSelfUpdate(t *testing.T) {
	tests := []struct {
		name        string
		executable  string
		wantRestart bool
	}{
		{name: "known executable", executable: filepath.Join(t.TempDir(), "v4lens"), wantRestart: true},
		// Without the startup path there is nothing safe to relaunch.
		{name: "unknown executable", executable: "", wantRestart: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, _, _ := newUpdateFixture(t)
			m := f.window

			m.setupSelfUpdate(tc.executable)

			if m.upd.guard == nil || m.upd.selfUpdate.Updater != m.upd.guard {
				t.Fatal("expected the dialog to update through the install guard")
			}

			if m.upd.selfUpdate.Disabled || m.upd.selfUpdate.OnApplied == nil || m.upd.cleanup == nil {
				t.Fatalf("self-update = %+v, want it enabled with outcome logging and cleanup", m.upd.selfUpdate)
			}

			if got := m.upd.selfUpdate.Restart != nil; got != tc.wantRestart {
				t.Fatalf("restart offered = %v, want %v", got, tc.wantRestart)
			}
		})
	}
}

// The names GoReleaser publishes (D017) must keep matching the name
// self-update looks for.
func TestReleaseAssetNamesMatch(t *testing.T) {
	name := "v4lens_0.2.0_linux_amd64.tar.gz"

	if !selfupdate.MatchAssetName(name, buildinfo.ExecutableName, "linux", "amd64") {
		t.Errorf("asset %q does not match linux/amd64", name)
	}

	if !selfupdate.MatchAssetName(name, "v4lens", "linux", "amd64") {
		t.Errorf("asset %q does not match the literal app name", name)
	}
}
