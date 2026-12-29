package viewmodel

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// IntervalProvider lazily queries frame intervals for one concrete
// FOURCC+W+H (ENUM_FRAMEINTERVALS requires the concrete triple).
type IntervalProvider func(ctx context.Context, cc domain.FOURCC, w, h uint32) ([]domain.IntervalCap, error)

// SizeValidator resolves a staged config against the device (TRY_FMT
// path); used to normalize stepwise/continuous selections to concrete
// driver-validated values.
type SizeValidator func(ctx context.Context, cfg domain.CaptureConfig) (domain.CaptureConfig, error)

// FormatVM is the Fyne-free staged format-change model. Selections are
// capability-dependent: resolutions come from the selected format, frame
// rates load lazily for the concrete FOURCC+W+H, and a staged input that
// differs from the active one flags downstream choices as unvalidated
// (formats/sizes describe the CURRENTLY ACTIVE input only).
type FormatVM struct {
	Inputs  []domain.InputInfo
	Formats []domain.FormatDesc
	Active  domain.CaptureConfig

	// TimePerFrame reflects the device capability: false removes the frame
	// rate row entirely (an interval is never stored for such devices).
	TimePerFrame bool

	intervals IntervalProvider
	try       SizeValidator

	staged domain.CaptureConfig

	// Uncertain is true while the staged input differs from the active
	// one: downstream format/size/rate choices cannot be validated until
	// Apply, because capabilities were only enumerated for the active input.
	Uncertain bool
}

// NewFormatVM builds the model; intervals and try may be nil only in
// devices/tests that never query them.
func NewFormatVM(inputs []domain.InputInfo, formats []domain.FormatDesc, active domain.CaptureConfig, timePerFrame bool, intervals IntervalProvider, try SizeValidator) *FormatVM {
	vm := &FormatVM{
		Inputs:       inputs,
		Formats:      formats,
		Active:       active,
		TimePerFrame: timePerFrame,
		intervals:    intervals,
		try:          try,
	}

	vm.staged = active
	vm.staged.Input = active.Input

	return vm
}

// SetActive resets the model to a new effective device state (after an
// apply or a snapshot refresh); staged values return to the active ones.
func (vm *FormatVM) SetActive(active domain.CaptureConfig, inputs []domain.InputInfo, formats []domain.FormatDesc) {
	vm.Active = active
	vm.Inputs = inputs
	vm.Formats = formats
	vm.staged = active
	vm.staged.Input = active.Input
	vm.Uncertain = false
}

// Refresh replaces the capability lists while the active configuration stays
// the same, keeping staged edits the device still offers.
func (vm *FormatVM) Refresh(inputs []domain.InputInfo, formats []domain.FormatDesc) {
	vm.Inputs = inputs
	vm.Formats = formats

	// Only a staged choice can go stale: the active input and format stand even
	// when the device does not list them.
	inputGone := vm.staged.Input != vm.Active.Input &&
		!slices.ContainsFunc(inputs, func(in domain.InputInfo) bool { return in.Index == vm.staged.Input })
	formatGone := vm.staged.FourCC != vm.Active.FourCC && vm.formatOf(vm.staged.FourCC) == nil

	if inputGone || formatGone {
		vm.SetActive(vm.Active, inputs, formats)

		return
	}

	vm.SelectInput(vm.staged.Input)
}

// Staged returns the current staged configuration.
func (vm *FormatVM) Staged() domain.CaptureConfig {
	return vm.staged
}

// Dirty reports whether staged values differ from the active ones.
func (vm *FormatVM) Dirty() bool {
	return !vm.staged.Equal(vm.Active)
}

// SelectInput stages an input. Selecting a different input than the active
// one marks all downstream choices unvalidated until Apply.
func (vm *FormatVM) SelectInput(idx uint32) {
	vm.staged.Input = idx
	vm.Uncertain = idx != vm.Active.Input

	if vm.Uncertain {
		return
	}

	if vm.stagesActiveSize() {
		return
	}

	// Back on the active input: drop choices it never reported.
	spec := vm.formatOf(vm.staged.FourCC)
	if spec != nil && len(spec.Sizes) > 0 && !supportsSize(spec, vm.staged.Width, vm.staged.Height) {
		vm.applySizeCap(spec.Sizes[0])
	}
}

// SelectFormat stages a pixel format. The staged size is kept when the format
// supports it, else it moves to the format's first capability (never a made-up
// combination).
func (vm *FormatVM) SelectFormat(cc domain.FOURCC) error {
	if vm.Uncertain {
		// With another input staged we cannot know valid sizes yet; keep
		// the choice but refuse to invent size/rate values.
		vm.staged.FourCC = cc

		return nil
	}

	spec := vm.formatOf(cc)
	if spec == nil {
		return fmt.Errorf("format %s was not reported by the device", cc)
	}

	vm.staged.FourCC = cc

	if vm.stagesActiveSize() {
		return nil
	}

	if len(spec.Sizes) == 0 {
		vm.staged.Width, vm.staged.Height = vm.Active.Width, vm.Active.Height

		return nil
	}

	if !supportsSize(spec, vm.staged.Width, vm.staged.Height) {
		vm.applySizeCap(spec.Sizes[0])
	}

	return nil
}

// stagesActiveSize reports that the active format and size are staged; they
// stand even when the device does not list them.
func (vm *FormatVM) stagesActiveSize() bool {
	return vm.staged.FourCC == vm.Active.FourCC &&
		vm.staged.Width == vm.Active.Width && vm.staged.Height == vm.Active.Height
}

func supportsSize(spec *domain.FormatDesc, w, h uint32) bool {
	for _, s := range spec.Sizes {
		switch s.Type {
		case domain.FrameSizeDiscrete:
			if s.Width == w && s.Height == h {
				return true
			}
		default:
			if w >= s.MinW && w <= s.MaxW && h >= s.MinH && h <= s.MaxH {
				return true
			}
		}
	}

	return false
}

func (vm *FormatVM) formatOf(cc domain.FOURCC) *domain.FormatDesc {
	for i := range vm.Formats {
		if vm.Formats[i].FourCC == cc {
			return &vm.Formats[i]
		}
	}

	return nil
}

func (vm *FormatVM) applySizeCap(s domain.FrameSize) {
	switch s.Type {
	case domain.FrameSizeDiscrete:
		vm.staged.Width, vm.staged.Height = s.Width, s.Height
	default:
		// Stepwise/continuous: stage the current value if it fits, else the
		// minimum; Apply normalizes through the device.
		vm.staged.Width = clampCap(vm.staged.Width, s.MinW, s.MaxW)
		vm.staged.Height = clampCap(vm.staged.Height, s.MinH, s.MaxH)
	}
}

func clampCap(v, min, max uint32) uint32 {
	if v < min || v > max {
		return min
	}

	return v
}

// SelectSize stages a concrete W/H. Discrete choices must be device-reported;
// stepwise/continuous bounds are checked here and normalized on Apply.
func (vm *FormatVM) SelectSize(w, h uint32) error {
	if vm.Uncertain {
		vm.staged.Width, vm.staged.Height = w, h

		return nil
	}

	spec := vm.formatOf(vm.staged.FourCC)
	if spec == nil {
		return fmt.Errorf("format %s was not reported by the device", vm.staged.FourCC)
	}

	if supportsSize(spec, w, h) {
		vm.staged.Width, vm.staged.Height = w, h

		return nil
	}

	return fmt.Errorf("%dx%d is not a reported size for %s", w, h, vm.staged.FourCC)
}

// SizeChoices returns the selectable sizes for the staged format: discrete
// entries as-is, plus a bounded entry for stepwise/continuous formats.
func (vm *FormatVM) SizeChoices() []domain.FrameSize {
	if vm.Uncertain {
		return nil
	}

	spec := vm.formatOf(vm.staged.FourCC)
	if spec == nil {
		return nil
	}

	return spec.Sizes
}

// Intervals lazily queries the interval capabilities for the staged
// FOURCC+W+H. Returns a domain error-shaped failure when the query is not
// possible (e.g. unvalidated staged input, no timeperframe support).
func (vm *FormatVM) Intervals(ctx context.Context) ([]domain.IntervalCap, error) {
	if !vm.TimePerFrame {
		return nil, fmt.Errorf("device does not support configurable frame intervals")
	}

	if vm.Uncertain {
		return nil, fmt.Errorf("select Apply to validate staged input first")
	}

	if vm.intervals == nil {
		return nil, fmt.Errorf("interval query unavailable")
	}

	return vm.intervals(ctx, vm.staged.FourCC, vm.staged.Width, vm.staged.Height)
}

// SelectInterval stages an exact rational interval. 0/0 is never accepted.
func (vm *FormatVM) SelectInterval(iv domain.FrameInterval) error {
	if !vm.TimePerFrame {
		return fmt.Errorf("device does not support configurable frame intervals")
	}

	if !iv.Valid() {
		return fmt.Errorf("invalid frame interval %d/%d", iv.Num, iv.Den)
	}

	ivCopy := iv
	vm.staged.Interval = &ivCopy

	return nil
}

// Resolved returns the staged config normalized through the device's
// TRY-shaped validator when one is available and the selection is
// validated; the returned config is what Apply should submit.
func (vm *FormatVM) Resolved(ctx context.Context) (domain.CaptureConfig, error) {
	if vm.Uncertain || vm.try == nil {
		return vm.staged, nil
	}

	resolved, err := vm.try(ctx, vm.staged)
	if err != nil {
		return domain.CaptureConfig{}, err
	}

	return resolved, nil
}

// FPSLabel renders an interval as the conventional derived rate, e.g.
// "60 fps" or "59.94 fps" (storage stays exact).
func FPSLabel(iv domain.FrameInterval) string {
	if iv.Num == 0 || iv.Den == 0 {
		return "?"
	}

	rate := fps(iv)

	if rate == math.Trunc(rate) {
		return fmt.Sprintf("%.0f fps", rate)
	}

	return fmt.Sprintf("%.2f fps", rate)
}

// SameRate reports whether two intervals describe the same frame rate; one with
// a zero part describes none.
func SameRate(a, b domain.FrameInterval) bool {
	return a.Valid() && b.Valid() && uint64(a.Num)*uint64(b.Den) == uint64(b.Num)*uint64(a.Den)
}

// FitInterval moves an unsupported staged frame rate to the nearest one caps
// offer: ranges clamp, ties go to the higher rate. It reports whether the
// staged interval changed.
func (vm *FormatVM) FitInterval(caps []domain.IntervalCap) bool {
	if vm.staged.Interval == nil {
		return false
	}

	want := *vm.staged.Interval

	var best *domain.FrameInterval

	bestDiff := math.Inf(1)

	for _, iv := range candidateIntervals(caps, want) {
		if SameRate(iv, want) {
			return false
		}

		diff := math.Abs(fps(iv) - fps(want))
		// An unusable staged interval has no finite distance to anything.
		if best == nil || diff < bestDiff || (diff == bestDiff && fps(iv) > fps(*best)) {
			best, bestDiff = &iv, diff
		}
	}

	if best == nil {
		return false
	}

	vm.staged.Interval = best

	return true
}

// candidateIntervals lists, per capability, the supported interval closest to
// want: every discrete entry, and want itself or a bound for a range.
func candidateIntervals(caps []domain.IntervalCap, want domain.FrameInterval) []domain.FrameInterval {
	var out []domain.FrameInterval

	add := func(iv domain.FrameInterval) {
		if iv.Valid() {
			out = append(out, iv)
		}
	}

	for _, c := range caps {
		switch {
		case c.Type != domain.IntervalDiscrete:
			slow, fast := c.Max, c.Min
			if fps(slow) > fps(fast) {
				slow, fast = fast, slow
			}

			switch {
			case !want.Valid():
				add(fast)
			case fps(want) < fps(slow):
				add(slow)
			case fps(want) > fps(fast):
				add(fast)
			default:
				add(want)
			}
		case len(c.Discrete) > 0:
			for _, iv := range c.Discrete {
				add(iv)
			}
		default:
			add(c.Min)
		}
	}

	return out
}

func fps(iv domain.FrameInterval) float64 {
	return float64(iv.Den) / float64(iv.Num)
}

// ntscRates are the decimal spellings of the 1001-based rates, in
// thousandths of a frame per second.
var ntscRates = map[uint64]domain.FrameInterval{
	23976:  {Num: 1001, Den: 24000},
	29970:  {Num: 1001, Den: 30000},
	59940:  {Num: 1001, Den: 60000},
	119880: {Num: 1001, Den: 120000},
}

// ParseFrameRate reads a typed rate, either frames per second ("30", "29.97",
// up to three decimals) or an exact interval ("1/30").
func ParseFrameRate(s string) (domain.FrameInterval, error) {
	s = strings.TrimSpace(s)

	var iv domain.FrameInterval

	if num, den, ok := strings.Cut(s, "/"); ok {
		n, nerr := strconv.ParseUint(strings.TrimSpace(num), 10, 32)
		d, derr := strconv.ParseUint(strings.TrimSpace(den), 10, 32)

		if nerr != nil || derr != nil {
			return iv, fmt.Errorf("bad interval %q", s)
		}

		iv = domain.FrameInterval{Num: uint32(n), Den: uint32(d)} //nolint:gosec // bounded by ParseUint 32
	} else {
		whole, frac, point := strings.Cut(s, ".")

		if point && (frac == "" || len(frac) > 3 || whole == "") {
			return iv, fmt.Errorf("expected a rate with at most three decimals or num/den, got %q", s)
		}

		// The rate in thousandths.
		milli, err := strconv.ParseUint(whole+(frac + "000")[:3], 10, 64)
		if err != nil || milli/1000 > math.MaxUint32 {
			return iv, fmt.Errorf("expected a frame rate or num/den, got %q", s)
		}

		ntsc, isNTSC := ntscRates[milli]

		switch {
		case isNTSC:
			iv = ntsc
		case milli%1000 == 0:
			iv = domain.FrameInterval{Num: 1, Den: uint32(milli / 1000)} //nolint:gosec // checked above
		case milli <= math.MaxUint32:
			iv = domain.FrameInterval{Num: 1000, Den: uint32(milli)}
		}
	}

	if !iv.Valid() {
		return iv, fmt.Errorf("%q is not a usable frame rate", s)
	}

	return iv, nil
}

// FormatFrameRate renders iv the way ParseFrameRate reads it back: frames per
// second when up to three decimals describe it, else the exact interval.
func FormatFrameRate(iv domain.FrameInterval) string {
	s := strings.TrimRight(strings.TrimRight(strconv.FormatFloat(fps(iv), 'f', 3, 64), "0"), ".")

	if back, err := ParseFrameRate(s); err == nil && SameRate(back, iv) {
		return s
	}

	return fmt.Sprintf("%d/%d", iv.Num, iv.Den)
}
