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
	images      key.Binding
	undoRewind  key.Binding
	search      key.Binding
	jumpBottom  key.Binding
	jumpTop     key.Binding
	shortcuts   key.Binding
	submit      key.Binding
	background  key.Binding
	raiseEffort key.Binding
	lowerEffort key.Binding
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
	images:      key.NewBinding(key.WithKeys("alt+i")),
	undoRewind:  key.NewBinding(key.WithKeys("alt+u")),
	search:      key.NewBinding(key.WithKeys("ctrl+f")),
	jumpBottom:  key.NewBinding(key.WithKeys("ctrl+end")),
	jumpTop:     key.NewBinding(key.WithKeys("ctrl+home")),
	shortcuts:   key.NewBinding(key.WithKeys("?")),
	submit:      key.NewBinding(key.WithKeys("enter")),
	background:  key.NewBinding(key.WithKeys("ctrl+b")),
	// Taken from the input's line selection; shift+←/→ and the mouse still select.
	raiseEffort: key.NewBinding(key.WithKeys("shift+up")),
	lowerEffort: key.NewBinding(key.WithKeys("shift+down")),
}

// sendNowKeyMap hands steered messages to the model mid-turn; lead then chord stands in where ctrl+enter reads as enter.
type sendNowKeyMap struct {
	now   key.Binding
	lead  key.Binding
	chord key.Binding
}

var sendNowKeys = sendNowKeyMap{
	now:   key.NewBinding(key.WithKeys("ctrl+enter")),
	lead:  key.NewBinding(key.WithKeys("ctrl+x")),
	chord: key.NewBinding(key.WithKeys("ctrl+s")),
}

// shellsKeyMap holds the /tasks panel's keys; in a command's details enter and space close it too.
type shellsKeyMap struct {
	up      key.Binding
	down    key.Binding
	view    key.Binding
	stop    key.Binding
	back    key.Binding
	close   key.Binding
	dismiss key.Binding
	page    key.Binding
}

var shellsKeys = shellsKeyMap{
	up:      key.NewBinding(key.WithKeys("up", "k")),
	down:    key.NewBinding(key.WithKeys("down", "j")),
	view:    key.NewBinding(key.WithKeys("enter")),
	stop:    key.NewBinding(key.WithKeys("x")),
	back:    key.NewBinding(key.WithKeys("left")),
	close:   key.NewBinding(key.WithKeys("esc")),
	dismiss: key.NewBinding(key.WithKeys("esc", "enter", "space", " ")),
	page:    key.NewBinding(key.WithKeys("pgup", "pgdown")),
}

// diffKeyMap holds the /diff panel's keys; in a file's diff esc goes back to the list.
type diffKeyMap struct {
	up       key.Binding
	down     key.Binding
	view     key.Binding
	back     key.Binding
	close    key.Binding
	pageUp   key.Binding
	pageDown key.Binding
}

var diffKeys = diffKeyMap{
	up:       key.NewBinding(key.WithKeys("up", "k")),
	down:     key.NewBinding(key.WithKeys("down", "j")),
	view:     key.NewBinding(key.WithKeys("enter", "right")),
	back:     key.NewBinding(key.WithKeys("esc", "left")),
	close:    key.NewBinding(key.WithKeys("esc")),
	pageUp:   key.NewBinding(key.WithKeys("pgup")),
	pageDown: key.NewBinding(key.WithKeys("pgdown")),
}

// switcherKeyMap holds the agent list's keys while its caret is on a row or on the shells count before them.
type switcherKeyMap struct {
	down    key.Binding
	up      key.Binding
	open    key.Binding
	back    key.Binding
	stop    key.Binding
	stopAll key.Binding
}

var switcherKeys = switcherKeyMap{
	down:    key.NewBinding(key.WithKeys("down", "ctrl+n")),
	up:      key.NewBinding(key.WithKeys("up", "ctrl+p")),
	open:    key.NewBinding(key.WithKeys("enter")),
	back:    key.NewBinding(key.WithKeys("esc")),
	stop:    key.NewBinding(key.WithKeys("x")),
	stopAll: key.NewBinding(key.WithKeys("ctrl+x")),
}

// searchKeyMap holds the keys of ctrl+f's transcript search; any other key types into the query.
type searchKeyMap struct {
	close key.Binding
	next  key.Binding
	prev  key.Binding
	back  key.Binding
}

var searchKeys = searchKeyMap{
	close: key.NewBinding(key.WithKeys("esc")),
	next:  key.NewBinding(key.WithKeys("enter", "down", "ctrl+n")),
	prev:  key.NewBinding(key.WithKeys("up", "ctrl+p")),
	back:  key.NewBinding(key.WithKeys("backspace")),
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

// skillsKeyMap holds the /skills browser's list keys on top of the shared picker's.
type skillsKeyMap struct {
	toggle  key.Binding
	details key.Binding
	sort    key.Binding
	search  key.Binding
}

var skillsKeys = skillsKeyMap{
	toggle:  key.NewBinding(key.WithKeys("enter", "space", " ")),
	details: key.NewBinding(key.WithKeys("right")),
	sort:    key.NewBinding(key.WithKeys("t")),
	search:  key.NewBinding(key.WithKeys("/")),
}

// panelKeyMap holds a tabbed panel's keys; every other key is its shown tab's.
type panelKeyMap struct {
	next key.Binding
	prev key.Binding
}

var panelKeys = panelKeyMap{
	next: key.NewBinding(key.WithKeys("tab")),
	prev: key.NewBinding(key.WithKeys("shift+tab")),
}

// commandTabKeyMap holds the keys of a tab showing commands' answers.
type commandTabKeyMap struct {
	up       key.Binding
	down     key.Binding
	pageUp   key.Binding
	pageDown key.Binding
	refresh  key.Binding
	close    key.Binding
}

var commandTabKeys = commandTabKeyMap{
	up:       key.NewBinding(key.WithKeys("up", "k")),
	down:     key.NewBinding(key.WithKeys("down", "j")),
	pageUp:   key.NewBinding(key.WithKeys("pgup")),
	pageDown: key.NewBinding(key.WithKeys("pgdown")),
	refresh:  key.NewBinding(key.WithKeys("ctrl+r")),
	close:    key.NewBinding(key.WithKeys("esc")),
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

// modelPickerKeyMap holds the model picker's keys on top of the shared picker's.
type modelPickerKeyMap struct {
	refresh key.Binding
}

var modelPickerKeys = modelPickerKeyMap{
	refresh: key.NewBinding(key.WithKeys("ctrl+r")),
}

// choiceKeyMap holds a numbered choice's keys on top of the shared picker's.
type choiceKeyMap struct {
	pick key.Binding
}

var choiceKeys = choiceKeyMap{
	pick: key.NewBinding(key.WithKeys("1", "2", "3", "4", "5", "6", "7", "8", "9")),
}

// addDirKeyMap holds the add-directory dialog's keys on top of the shared picker's.
type addDirKeyMap struct {
	complete key.Binding
}

var addDirKeys = addDirKeyMap{
	complete: key.NewBinding(key.WithKeys("tab")),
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

// askKeyMap holds the question's keys; on its typed rows digits, j, k, n and space type instead.
type askKeyMap struct {
	up     key.Binding
	down   key.Binding
	toggle key.Binding
	pick   key.Binding
	choose key.Binding
	cancel key.Binding
	page   key.Binding
	notes  key.Binding
}

var askKeys = askKeyMap{
	up:     key.NewBinding(key.WithKeys("up", "k")),
	down:   key.NewBinding(key.WithKeys("down", "j")),
	toggle: key.NewBinding(key.WithKeys("space", " ")),
	pick:   key.NewBinding(key.WithKeys("1", "2", "3", "4", "5", "6", "7", "8", "9")),
	choose: key.NewBinding(key.WithKeys("enter")),
	cancel: key.NewBinding(key.WithKeys("esc")),
	page:   key.NewBinding(key.WithKeys("pgup", "pgdown")),
	notes:  key.NewBinding(key.WithKeys("n")),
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
