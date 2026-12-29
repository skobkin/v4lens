package viewmodel

import (
	"context"
	"fmt"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func testCaps() ([]domain.InputInfo, []domain.FormatDesc, domain.CaptureConfig) {
	inputs := []domain.InputInfo{
		{Index: 0, Name: "Camera"},
		{Index: 1, Name: "Component"},
	}

	formats := []domain.FormatDesc{
		{
			FourCC: "MJPG",
			Sizes: []domain.FrameSize{
				{Type: domain.FrameSizeDiscrete, Width: 1920, Height: 1080},
				{Type: domain.FrameSizeDiscrete, Width: 1280, Height: 720},
			},
		},
		{
			FourCC: "UYVY",
			Sizes: []domain.FrameSize{
				{Type: domain.FrameSizeDiscrete, Width: 640, Height: 480},
			},
		},
		{
			FourCC: "NV12",
			Sizes: []domain.FrameSize{
				{Type: domain.FrameSizeStepwise, MinW: 160, MaxW: 1920, StepW: 2, MinH: 120, MaxH: 1080, StepH: 2},
			},
		},
	}

	active := domain.CaptureConfig{
		Input: 0, FourCC: "MJPG", Width: 1920, Height: 1080,
		Interval: &domain.FrameInterval{Num: 1, Den: 60},
	}

	return inputs, formats, active
}

func TestFormatVMInitialStageMatchesActive(t *testing.T) {
	inputs, formats, active := testCaps()

	vm := NewFormatVM(inputs, formats, active, true, nil, nil)

	if vm.Dirty() {
		t.Fatal("fresh VM must not be dirty")
	}

	if got := vm.Staged(); !got.Equal(active) {
		t.Fatalf("staged = %+v, want active", got)
	}
}

func TestFormatVMCascadeSelectsValidCombos(t *testing.T) {
	inputs, formats, active := testCaps()

	vm := NewFormatVM(inputs, formats, active, true, nil, nil)

	// MJPG: two discrete sizes.
	if err := vm.SelectFormat("MJPG"); err != nil {
		t.Fatal(err)
	}

	choices := vm.SizeChoices()
	if len(choices) != 2 {
		t.Fatalf("size choices = %d, want 2", len(choices))
	}

	if err := vm.SelectSize(1280, 720); err != nil {
		t.Fatal(err)
	}

	if vm.Staged().Width != 1280 || vm.Staged().Height != 720 {
		t.Fatalf("staged size wrong: %+v", vm.Staged())
	}

	if !vm.Dirty() {
		t.Fatal("staged size differs from active -> dirty")
	}

	// A size the device never reported is rejected.
	if err := vm.SelectSize(100, 100); err == nil {
		t.Fatal("invalid size accepted")
	}

	// Switching formats resets to that format's first capability.
	if err := vm.SelectFormat("UYVY"); err != nil {
		t.Fatal(err)
	}

	if vm.Staged().Width != 640 || vm.Staged().Height != 480 {
		t.Fatalf("format switch must pick its first size: %+v", vm.Staged())
	}
}

func TestFormatVMStepwiseBounds(t *testing.T) {
	inputs, formats, active := testCaps()

	vm := NewFormatVM(inputs, formats, active, true, nil, nil)

	if err := vm.SelectFormat("NV12"); err != nil {
		t.Fatal(err)
	}

	// Current 1280x720 fits the stepwise bounds.
	if err := vm.SelectSize(1280, 720); err != nil {
		t.Fatal(err)
	}

	if vm.Staged().Width != 1280 || vm.Staged().Height != 720 {
		t.Fatalf("stepwise in-bounds selection lost: %+v", vm.Staged())
	}

	// Out-of-bounds rejected.
	if err := vm.SelectSize(9999, 720); err == nil {
		t.Fatal("out-of-bounds size accepted")
	}

	// Discrete sizes remain for discrete formats; NV12 has none.
	for _, s := range vm.SizeChoices() {
		if s.Type != domain.FrameSizeStepwise {
			t.Fatalf("unexpected choice %+v", s)
		}
	}
}

func TestFormatVMIntervalsLazyAndExact(t *testing.T) {
	inputs, formats, active := testCaps()

	var queried [3]any

	provider := func(_ context.Context, cc domain.FOURCC, w, h uint32) ([]domain.IntervalCap, error) {
		queried = [3]any{cc, w, h}

		return []domain.IntervalCap{
			{Type: domain.IntervalDiscrete, Min: domain.FrameInterval{Num: 1, Den: 60}},
			{Type: domain.IntervalDiscrete, Min: domain.FrameInterval{Num: 1001, Den: 60000}},
		}, nil
	}

	vm := NewFormatVM(inputs, formats, active, true, provider, nil)

	ivs, err := vm.Intervals(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(ivs) != 2 || queried[0] != domain.FOURCC("MJPG") || queried[1] != uint32(1920) {
		t.Fatalf("lazy query wrong: queried=%v ivs=%d", queried, len(ivs))
	}

	// Exact rational interval staging (never rounded).
	if err := vm.SelectInterval(domain.FrameInterval{Num: 1001, Den: 60000}); err != nil {
		t.Fatal(err)
	}

	if got := vm.Staged().Interval; got == nil || *got != (domain.FrameInterval{Num: 1001, Den: 60000}) {
		t.Fatalf("exact interval lost: %+v", got)
	}

	// 0/0 is never valid.
	if err := vm.SelectInterval(domain.FrameInterval{}); err == nil {
		t.Fatal("0/0 interval accepted")
	}
}

func TestFormatVMNoTimePerFrameRemovesIntervals(t *testing.T) {
	inputs, formats, active := testCaps()
	active.Interval = nil

	vm := NewFormatVM(inputs, formats, active, false, nil, nil)

	if _, err := vm.Intervals(context.Background()); err == nil {
		t.Fatal("interval query must fail without timeperframe support")
	}

	if err := vm.SelectInterval(domain.FrameInterval{Num: 1, Den: 30}); err == nil {
		t.Fatal("interval staging must fail without timeperframe support")
	}
}

func TestFormatVMStagedDifferentInputUncertain(t *testing.T) {
	inputs, formats, active := testCaps()

	vm := NewFormatVM(inputs, formats, active, true, nil, nil)

	vm.SelectInput(1)

	if !vm.Uncertain {
		t.Fatal("staged input != active input must be uncertain")
	}

	if vm.SizeChoices() != nil {
		t.Fatal("size choices are unknowable for a different input")
	}

	if _, err := vm.Intervals(context.Background()); err == nil {
		t.Fatal("interval query must refuse while uncertain")
	}

	// Format selection keeps the choice but invents no sizes.
	if err := vm.SelectFormat("UYVY"); err != nil {
		t.Fatal(err)
	}

	if vm.Staged().Width != 1920 || vm.Staged().Height != 1080 {
		t.Fatalf("uncertain staging must keep previous size: %+v", vm.Staged())
	}

	// Selecting the active input again resolves the uncertainty.
	vm.SelectInput(0)

	if vm.Uncertain {
		t.Fatal("staged input == active input must not be uncertain")
	}
}

func TestFormatVMResolvedNormalizesThroughDevice(t *testing.T) {
	inputs, formats, active := testCaps()

	validator := func(_ context.Context, cfg domain.CaptureConfig) (domain.CaptureConfig, error) {
		out := cfg
		out.Width = 1920 // pretend the driver rounds up to its max
		out.Height = 1080

		return out, nil
	}

	vm := NewFormatVM(inputs, formats, active, true, nil, validator)

	if err := vm.SelectFormat("NV12"); err != nil {
		t.Fatal(err)
	}

	if err := vm.SelectSize(500, 500); err != nil {
		t.Fatal(err)
	}

	got, err := vm.Resolved(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if got.Width != 1920 || got.Height != 1080 {
		t.Fatalf("resolved = %dx%d, want device-normalized 1920x1080", got.Width, got.Height)
	}
}

func TestFPSLabel(t *testing.T) {
	if got := FPSLabel(domain.FrameInterval{Num: 1, Den: 60}); got != "60 fps" {
		t.Fatalf("60 fps label = %q", got)
	}

	if got := FPSLabel(domain.FrameInterval{Num: 1001, Den: 60000}); got != "59.94 fps" {
		t.Fatalf("59.94 label = %q", got)
	}

	if got := FPSLabel(domain.FrameInterval{}); got != "?" {
		t.Fatalf("0/0 label = %q", got)
	}
}

func TestFormatVMFormatSwitchKeepsSupportedSize(t *testing.T) {
	inputs, formats, active := testCaps()
	active.Width, active.Height = 1280, 720

	vm := NewFormatVM(inputs, formats, active, true, nil, nil)

	if err := vm.SelectFormat("NV12"); err != nil {
		t.Fatal(err)
	}

	if err := vm.SelectFormat("MJPG"); err != nil {
		t.Fatal(err)
	}

	if got := vm.Staged(); got.Width != 1280 || got.Height != 720 {
		t.Fatalf("supported size not kept: %dx%d", got.Width, got.Height)
	}
}

// A size typed for another input must not survive the switch back.
func TestFormatVMReturningToActiveInputRevalidatesSize(t *testing.T) {
	inputs, formats, active := testCaps()

	vm := NewFormatVM(inputs, formats, active, true, nil, nil)
	vm.SelectInput(1)

	if err := vm.SelectFormat("UYVY"); err != nil {
		t.Fatal(err)
	}

	vm.SelectInput(0)

	if got := vm.Staged(); got.Width != 640 || got.Height != 480 {
		t.Fatalf("staged %dx%d, want a UYVY size", got.Width, got.Height)
	}
}

func TestFormatVMFitInterval(t *testing.T) {
	iv := func(num, den uint32) domain.FrameInterval { return domain.FrameInterval{Num: num, Den: den} }
	discrete := func(ivs ...domain.FrameInterval) []domain.IntervalCap {
		return []domain.IntervalCap{{Type: domain.IntervalDiscrete, Discrete: ivs}}
	}
	// 10 to 30 fps.
	ranged := []domain.IntervalCap{{Type: domain.IntervalStepwise, Min: iv(1, 30), Max: iv(1, 10), Step: iv(1, 1000)}}

	for _, tc := range []struct {
		name         string
		staged, want domain.FrameInterval
		caps         []domain.IntervalCap
	}{
		{"supported stays", iv(1, 30), iv(1, 30), discrete(iv(1, 60), iv(1, 30))},
		{"same rate, other rational", iv(1000, 30000), iv(1000, 30000), discrete(iv(1, 30))},
		{"nearest", iv(1, 50), iv(1, 60), discrete(iv(1, 30), iv(1, 60))},
		{"tie goes up", iv(1, 30), iv(1, 45), discrete(iv(1, 15), iv(1, 45))},
		{"one entry per cap", iv(1, 60), iv(1, 30), []domain.IntervalCap{{Min: iv(1, 15)}, {Min: iv(1, 30)}}},
		{"range keeps inner", iv(1, 25), iv(1, 25), ranged},
		{"range clamps fast", iv(1, 60), iv(1, 30), ranged},
		{"range clamps slow", iv(1, 5), iv(1, 10), ranged},
		{"no caps", iv(1, 60), iv(1, 60), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs, formats, active := testCaps()
			vm := NewFormatVM(inputs, formats, active, true, nil, nil)

			if err := vm.SelectInterval(tc.staged); err != nil {
				t.Fatal(err)
			}

			changed := vm.FitInterval(tc.caps)

			if got := *vm.Staged().Interval; got != tc.want {
				t.Fatalf("fitted %v, want %v", got, tc.want)
			}

			if changed != (tc.want != tc.staged) {
				t.Fatalf("changed = %v", changed)
			}
		})
	}
}

// A driver may report an active interval with a zero part. Fitting must not
// crash on it and has to end on a rate the device offers.
func TestFormatVMFitIntervalReplacesAnUnusableActiveOne(t *testing.T) {
	slow, fast := domain.FrameInterval{Num: 1, Den: 15}, domain.FrameInterval{Num: 1, Den: 30}

	for kind, limits := range map[string]domain.IntervalCap{
		"discrete": {Type: domain.IntervalDiscrete, Discrete: []domain.FrameInterval{slow, fast}},
		"range":    {Type: domain.IntervalStepwise, Min: fast, Max: slow},
	} {
		for _, bad := range []domain.FrameInterval{{Num: 0, Den: 1}, {Num: 1, Den: 0}, {Num: 0, Den: 0}} {
			t.Run(fmt.Sprintf("%s %d of %d", kind, bad.Num, bad.Den), func(t *testing.T) {
				inputs, formats, active := testCaps()
				active.Interval = &bad

				vm := NewFormatVM(inputs, formats, active, true, nil, nil)

				if !vm.FitInterval([]domain.IntervalCap{limits}) {
					t.Fatal("the unusable interval was kept")
				}

				if got := *vm.Staged().Interval; got != slow && got != fast {
					t.Fatalf("fitted %v, want an offered interval", got)
				}
			})
		}
	}
}

func TestParseFrameRate(t *testing.T) {
	for in, want := range map[string]domain.FrameInterval{
		"30":      {Num: 1, Den: 30},
		"60":      {Num: 1, Den: 60},
		"30.000":  {Num: 1, Den: 30},
		"23.976":  {Num: 1001, Den: 24000},
		"29.97":   {Num: 1001, Den: 30000},
		"59.94":   {Num: 1001, Den: 60000},
		"119.88":  {Num: 1001, Den: 120000},
		"7.5":     {Num: 1000, Den: 7500},
		"0.125":   {Num: 1000, Den: 125},
		"1/30":    {Num: 1, Den: 30},
		"1001/60": {Num: 1001, Den: 60},
	} {
		got, err := ParseFrameRate(in)
		if err != nil || got != want {
			t.Errorf("ParseFrameRate(%q) = %v, %v; want %v", in, got, err, want)
		}
	}

	if got, err := ParseFrameRate(" 25 "); err != nil || got.Den != 25 {
		t.Errorf("padded input = %v, %v", got, err)
	}

	for _, in := range []string{"", "0", "0.000", "-30", "+30", "abc", "29.9701", "30.", ".5", "1e3", "0/0", "1/0", "4294968.5", "5000000000"} {
		if got, err := ParseFrameRate(in); err == nil {
			t.Errorf("ParseFrameRate(%q) = %v, want an error", in, got)
		}
	}
}

func TestFormatVMRepickingActiveFormatKeepsOffListSize(t *testing.T) {
	inputs, formats, active := testCaps()
	active.FourCC, active.Width, active.Height = "UYVY", 1000, 500

	vm := NewFormatVM(inputs, formats, active, true, nil, nil)

	if err := vm.SelectFormat("UYVY"); err != nil {
		t.Fatal(err)
	}

	if vm.Dirty() {
		t.Fatalf("re-picking the format staged %+v", vm.Staged())
	}
}
