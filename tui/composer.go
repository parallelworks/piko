package tui

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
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
	ta := newTextarea(minInputHeight, maxInputHeight)
	ta.Placeholder = defaultPlaceholder
	ta.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "> "
		}
		return "  "
	})
	return ta
}

// newTextarea is the multi-line input the composer and the prompts' typed rows share.
func newTextarea(minHeight, maxHeight int) textarea.Model {
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.CharLimit = 0
	// Sized by visual rows, so soft-wrapped pastes expand the input too.
	ta.DynamicHeight = true
	ta.MinHeight = minHeight
	ta.MaxHeight = maxHeight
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

// shellPromptFunc swaps the input's "> " for a magenta "! " so a `!` command being typed reads as shell mode.
func shellPromptFunc(info textarea.PromptInfo) string {
	if info.LineNumber == 0 {
		return shellPrefixStyle.Render("!") + " "
	}
	return "  "
}

// composer is the message input: the textarea, input history, pasted images and the typeaheads.
type composer struct {
	textarea textarea.Model
	commands []SlashCommandInfo

	showShortcuts bool // the ? keybindings grid is expanded

	palettePicker picker
	// paletteDismissedFor hides the palette Esc closed until the input changes, leaving the draft alone.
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

	// images holds pasted images by placeholder until a submit takes them; imageSeq numbers them per session.
	images   map[string]ImageAttachment
	imageSeq int

	// pastes holds collapsed text pastes by placeholder; pasteSeq numbers them like imageSeq.
	pastes   map[string]pastedText
	pasteSeq int
	// pasteGen drops an upload that finishes after its pastes were reset.
	pasteGen int
	// pasteSendWaiting is set when Enter met a paste still uploading, so the upload's end says the message can go.
	pasteSendWaiting bool
}

// setFocus drops Focus's blink command: the composer's cursor never blinks.
func (c *composer) setFocus(on bool) {
	switch {
	case on && !c.textarea.Focused():
		c.textarea.Focus()
	case !on && c.textarea.Focused():
		c.textarea.Blur()
	}
}

// restoreLastSent refills an empty input with the session's own last message, never another agent's.
func (c *composer) restoreLastSent(lastSent string) {
	if strings.TrimSpace(c.textarea.Value()) != "" || lastSent == "" {
		return
	}
	c.setInputCursorAtEnd(lastSent)
}

func (c *composer) clearDraft() {
	c.textarea.Reset()
	c.historyIdx = len(c.inputHistory)
	c.historyDraft = ""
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

func (c composer) cursorOnFirstRow() bool { return atFirstRow(&c.textarea) }

func (c composer) cursorOnLastRow() bool { return atLastRow(&c.textarea) }

// atFirstRow and atLastRow count soft-wrapped rows, not logical lines.
func atFirstRow(ta *textarea.Model) bool {
	return ta.Line() == 0 && ta.LineInfo().RowOffset == 0
}

func atLastRow(ta *textarea.Model) bool {
	li := ta.LineInfo()
	return ta.Line() == ta.LineCount()-1 && li.RowOffset == li.Height-1
}

func (c *composer) recordHistory(r AgentRunner, text string) {
	prev := len(c.inputHistory)
	c.inputHistory = appendHistory(c.inputHistory, text)
	if len(c.inputHistory) > prev {
		r.AppendInputHistory(text)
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

// filteredCommands returns the commands whose name or an alias prefix-matches the slash command being typed.
func (c composer) filteredCommands(r AgentRunner) []SlashCommandInfo {
	return slices.DeleteFunc(filterCommands(c.commands, c.textarea.Value()), func(cmd SlashCommandInfo) bool { return commandHidden(r, cmd) })
}

func commandHidden(r AgentRunner, cmd SlashCommandInfo) bool {
	return cmd.Name == "usage" && !r.ProviderUsageAvailable()
}

func (c composer) knownCommand(r AgentRunner, name string) (SlashCommandInfo, bool) {
	for _, cmd := range c.commands {
		if (cmd.Name == name || slices.Contains(cmd.Aliases, name)) && !commandHidden(r, cmd) {
			return cmd, true
		}
	}
	return SlashCommandInfo{}, false
}

func (c *composer) reloadCommands(r AgentRunner) {
	c.commands = mergeMCPPromptCommands(r.PaletteCommands(), r.MCPPromptCommands())
}

// canonicalCommand returns the command a typed name or alias runs.
func (c composer) canonicalCommand(r AgentRunner, typed string) string {
	if cmd, ok := c.knownCommand(r, typed); ok {
		return cmd.Name
	}
	return typed
}

// argumentHint shows until an argument is typed, and again after a trailing space.
func (c composer) argumentHint(r AgentRunner) (string, bool) {
	value := c.textarea.Value()
	if !strings.HasPrefix(value, "/") || strings.Contains(value, "\n") || c.textarea.LineInfo().Height != 1 {
		return "", false
	}
	if strings.ContainsAny(strings.TrimSpace(value), " \t") && !strings.HasSuffix(value, " ") {
		return "", false
	}
	name, _, _ := serverapi.SplitSlashInvocation(value)
	cmd, ok := c.knownCommand(r, name)
	if !ok {
		return "", false
	}
	hint := strings.TrimSpace(strings.TrimPrefix(cmd.Usage, "/"+cmd.Name))
	return hint, hint != ""
}

// insertPaletteSelection replaces the trailing slash token, keeping whatever was typed before it.
func (c *composer) insertPaletteSelection(name, suffix string) {
	val := c.textarea.Value()
	c.textarea.SetValue(val[:strings.LastIndexAny(val, " \t\n")+1] + "/" + name + suffix)
}

// paletteTyping reports a slash command being typed with matches to show; callers add the composerActive gate.
func (c composer) paletteTyping(r AgentRunner) bool {
	return !c.browsingHistory() && isSlashTyping(c.textarea.Value()) &&
		c.textarea.Value() != c.paletteDismissedFor && len(c.filteredCommands(r)) > 0
}

// refreshAtMatches matches live subagents on every call, but walks the files only when the query changes.
func (c *composer) refreshAtMatches(r AgentRunner, targets []mentionTarget) {
	q, ok := atQuery(c.textarea.Value())
	if !ok {
		c.closeAtPicker()
		return
	}
	c.mentionMatches = matchMentions(targets, q)
	if q != c.fileQuery || c.fileMatches == nil {
		c.fileQuery = q
		c.fileMatches = r.SearchFiles(q)
		c.atPicker.resetTop()
	}
}

// atPickerTyping reports an @ reference being typed with matches; callers add the composerActive gate.
func (c composer) atPickerTyping() bool {
	_, ok := atQuery(c.textarea.Value())
	return !c.browsingHistory() && ok && len(c.mentionMatches)+len(c.fileMatches) > 0
}

// insertAtSelection reports whether the picker should reopen on what it inserted, as it does on a directory.
func (c *composer) insertAtSelection() bool {
	val := c.textarea.Value()
	before, _, ok := strings.CutLast(val, "@")
	if !ok {
		return false
	}
	idx := c.atPicker.cursor
	if idx < len(c.mentionMatches) {
		c.textarea.SetValue(before + "@" + c.mentionMatches[idx].id + " ")
		c.closeAtPicker()
		return false
	}
	idx -= len(c.mentionMatches)
	if idx >= len(c.fileMatches) {
		return false
	}
	sel := c.fileMatches[idx]
	if strings.HasSuffix(sel, "/") {
		// No trailing space on a directory: the picker reopens on its contents to keep browsing inward.
		c.textarea.SetValue(before + "@" + sel)
		return true
	}
	c.textarea.SetValue(before + "@" + sel + " ")
	c.closeAtPicker()
	return false
}

func (c *composer) closeAtPicker() {
	c.mentionMatches = nil
	c.fileMatches = nil
	c.fileQuery = ""
	c.atPicker.resetTop()
}

// refreshEmojiMatches searches only when the query changes, so the picker keeps its cursor on the same shortcode.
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

// emojiPickerTyping reports a :shortcode being typed with matches; callers add the composerActive gate.
func (c composer) emojiPickerTyping() bool {
	_, ok := colonQuery(c.textarea.Value())
	return !c.browsingHistory() && ok && len(c.emojiMatches) > 0
}

func (c *composer) insertEmojiSelection() {
	if c.emojiPicker.cursor >= len(c.emojiMatches) {
		return
	}
	val := c.textarea.Value()
	before, _, ok := strings.CutLast(val, ":")
	if !ok {
		return
	}
	c.textarea.SetValue(before + c.emojiMatches[c.emojiPicker.cursor].glyph + " ")
	c.emojiMatches = nil
	c.emojiQuery = ""
	c.emojiPicker.resetTop()
}
