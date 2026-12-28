package app

import (
	"context"
	"fmt"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// ownerStub counts how often an apply suspends our preview.
type ownerStub struct{ suspends int }

func (o *ownerStub) SuspendForReconfigure(context.Context, string) (
	func(context.Context, domain.CaptureConfig) error, bool, error,
) {
	o.suspends++

	return func(context.Context, domain.CaptureConfig) error { return nil }, true, nil
}

func TestAutomaticAppliesUseTheirOwnStreamOwner(t *testing.T) {
	for _, automatic := range []bool{true, false} {
		t.Run(fmt.Sprintf("automatic=%t", automatic), func(t *testing.T) {
			h := newHarness(t, map[string]string{testKey: "Desk"})
			h.seedProfile("Desk", nil)

			var asked, unasked ownerStub

			a := h.newApp(func(o *Options) { o.StreamOwner, o.AutomaticStreamOwner = &asked, &unasked })
			defer a.Stop()

			a.deviceAppeared(identityFor(testKey))

			used, other := &asked, &unasked

			if automatic {
				used, other = other, used

				a.applyDefaultProfile(testKey, "reconnect")
			} else if _, err := a.ApplyProfile(testKey, "Desk"); err != nil {
				t.Fatal(err)
			}

			if used.suspends != 1 || other.suspends != 0 {
				t.Fatalf("suspends = %d by the right owner, %d by the other", used.suspends, other.suspends)
			}
		})
	}
}
