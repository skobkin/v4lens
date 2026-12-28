package app

import (
	"fmt"
	"sync"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/config"
)

func TestConcurrentPreferenceChangesAreAllStored(t *testing.T) {
	h := newHarness(t, nil)
	defer h.app.Stop()

	var wg sync.WaitGroup

	for i := range 20 {
		wg.Go(func() {
			if err := h.app.SetDefaultProfile(fmt.Sprintf("cam-%d", i), "Desk"); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if err := h.app.ChangePrefs(func(p *config.Prefs) { p.ApplyOnStart = !p.ApplyOnStart }); err != nil {
				t.Error(err)
			}
		})
	}

	wg.Wait()

	stored, err := h.cfg.Load()
	if err != nil {
		t.Fatal(err)
	}

	if len(stored.Defaults) != 20 || !stored.ApplyOnStart {
		t.Fatalf("stored = %+v", stored)
	}
}
