package tui

import "charm.land/bubbles/v2/key"

// globalKeyMap holds the root's own keys, matched after surfaces, search and typeaheads pass.
type globalKeyMap struct {
	interrupt   key.Binding
	escape      key.Binding
	quit        key.Binding
	clearScreen key.Binding
	paste       key.Binding
	cycleMode   key.Binding
	follow      key.Binding
	verbose     key.Binding
	todos       key.Binding
	search      key.Binding
	jumpBottom  key.Binding
	jumpTop     key.Binding
	shortcuts   key.Binding
}

var globalKeys = globalKeyMap{
	interrupt:   key.NewBinding(key.WithKeys("ctrl+c")),
	escape:      key.NewBinding(key.WithKeys("esc")),
	quit:        key.NewBinding(key.WithKeys("ctrl+d")),
	clearScreen: key.NewBinding(key.WithKeys("ctrl+l")),
	paste:       key.NewBinding(key.WithKeys("ctrl+v")),
	cycleMode:   key.NewBinding(key.WithKeys("shift+tab")),
	follow:      key.NewBinding(key.WithKeys("ctrl+r")),
	verbose:     key.NewBinding(key.WithKeys("ctrl+o")),
	todos:       key.NewBinding(key.WithKeys("ctrl+t")),
	search:      key.NewBinding(key.WithKeys("ctrl+f")),
	jumpBottom:  key.NewBinding(key.WithKeys("ctrl+end")),
	jumpTop:     key.NewBinding(key.WithKeys("ctrl+home")),
	shortcuts:   key.NewBinding(key.WithKeys("?")),
}

// browserKeyMap holds the drill-down keys the /mcp and /hooks browsers share.
type browserKeyMap struct {
	up    key.Binding
	down  key.Binding
	open  key.Binding
	back  key.Binding
	close key.Binding
	page  key.Binding
}

var browserKeys = browserKeyMap{
	up:    key.NewBinding(key.WithKeys("up", "k")),
	down:  key.NewBinding(key.WithKeys("down", "j")),
	open:  key.NewBinding(key.WithKeys("enter", "right", "l")),
	back:  key.NewBinding(key.WithKeys("esc", "left", "h")),
	close: key.NewBinding(key.WithKeys("q")),
	page:  key.NewBinding(key.WithKeys("pgup", "pgdown")),
}

func (k browserKeyMap) all() []key.Binding {
	return []key.Binding{k.up, k.down, k.open, k.back, k.close, k.page}
}
