package resources

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
)

// Every exported icon must resolve from the embedded set to non-empty SVG
// content — a broken //go:embed pattern or a renamed file must fail here,
// not panic at application startup.
func TestEmbeddedIconsResolve(t *testing.T) {
	icons := []fyne.Resource{
		CameraIcon,
		CameraIconAvailable,
		CameraIconBusy,
		CameraIconPreviewing,
		CameraIconPossible,
		CrosshairIcon,
		StarIcon,
		PowerIcon,
		SunIcon,
		SlidersIcon,
		ThermometerIcon,
		LensIcon,
		ChipIcon,
	}

	if len(icons) == 0 {
		t.Fatal("icon set is empty")
	}

	for _, r := range icons {
		if !strings.HasSuffix(r.Name(), ".svg") {
			t.Fatalf("icon name %q must keep the .svg extension", r.Name())
		}

		content := string(r.Content())
		if !strings.Contains(content, "<svg") || !strings.Contains(content, "</svg>") {
			t.Fatalf("%s: content does not look like SVG: %.40q", r.Name(), content)
		}
	}
}

// The state-colored tray marks must carry EXPLICIT fills: a fill-less copy
// would be silently recolored by themed rendering and the state color
// would disappear (D016/D018 rationale).
func TestStateIconsHaveExplicitFills(t *testing.T) {
	cases := []struct {
		r     fyne.Resource
		color string
	}{
		{CameraIconAvailable, "#3fb950"},
		{CameraIconBusy, "#d29922"},
		{CameraIconPreviewing, "#3b82f6"},
		{CameraIconPossible, "#e3b341"},
	}

	for _, tc := range cases {
		if !strings.Contains(string(tc.r.Content()), `fill="`+tc.color+`"`) {
			t.Fatalf("%s: explicit fill %q missing", tc.r.Name(), tc.color)
		}
	}
}
