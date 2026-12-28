package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// visibleText joins the labels on screen below o.
func visibleText(o fyne.CanvasObject) string {
	var out []string

	if o.Visible() {
		for _, c := range test.LaidOutObjects(o) {
			if l, ok := c.(*widget.Label); ok && l.Visible() {
				out = append(out, l.Text)
			}
		}
	}

	return strings.Join(out, "\n")
}

func TestEmptyWindowSaysWhy(t *testing.T) {
	f := newUIFixture(t)
	m := f.window

	for name, tc := range map[string]struct {
		cameras []app.InaccessibleCamera
		want    []string
	}{
		"nothing": {want: []string{"No camera found", "Connect a camera; it appears here automatically."}},
		"permission": {
			cameras: []app.InaccessibleCamera{{Name: "Cam A", Node: "/dev/video0", Reason: "open: permission denied", Permission: true}},
			want:    []string{"Cam A", "/dev/video0", "permission denied", "video group", "log in again"},
		},
		"busy": {
			cameras: []app.InaccessibleCamera{{Name: "Cam B", Node: "/dev/video2", Reason: "device busy", Busy: true}},
			want:    []string{"Cam B", "in use"},
		},
	} {
		m.onEvent(app.DevicesChanged{Inaccessible: tc.cameras})

		text := visibleText(m.empty.object)
		if m.tabs.Visible() {
			t.Fatalf("%s: the tabs are still shown", name)
		}

		for _, w := range tc.want {
			if !strings.Contains(text, w) {
				t.Fatalf("%s: %q lacks %q", name, text, w)
			}
		}
	}

	m.onEvent(f.deviceEvent())

	if !m.tabs.Visible() || m.empty.object.Visible() || m.accessHint.Visible() {
		t.Fatal("a camera must bring the tabs back")
	}
}

func TestUnopenableCameraIsHintedNextToAWorkingOne(t *testing.T) {
	f := newUIFixture(t)
	m := f.window

	ev := f.deviceEvent()
	ev.Inaccessible = []app.InaccessibleCamera{{Name: "Cam B", Node: "/dev/video2", Permission: true}}
	m.onEvent(ev)

	if !m.tabs.Visible() || !m.accessHint.Visible() || m.accessHint.Text != "1 camera cannot be opened" {
		t.Fatalf("hint %t %q", m.accessHint.Visible(), m.accessHint.Text)
	}

	test.Tap(m.accessHint)

	if text := overlayText(m); !strings.Contains(text, "Cam B") || !strings.Contains(text, "video group") {
		t.Fatalf("details = %q", text)
	}
}

func TestNewWindowWithoutCameraIsNotBlank(t *testing.T) {
	m := newUIFixture(t).window

	if got := visibleText(m.empty.object); !strings.Contains(got, "No camera found") {
		t.Fatalf("text = %q", got)
	}

	if m.tabs.Visible() || m.footerMsg.Text != "" {
		t.Fatalf("tabs %t, footer %q", m.tabs.Visible(), m.footerMsg.Text)
	}
}

// The window is created after discovery has already reported its cameras.
func TestCamerasFoundBeforeTheWindowStartsAreNamed(t *testing.T) {
	r := newControlRigWith(t, nil, rigCamera("Cam A"))
	r.a.Stop()

	a, err := app.New(app.Options{
		Config:       config.NewStore(filepath.Join(t.TempDir(), "config.yaml")),
		Profiles:     r.store,
		ScanInterval: 10 * time.Millisecond,
		OpenBackend: func(domain.DeviceIdentity) (device.Handle, error) {
			return nil, os.ErrPermission
		},
		Roots: r.roots,
	})
	if err != nil {
		t.Fatal(err)
	}

	a.Start()
	t.Cleanup(a.Stop)

	deadline := time.Now().Add(10 * time.Second)
	for len(a.Inaccessible()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the camera was not reported")
		}

		time.Sleep(5 * time.Millisecond)
	}

	m := NewMainWindow(r.m.fa, a, r.m.dirs, discardLogger())
	// Queued and run here: results also arrive from other goroutines.
	r.m = m
	m.Dispatch = func(fn func()) { r.q <- fn }
	m.Start()
	t.Cleanup(m.stopMessageTimer)
	r.drain(100 * time.Millisecond)

	if got := visibleText(m.empty.object); !strings.Contains(got, "Camera cannot be opened") {
		t.Fatalf("text = %q", got)
	}
}
