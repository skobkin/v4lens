package ui

import (
	"fmt"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2/test"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/profile"
)

// prefsFixture builds an app + preferences window over a temp store seeded
// with the given probe interval.
func prefsFixture(t *testing.T, seedSecs int) (*config.Store, *PreferencesWindow) {
	t.Helper()

	newTestEnv(t)

	fa := test.NewApp()

	dir := t.TempDir()

	cfg := config.NewStore(filepath.Join(dir, "config.yaml"))

	prefs := config.Default()
	prefs.ProbeIntervalSeconds = seedSecs

	if err := cfg.Save(prefs); err != nil {
		t.Fatal(err)
	}

	store := profile.NewStore(filepath.Join(dir, "profiles"), nil)

	a, err := app.New(app.Options{
		Config:      cfg,
		Profiles:    store,
		OpenBackend: func(domain.DeviceIdentity) (device.Handle, error) { return nil, fmt.Errorf("not used") },
	})
	if err != nil {
		t.Fatal(err)
	}

	return cfg, NewPreferencesWindow(fa, a)
}

func TestPreferencesProbeIntervalSeedsAndPersists(t *testing.T) {
	cfg, p := prefsFixture(t, 5)

	if got := p.probeInterval.Selected; got != "5 s" {
		t.Fatalf("select seeded with %q, want %q", got, "5 s")
	}

	p.probeInterval.SetSelected("30 s")
	p.apply()

	got, err := cfg.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	if got.ProbeIntervalSeconds != 30 {
		t.Fatalf("persisted probe interval = %d, want 30", got.ProbeIntervalSeconds)
	}
}

// A stored value outside the offered choices shows as unselected and is
// preserved on apply (mirrors the LogLevel handling).
func TestPreferencesProbeIntervalCustomValuePreserved(t *testing.T) {
	cfg, p := prefsFixture(t, 7)

	if got := p.probeInterval.Selected; got != "" {
		t.Fatalf("select seeded with %q, want unselected for custom value", got)
	}

	p.apply()

	got, err := cfg.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	if got.ProbeIntervalSeconds != 7 {
		t.Fatalf("custom probe interval = %d, want preserved 7", got.ProbeIntervalSeconds)
	}
}

// The active usage probe is opt-in (D019): the checkbox seeds off by
// default, and enabling it persists with the rest of the preference set.
func TestPreferencesProbeActiveSeedsAndPersists(t *testing.T) {
	cfg, p := prefsFixture(t, 2)

	if p.probeActive.Checked {
		t.Fatal("active probe seeded checked; want off (opt-in, D019)")
	}

	p.probeActive.SetChecked(true)
	p.probeInterval.SetSelected("10 s")
	p.apply()

	got, err := cfg.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	if !got.ProbeActive {
		t.Fatal("enabled active probe not persisted")
	}

	if got.ProbeIntervalSeconds != 10 {
		t.Fatalf("probe interval = %d, want 10", got.ProbeIntervalSeconds)
	}
}

// The automatic probe of verified-compatible devices is ON by default
// (D020) and the checkbox is its user-accessible opt-out.
func TestPreferencesAutoProbeKnownSeedsAndPersists(t *testing.T) {
	cfg, p := prefsFixture(t, 2)

	if !p.probeKnown.Checked {
		t.Fatal("auto-probe known-compatible seeded off; want on (default, D020)")
	}

	p.probeKnown.SetChecked(false)
	p.apply()

	got, err := cfg.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	if got.AutoProbeCompatible() {
		t.Fatal("auto-probe opt-out not persisted")
	}
}
