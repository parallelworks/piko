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
	up      key.Binding
	down    key.Binding
	toggle  key.Binding
	confirm key.Binding
	dismiss key.Binding
	page    key.Binding
}

var pickerKeys = pickerKeyMap{
	up:      key.NewBinding(key.WithKeys("up")),
	down:    key.NewBinding(key.WithKeys("down")),
	toggle:  key.NewBinding(key.WithKeys("left", "right")),
	confirm: key.NewBinding(key.WithKeys("enter")),
	dismiss: key.NewBinding(key.WithKeys("esc")),
	page:    key.NewBinding(key.WithKeys("pgup", "pgdown")),
}

func (k pickerKeyMap) all() []key.Binding {
	return []key.Binding{k.up, k.down, k.toggle, k.confirm, k.dismiss, k.page}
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
	density  key.Binding
	expand   key.Binding
	preview  key.Binding
	rename   key.Binding
	prev     key.Binding
	next     key.Binding
	nextZone key.Binding
	prevZone key.Binding
}

var sessionPickerKeys = sessionPickerKeyMap{
	density:  key.NewBinding(key.WithKeys("ctrl+o")),
	expand:   key.NewBinding(key.WithKeys("ctrl+g")),
	preview:  key.NewBinding(key.WithKeys("ctrl+t")),
	rename:   key.NewBinding(key.WithKeys("f2")),
	prev:     key.NewBinding(key.WithKeys("ctrl+p")),
	next:     key.NewBinding(key.WithKeys("ctrl+n")),
	nextZone: key.NewBinding(key.WithKeys("tab")),
	prevZone: key.NewBinding(key.WithKeys("shift+tab")),
}

func (k sessionPickerKeyMap) all() []key.Binding {
	return []key.Binding{k.density, k.expand, k.preview, k.rename, k.prev, k.next, k.nextZone, k.prevZone}
}

// agentCenterKeyMap holds the agents list's keys on top of the shared picker's.
type agentCenterKeyMap struct {
	help        key.Binding
	open        key.Binding
	nextFilter  key.Binding
	prevFilter  key.Binding
	group       key.Binding
	search      key.Binding
	newSession  key.Binding
	newWorktree key.Binding
	resume      key.Binding
	fork        key.Binding
	rename      key.Binding
	pin         key.Binding
	stop        key.Binding
	archive     key.Binding
	hide        key.Binding
	remove      key.Binding
}

var agentCenterKeys = agentCenterKeyMap{
	help:        key.NewBinding(key.WithKeys("?")),
	open:        key.NewBinding(key.WithKeys("right")),
	nextFilter:  key.NewBinding(key.WithKeys("tab")),
	prevFilter:  key.NewBinding(key.WithKeys("shift+tab")),
	group:       key.NewBinding(key.WithKeys("g")),
	search:      key.NewBinding(key.WithKeys("f3", "/")),
	newSession:  key.NewBinding(key.WithKeys("n")),
	newWorktree: key.NewBinding(key.WithKeys("w")),
	resume:      key.NewBinding(key.WithKeys("o")),
	fork:        key.NewBinding(key.WithKeys("f")),
	rename:      key.NewBinding(key.WithKeys("r")),
	pin:         key.NewBinding(key.WithKeys("p")),
	stop:        key.NewBinding(key.WithKeys("x")),
	archive:     key.NewBinding(key.WithKeys("a")),
	hide:        key.NewBinding(key.WithKeys("h")),
	remove:      key.NewBinding(key.WithKeys("backspace")),
}

// agentCenterActions names each rebindable key in the agentsKeymap setting.
func (k *agentCenterKeyMap) actions() map[string]*key.Binding {
	return map[string]*key.Binding{
		"help": &k.help, "open": &k.open, "filter_next": &k.nextFilter, "filter_prev": &k.prevFilter,
		"group": &k.group, "search": &k.search, "new": &k.newSession, "new_worktree": &k.newWorktree,
		"resume": &k.resume, "fork": &k.fork, "rename": &k.rename, "toggle_pin": &k.pin,
		"stop": &k.stop, "archive": &k.archive, "hide": &k.hide, "delete": &k.remove,
	}
}

// openAgentsAction is the agentsKeymap entry that opens the agents list from
// the chat, on top of ← at an empty prompt; it has no default.
const openAgentsAction = "open_agents"

// withKeymap is the default keys with the user's overrides: an action given
// keys answers only to them, one given none is unbound, and an unknown action
// is ignored.
func (k agentCenterKeyMap) withKeymap(overrides map[string][]string) agentCenterKeyMap {
	actions := k.actions()
	for name, keys := range overrides {
		if b, ok := actions[name]; ok {
			*b = key.NewBinding(key.WithKeys(keys...))
			if len(keys) == 0 {
				b.SetEnabled(false)
			}
		}
	}
	return k
}

// keyLabel is a binding's first key as the help spells it.
func keyLabel(b key.Binding) string {
	keys := b.Keys()
	if !b.Enabled() || len(keys) == 0 {
		return "—"
	}
	switch keys[0] {
	case "shift+tab":
		return "⇧tab"
	case "tab":
		if len(keys) > 1 && keys[1] == "shift+tab" {
			return "tab/⇧tab"
		}
	}
	return keys[0]
}

func (k agentCenterKeyMap) all() []key.Binding {
	return []key.Binding{
		k.help, k.open, k.nextFilter, k.prevFilter, k.group, k.search, k.newSession, k.newWorktree,
		k.resume, k.fork, k.rename, k.pin, k.stop, k.archive, k.hide, k.remove,
	}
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

// confirmKeyMap holds the permission prompt's keys; on the rule row j and k type instead of moving.
type confirmKeyMap struct {
	up     key.Binding
	down   key.Binding
	choose key.Binding
	deny   key.Binding
	page   key.Binding
}

var confirmKeys = confirmKeyMap{
	up:     key.NewBinding(key.WithKeys("up", "k")),
	down:   key.NewBinding(key.WithKeys("down", "j")),
	choose: key.NewBinding(key.WithKeys("enter")),
	deny:   key.NewBinding(key.WithKeys("esc")),
	page:   key.NewBinding(key.WithKeys("pgup", "pgdown")),
}

func (k confirmKeyMap) all() []key.Binding {
	return []key.Binding{k.up, k.down, k.choose, k.deny, k.page}
}

// askKeyMap holds the question's keys; on its typed row digits, j, k and space type instead.
type askKeyMap struct {
	up     key.Binding
	down   key.Binding
	toggle key.Binding
	pick   key.Binding
	choose key.Binding
	cancel key.Binding
	page   key.Binding
}

var askKeys = askKeyMap{
	up:     key.NewBinding(key.WithKeys("up", "k")),
	down:   key.NewBinding(key.WithKeys("down", "j")),
	toggle: key.NewBinding(key.WithKeys("space", " ")),
	pick:   key.NewBinding(key.WithKeys("1", "2", "3", "4", "5", "6", "7", "8", "9")),
	choose: key.NewBinding(key.WithKeys("enter")),
	cancel: key.NewBinding(key.WithKeys("esc")),
	page:   key.NewBinding(key.WithKeys("pgup", "pgdown")),
}

func (k askKeyMap) all() []key.Binding {
	return []key.Binding{k.up, k.down, k.toggle, k.pick, k.choose, k.cancel, k.page}
}

// planKeyMap holds the plan review's keys; on its typed row digits, j, k, home and end type instead.
type planKeyMap struct {
	up        key.Binding
	down      key.Binding
	pick      key.Binding
	choose    key.Binding
	cancel    key.Binding
	edit      key.Binding
	withNote  key.Binding
	pageUp    key.Binding
	pageDown  key.Binding
	top       key.Binding
	bottom    key.Binding
	fieldEnds key.Binding
}

var planKeys = planKeyMap{
	up:        key.NewBinding(key.WithKeys("up", "k")),
	down:      key.NewBinding(key.WithKeys("down", "j")),
	pick:      key.NewBinding(key.WithKeys("1", "2", "3", "4", "5", "6", "7", "8", "9")),
	choose:    key.NewBinding(key.WithKeys("enter")),
	cancel:    key.NewBinding(key.WithKeys("esc")),
	edit:      key.NewBinding(key.WithKeys("ctrl+g")),
	withNote:  key.NewBinding(key.WithKeys("shift+tab")),
	pageUp:    key.NewBinding(key.WithKeys("pgup")),
	pageDown:  key.NewBinding(key.WithKeys("pgdown")),
	top:       key.NewBinding(key.WithKeys("home", "ctrl+home")),
	bottom:    key.NewBinding(key.WithKeys("end", "ctrl+end")),
	fieldEnds: key.NewBinding(key.WithKeys("home", "end")),
}

func (k planKeyMap) all() []key.Binding {
	return []key.Binding{k.up, k.down, k.pick, k.choose, k.cancel, k.edit, k.withNote, k.pageUp, k.pageDown, k.top, k.bottom}
}
