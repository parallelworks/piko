package tui

import (
	"context"
	"fmt"
	"strings"

	parallelworks "github.com/parallelworks/sdk/go/v8"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
)

// allocationPickerSurface is the /allocation picker, which shows a spinner until its list arrives.
type allocationPickerSurface struct {
	picker
	ctx         context.Context
	client      *parallelworks.Client
	svc         ModelService
	fetch       listFetch
	all         []parallelworks.Allocation
	allocations []parallelworks.Allocation // all, filtered by the query
	maxHeight   int                        // from the last render, which keys measure against
}

func newAllocationPickerSurface(ctx context.Context, client *parallelworks.Client, svc ModelService) *allocationPickerSurface {
	return &allocationPickerSurface{
		picker: newPickerWithSearch(0),
		ctx:    ctx,
		client: client,
		svc:    svc,
		fetch:  newListFetch("Fetching allocations..."),
	}
}

// allocationPickedMsg is the picker's answer; name is empty when it closed without one.
type allocationPickedMsg struct{ name string }

func (*allocationPickerSurface) id() string { return "allocation" }

func (p *allocationPickerSurface) loading() bool { return p.fetch.loading() }

func (p *allocationPickerSurface) refresh() tea.Cmd {
	return p.fetch.start(fetchAllocationsCmd(p.ctx, p.client))
}

func (p *allocationPickerSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return p.handleKey(msg)
	case spinner.TickMsg:
		return surfaceResult{}, p.fetch.tick(msg)
	case allocationsLoadedMsg:
		if !p.fetch.pending {
			break
		}
		// The root reports an empty list, as it does an error.
		if len(msg.Allocations) == 0 {
			return surfaceResult{close: true}, nil
		}
		p.fetch.pending = false
		p.all = msg.Allocations
		p.refilter()
	case allocationsErrMsg:
		if p.fetch.pending {
			return surfaceResult{close: true}, nil
		}
	}
	return surfaceResult{}, nil
}

func (p *allocationPickerSurface) handleKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	if p.fetch.pending {
		return surfaceResult{}, nil
	}
	switch p.navigate(msg, pickerNav{budget: p.rowBudget()}) {
	case pickerRefilter:
		p.refilter()
	case pickerActivate:
		return p.pick()
	case pickerDismiss:
		return surfaceResult{close: true, intent: allocationPickedMsg{}}, nil
	}
	return surfaceResult{}, nil
}

func (p *allocationPickerSurface) pick() (surfaceResult, tea.Cmd) {
	if p.cursor < 0 || p.cursor >= len(p.allocations) {
		return surfaceResult{}, nil
	}
	selected := p.allocations[p.cursor]
	p.svc.SetAllocation(selected.Name)
	p.svc.SaveAllocationPreference(selected.Name)
	return surfaceResult{close: true, intent: allocationPickedMsg{name: selected.Name}}, nil
}

func (p *allocationPickerSurface) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	if p.fetch.pending {
		return surfaceResult{}, nil, false
	}
	clicked, took := p.listMouse(msg, row, searchPickerFirstRow(), p.rowBudget())
	if clicked {
		res, cmd := p.pick()
		return res, cmd, true
	}
	return surfaceResult{}, nil, took
}

func (p *allocationPickerSurface) refilter() {
	if p.query() == "" {
		p.allocations = p.all
	} else {
		lower := strings.ToLower(p.query())
		filtered := make([]parallelworks.Allocation, 0, len(p.all))
		for _, a := range p.all {
			if strings.Contains(strings.ToLower(a.Name), lower) {
				filtered = append(filtered, a)
			}
		}
		p.allocations = filtered
	}
	p.setRows(len(p.allocations), func(int) string { return "" })
}

// rowBudget caps the list so the transcript above keeps some space.
func (p *allocationPickerSurface) rowBudget() int {
	return pickerRowBudget(p.maxHeight, 3)
}

const allocationHint = "type to filter · ↑/↓ move · enter select · esc close"

func allocationUsage(alloc parallelworks.Allocation) string {
	if alloc.Used == nil && alloc.EstimatedUsed == nil {
		return ""
	}
	var used float64
	if alloc.Used != nil {
		used = *alloc.Used
	}
	if alloc.EstimatedUsed != nil {
		used = max(used, *alloc.EstimatedUsed)
	}
	if alloc.Unit == "" || alloc.Unit == "USD" {
		return fmt.Sprintf("$%.2f / $%.2f used", used, alloc.Total)
	}
	return fmt.Sprintf("%.2f / %.2f %s used", used, alloc.Total, sanitizeLabel(alloc.Unit))
}

func (p *allocationPickerSurface) view(width, maxHeight int) string {
	p.maxHeight = maxHeight
	if p.fetch.pending {
		return p.fetch.view()
	}
	empty := dimStyle.Render("No allocations available")
	if p.query() != "" {
		empty = dimStyle.Render(fmt.Sprintf("No allocations match %q", p.query()))
	}
	chrome := searchPickerChrome{
		title:       "Select an allocation",
		placeholder: "Search allocations…",
		hint:        allocationHint,
	}
	return strings.TrimSuffix(searchPickerView(width, &p.picker, chrome, p.rowBudget(), empty, func(itemIdx int, selected bool) string {
		alloc := p.allocations[itemIdx]
		usage := ""
		if text := allocationUsage(alloc); text != "" {
			usage = dimStyle.Render(" (" + text + ")")
		}
		return listRow(alloc.Name, selected && !p.onSearch()) + usage
	}, nil), "\n")
}
