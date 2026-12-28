package ui

import (
	"cmp"
	"math"
	"slices"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/resources"
	"git.skobk.in/skobkin/v4lens/internal/ui/viewmodel"
)

// cardGap is the vertical air between group cards.
const cardGap = 10

// ControlPanel renders one tab's controls: curated semantics place
// well-known controls into ordered groups (Image/PTZ), everything else
// lands in Advanced grouped by control class in driver order. Unknown
// controls never disappear. Groups render as rounded cards, and the card
// stack scrolls — cards are much taller than the old flat lists.
type ControlPanel struct {
	hooks Hooks
	// canvas holds the focus that removed rows must give up; may be nil.
	canvas fyne.Canvas
	sink   *focusSink
	// disconnected disables every row; the values stay readable.
	disconnected bool
	// descs are the shown controls, for replaying their state.
	descs []domain.ControlDescriptor

	box       *fyne.Container
	scroller  *container.Scroll
	renderers map[uint32]ControlRenderer
}

// NewControlPanel builds an empty panel.
func NewControlPanel(hooks Hooks) *ControlPanel {
	p := &ControlPanel{
		hooks:     hooks,
		box:       newSpacedVBox(cardGap),
		renderers: map[uint32]ControlRenderer{},
	}

	p.scroller = container.NewVScroll(container.NewPadded(p.box))

	return p
}

// Object returns the panel canvas object.
func (p *ControlPanel) Object() fyne.CanvasObject {
	return p.scroller
}

// Renderer returns the live renderer for one control (nil when the panel
// does not show it).
func (p *ControlPanel) Renderer(id uint32) ControlRenderer {
	return p.renderers[id]
}

// Update refreshes the values and state of the shown controls in place;
// unsettled names the controls whose widgets must keep what they show, older
// those whose values here are out of date.
func (p *ControlPanel) Update(
	descs []domain.ControlDescriptor,
	values map[uint32]domain.ControlValue,
	unsettled, older func(id uint32) bool,
) {
	for _, d := range descs {
		r, ok := p.renderers[d.ID]
		if !ok {
			continue
		}

		// Asked first: a write finishing right after is then seen as newer
		// than the values.
		busy := unsettled(d.ID)
		if older(d.ID) {
			continue
		}

		var v *domain.ControlValue

		if val, ok := values[d.ID]; ok {
			v = &val
		}

		r.Update(v, busy)
	}

	p.descs = descs
	p.applyState()
}

// SetConnected enables or disables the rows with the device's presence.
func (p *ControlPanel) SetConnected(connected bool) {
	p.disconnected = !connected
	p.applyState()
}

func (p *ControlPanel) applyState() {
	for _, d := range p.descs {
		if r, ok := p.renderers[d.ID]; ok {
			enabled, reason := viewmodel.ControlState(!p.disconnected, d)
			r.SetDisabled(!enabled, reason)
		}
	}
}

// ShowMessage replaces the controls with a note, e.g. while they load.
func (p *ControlPanel) ShowMessage(message string) {
	p.clear()

	label := widget.NewLabel(message)
	label.Alignment = fyne.TextAlignCenter
	label.TextStyle = fyne.TextStyle{Italic: true}
	label.Importance = widget.LowImportance
	label.Wrapping = fyne.TextWrapWord

	p.box.Add(label)
}

// clear detaches and removes all rows.
func (p *ControlPanel) clear() {
	for _, r := range p.renderers {
		r.Detach(p.canvas, p.sink)
	}

	p.renderers = map[uint32]ControlRenderer{}
	p.descs = nil
	p.box.RemoveAll()
}

// SetContent rebuilds the panel from descriptors and current values.
// Values may lack entries for write-only controls; those render editable
// without an echo.
func (p *ControlPanel) SetContent(descs []domain.ControlDescriptor, values map[uint32]domain.ControlValue, advanced bool) {
	p.clear()

	if len(descs) == 0 {
		empty := widget.NewLabel("No controls in this tab.")
		empty.Alignment = fyne.TextAlignCenter
		empty.TextStyle = fyne.TextStyle{Italic: true}
		empty.Importance = widget.LowImportance

		p.box.Add(container.NewCenter(empty))

		return
	}

	for _, group := range groupControls(descs, advanced) {
		rows := make([]fyne.CanvasObject, 0, len(group.descs))

		for _, d := range group.descs {
			var v *domain.ControlValue

			if val, ok := values[d.ID]; ok {
				v = &val
			}

			r := newControlRenderer(d, v, p.hooks)
			p.renderers[d.ID] = r
			rows = append(rows, r.Object())
		}

		p.box.Add(newCard(groupIcon(group.title), group.title, rows))
	}

	p.descs = descs
	p.applyState()
}

// groupIcon picks a card header icon for a group title: curated groups
// get their semantic glyph, driver-class groups the generic chip.
func groupIcon(title string) fyne.Resource {
	switch title {
	case viewmodel.GroupExposure:

		return theme.NewThemedResource(resources.SunIcon)
	case viewmodel.GroupImage:

		return theme.NewThemedResource(resources.SlidersIcon)
	case viewmodel.GroupWhiteBalance:

		return theme.NewThemedResource(resources.ThermometerIcon)
	case viewmodel.GroupFocus:

		return theme.NewThemedResource(resources.LensIcon)
	case viewmodel.GroupPTZ:

		return theme.NewThemedResource(resources.CrosshairIcon)
	default:

		return theme.NewThemedResource(resources.ChipIcon)
	}
}

// controlGroup is one titled block of controls.
type controlGroup struct {
	title string
	descs []domain.ControlDescriptor
}

// groupControls buckets descriptors into titled groups. Curated tabs order
// the groups by the curated table; Advanced puts its curated groups first and
// the rest by control class in driver order. Within a group the curated
// controls come first in their curated order, then the others in driver order.
func groupControls(descs []domain.ControlDescriptor, advanced bool) []controlGroup {
	type bucket struct {
		title string
		order int
		descs []domain.ControlDescriptor
	}

	var (
		buckets []*bucket
		byTitle = map[string]*bucket{}
	)

	bucketFor := func(title string, order int) *bucket {
		if b, ok := byTitle[title]; ok {
			return b
		}

		b := &bucket{title: title, order: order}
		byTitle[title] = b
		buckets = append(buckets, b)

		return b
	}

	for _, d := range descs {
		sem := viewmodel.Classify(d)

		// A control classified out of this tab still shows, never dropped.
		title, order := sem.Group, groupOrderOf(sem.Group)

		if advanced {
			// Curated controls routed here (white balance) keep their
			// semantic group, so the gating toggle and the gated control
			// stay together.
			if sem.Curated && sem.Tab == viewmodel.TabAdvanced {
				order = 0
			} else {
				title, order = d.ClassName, len(descs)+len(buckets)

				if title == "" {
					title = sem.Group
				}
			}
		}

		b := bucketFor(title, order)
		b.descs = append(b.descs, d)
	}

	slices.SortStableFunc(buckets, func(x, y *bucket) int { return cmp.Compare(x.order, y.order) })

	out := make([]controlGroup, 0, len(buckets))

	for _, b := range buckets {
		slices.SortStableFunc(b.descs, func(x, y domain.ControlDescriptor) int {
			return cmp.Compare(controlOrderOf(x), controlOrderOf(y))
		})
		out = append(out, controlGroup{title: b.title, descs: b.descs})
	}

	return out
}

func controlOrderOf(d domain.ControlDescriptor) int {
	if sem := viewmodel.Classify(d); sem.Curated {
		return sem.Order
	}

	return math.MaxInt
}

func groupOrderOf(group string) int {
	if o, ok := viewmodel.GroupOrder[group]; ok {
		return o
	}

	return 1 << 30
}
