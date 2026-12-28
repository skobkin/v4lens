package ui

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/ui/viewmodel"
)

const applyingText = "Applying…"

// FormatTab is the staged capture-configuration editor: input → pixel
// format → resolution → frame rate cascade with Apply/Revert. Formats and
// sizes describe the currently ACTIVE input (S_INPUT is never issued for
// discovery); intervals load lazily per concrete FOURCC+W+H; a staged
// input differing from the active one shows its downstream values as
// unvalidated until Apply. All selection logic lives in the Fyne-free
// FormatVM.
type FormatTab struct {
	// Lookup returns the selected device key ("" = none).
	Lookup func() string
	// BeforeApply runs on the UI goroutine right before an apply starts.
	BeforeApply func()
	// Apply applies the staged config through the app engine path.
	Apply func(key string, cfg domain.CaptureConfig) (domain.CaptureConfig, error)
	// QueryIntervals lazily enumerates intervals for the staged triple.
	QueryIntervals func(key string, cc domain.FOURCC, w, h uint32) ([]domain.IntervalCap, error)
	// OnDirty re-renders footer state after staging changes.
	OnDirty func()
	// ReportError shows a failed apply of the device; nil opens a dialog.
	ReportError func(key string, err error)
	// Dispatch defaults to fyne.Do; tests inject a synchronous runner.
	Dispatch func(fn func())

	unavailable bool

	win      fyne.Window
	sink     *focusSink
	box      *fyne.Container
	scroller fyne.CanvasObject // nil when constructed directly in tests
	empty    *widget.Label

	vm *viewmodel.FormatVM
	// key is the device vm describes; it can lag behind Lookup until that
	// device's snapshot arrives.
	key string
	// epoch changes whenever the context does (device switch, Clear): an apply
	// started before must not touch the values staged since.
	epoch    int
	applying map[string]bool

	echo bool
	gen  int

	// State of the latest frame-rate query.
	caps         []domain.IntervalCap
	ratesLoading bool
	ratesErr     error

	inputSel  *widget.Select
	formatSel *widget.Select
	sizeSel   *widget.Select
	wEntry    *commitEntry
	hEntry    *commitEntry
	fpsSel    *widget.Select
	fpsEntry  *commitEntry
	// entryKey is the device the entries were made for.
	entryKey string
	// fromEntry marks a rate query started by a typed size: Apply stays
	// usable, as the tap that ended the typing may already be on its way.
	// applyQueued is that tap, waiting for the rates.
	fromEntry   bool
	applyQueued bool
	// rejected is set when leaving a field refused its text and put it back:
	// the tap on Apply that took the focus must not send something else in
	// its place.
	rejected bool
	// note says how a typed rate was changed; it stays while noteRate, the
	// rate it names, is the staged one.
	note      string
	noteRate  domain.FrameInterval
	status    *widget.Label
	current   *widget.Label
	applyBtn  *widget.Button
	revertBtn *widget.Button
}

// NewFormatTab builds the tab shell.
func NewFormatTab(win fyne.Window) *FormatTab {
	t := &FormatTab{
		win:   win,
		box:   newSpacedVBox(cardGap),
		empty: widget.NewLabel("No device selected."),
	}

	t.box.Add(t.empty)

	// The staged card scrolls, like the control panels do.
	t.scroller = container.NewVScroll(container.NewPadded(t.box))

	return t
}

// Object returns the tab canvas object.
func (t *FormatTab) Object() fyne.CanvasObject {
	if t.scroller != nil {
		return t.scroller
	}

	return t.box
}

func (t *FormatTab) dispatch(fn func()) {
	if t.Dispatch != nil {
		t.Dispatch(fn)

		return
	}

	fyne.Do(fn)
}

// SetSnapshot rebuilds the tab from a device snapshot. timePerFrame is
// derived from the effective config: an interval is reported only when the
// driver supports V4L2_CAP_TIMEPERFRAME.
// Staged edits survive a refresh that left the active configuration alone.
func (t *FormatTab) SetSnapshot(inputs []domain.InputInfo, formats []domain.FormatDesc, active domain.CaptureConfig) {
	key := t.lookup()

	// Another device's fields must not stage anything into this one.
	if t.entryKey != key {
		t.releaseEntries()
	}

	var before *domain.CaptureConfig

	if t.vm != nil {
		staged := t.vm.Staged()
		before = &staged
	}

	if t.vm != nil && key == t.key && t.vm.Active.Equal(active) {
		t.vm.Refresh(inputs, formats)
	} else {
		t.vm = viewmodel.NewFormatVM(
			inputs, formats, active,
			active.Interval != nil,
			nil, nil,
		)
	}

	if key != t.key {
		t.epoch++
	}

	queued, fromEntry := t.applyQueued, t.fromEntry
	sameContext := key == t.key && before != nil

	t.key = key
	t.gen++
	t.rebuild()

	// An Apply waiting for the rates still stands if it would send the same.
	if sameContext && queued && t.ratesLoading && t.vm.Staged().Equal(*before) {
		t.applyQueued, t.fromEntry = true, fromEntry
		t.status.SetText(applyingText)
		t.updateButtons()
	}
}

func (t *FormatTab) lookup() string {
	if t.Lookup == nil {
		return ""
	}

	return t.Lookup()
}

// Clear resets the tab when no device is selected.
func (t *FormatTab) Clear() {
	t.ClearWithMessage("No device selected.")
}

// ClearWithMessage drops the device context (model, staged edits, pending
// results, unavailability) and shows message instead.
func (t *FormatTab) ClearWithMessage(message string) {
	t.vm = nil
	t.gen++
	t.epoch++
	t.unavailable = false
	t.releaseEntries()
	t.empty.SetText(message)
	t.box.Objects = []fyne.CanvasObject{t.empty}
	t.box.Refresh()
}

// releaseEntries discards the typed fields: they give up the keyboard focus
// without staging anything.
func (t *FormatTab) releaseEntries() {
	for _, e := range []*commitEntry{t.wEntry, t.hEntry, t.fpsEntry} {
		if e == nil {
			continue
		}

		e.OnSubmitted, e.restore = func(string) {}, nil

		if t.win != nil {
			releaseFocus(t.win.Canvas(), t.sink, []fyne.Focusable{e})
		}
	}

	t.wEntry, t.hEntry, t.fpsEntry = nil, nil, nil
	t.rejected, t.note = false, ""
}

// makeEntries builds the typed fields. They are kept across refreshes of one
// device so typing is not lost.
func (t *FormatTab) makeEntries() {
	t.wEntry = numericEntry("width", func(string) { t.stageFromEntries() })
	t.hEntry = numericEntry("height", func(string) { t.stageFromEntries() })
	t.fpsEntry = newCommitEntry(t.onFPSEntry)
	t.fpsEntry.SetPlaceHolder("fps or 1/60")
	t.entryKey = t.key

	t.wEntry.restore = t.restoreSize
	t.hEntry.restore = t.restoreSize
	t.fpsEntry.restore = func() {
		if t.vm != nil {
			t.syncFPSEntry(true)
		}
	}
}

func (t *FormatTab) restoreSize() {
	if t.vm != nil {
		staged := t.vm.Staged()
		setEntries(t.wEntry, t.hEntry, staged.Width, staged.Height)
	}
}

// SetAvailable disables every input and action of a device that cannot be
// used, leaving the values visible. It holds across snapshots until Clear.
func (t *FormatTab) SetAvailable(available bool) {
	if t.unavailable == !available {
		return
	}

	t.unavailable = !available

	if t.vm == nil {
		return
	}

	if available {
		t.loadIntervals()
		t.refresh()
	}

	t.applyAvailability()
}

func (t *FormatTab) applyAvailability() {
	for _, w := range []fyne.Disableable{t.inputSel, t.formatSel, t.sizeSel, t.fpsSel} {
		setEnabled(w, !t.unavailable)
	}

	for _, e := range []*commitEntry{t.wEntry, t.hEntry, t.fpsEntry} {
		setEnabled(e, !t.unavailable)
	}

	t.updateButtons()
}

// VM exposes the current model (nil without a device).
func (t *FormatTab) VM() *viewmodel.FormatVM {
	return t.vm
}

func (t *FormatTab) rebuild() {
	t.rejected = false

	if t.vm == nil {
		t.box.Objects = []fyne.CanvasObject{t.empty}

		return
	}

	t.echo = true
	defer t.resetEcho()

	vm := t.vm

	t.inputSel = widget.NewSelect(inputOptions(vm), func(_ string) { t.onInputChanged() })
	t.formatSel = widget.NewSelect(formatOptions(vm), func(_ string) { t.onFormatChanged() })
	t.sizeSel = widget.NewSelect(sizeOptions(vm), func(label string) { t.onSizeLabel(label) })
	t.fpsSel = widget.NewSelect(nil, t.onFPSLabel)

	if t.fpsEntry == nil {
		t.makeEntries()
	}

	t.status = widget.NewLabel("")
	t.status.Wrapping = fyne.TextWrapWord
	t.current = widget.NewLabel("")

	// Spec wording (UI_UX §5): "Apply format settings" / "Revert"; the
	// apply is the card's primary action.
	t.applyBtn = widget.NewButtonWithIcon("Apply format settings", theme.ConfirmIcon(), t.onApply)
	t.applyBtn.Importance = widget.HighImportance
	t.revertBtn = widget.NewButtonWithIcon("Revert", theme.ViewRestoreIcon(), t.onRevert)
	t.applyBtn.Disable()
	t.revertBtn.Disable()

	// Reflect the staged config in the pickers (echo-guarded).
	staged := vm.Staged()
	t.inputSel.SetSelected(inputLabelFor(vm, staged.Input))
	t.formatSel.SetSelected(string(staged.FourCC))
	t.syncStagedSize()
	t.echo = true // syncStagedSize lifted the guard

	t.layoutRows()
	t.loadIntervals()
	t.refresh()
	t.applyAvailability()
}

// layoutRows assembles the card from the widgets the staged format calls for:
// a resolution picker for discrete sizes, width/height fields for free-form
// ones.
func (t *FormatTab) layoutRows() {
	vm := t.vm

	// Assemble on the shared label column: the frame-rate row exists ONLY
	// when the device supports configurable frame intervals.
	row := func(label string, editor fyne.CanvasObject) fyne.CanvasObject {
		return container.NewBorder(nil, nil, withFixedWidth(controlLabelWidth, widget.NewLabel(label)), nil, editor)
	}

	rows := []fyne.CanvasObject{
		row("Input", t.inputSel),
		row("Pixel format", t.formatSel),
	}

	if hasDiscrete(vm) {
		rows = append(rows, row("Resolution", t.sizeSel))
	}

	if hasFreeSizes(vm) {
		rows = append(rows,
			row("Width", withFixedWidth(80, t.wEntry)),
			row("Height", withFixedWidth(80, t.hEntry)),
		)
	}

	if vm.TimePerFrame {
		rows = append(rows, row("Frame rate",
			container.NewHBox(withFixedWidth(170, t.fpsSel), withFixedWidth(130, t.fpsEntry))))
	}

	rows = append(rows,
		t.status,
		t.current,
		container.NewHBox(t.applyBtn, t.revertBtn),
	)

	t.box.Objects = []fyne.CanvasObject{newCard(theme.DocumentIcon(), "Format", rows)}
	t.box.Refresh()
}

func (t *FormatTab) resetEcho() { t.echo = false }

func (t *FormatTab) onInputChanged() {
	if t.echo || t.vm == nil {
		return
	}

	idx := t.inputSel.SelectedIndex()

	if idx < 0 || idx >= len(t.vm.Inputs) {
		return
	}

	t.rejected, t.note = false, ""
	t.vm.SelectInput(t.vm.Inputs[idx].Index)
	t.syncStagedSize()
	t.layoutRows()
	t.loadIntervals()
	t.refresh()
}

func (t *FormatTab) onFormatChanged() {
	if t.echo || t.vm == nil {
		return
	}

	idx := t.formatSel.SelectedIndex()

	if idx < 0 || idx >= len(t.vm.Formats) {
		return
	}

	t.rejected, t.note = false, ""

	if err := t.vm.SelectFormat(t.vm.Formats[idx].FourCC); err != nil {
		t.status.SetText(err.Error())
	}

	t.syncStagedSize()
	t.layoutRows()
	t.loadIntervals()
	t.refresh()
}

func (t *FormatTab) onSizeLabel(label string) {
	if t.echo || t.vm == nil {
		return
	}

	if w, h, ok := parseSizeLabel(label); ok {
		t.stageSize(w, h)
	}
}

func (t *FormatTab) stageSize(w, h uint32) {
	if err := t.vm.SelectSize(w, h); err != nil {
		t.restoreSize()
		t.reject(err.Error())

		return
	}

	t.rejected, t.note = false, ""

	t.syncStagedSize()
	t.loadIntervals()
	t.refresh()
}

func (t *FormatTab) stageFromEntries() {
	if t.echo || t.vm == nil {
		return
	}

	w, werr := strconv.ParseUint(strings.TrimSpace(t.wEntry.Text), 10, 32)
	h, herr := strconv.ParseUint(strings.TrimSpace(t.hEntry.Text), 10, 32)

	if werr != nil || herr != nil {
		t.restoreSize()
		t.reject("width/height must be numeric")

		return
	}

	before := t.gen
	t.stageSize(uint32(w), uint32(h)) //nolint:gosec // bounded by ParseUint 32

	if t.gen != before && t.ratesLoading {
		t.fromEntry = true
		t.updateButtons()
	}
}

func (t *FormatTab) onFPSLabel(label string) {
	if t.echo || t.vm == nil {
		return
	}

	if iv, ok := intervalForLabel(label); ok {
		t.stageInterval(iv)
	}
}

func (t *FormatTab) onFPSEntry(s string) {
	if t.echo || t.vm == nil {
		return
	}

	iv, err := viewmodel.ParseFrameRate(s)
	if err != nil {
		t.syncFPSEntry(true)
		t.reject("invalid frame rate: " + err.Error())

		return
	}

	t.stageInterval(iv)

	// The field only exists for ranges: keep the value inside them.
	if hasRange(t.caps) && t.vm.FitInterval(t.caps) {
		t.note = fmt.Sprintf("%s is not supported; using %s.",
			viewmodel.FPSLabel(iv), viewmodel.FPSLabel(*t.vm.Staged().Interval))
		t.noteRate = *t.vm.Staged().Interval
		t.refresh()
		t.syncFPSSelection()
	}

	t.syncFPSEntry(true)
}

// reject reports a refused value and calls off a waiting Apply. After Enter
// the message and the restored field are there to see, so a later Apply is
// the user's decision.
func (t *FormatTab) reject(message string) {
	t.rejected = slices.ContainsFunc([]*commitEntry{t.wEntry, t.hEntry, t.fpsEntry}, func(e *commitEntry) bool {
		return e != nil && e.leaving
	})
	t.applyQueued, t.fromEntry = false, false
	t.status.SetText(message)
	t.updateButtons()
}

// syncFPSEntry writes the staged rate into the exact field of a rate range.
// Unless submitted, text the user is still typing is left alone.
func (t *FormatTab) syncFPSEntry(submitted bool) {
	iv := t.vm.Staged().Interval
	if iv == nil || !hasRange(t.caps) {
		return
	}

	if t.fpsEntry.typing() && !submitted {
		return
	}

	t.fpsEntry.show(viewmodel.FormatFrameRate(*iv))
}

func (t *FormatTab) stageInterval(iv domain.FrameInterval) {
	if err := t.vm.SelectInterval(iv); err != nil {
		t.reject(err.Error())

		return
	}

	t.rejected, t.note = false, ""

	t.refresh()
	t.syncFPSSelection()
}

// syncFPSSelection reflects the staged interval (the active one while the
// tab is clean) in the rate picker — the placeholder must never masquerade
// as the current frame rate. Off-list values (typed exact intervals) clear
// the picker back to the placeholder instead of showing a stale rate.
func (t *FormatTab) syncFPSSelection() {
	if t.vm == nil || t.fpsSel == nil {
		return
	}

	iv := t.vm.Staged().Interval
	if iv == nil {
		return
	}

	t.syncFPSEntry(false)

	if opt, ok := fpsOptionFor(t.fpsSel.Options, *iv); ok {
		was := t.echo
		t.echo = true

		t.fpsSel.SetSelected(opt)

		t.echo = was

		return
	}

	if cur, ok := intervalForLabel(t.fpsSel.Selected); ok && cur == *iv {
		return
	}

	if t.fpsSel.SelectedIndex() >= 0 {
		t.fpsSel.Selected = ""
		t.fpsSel.Refresh()
	}
}

// syncStagedSize updates the size picker/entries to the staged size.
func (t *FormatTab) syncStagedSize() {
	staged := t.vm.Staged()

	defer t.resetEcho()
	t.echo = true

	// The offered resolutions follow the staged format.
	t.sizeSel.Options = sizeOptions(t.vm)
	t.sizeSel.Selected = ""

	if hasDiscrete(t.vm) {
		t.sizeSel.SetSelected(sizeLabel(staged.Width, staged.Height))
	}

	t.sizeSel.Refresh()

	setEntries(t.wEntry, t.hEntry, staged.Width, staged.Height)
}

func (t *FormatTab) report(key string, err error) {
	switch {
	case t.ReportError != nil:
		t.ReportError(key, err)
	case t.lookup() == key:
		dialog.ShowError(err, t.win)
	}
}

func (t *FormatTab) onApply() {
	if t.vm == nil || t.Apply == nil {
		return
	}

	key := t.lookup()

	// Edits belong to the device whose capabilities are shown.
	if key == "" || key != t.key {
		return
	}

	// The tap that ended the typing: the message stays, the fields show what
	// a further tap sends.
	if t.rejected {
		t.rejected = false

		return
	}

	if t.ratesLoading {
		if t.fromEntry {
			t.applyQueued = true
			t.status.SetText(applyingText)
		}

		return
	}

	staged := t.vm.Staged()
	want := staged

	// Without known rates any interval would be a guess.
	if t.ratesErr != nil {
		want.Interval = nil
	}

	if t.BeforeApply != nil {
		t.BeforeApply()
	}

	if t.applying == nil {
		t.applying = map[string]bool{}
	}

	t.applying[key] = true
	epoch := t.epoch

	t.updateButtons()
	t.status.SetText(applyingText)

	go func() {
		effective, err := t.Apply(key, want)

		t.dispatch(func() {
			delete(t.applying, key)

			// The failure is news even before the device's snapshot is back.
			if err != nil {
				t.report(key, err)
			}

			if t.vm == nil {
				return
			}

			if t.key != key || t.lookup() != key {
				t.updateButtons()

				return
			}

			// The tab shows the device (again): drop "Applying…".
			t.refresh()

			if err != nil {
				t.status.SetText("Apply failed: " + err.Error())

				return
			}

			// The staged values of another context are not ours to judge.
			if epoch != t.epoch {
				return
			}

			// A new effective state arrives via the FormatSnapshot event. A
			// request the driver adjusted back to the active one brings no
			// news, so drop it here.
			if t.vm.Active.Equal(effective) && t.vm.Staged().Equal(staged) && t.vm.Dirty() {
				t.onRevert()
			}

			t.status.SetText(t.noted("Applied."))
		})
	}()
}

func (t *FormatTab) onRevert() {
	if t.vm == nil {
		return
	}

	t.rejected = false

	t.note = ""

	// Revert discards typed text too.
	for _, e := range []*commitEntry{t.wEntry, t.hEntry, t.fpsEntry} {
		if e != nil {
			e.committed = e.Text
		}
	}

	t.vm.SetActive(t.vm.Active, t.vm.Inputs, t.vm.Formats)
	t.rebuild()
}

// loadIntervals queries interval capabilities lazily for the staged
// FOURCC+W+H. Only the newest query's result populates the picker.
func (t *FormatTab) loadIntervals() {
	t.gen++
	gen := t.gen
	t.ratesLoading, t.ratesErr, t.caps = false, nil, nil
	t.fromEntry, t.applyQueued = false, false

	if t.vm == nil || !t.vm.TimePerFrame {
		return
	}

	t.fpsEntry.Hide()

	t.fpsSel.Options = nil
	t.fpsSel.PlaceHolder = "loading…"
	t.fpsSel.Refresh()

	key := t.lookup()

	staged := t.vm.Staged()

	// A device that is gone is not queried; keep its rate readable.
	if t.unavailable {
		if staged.Interval != nil {
			t.fpsSel.PlaceHolder = viewmodel.FPSLabel(*staged.Interval)
			t.fpsSel.Refresh()
		}

		return
	}

	// Capabilities are only known for the active input.
	if t.vm.Uncertain {
		t.fpsSel.PlaceHolder = "after Apply"
		t.fpsSel.Selected = ""
		t.fpsSel.Refresh()

		return
	}

	if key == "" || t.QueryIntervals == nil {
		t.fpsSel.PlaceHolder = "unavailable"

		return
	}

	cc, w, h := staged.FourCC, staged.Width, staged.Height
	t.ratesLoading = true

	go func() {
		caps, err := t.QueryIntervals(key, cc, w, h)

		t.dispatch(func() {
			if t.vm == nil || gen != t.gen {
				return
			}

			t.fpsSel.PlaceHolder = "frame rate"
			t.ratesLoading = false

			queued := t.applyQueued
			t.fromEntry, t.applyQueued = false, false

			opts := make([]string, 0, len(caps))

			for _, c := range caps {
				opts = append(opts, fpsOptionsOf(c)...)
			}

			t.fpsSel.Options = opts
			t.fpsSel.Refresh()

			if err == nil && len(opts) == 0 {
				err = errors.New("none reported")
			}

			t.ratesErr, t.caps = err, caps

			if hasRange(caps) {
				t.fpsEntry.Show()
			}

			// A clean tab shows what the device does, listed or not.
			fitted := err == nil && t.vm.Dirty() && t.vm.FitInterval(caps)

			if err != nil {
				// No rate will be sent, so none is shown as chosen.
				t.fpsSel.Selected = ""
				t.fpsSel.Refresh()
			} else {
				t.syncFPSSelection()
			}

			// Leave an apply's outcome or a refusal on screen unless there
			// is news.
			if !t.rejected && (err != nil || fitted) {
				t.refresh()
			} else {
				t.updateButtons()
			}

			if queued && !t.unavailable {
				t.onApply()
			}
		})
	}()
}

// refresh re-renders staged-vs-current state.
func (t *FormatTab) refresh() {
	if t.vm == nil {
		return
	}

	staged := t.vm.Staged()

	if t.ratesErr != nil {
		staged.Interval = nil
	}

	stagedDesc := captureDesc(staged)

	var text string

	t.status.TextStyle = fyne.TextStyle{}

	switch {
	case t.vm.Uncertain:
		t.status.TextStyle = fyne.TextStyle{Italic: true}
		text = "Staged input differs from the active one — format/size/rate are unvalidated until Apply. " + stagedDesc
	case t.vm.Dirty():
		text = stagedDesc + " — unapplied"
	default:
		text = "No staged changes."
	}

	if t.ratesErr != nil {
		text += "\nFrame rates unavailable (" + t.ratesErr.Error() + "); the driver will choose."
	}

	if t.applying[t.key] {
		text = applyingText
	}

	t.status.SetText(t.noted(text))
	t.current.SetText("Current: " + captureDesc(t.vm.Active))
	t.updateButtons()

	if t.OnDirty != nil {
		t.OnDirty()
	}
}

// noted appends the note about a changed rate to a status line.
func (t *FormatTab) noted(status string) string {
	if t.note != "" && t.vm != nil {
		if iv := t.vm.Staged().Interval; iv == nil || !viewmodel.SameRate(*iv, t.noteRate) {
			t.note = ""
		}
	}

	if t.note == "" {
		return status
	}

	return status + "\n" + t.note
}

func hasRange(caps []domain.IntervalCap) bool {
	for _, c := range caps {
		if c.Type != domain.IntervalDiscrete {
			return true
		}
	}

	return false
}

// updateButtons enables Apply and Revert for staged changes. Apply also waits
// for the rate query, which may still move the staged rate, and for an apply
// already running on this device.
func (t *FormatTab) updateButtons() {
	ready := !t.ratesLoading || t.fromEntry
	setEnabled(t.applyBtn, !t.unavailable && t.vm.Dirty() && ready && !t.applying[t.key])
	setEnabled(t.revertBtn, !t.unavailable && t.vm.Dirty())
}

func setEnabled(w fyne.Disableable, on bool) {
	if on {
		w.Enable()
	} else {
		w.Disable()
	}
}

// fpsOptionsOf renders one interval capability as selectable labels:
// discrete entries as-is, stepwise/continuous as a bounded rational hint.
func fpsOptionsOf(c domain.IntervalCap) []string {
	if c.Type == domain.IntervalDiscrete {
		if len(c.Discrete) > 0 {
			out := make([]string, 0, len(c.Discrete))

			for _, iv := range c.Discrete {
				out = append(out, viewmodel.FPSLabel(iv)+"  ("+ivLabel(iv)+")")
			}

			return out
		}

		return []string{viewmodel.FPSLabel(c.Min) + "  (" + ivLabel(c.Min) + ")"}
	}

	return []string{fmt.Sprintf("%s – %s  (type an exact value below)", viewmodel.FPSLabel(c.Min), viewmodel.FPSLabel(c.Max))}
}

func ivLabel(iv domain.FrameInterval) string {
	return strconv.FormatUint(uint64(iv.Num), 10) + "/" + strconv.FormatUint(uint64(iv.Den), 10)
}

// intervalForLabel extracts the exact rational from a picker label.
func intervalForLabel(label string) (domain.FrameInterval, bool) {
	if i := strings.LastIndex(label, "("); i >= 0 {
		if iv, err := viewmodel.ParseFrameRate(strings.TrimSuffix(label[i+1:], ")")); err == nil {
			return iv, true
		}
	}

	return domain.FrameInterval{}, false
}

// fpsOptionFor finds the picker label whose exact rational equals iv.
func fpsOptionFor(opts []string, iv domain.FrameInterval) (string, bool) {
	for _, opt := range opts {
		if m, ok := intervalForLabel(opt); ok && viewmodel.SameRate(m, iv) {
			return opt, true
		}
	}

	return "", false
}

func inputOptions(vm *viewmodel.FormatVM) []string {
	out := make([]string, 0, len(vm.Inputs))

	for _, in := range vm.Inputs {
		out = append(out, inputLabel(in))
	}

	return out
}

// inputLabel renders the name users pick by; the numeric index is internal
// bookkeeping, not something to confront them with.
func inputLabel(in domain.InputInfo) string {
	if in.Name != "" {
		return in.Name
	}

	return "Input " + strconv.FormatUint(uint64(in.Index), 10)
}

func inputLabelFor(vm *viewmodel.FormatVM, idx uint32) string {
	for _, in := range vm.Inputs {
		if in.Index == idx {
			return inputLabel(in)
		}
	}

	return "Input " + strconv.FormatUint(uint64(idx), 10)
}

func formatOptions(vm *viewmodel.FormatVM) []string {
	out := make([]string, 0, len(vm.Formats))

	for _, f := range vm.Formats {
		out = append(out, string(f.FourCC))
	}

	return out
}

func sizeOptions(vm *viewmodel.FormatVM) []string {
	choices := vm.SizeChoices()
	out := make([]string, 0, len(choices))

	for _, s := range choices {
		if s.Type == domain.FrameSizeDiscrete {
			out = append(out, sizeLabel(s.Width, s.Height))
		}
	}

	return out
}

func hasDiscrete(vm *viewmodel.FormatVM) bool {
	for _, s := range vm.SizeChoices() {
		if s.Type == domain.FrameSizeDiscrete {
			return true
		}
	}

	return false
}

func hasFreeSizes(vm *viewmodel.FormatVM) bool {
	for _, s := range vm.SizeChoices() {
		if s.Type != domain.FrameSizeDiscrete {
			return true
		}
	}

	return false
}

func sizeLabel(w, h uint32) string {
	return fmt.Sprintf("%d×%d", w, h)
}

func parseSizeLabel(label string) (uint32, uint32, bool) {
	ws, hs, ok := strings.Cut(label, "×")
	if !ok {
		return 0, 0, false
	}

	w, err1 := strconv.ParseUint(ws, 10, 32)
	h, err2 := strconv.ParseUint(hs, 10, 32)

	return uint32(w), uint32(h), err1 == nil && err2 == nil //nolint:gosec // bounded by ParseUint 32
}

// setEntries shows the staged size, leaving a field being typed into alone.
func setEntries(wEntry, hEntry *commitEntry, w, h uint32) {
	show := func(e *commitEntry, v uint32) {
		if !e.typing() {
			e.show(strconv.FormatUint(uint64(v), 10))
		}
	}

	show(wEntry, w)
	show(hEntry, h)
}

func numericEntry(placeholder string, commit func(string)) *commitEntry {
	e := newCommitEntry(commit)
	e.TextStyle = fyne.TextStyle{Monospace: true}
	e.SetPlaceHolder(placeholder)

	return e
}

// captureDesc renders a capture config for the status lines.
func captureDesc(cfg domain.CaptureConfig) string {
	s := fmt.Sprintf("%s %d×%d (input %d)", string(cfg.FourCC), cfg.Width, cfg.Height, cfg.Input)

	if cfg.Interval != nil {
		s += " @ " + viewmodel.FPSLabel(*cfg.Interval)
	}

	return s
}
