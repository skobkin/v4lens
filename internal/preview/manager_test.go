package preview

import (
	"context"
	"testing"
	"time"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// TestManagerStreamingKeys: the status monitor's suppression seam reports
// exactly the pipelines holding the streaming lane or suspended for a
// reconfiguration — and drops keys once their pipeline is gone.
func TestManagerStreamingKeys(t *testing.T) {
	op := newFakeOpener()
	m := NewManager(op.open, nil)

	if got := m.StreamingKeys(); got != nil {
		t.Fatalf("empty manager keys = %v, want nil", got)
	}

	// Created but never started: not streaming.
	if got := m.PipelineFor("dev-a"); got == nil {
		t.Fatal("PipelineFor returned nil")
	}

	if got := m.StreamingKeys(); got != nil {
		t.Fatalf("idle pipeline keys = %v, want nil", got)
	}

	p := m.PipelineFor("dev-b")
	p.renderEvery = 5 * time.Millisecond

	if err := p.Start(context.Background(), domain.CaptureConfig{FourCC: "UYVY", Width: 4, Height: 2}); err != nil {
		t.Fatal(err)
	}

	// startGeneration marks the state streaming before the fd opens; the
	// opened fake stream just proves the generation really runs.
	_ = op.waitOpened(t)

	if got := m.StreamingKeys(); len(got) != 1 || got[0] != "dev-b" {
		t.Fatalf("streaming keys = %v, want [dev-b]", got)
	}

	// Suspend for reconfiguration: the lane is still ours (frozen), so the
	// key must stay reported — a probe would race the resume.
	resume, owned, err := m.SuspendForReconfigure(context.Background(), "dev-b")
	if err != nil || !owned || resume == nil {
		t.Fatalf("suspend: owned=%v err=%v", owned, err)
	}

	waitState(t, p, StateFrozen)

	if got := m.StreamingKeys(); len(got) != 1 || got[0] != "dev-b" {
		t.Fatalf("frozen keys = %v, want [dev-b]", got)
	}

	if rerr := resume(context.Background(), domain.CaptureConfig{FourCC: "UYVY", Width: 4, Height: 2}); rerr != nil {
		t.Fatalf("resume: %v", rerr)
	}

	if st, _ := p.State(); st != StateStreaming {
		t.Fatalf("state after resume = %v, want Streaming", st)
	}

	if got := m.StreamingKeys(); len(got) != 1 || got[0] != "dev-b" {
		t.Fatalf("resumed keys = %v, want [dev-b]", got)
	}

	m.StopKey("dev-b")

	if got := m.StreamingKeys(); got != nil {
		t.Fatalf("keys after StopKey = %v, want nil", got)
	}
}

// TestManagerHeldKeys: probe suppression reports every pipeline that still
// holds the capture lane — streaming/frozen like StreamingKeys, and also
// failed pipelines whose stream fd stays held until Stop.
func TestManagerHeldKeys(t *testing.T) {
	op := newFakeOpener()
	m := NewManager(op.open, nil)

	if got := m.HeldKeys(); got != nil {
		t.Fatalf("empty manager held = %v, want nil", got)
	}

	// Created but never started: holds nothing.
	_ = m.PipelineFor("dev-a")

	if got := m.HeldKeys(); got != nil {
		t.Fatalf("idle pipeline held = %v, want nil", got)
	}

	p := m.PipelineFor("dev-b")
	p.renderEvery = 5 * time.Millisecond

	if err := p.Start(context.Background(), domain.CaptureConfig{FourCC: "UYVY", Width: 4, Height: 2}); err != nil {
		t.Fatal(err)
	}

	_ = op.waitOpened(t)

	if got := m.HeldKeys(); len(got) != 1 || got[0] != "dev-b" {
		t.Fatalf("streaming held = %v, want [dev-b]", got)
	}

	resume, owned, err := m.SuspendForReconfigure(context.Background(), "dev-b")
	if err != nil || !owned || resume == nil {
		t.Fatalf("suspend: owned=%v err=%v", owned, err)
	}

	waitState(t, p, StateFrozen)

	if got := m.HeldKeys(); len(got) != 1 || got[0] != "dev-b" {
		t.Fatalf("frozen held = %v, want [dev-b]", got)
	}

	if rerr := resume(context.Background(), domain.CaptureConfig{FourCC: "UYVY", Width: 4, Height: 2}); rerr != nil {
		t.Fatalf("resume: %v", rerr)
	}

	// resume flips the state synchronously (startGeneration).
	if st, _ := p.State(); st != StateStreaming {
		t.Fatalf("state after resume = %v, want Streaming", st)
	}

	if got := m.HeldKeys(); len(got) != 1 || got[0] != "dev-b" {
		t.Fatalf("held after resume = %v, want [dev-b]", got)
	}

	m.StopKey("dev-b")

	if got := m.HeldKeys(); got != nil {
		t.Fatalf("held after StopKey = %v, want nil", got)
	}
}
