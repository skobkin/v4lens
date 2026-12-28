package app

import (
	"context"
	"errors"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// canceledLate is a context whose cancellation is only seen by asking: the
// race in which a grant wins over the cancellation.
type canceledLate struct{ context.Context }

func (canceledLate) Done() <-chan struct{} { return nil }
func (canceledLate) Err() error            { return context.Canceled }

func TestWritesAndControlSnapshotsAreOrdered(t *testing.T) {
	a, _, events := hookApp(t, func(*hookHandle) {})
	drainExisting(events)

	snapshot := func() uint64 {
		a.RefreshControls(testKey)

		s, ok := lastOf[ControlsSnapshot](drainExisting(events))
		if !ok {
			t.Fatal("no controls snapshot")
		}

		return s.Seq
	}
	v := domain.NewIntValue(idBrightness, domain.TypeInteger, 3)

	before := snapshot()

	wr, err := a.WriteControl(context.Background(), testKey, idBrightness, v)
	if err != nil {
		t.Fatal(err)
	}

	between := snapshot()

	exclusive, err := a.WriteControlExclusive(context.Background(), testKey, idBrightness, v)
	if err != nil {
		t.Fatal(err)
	}

	after := snapshot()

	if before >= wr.Seq || wr.Seq >= between || between >= exclusive.Seq || exclusive.Seq >= after {
		t.Fatalf("order: %d %d %d %d %d", before, wr.Seq, between, exclusive.Seq, after)
	}
}

func TestExclusiveWriteCanceledAtTheGrantIsNotMade(t *testing.T) {
	a, h, _ := hookApp(t, func(*hookHandle) {})

	_, err := a.WriteControlExclusive(canceledLate{context.Background()}, testKey, idBrightness,
		domain.NewIntValue(idBrightness, domain.TypeInteger, 9))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}

	if s, _ := h.FindControl(idBrightness); s.Value == 9 {
		t.Fatal("the canceled write reached the device")
	}
}
