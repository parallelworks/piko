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

// pickerKeyMap holds the list-picker keys picker.navigate matches.
type pickerKeyMap struct {
	up       key.Binding
	down     key.Binding
	prev     key.Binding
	next     key.Binding
	nextZone key.Binding
	prevZone key.Binding
	toggle   key.Binding
	confirm  key.Binding
	dismiss  key.Binding
	page     key.Binding
}

var pickerKeys = pickerKeyMap{
	up:       key.NewBinding(key.WithKeys("up")),
	down:     key.NewBinding(key.WithKeys("down")),
	prev:     key.NewBinding(key.WithKeys("ctrl+p")),
	next:     key.NewBinding(key.WithKeys("ctrl+n")),
	nextZone: key.NewBinding(key.WithKeys("tab")),
	prevZone: key.NewBinding(key.WithKeys("shift+tab")),
	toggle:   key.NewBinding(key.WithKeys("left", "right")),
	confirm:  key.NewBinding(key.WithKeys("enter")),
	dismiss:  key.NewBinding(key.WithKeys("esc")),
	page:     key.NewBinding(key.WithKeys("pgup", "pgdown")),
}

func (k pickerKeyMap) all() []key.Binding {
	return []key.Binding{k.up, k.down, k.prev, k.next, k.nextZone, k.prevZone, k.toggle, k.confirm, k.dismiss, k.page}
}

// modelPickerKeyMap holds the model picker's keys on top of the shared picker's.
type modelPickerKeyMap struct {
	refresh key.Binding
}

var modelPickerKeys = modelPickerKeyMap{
	refresh: key.NewBinding(key.WithKeys("ctrl+r")),
}

func (k modelPickerKeyMap) all() []key.Binding {
	return []key.Binding{k.refresh}
}

// sessionPickerKeyMap holds the resume picker's keys on top of the shared picker's.
type sessionPickerKeyMap struct {
	density key.Binding
	expand  key.Binding
	preview key.Binding
	rename  key.Binding
}

var sessionPickerKeys = sessionPickerKeyMap{
	density: key.NewBinding(key.WithKeys("ctrl+o")),
	expand:  key.NewBinding(key.WithKeys("ctrl+g")),
	preview: key.NewBinding(key.WithKeys("ctrl+t")),
	rename:  key.NewBinding(key.WithKeys("f2")),
}

func (k sessionPickerKeyMap) all() []key.Binding {
	return []key.Binding{k.density, k.expand, k.preview, k.rename}
}

// previewKeyMap holds the keys of the resume picker's session preview.
type previewKeyMap struct {
	back     key.Binding
	up       key.Binding
	down     key.Binding
	pageUp   key.Binding
	pageDown key.Binding
	top      key.Binding
	bottom   key.Binding
	tools    key.Binding
	resume   key.Binding
}

var previewKeys = previewKeyMap{
	back:     key.NewBinding(key.WithKeys("ctrl+t", "esc")),
	up:       key.NewBinding(key.WithKeys("up", "ctrl+p")),
	down:     key.NewBinding(key.WithKeys("down", "ctrl+n")),
	pageUp:   key.NewBinding(key.WithKeys("pgup")),
	pageDown: key.NewBinding(key.WithKeys("pgdown")),
	top:      key.NewBinding(key.WithKeys("home", "ctrl+home")),
	bottom:   key.NewBinding(key.WithKeys("end", "ctrl+end")),
	tools:    key.NewBinding(key.WithKeys("ctrl+o")),
	resume:   key.NewBinding(key.WithKeys("enter")),
}

type effortKeyMap struct {
	lower   key.Binding
	raise   key.Binding
	confirm key.Binding
	cancel  key.Binding
}

var effortKeys = effortKeyMap{
	lower:   key.NewBinding(key.WithKeys("left")),
	raise:   key.NewBinding(key.WithKeys("right")),
	confirm: key.NewBinding(key.WithKeys("enter")),
	cancel:  key.NewBinding(key.WithKeys("esc")),
}

func (k effortKeyMap) all() []key.Binding {
	return []key.Binding{k.lower, k.raise, k.confirm, k.cancel}
}
