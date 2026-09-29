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
