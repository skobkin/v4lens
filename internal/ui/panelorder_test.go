package ui

import (
	"slices"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// names lists the control names of a panel in display order.
func names(p *ControlPanel, descs []domain.ControlDescriptor) []string {
	var out []string

	walk(p.box, func(o fyne.CanvasObject) {
		l, ok := o.(*widget.Label)
		if ok && slices.ContainsFunc(descs, func(d domain.ControlDescriptor) bool { return d.Name == l.Text }) {
			out = append(out, l.Text)
		}
	})

	return out
}

func TestPanelFollowsTheCuratedOrder(t *testing.T) {
	newTestEnv(t)

	intControl := func(id uint32, name string) domain.ControlDescriptor {
		return domain.ControlDescriptor{ID: id, Name: name, Type: domain.TypeInteger, Max: 10, Step: 1, ClassName: "Class"}
	}

	// Device (ID) order.
	image := []domain.ControlDescriptor{
		intControl(0x00980900, "Brightness"),
		intControl(0x00980912, "Autogain"),
		intControl(0x00980913, "Gain"),
		intControl(0x0098091b, "Sharpness"),
		intControl(0x009a0902, "Exposure Time"),
	}
	p := NewControlPanel(Hooks{})
	p.SetContent(image, nil, false)

	want := []string{"Exposure Time", "Autogain", "Gain", "Brightness", "Sharpness"}
	if got := names(p, image); !slices.Equal(got, want) {
		t.Fatalf("image = %v, want %v", got, want)
	}

	advanced := []domain.ControlDescriptor{
		intControl(0x00980001+100, "Vendor B"),
		intControl(0x0098090d, "Do White Balance"),
		intControl(0x0098090c, "Auto White Balance"),
		intControl(0x00980001+50, "Vendor A"),
	}
	p.SetContent(advanced, nil, true)

	want = []string{"Auto White Balance", "Do White Balance", "Vendor B", "Vendor A"}
	if got := names(p, advanced); !slices.Equal(got, want) {
		t.Fatalf("advanced = %v, want %v", got, want)
	}
}
