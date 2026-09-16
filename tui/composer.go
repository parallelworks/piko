package tui

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

const (
	minInputHeight = 1
	maxInputHeight = 10

	defaultPlaceholder = "Type a message (or /help for commands)..."
	queuedPlaceholder  = "Press up to edit queued messages"

	inputChipNameMax = 40
	// inputChipMinRoom: below this a clipped label is mostly ellipsis.
	inputChipMinRoom = 8
)

func newInputTextarea() textarea.Model {
	ta := textarea.New()
	ta.Placeholder = defaultPlaceholder
	ta.ShowLineNumbers = false
	ta.CharLimit = 0
	// Sized by visual rows, so soft-wrapped pastes expand the input too.
	ta.DynamicHeight = true
	ta.MinHeight = minInputHeight
	ta.MaxHeight = maxInputHeight
	ta.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "> "
		}
		return "  "
	})
	// A legacy terminal can't distinguish shift+enter from enter, so ctrl+j and alt+enter are fallbacks.
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"))
	// The default cursor-line background is a hardcoded ANSI block that's illegible on light or custom terminal palettes.
	styles := textarea.DefaultStyles(mdDark)
	styles.Focused.CursorLine = styles.Focused.CursorLine.UnsetBackground()
	styles.Blurred.CursorLine = styles.Blurred.CursorLine.UnsetBackground()
	ta.SetStyles(styles)
	ta.Focus()
	return ta
}

// ruleLine is a full-width dim horizontal rule.
func ruleLine(width int) string {
	return dimStyle.Render(strings.Repeat("─", max(width, 1)))
}

// inputBoxView wraps the input body in edge-to-edge rules.
func inputBoxView(width int, body string, agent *agentSession, sessionLabel string) string {
	width = max(width, 1)
	ruleStyle, chipStyle := dimStyle, boldStyle
	left := ""
	if agent != nil {
		if st, ok := agentColorStyle(agent.color); ok {
			ruleStyle, chipStyle = st, st.Bold(true)
		}
		chip := chipStyle.Render("@" + agent.id)
		if name := sanitizeLabel(agent.name); name != "" && name != agent.id {
			chip += ruleStyle.Render(" · " + ansi.Truncate(name, inputChipNameMax, "..."))
		}
		left = ruleStyle.Render("─ ") + chip + ruleStyle.Render(" ")
	}
	right := ""
	if label := sanitizeLabel(sessionLabel); label != "" {
		// The label's dressing plus one rule cell before it; View clips at width,
		// so a label that cannot fit is dropped rather than half drawn.
		if room := width - lipgloss.Width(left) - 4; room >= min(inputChipMinRoom, lipgloss.Width(label)) {
			right = ruleStyle.Render(" " + ansi.Truncate(label, min(inputChipNameMax, room), "...") + " ─")
		}
	}
	fill := strings.Repeat("─", max(width-lipgloss.Width(left)-lipgloss.Width(right), 0))
	top := left + ruleStyle.Render(fill) + right
	return top + "\n" + body + "\n" + ruleStyle.Render(strings.Repeat("─", width))
}

// shellPromptFunc swaps the input's leading "> " for a magenta "! " so a `!`
// shell shortcut being typed reads as shell mode.
func shellPromptFunc(info textarea.PromptInfo) string {
	if info.LineNumber == 0 {
		return shellPrefixStyle.Render("!") + " "
	}
	return "  "
}

// openAskInput readies the textarea for a free-text ask answer or discussion.
func (c *composer) openAskInput(chat bool) {
	c.textarea.SetValue("")
	if chat {
		c.textarea.Placeholder = "Type a message to discuss..."
	} else {
		c.textarea.Placeholder = "Type your answer..."
	}
	c.textarea.Focus()
}

// composer holds the shared message-input state — the textarea, input-history
// recall, the slash-command palette, the @ file picker, and the model
// type-ahead filter — plus the helpers that drive them. FSModel embeds it.
type composer struct {
	agent    AgentRunner
	textarea textarea.Model
	commands []SlashCommandInfo

	showShortcuts bool // the ? keybindings grid is expanded

	palettePicker picker
	// paletteDismissedFor is the input value when Esc closed the palette; the
	// palette stays hidden until the input changes, without touching the draft.
	paletteDismissedFor string

	fileMatches    []string
	fileQuery      string
	mentionMatches []mentionTarget
	atPicker       picker

	emojiMatches []emojiEntry
	emojiQuery   string
	emojiPicker  picker

	inputHistory []string
	historyIdx   int
	historyDraft string

	// images holds pasted images keyed by their "[Image #N]" placeholder until
	// a submit consumes them; imageSeq numbers pastes per session.
	images   map[string]ImageAttachment
	imageSeq int

	modelListAll []parallelworks.ModelEntry
	modelList    []parallelworks.ModelEntry
	modelPicker  picker

	// modelsCache holds the most recently fetched model list so opening the
	// picker again reuses it instead of refetching. Cleared on re-authentication.
	modelsCache []parallelworks.ModelEntry

	settingsPicker picker
	// effortCursor is the highlighted stop while the /effort slider is open;
	// effortLevels are the stops themselves, computed from the current model's
	// supported levels when the slider opens.
	effortCursor int
	effortLevels []EffortLevel
	// effortWavePhase drives the max stop's wave animation; effortWaveGen
	// invalidates a superseded tick loop.
	effortWavePhase int
	effortWaveGen   int
	// settingsEditRow is the numeric settings row being edited in the type-in
	// box (zero value = not editing); settingsEdit holds the typed number.
	settingsEditRow settingKind
	settingsEdit    textinput.Model
	// pickerReturn is the state to return to when a model/allocation picker
	// closes: stateSettings when launched from the settings menu, else the zero
	// value (stateReady).
	pickerReturn agentState
	// pickerForSubagent routes the next model pick to the subagent default
	// instead of the session model.
	pickerForSubagent bool
	// reduceMotion caches the spinner-animation preference so renderActivity
	// avoids a disk read per frame; refreshed when toggled in the menu.
	reduceMotion bool
}

// sortModelsByProvider returns the models stably regrouped so same-provider
// entries are contiguous, providers in first-appearance order. The picker rows
// group by adjacency and the cursor keys walk modelList order, so a provider
// split across the API response would otherwise render as duplicate groups
// with an inflated provider count.
func sortModelsByProvider(models []parallelworks.ModelEntry) []parallelworks.ModelEntry {
	rank := make(map[string]int, len(models))
	for _, model := range models {
		p := providerLabel(model)
		if _, ok := rank[p]; !ok {
			rank[p] = len(rank)
		}
	}
	sorted := slices.Clone(models)
	slices.SortStableFunc(sorted, func(a, b parallelworks.ModelEntry) int {
		return rank[providerLabel(a)] - rank[providerLabel(b)]
	})
	return sorted
}

// providerLabel is the group heading for a model: its Provider, falling back to
// OwnedBy, then "Other".
func providerLabel(model parallelworks.ModelEntry) string {
	if model.Provider != nil && *model.Provider != "" {
		return *model.Provider
	}
	if model.OwnedBy != "" {
		return model.OwnedBy
	}
	return "Other"
}

// modelShortName is the segment of the model ID after the last "/", the clean
// name shown under a provider header.
func modelShortName(model parallelworks.ModelEntry) string {
	if i := strings.LastIndex(model.ID, "/"); i >= 0 && i < len(model.ID)-1 {
		return model.ID[i+1:]
	}
	return model.ID
}

func (c *composer) filterModels() {
	if c.modelPicker.query() == "" {
		c.modelList = c.modelListAll
	} else {
		lower := strings.ToLower(c.modelPicker.query())
		filtered := make([]parallelworks.ModelEntry, 0)
		for _, model := range c.modelListAll {
			if strings.Contains(strings.ToLower(model.ID), lower) {
				filtered = append(filtered, model)
			} else if model.Name != nil && strings.Contains(strings.ToLower(*model.Name), lower) {
				filtered = append(filtered, model)
			}
		}
		c.modelList = filtered
	}
	c.modelPicker.setRows(len(c.modelList), func(i int) string { return providerLabel(c.modelList[i]) })
}

// modelRenderItem renders one model row: the friendly name (falling back to the
// short name), then the full model ID dimmed so the exact identifier stays
// visible. The cursor row keeps the ❯ pointer, bold, and an underline on the
// name as a clickability affordance.
func (c composer) modelRenderItem(itemIdx int, selected bool) string {
	model := c.modelList[itemIdx]
	name := modelShortName(model)
	if model.Name != nil && *model.Name != "" && *model.Name != model.ID {
		name = *model.Name
	}
	id := dimStyle.Render("  " + model.ID)
	capability := ""
	noTools := c.agent.ToolsEffectivelyDisabled()
	switch model.ToolCallingMode {
	case "emulated":
		if noTools {
			capability = dimStyle.Render("  no tools")
		} else {
			capability = dimStyle.Render("  emulated tools")
		}
	case "none":
		if noTools {
			capability = dimStyle.Render("  no tools")
		} else {
			capability = errorStyle.Render("  unavailable · use --no-tools")
		}
	}
	if model.SupportsVision != nil && !*model.SupportsVision {
		capability += dimStyle.Render("  text only")
	}
	if !selected {
		return pickerNoPointer + name + id + capability
	}
	return boldStyle.Render(pickerPointer) + boldStyle.Underline(true).Render(name) + id + capability
}

// restoreLastSent puts the interrupted turn's message back in the input for
// editing and resending, unless the user already typed a new draft. lastSent is
// the interrupted session's own last message, so interrupting one agent never
// resurfaces another's prompt.
func (c *composer) restoreLastSent(lastSent string) {
	if strings.TrimSpace(c.textarea.Value()) != "" || lastSent == "" {
		return
	}
	c.setInputCursorAtEnd(lastSent)
}

func (c *composer) setInputCursorAtEnd(text string) {
	c.textarea.SetValue(text)
	_ = c.textarea.View() // primes the viewport content MoveToEnd's scroll clamps against
	c.textarea.MoveToEnd()
}

// browsingHistory reports whether the input shows a recalled entry, not the live draft.
func (c composer) browsingHistory() bool {
	return c.historyIdx < len(c.inputHistory)
}

// cursorOnFirstRow and cursorOnLastRow count soft-wrapped rows, not logical lines.
func (c composer) cursorOnFirstRow() bool {
	return c.textarea.Line() == 0 && c.textarea.LineInfo().RowOffset == 0
}

func (c composer) cursorOnLastRow() bool {
	li := c.textarea.LineInfo()
	return c.textarea.Line() == c.textarea.LineCount()-1 && li.RowOffset == li.Height-1
}

// recordHistory stores and persists a new prompt, then resets the recall cursor to the draft.
func (c *composer) recordHistory(text string) {
	prev := len(c.inputHistory)
	c.inputHistory = appendHistory(c.inputHistory, text)
	if len(c.inputHistory) > prev {
		c.agent.AppendInputHistory(text)
	}
	c.historyIdx = len(c.inputHistory)
	c.historyDraft = ""
}

// historyPrev recalls the previous input, cursor at the end so ↑ walks a multi-row entry first.
func (c *composer) historyPrev() bool {
	if len(c.inputHistory) == 0 || !c.cursorOnFirstRow() {
		return false
	}
	if c.historyIdx == len(c.inputHistory) {
		c.historyDraft = c.textarea.Value()
	}
	if c.historyIdx > 0 {
		c.historyIdx--
		c.setInputCursorAtEnd(c.inputHistory[c.historyIdx])
	}
	return true
}

// historyNext steps forward, restoring the draft past the newest entry, cursor at the start.
func (c *composer) historyNext() bool {
	if c.historyIdx >= len(c.inputHistory) || !c.cursorOnLastRow() {
		return false
	}
	c.historyIdx++
	if c.historyIdx == len(c.inputHistory) {
		c.textarea.SetValue(c.historyDraft)
	} else {
		c.textarea.SetValue(c.inputHistory[c.historyIdx])
	}
	c.textarea.MoveToBegin()
	return true
}

// filteredCommands returns the commands whose name prefix-matches the partial
// slash command currently typed.
func (c composer) filteredCommands() []SlashCommandInfo {
	return slices.DeleteFunc(filterCommands(c.commands, c.textarea.Value()), c.commandHidden)
}

func (c composer) commandHidden(cmd SlashCommandInfo) bool {
	return cmd.Name == "usage" && !c.agent.ProviderUsageAvailable()
}

func (c composer) knownCommand(name string) (SlashCommandInfo, bool) {
	for _, cmd := range c.commands {
		if cmd.Name == name && !c.commandHidden(cmd) {
			return cmd, true
		}
	}
	return SlashCommandInfo{}, false
}

// Shown until an argument is typed, and again after a trailing space, as in Claude Code.
func (c composer) argumentHint() (string, bool) {
	value := c.textarea.Value()
	if !strings.HasPrefix(value, "/") || strings.Contains(value, "\n") || c.textarea.LineInfo().Height != 1 {
		return "", false
	}
	if strings.ContainsAny(strings.TrimSpace(value), " \t") && !strings.HasSuffix(value, " ") {
		return "", false
	}
	name, _, _ := SplitSlashInvocation(value)
	cmd, ok := c.knownCommand(name)
	if !ok {
		return "", false
	}
	hint := strings.TrimSpace(strings.TrimPrefix(cmd.Usage, "/"+name))
	return hint, hint != ""
}

// insertPaletteSelection replaces the trailing slash token with the chosen
// command, keeping whatever was typed before it.
func (c *composer) insertPaletteSelection(name, suffix string) {
	val := c.textarea.Value()
	c.textarea.SetValue(val[:strings.LastIndexAny(val, " \t\n")+1] + "/" + name + suffix)
}

// paletteTyping reports whether the input is a slash command still being typed
// with matches to show; callers add the ready-state gate.
func (c composer) paletteTyping() bool {
	return !c.browsingHistory() && isSlashTyping(c.textarea.Value()) &&
		c.textarea.Value() != c.paletteDismissedFor && len(c.filteredCommands()) > 0
}

// refreshAtMatches recomputes the @ picker: live subagents matching the query
// on every call (cheap), and file matches only when the query changes, so the
// walk runs at most once per distinct query.
func (c *composer) refreshAtMatches(targets []mentionTarget) {
	q, ok := atQuery(c.textarea.Value())
	if !ok {
		c.closeAtPicker()
		return
	}
	c.mentionMatches = matchMentions(targets, q)
	if q != c.fileQuery || c.fileMatches == nil {
		c.fileQuery = q
		c.fileMatches = c.agent.SearchFiles(q)
		c.atPicker.resetTop()
	}
}

// atPickerTyping reports whether an @ reference with matches is being typed;
// callers add the ready-state gate.
func (c composer) atPickerTyping() bool {
	_, ok := atQuery(c.textarea.Value())
	return !c.browsingHistory() && ok && len(c.mentionMatches)+len(c.fileMatches) > 0
}

// insertAtSelection replaces the trailing @query with the chosen subagent id
// or path, reporting whether the picker should reopen on the inserted text.
func (c *composer) insertAtSelection() bool {
	val := c.textarea.Value()
	i := strings.LastIndex(val, "@")
	if i < 0 {
		return false
	}
	idx := c.atPicker.cursor
	if idx < len(c.mentionMatches) {
		c.textarea.SetValue(val[:i] + "@" + c.mentionMatches[idx].id + " ")
		c.closeAtPicker()
		return false
	}
	idx -= len(c.mentionMatches)
	if idx >= len(c.fileMatches) {
		return false
	}
	sel := c.fileMatches[idx]
	if strings.HasSuffix(sel, "/") {
		// A directory: insert without a trailing space and re-open the picker on
		// its contents so the user keeps browsing inward.
		c.textarea.SetValue(val[:i] + "@" + sel)
		return true
	}
	c.textarea.SetValue(val[:i] + "@" + sel + " ")
	c.closeAtPicker()
	return false
}

func (c *composer) closeAtPicker() {
	c.mentionMatches = nil
	c.fileMatches = nil
	c.fileQuery = ""
	c.atPicker.resetTop()
}

// refreshEmojiMatches recomputes emoji matches only when the query changes, so
// the picker keeps its cursor while the same shortcode is being typed.
func (c *composer) refreshEmojiMatches() {
	q, ok := colonQuery(c.textarea.Value())
	if !ok {
		c.emojiMatches = nil
		c.emojiQuery = ""
		c.emojiPicker.resetTop()
		return
	}
	if q != c.emojiQuery || c.emojiMatches == nil {
		c.emojiQuery = q
		c.emojiMatches = searchEmoji(q)
		c.emojiPicker.resetTop()
	}
}

// emojiPickerTyping reports whether a :shortcode with matches is being typed;
// callers add the ready-state gate.
func (c composer) emojiPickerTyping() bool {
	_, ok := colonQuery(c.textarea.Value())
	return !c.browsingHistory() && ok && len(c.emojiMatches) > 0
}

// insertEmojiSelection replaces the trailing :shortcode with the chosen glyph.
func (c *composer) insertEmojiSelection() {
	if c.emojiPicker.cursor >= len(c.emojiMatches) {
		return
	}
	val := c.textarea.Value()
	i := strings.LastIndex(val, ":")
	if i < 0 {
		return
	}
	c.textarea.SetValue(val[:i] + c.emojiMatches[c.emojiPicker.cursor].glyph + " ")
	c.emojiMatches = nil
	c.emojiQuery = ""
	c.emojiPicker.resetTop()
}
