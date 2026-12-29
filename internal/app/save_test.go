package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

const idContrast = 0x00980901

func profileFile(t *testing.T, a *App, name string) []byte {
	t.Helper()

	path, err := a.ProfileStore().Path(testKey, name)
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path) //nolint:gosec // test file under the temp store
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func savedValue(t *testing.T, a *App, name string, id uint32) (int64, bool) {
	t.Helper()

	p, err := a.ProfileStore().Load(testKey, name)
	if err != nil {
		t.Fatal(err)
	}

	for _, s := range p.Controls {
		if s.ID == id {
			return s.Value.Int, true
		}
	}

	return 0, false
}

func TestSaveKeepsTheOldValueOfAnUnreadableControl(t *testing.T) {
	a, h, _ := hookApp(t, nil)

	if unread, err := a.SaveProfile(testKey, "Desk"); err != nil || len(unread) != 0 {
		t.Fatalf("save: %v %v", unread, err)
	}

	h.set(func() { h.readErr[idContrast] = errors.New("boom") })

	unread, err := a.SaveProfile(testKey, "Desk")
	if err != nil || !slices.Equal(unread, []string{"Contrast"}) {
		t.Fatalf("resave: unread = %q, %v", unread, err)
	}

	if v, ok := savedValue(t, a, "Desk", idContrast); !ok || v != 128 {
		t.Fatalf("old value lost: %d %v", v, ok)
	}

	// Without an earlier profile there is nothing to keep.
	unread, err = a.SaveProfile(testKey, "New")
	if err != nil || !slices.Equal(unread, []string{"Contrast"}) {
		t.Fatalf("new save: unread = %q, %v", unread, err)
	}

	if _, ok := savedValue(t, a, "New", idContrast); ok {
		t.Fatal("unreadable control invented")
	}
}

func TestSaveFailsAndKeepsTheFile(t *testing.T) {
	for name, breakIt := range map[string]func(*App, *hookHandle){
		"closed handle": func(_ *App, h *hookHandle) { h.readErr[idContrast] = unix.EBADF },
		"closed file":   func(_ *App, h *hookHandle) { h.readErr[idContrast] = fs.ErrClosed },
		"every control fails": func(_ *App, h *hookHandle) {
			for id := range uint32(0x100) {
				h.readErr[0x00980900+id] = errors.New("boom")
			}
		},
		// The reads still succeed, but the camera is gone.
		"unplugged": func(a *App, h *hookHandle) {
			h.afterRead = func(uint32) { a.deviceDisappeared(testKey) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, _ := hookApp(t, nil)

			if _, err := a.SaveProfile(testKey, "Desk"); err != nil {
				t.Fatal(err)
			}

			before := profileFile(t, a, "Desk")

			if _, err := a.WriteControl(context.Background(), testKey, idBrightness, domain.NewIntValue(idBrightness, domain.TypeInteger, 9)); err != nil {
				t.Fatal(err)
			}

			h.set(func() { breakIt(a, h) })

			if _, err := a.SaveProfile(testKey, "Desk"); err == nil {
				t.Fatal("save succeeded")
			}

			if !bytes.Equal(before, profileFile(t, a, "Desk")) {
				t.Fatal("profile file changed")
			}
		})
	}
}

func TestReadFailureWarnsOncePerConnection(t *testing.T) {
	a, h, _ := hookApp(t, nil)

	var out bytes.Buffer

	a.log = slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))

	h.set(func() { h.readErr[idContrast] = errors.New("boom") })

	count := func(level string) int {
		n := 0

		for line := range strings.Lines(out.String()) {
			if strings.Contains(line, "control read failed") && strings.Contains(line, "level="+level) {
				n++
			}
		}

		return n
	}

	a.RefreshControls(testKey)
	a.RefreshControls(testKey)

	if count("WARN") != 1 || count("DEBUG") != 1 {
		t.Fatalf("warn=%d debug=%d", count("WARN"), count("DEBUG"))
	}

	a.deviceDisappeared(testKey)
	a.deviceAppeared(identityFor(testKey))

	if count("WARN") != 2 {
		t.Fatalf("no warning after reconnect: warn=%d", count("WARN"))
	}
}

func TestSaveWithUnreadableFormat(t *testing.T) {
	a, h, _ := hookApp(t, nil)

	if _, err := a.SaveProfile(testKey, "Desk"); err != nil {
		t.Fatal(err)
	}

	capture := func(name string) *domain.CaptureConfig {
		t.Helper()

		p, err := a.ProfileStore().Load(testKey, name)
		if err != nil {
			t.Fatal(err)
		}

		return p.Capture
	}
	before := *capture("Desk")

	h.set(func() { h.activeErr = errors.New("boom") })

	for _, name := range []string{"Desk", "New"} {
		unread, err := a.SaveProfile(testKey, name)
		if err != nil || !slices.Equal(unread, []string{UnreadCaptureFormat}) {
			t.Fatalf("%s: unread = %q, %v", name, unread, err)
		}
	}

	if got := capture("Desk"); got == nil || !got.Equal(before) {
		t.Fatalf("capture section lost: %+v", got)
	}

	if got := capture("New"); got != nil {
		t.Fatalf("capture invented: %+v", got)
	}

	// A device that cannot report a format at all is not a failed read.
	h.set(func() { h.activeErr = fmt.Errorf("G_FMT: %w", domain.ErrUnsupported) })

	for _, name := range []string{"Desk", "Other"} {
		if unread, err := a.SaveProfile(testKey, name); err != nil || len(unread) != 0 {
			t.Fatalf("%s: unread = %q, %v", name, unread, err)
		}
	}

	if capture("Desk") == nil || capture("Other") != nil {
		t.Fatal("unsupported format changed the capture sections")
	}
}

// A format applied after Save was asked for must not end up in the profile.
func TestSaveIsNotOvertakenByALaterFormatApply(t *testing.T) {
	a, h, _ := hookApp(t, nil)

	save, _ := a.BeginSave(testKey, "Desk")
	applied := make(chan error, 1)

	go func() {
		_, err := a.ApplyFormat(testKey, domain.CaptureConfig{FourCC: "UYVY", Width: 640, Height: 480})
		applied <- err
	}()

	// Long enough for an apply that does not wait to reach the device.
	time.Sleep(50 * time.Millisecond)

	if _, err := save(); err != nil {
		t.Fatal(err)
	}

	if err := await(t, applied, "format apply"); err != nil {
		t.Fatal(err)
	}

	p, err := a.ProfileStore().Load(testKey, "Desk")
	if err != nil {
		t.Fatal(err)
	}

	if p.Capture == nil || p.Capture.Width != 1280 {
		t.Fatalf("saved capture = %+v", p.Capture)
	}

	if cfg, err := h.ActiveCaptureConfig(context.Background()); err != nil || cfg.Width != 640 {
		t.Fatalf("active = %+v, %v", cfg, err)
	}
}
