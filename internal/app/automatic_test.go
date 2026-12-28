package app

import (
	"os"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/profile"
)

func TestUnreadableDefaultProfileIsPublished(t *testing.T) {
	for name, content := range map[string]string{"missing": "", "malformed": "name: [unclosed"} {
		t.Run(name, func(t *testing.T) {
			a, _, events := hookApp(t, nil)

			if content != "" {
				if err := a.ProfileStore().Save(testKey, &profile.Profile{Name: "Desk"}); err != nil {
					t.Fatal(err)
				}

				path, err := a.ProfileStore().Path(testKey, "Desk")
				if err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			if err := a.SetDefaultProfile(testKey, "Desk"); err != nil {
				t.Fatal(err)
			}

			prefs := a.Prefs()
			prefs.NotifyApplyIssues = true

			if err := a.UpdatePrefs(prefs); err != nil {
				t.Fatal(err)
			}

			drainExisting(events)

			for i, wantNotify := range []bool{true, false} {
				a.applyDefaultProfile(testKey, "reconnect")

				got := drainExisting(events)

				ev, ok := lastOf[ApplyFinished](got)
				if !ok || !ev.Automatic || ev.Notify != wantNotify {
					t.Fatalf("apply %d: %+v (found %v)", i, ev, ok)
				}

				r := ev.Result
				if r.Status != profile.StatusTotalFailure || r.Profile != "Desk" || r.Key != testKey ||
					r.Capture.Status != profile.StepFailed || r.Capture.Reason == "" {
					t.Fatalf("result: %+v", r)
				}

				if countKind[ControlsSnapshot](got) != 1 {
					t.Fatal("no refresh")
				}
			}
		})
	}
}
