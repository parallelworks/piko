package tui

import (
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// loadedAllocationPicker shows allocations at the size a 24-row terminal gives the picker.
func loadedAllocationPicker(t *testing.T, svc *stubModels, allocations ...parallelworks.Allocation) *allocationPickerSurface {
	t.Helper()
	p := newAllocationPickerSurface(t.Context(), nil, svc)
	p.refresh()
	p.update(allocationsLoadedMsg{Allocations: allocations})
	var h surfaceHost
	p.view(80, h.budget(24))
	return p
}

func TestAllocationPickerLoadsInPlace(t *testing.T) {
	p := newAllocationPickerSurface(t.Context(), nil, &stubModels{})
	if cmd := p.refresh(); cmd == nil {
		t.Fatal("refresh returned no fetch")
	}
	if got := p.loading(); got != "fetching allocations..." {
		t.Errorf("loading() = %q, want the status line's hint", got)
	}
	// Keys and the mouse wait for the list.
	if res, cmd := p.update(tea.KeyPressMsg{Code: tea.KeyEscape}); res.close || cmd != nil {
		t.Error("esc acted on a loading picker")
	}
	if _, _, took := p.mouse(tea.MouseWheelMsg{Button: tea.MouseWheelDown}, searchPickerFirstRow()); took {
		t.Error("a loading picker took the wheel from the transcript")
	}
	p.update(allocationsLoadedMsg{Allocations: []parallelworks.Allocation{{Name: "prod"}}})
	if p.loading() != "" || len(p.allocations) != 1 {
		t.Fatalf("the list did not replace the spinner: loading %q, %d allocations", p.loading(), len(p.allocations))
	}
}

func TestAllocationPickerHoverAndClick(t *testing.T) {
	svc := &stubModels{}
	p := loadedAllocationPicker(t, svc, parallelworks.Allocation{Name: "alloc-a"}, parallelworks.Allocation{Name: "alloc-b"})
	row := searchPickerFirstRow() + 1 // the second allocation: a flat list has no header
	p.mouse(tea.MouseMotionMsg{}, row)
	if p.cursor != 1 {
		t.Errorf("hover set cursor = %d, want 1", p.cursor)
	}
	res, _, _ := p.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, row)
	if svc.allocation != "alloc-b" || svc.savedAllocation != "alloc-b" {
		t.Errorf("allocation %q, saved %q; want both alloc-b", svc.allocation, svc.savedAllocation)
	}
	if got, ok := res.intent.(allocationPickedMsg); !res.close || !ok || got.name != "alloc-b" {
		t.Errorf("result %+v, want the picker closed on alloc-b", res)
	}
}

func TestAllocationPickerFilter(t *testing.T) {
	p := loadedAllocationPicker(t, &stubModels{},
		parallelworks.Allocation{Name: "prod-east"}, parallelworks.Allocation{Name: "prod-west"}, parallelworks.Allocation{Name: "staging"})
	for _, r := range "stag" {
		p.update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if len(p.allocations) != 1 || p.allocations[0].Name != "staging" {
		t.Fatalf("filter narrowed to %d, want just staging", len(p.allocations))
	}
}

func TestAllocationPickerClosesWithNothingToPick(t *testing.T) {
	for name, msg := range map[string]tea.Msg{
		"an empty list": allocationsLoadedMsg{},
		"a fetch error": allocationsErrMsg{Err: errors.New("unreachable")},
	} {
		p := newAllocationPickerSurface(t.Context(), nil, &stubModels{})
		p.refresh()
		if res, _ := p.update(msg); !res.close {
			t.Errorf("%s left the picker open", name)
		}
	}
}

func TestAllocationPickerEscAnswersNone(t *testing.T) {
	svc := &stubModels{}
	p := loadedAllocationPicker(t, svc, parallelworks.Allocation{Name: "prod"})
	res, _ := p.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if got, ok := res.intent.(allocationPickedMsg); !res.close || !ok || got.name != "" {
		t.Errorf("result %+v, want the picker closed on no allocation", res)
	}
	if svc.allocation != "" {
		t.Errorf("esc set allocation %q", svc.allocation)
	}
}
