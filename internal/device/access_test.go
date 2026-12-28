package device

import (
	"bytes"
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func nextEvent(t *testing.T, sc *Scanner) DeviceEvent {
	t.Helper()

	select {
	case ev := <-sc.Events():
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("no scanner event")

		return DeviceEvent{}
	}
}

func TestDiscoverWithoutVideoClass(t *testing.T) {
	roots := fixture(t)
	roots.SysClassV4L = filepath.Join(roots.DevDir, "absent")

	got, err := Discover(roots, slog.New(slog.DiscardHandler))
	if err != nil || len(got) != 0 {
		t.Fatalf("Discover = %v, %v; want no devices", got, err)
	}
}

func TestScannerLogsARepeatedProblemOnce(t *testing.T) {
	roots := fixture(t)

	var scans atomic.Int32

	roots.Classify = func(string) (NodeClass, error) {
		scans.Add(1)

		return NodeClass{}, context.DeadlineExceeded
	}

	out := &lockedBuffer{}
	sc := NewScanner(roots, slog.New(slog.NewTextHandler(out, nil)), time.Millisecond)
	sc.Start()

	for deadline := time.Now().Add(2 * time.Second); scans.Load() < 10; {
		if time.Now().After(deadline) {
			t.Fatal("scanner not scanning")
		}

		time.Sleep(time.Millisecond)
	}

	sc.Stop()

	// Two nodes, one warning each.
	if n := strings.Count(out.String(), "classification failed"); n != 2 {
		t.Fatalf("logged %d times:\n%s", n, out)
	}
}

func TestScannerReportsInaccessibleCamera(t *testing.T) {
	roots := fixture(t)
	classify := roots.Classify

	var denied atomic.Bool

	denied.Store(true)

	roots.Classify = func(node string) (NodeClass, error) {
		if denied.Load() {
			return NodeClass{}, &fs.PathError{Op: "open", Path: node, Err: fs.ErrPermission}
		}

		return classify(node)
	}

	if err := os.WriteFile(filepath.Join(roots.SysClassV4L, "video0", "name"), []byte("Locked Cam\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sc := NewScanner(roots, nil, 10*time.Millisecond)
	sc.Start()

	defer sc.Stop()

	if ev := nextEvent(t, sc); ev.Kind != DeviceAccessChanged {
		t.Fatalf("event = %+v", ev)
	}

	// Both nodes belong to one camera.
	got := sc.Inaccessible()
	if len(got) != 1 || got[0].Name != "Locked Cam" || got[0].Node != filepath.Join(roots.DevDir, "video0") || got[0].Err == nil {
		t.Fatalf("inaccessible = %+v", got)
	}

	denied.Store(false)

	seen := map[DeviceEventKind]bool{}

	for range 2 {
		seen[nextEvent(t, sc).Kind] = true
	}

	if !seen[DeviceAccessChanged] || !seen[DeviceAddedInitial] || len(sc.Inaccessible()) != 0 {
		t.Fatalf("after access: %v, %+v", seen, sc.Inaccessible())
	}
}

func TestScannerRetryKeepsEventKind(t *testing.T) {
	sc := NewScanner(fixture(t), nil, 10*time.Millisecond)
	sc.Start()

	defer sc.Stop()

	first := nextEvent(t, sc)
	sc.Retry(first)

	again := nextEvent(t, sc)
	if again.Kind != DeviceAddedInitial || again.Identity.Key != first.Identity.Key {
		t.Fatalf("retried event = %+v", again)
	}

	// Without another request it stays quiet.
	select {
	case ev := <-sc.Events():
		t.Fatalf("unexpected event %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}
