package tui

import (
	"maps"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/internal/format"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const (
	minInputHeight = 1
	maxInputHeight = 10
	// maxTextareaRows matches the textarea's own cap on lines.
	maxTextareaRows = 10000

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
	// Without it the textarea refuses a newline, and truncates a paste, once the text has MaxHeight lines.
	ta.MaxContentHeight = maxTextareaRows
	// A legacy terminal can't distinguish shift+enter from enter, so ctrl+j and alt+enter are fallbacks.
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"))
	ta.SetStyles(textareaStyles())
	ta.Focus()
	return ta
}

// textareaStyles replaces the defaults' hardcoded ANSI grays, illegible on light or custom terminal palettes.
func textareaStyles() textarea.Styles {
	styles := textarea.DefaultStyles(mdDark)
	styles.Focused.CursorLine = styles.Focused.CursorLine.UnsetBackground()
	styles.Blurred.CursorLine, styles.Blurred.Text = dimStyle, dimStyle
	styles.Focused.Placeholder, styles.Blurred.Placeholder = dimStyle, dimStyle
	styles.Focused.Selection = lipgloss.NewStyle().Foreground(lipgloss.Color("15")).Background(lipgloss.Color("#19507a"))
	styles.Blurred.Selection = styles.Focused.Selection
	styles.Focused.Prompt, styles.Blurred.Prompt = plainStyle, plainStyle
	styles.Cursor.Color = nil
	return styles
}

func ruleLine(width int) string {
	return dimStyle.Render(strings.Repeat("─", max(width, 1)))
}

// inputBoxView wraps the input body in edge-to-edge rules, which take shell mode's color while a `!` command is typed.
func inputBoxView(width int, body string, agent *agentSession, sessionLabel string, shell bool) string {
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
	if shell {
		ruleStyle = shellPrefixStyle
	}
	fill := strings.Repeat("─", max(width-lipgloss.Width(left)-lipgloss.Width(right), 0))
	top := left + ruleStyle.Render(fill) + right
	return top + "\n" + body + "\n" + ruleStyle.Render(strings.Repeat("─", width))
}

// shellPromptFunc swaps the input's "> " for a magenta "! " in shell mode, where the `!` is no part of the text.
func shellPromptFunc(info textarea.PromptInfo) string {
	if info.LineNumber == 0 {
		return shellPrefixStyle.Render("!") + " "
	}
	return "  "
}

// inputDraft is input text put aside, with the paths of the images dropped into it.
type inputDraft struct {
	text         string
	droppedPaths map[string]string
}

// typedCommand is a queued shell command with the draft it was typed as.
type typedCommand struct {
	command string
	draft   inputDraft
}

// composer is the message input: the textarea, input history, pasted images and the typeaheads.
type composer struct {
	textarea         textarea.Model
	commands         []SlashCommandInfo
	arguments        *argumentCompletion
	claudeCompletion claudeAccountCompletion
	claudeUsage      *claudeAccountUsageCache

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

	// shell is shell mode: the input is a `!` command, its `!` shown by the prompt rather than typed in the text.
	shell bool

	inputHistory []InputEntry
	historyIdx   int
	historyDraft inputDraft
	// historyShells limits a history walk begun in shell mode to shell commands.
	historyShells bool

	// images holds pasted images by placeholder until a submit takes them; imageSeq numbers them per session.
	images     map[string]ImageAttachment
	imageSeq   int
	imageFocus string
	// droppedPaths is the path, quotes included, of each image dropped into this very text, by its placeholder. Any other placeholder may stand for another image, as each window and session numbers its own.
	droppedPaths map[string]string
	// typedCommands are the shell commands the sessions' queues hold, in the order they were queued.
	typedCommands []typedCommand
	// textImages are the image paths the draft keeps as text, because a deny rule covers them or they couldn't be attached.
	textImages map[string]textImage

	// uploads holds the stand-ins of pastes still uploading, each replaced by
	// the daemon's placeholder once it has saved the paste. uploadSeq is never
	// reset, so a result arriving after a reset matches no stand-in.
	uploads   map[string]bool
	uploadSeq int
	// pastes binds each paste placeholder this window shows to the saved paste
	// it sends; a label never names two.
	pastes map[string]serverapi.PasteRef
	// pasteSendWaiting is set when Enter met a paste still uploading, so the
	// upload finishing says the message can go.
	pasteSendWaiting bool

	sel selection
}

// providerIssueSet holds the connections the gateway could not use, keyed by providerIssueKey.
type providerIssueSet map[string]parallelworks.ProviderIssue

// providerIssueKey identifies a connection; display names can collide between owners.
func providerIssueKey(owner, name string) string {
	return owner + "\x00" + name
}

func newProviderIssueSet(issues []parallelworks.ProviderIssue) providerIssueSet {
	set := make(providerIssueSet, len(issues))
	for _, issue := range issues {
		set[providerIssueKey(format.FmtStrPtr(issue.ProviderOwner), issue.ProviderName)] = issue
	}
	return set
}

// forModel returns the connection problem blocking a model, or nil.
func (s providerIssueSet) forModel(model parallelworks.ModelEntry) *parallelworks.ProviderIssue {
	if len(s) == 0 || model.ProviderName == nil {
		return nil
	}
	issue, ok := s[providerIssueKey(format.FmtStrPtr(model.ProviderOwner), *model.ProviderName)]
	if !ok {
		return nil
	}
	return &issue
}

// activeModelIssue returns the problem blocking the current model, so the warning
// lands before the user spends a turn discovering it.
func (m FSModel) activeModelIssue(catalog []parallelworks.ModelEntry, issues providerIssueSet) *parallelworks.ProviderIssue {
	current := m.agent.Model()
	for _, model := range catalog {
		if model.ID == current {
			return issues.forModel(model)
		}
	}
	return nil
}

// activeModelMissing reports whether the session's model vanished from the catalog, as a
// renamed or deleted connection leaves behind. An empty catalog is a failed fetch, not a
// missing model.
func (m FSModel) activeModelMissing(catalog []parallelworks.ModelEntry) bool {
	current := m.agent.Model()
	if current == "" || len(catalog) == 0 {
		return false
	}
	return !slices.ContainsFunc(catalog, func(model parallelworks.ModelEntry) bool {
		return model.ID == current
	})
}

// providerIssueSummary is the short reason a connection is unusable.
func providerIssueSummary(issue parallelworks.ProviderIssue) string {
	reason := "unreachable"
	if issue.Status == "unauthorized" {
		reason = "API key rejected"
	}
	if detail := strings.TrimSuffix(format.FmtStrPtr(issue.Message), "."); detail != "" {
		return reason + " — " + detail
	}
	return reason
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
	if strings.TrimSpace(c.value()) != "" || lastSent == "" {
		return
	}
	c.setValue(lastSent)
}

func (c *composer) clearDraft() {
	c.textarea.Reset()
	c.textImages = nil
	c.droppedPaths = nil
	// The selection goes with its text, or recalling that text would paint the old highlight again.
	c.sel.clear()
	c.shell = false
	c.historyIdx = len(c.inputHistory)
	c.historyDraft = inputDraft{}
}

// value is the whole input as drafts, history and the queue hold it: a shell command keeps its leading `!`.
func (c composer) value() string {
	if c.shell {
		return "!" + c.textarea.Value()
	}
	return c.textarea.Value()
}

// setValue fills the input with a whole value, cursor at the end; a leading `!` means shell mode.
func (c *composer) setValue(text string) {
	c.textImages = nil
	c.droppedPaths = nil
	c.sel.clear()
	c.shell = false
	c.setInputCursorAtEnd(text)
	c.enterShellMode()
}

func (c composer) draft() inputDraft { return inputDraft{c.value(), c.droppedPaths} }

func (c *composer) setDraft(d inputDraft) {
	c.setValue(d.text)
	c.droppedPaths = d.droppedPaths
}

// takeTyped returns what each text leaving a queue was typed as.
func (c *composer) takeTyped(texts ...string) []inputDraft {
	var drafts []inputDraft
	for _, text := range texts {
		draft := inputDraft{text: text}
		if i := slices.IndexFunc(c.typedCommands, func(t typedCommand) bool { return t.command == text }); i >= 0 {
			draft = c.typedCommands[i].draft
			c.typedCommands = slices.Delete(c.typedCommands, i, i+1)
		}
		drafts = append(drafts, draft)
	}
	return drafts
}

// joinDrafts puts what was taken back ahead of d.
func joinDrafts(back []inputDraft, d inputDraft) inputDraft {
	if strings.TrimSpace(d.text) != "" {
		back = append(back, d)
	}
	var texts []string
	paths := map[string]string{}
	for _, draft := range back {
		texts = append(texts, draft.text)
		maps.Copy(paths, draft.droppedPaths)
	}
	return inputDraft{strings.Join(texts, "\n"), paths}
}

// setInputCursorAtEnd replaces the text and keeps the mode.
func (c *composer) setInputCursorAtEnd(text string) {
	limit := c.textarea.MaxContentHeight
	// Restoring a shell draft at a narrower width must not truncate the command.
	if c.shell || isShellPrefix(text) {
		c.textarea.MaxContentHeight = 0
	}
	c.textarea.SetValue(text)
	c.textarea.MaxContentHeight = limit
	_ = c.textarea.View() // primes the viewport content MoveToEnd's scroll clamps against
	c.textarea.MoveToEnd()
}

// enterShellMode takes a `!` typed or pasted at the start of the input as shell mode, dropping it from the text.
func (c *composer) enterShellMode() {
	v := c.textarea.Value()
	if c.shell || !isShellPrefix(v) {
		return
	}
	cut := strings.Index(v, "!") + 1
	// A `!` typed before the text leaves the cursor right after it, at the start of the command.
	typedFirst := c.textarea.Line() == 0 && c.textarea.Column() == len([]rune(v[:cut]))
	c.shell = true
	c.setInputCursorAtEnd(v[cut:])
	if typedFirst {
		c.textarea.MoveToBegin()
	}
}

// leaveShellMode answers a backspace at the very start of a shell command, keeping the text, as deleting a typed `!` would.
func (c *composer) leaveShellMode() bool {
	if !c.shell || c.textarea.Line() != 0 || c.textarea.Column() != 0 {
		return false
	}
	c.shell = false
	return true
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
	entry := InputEntry{Text: text, Pastes: c.pasteRefs(text)}
	prev := len(c.inputHistory)
	c.inputHistory = appendHistory(c.inputHistory, entry)
	if len(c.inputHistory) > prev {
		r.AppendInputHistory(entry)
	}
	c.historyIdx = len(c.inputHistory)
	c.historyDraft = inputDraft{}
}

// historyPrev recalls the previous input, cursor at the end so ↑ walks a multi-row entry first.
func (c *composer) historyPrev() bool {
	if len(c.inputHistory) == 0 || !c.cursorOnFirstRow() {
		return false
	}
	if c.historyIdx == len(c.inputHistory) {
		c.historyDraft = c.draft()
		c.historyShells = c.shell
	}
	for i := c.historyIdx - 1; i >= 0; i-- {
		if c.recallable(i) {
			c.historyIdx = i
			c.setValue(c.bindEntry(c.inputHistory[i]))
			break
		}
	}
	return true
}

// historyNext steps forward, restoring the draft past the newest entry, cursor at the start.
func (c *composer) historyNext() bool {
	if c.historyIdx >= len(c.inputHistory) || !c.cursorOnLastRow() {
		return false
	}
	c.historyIdx++
	for c.historyIdx < len(c.inputHistory) && !c.recallable(c.historyIdx) {
		c.historyIdx++
	}
	if c.historyIdx == len(c.inputHistory) {
		c.setDraft(c.historyDraft)
	} else {
		c.setValue(c.bindEntry(c.inputHistory[c.historyIdx]))
	}
	c.textarea.MoveToBegin()
	return true
}

// recallable is false for a message in a walk begun in shell mode, which recalls only shell commands.
func (c composer) recallable(i int) bool {
	return !c.historyShells || isShellPrefix(c.inputHistory[i].Text)
}

// filteredCommands returns argument choices or the matching slash commands.
func (c composer) filteredCommands() []SlashCommandInfo {
	if a := c.arguments; a != nil && a.argumentQuery == c.argumentQuery() {
		return a.choices
	}
	if query, ok := claudeAccountQuery(c.textarea.Value()); ok {
		if _, available := c.knownCommand("claude-code"); !available {
			return nil
		}
		var choices []SlashCommandInfo
		use := claudeUseCompletion(c.textarea.Value())
		for _, name := range c.claudeCompletion.names {
			if strings.HasPrefix(strings.ToLower(name), strings.ToLower(query)) {
				choices = append(choices, SlashCommandInfo{Name: use + name, Usage: name, Description: c.claudeUsage.summary(name)})
			}
		}
		return choices
	}
	return filterCommands(c.commands, c.textarea.Value())
}

func (c composer) knownCommand(name string) (SlashCommandInfo, bool) {
	for _, cmd := range c.commands {
		if cmd.Name == name || slices.Contains(cmd.Aliases, name) {
			return cmd, true
		}
	}
	return SlashCommandInfo{}, false
}

func (c *composer) reloadCommands(r AgentRunner) {
	c.commands = mergeMCPPromptCommands(r.PaletteCommands(), r.MCPPromptCommands())
}

// canonicalCommand returns the command a typed name or alias runs.
func (c composer) canonicalCommand(typed string) string {
	if cmd, ok := c.knownCommand(typed); ok {
		return cmd.Name
	}
	return typed
}

// argumentHint shows until an argument is typed, and again after a trailing space.
func (c composer) argumentHint() (string, bool) {
	value := c.textarea.Value()
	if _, ok := claudeAccountQuery(value); ok {
		return "", false
	}
	if !strings.HasPrefix(value, "/") || strings.Contains(value, "\n") || c.textarea.LineInfo().Height != 1 {
		return "", false
	}
	if strings.ContainsAny(strings.TrimSpace(value), " \t") && !strings.HasSuffix(value, " ") {
		return "", false
	}
	name, args, _ := serverapi.SplitSlashInvocation(value)
	if c.arguments != nil || (name == "model" && strings.Contains(args, "/")) {
		return "", false
	}
	if value == c.paletteDismissedFor && (c.argumentQuery().prefix != "" || name == "skills" && args == "reload") {
		return "", false
	}
	if name == "claude-code" {
		fields := strings.Fields(args)
		if len(fields) > 0 && (fields[0] == "use" || (fields[0] == "login" && len(fields) >= 2)) {
			return "", false
		}
	}
	cmd, ok := c.knownCommand(name)
	if !ok {
		return "", false
	}
	hint := strings.TrimSpace(strings.TrimPrefix(cmd.Usage, "/"+cmd.Name))
	return hint, hint != ""
}

func (c composer) completingArgument() bool {
	_, account := claudeAccountQuery(c.textarea.Value())
	return account || c.arguments != nil
}

// chooseCommand returns true when the composer keeps the draft instead of submitting it.
func (c *composer) chooseCommand(name string, tab bool) bool {
	defer c.palettePicker.resetTop()
	a := c.arguments
	if !tab && a != nil && !c.palettePicker.moved && a.submitTyped() {
		return false
	}
	advance := a != nil && a.prefix == "skills" && skillTakesName(strings.TrimPrefix(name, "skills "))
	if tab || advance {
		c.insertPaletteSelection(name, " ")
		if a != nil && !advance {
			c.paletteDismissedFor = c.value()
		}
		return true
	}
	c.insertPaletteSelection(name, "")
	return false
}

// Argument completions replace the whole invocation, command names only the trailing token.
func (c *composer) insertPaletteSelection(name, suffix string) {
	val := c.textarea.Value()
	if c.completingArgument() {
		c.textarea.SetValue("/" + name + suffix)
		return
	}
	c.textarea.SetValue(val[:strings.LastIndexAny(val, " \t\n")+1] + "/" + name + suffix)
}

func (c composer) paletteEnabled() bool {
	return !c.shell && !c.browsingHistory() && c.textarea.Value() != c.paletteDismissedFor
}

// paletteTyping reports a slash command being typed with matches to show; callers add the composerActive gate.
func (c composer) paletteTyping() bool {
	return c.paletteEnabled() && (isSlashTyping(c.textarea.Value()) || c.completingArgument()) && len(c.filteredCommands()) > 0
}

// pathTyping returns the path the @ picker completes: an @ reference's, or in shell mode, where @ means nothing, a word holding a /.
func (c composer) pathTyping() (string, bool) {
	if c.completingArgument() && !c.shell {
		return "", false
	}
	if c.shell {
		return shellPathQuery(c.textarea.Value())
	}
	return atQuery(c.textarea.Value())
}

// refreshAtMatches matches live subagents on every call, but walks the files only when the query changes.
func (c *composer) refreshAtMatches(r AgentRunner, targets []mentionTarget) {
	q, ok := c.pathTyping()
	if !ok {
		c.closeAtPicker()
		return
	}
	c.mentionMatches = nil
	if !c.shell {
		c.mentionMatches = matchMentions(targets, q)
	}
	if q != c.fileQuery || c.fileMatches == nil {
		c.fileQuery = q
		if c.shell {
			c.fileMatches = shellPathMatches(r, q)
		} else {
			c.fileMatches = r.SearchFiles(q)
		}
		c.atPicker.resetTop()
	}
}

// atPickerTyping reports a path being typed with matches; callers add the composerActive gate.
func (c composer) atPickerTyping() bool {
	_, ok := c.pathTyping()
	return !c.browsingHistory() && ok && len(c.mentionMatches)+len(c.fileMatches) > 0
}

// insertAtSelection reports whether the picker should reopen on what it inserted, as it does on a directory.
func (c *composer) insertAtSelection() bool {
	val := c.textarea.Value()
	before := val[:strings.LastIndexAny(val, " \t\n")+1]
	if !c.shell {
		before += "@"
	}
	idx := c.atPicker.cursor
	if idx < len(c.mentionMatches) {
		c.textarea.SetValue(before + c.mentionMatches[idx].id + " ")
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
		c.textarea.SetValue(before + sel)
		return true
	}
	c.textarea.SetValue(before + sel + " ")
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
	return !c.shell && !c.browsingHistory() && ok && len(c.emojiMatches) > 0 && !c.completingArgument()
}

func (c *composer) completeEmojiShortcode() {
	if c.shell || c.completingArgument() {
		return
	}
	value := c.textarea.Value()
	cursor := c.cursorOffset()
	before := value[:cursor]
	start := strings.LastIndexAny(before, " \t\n") + 1
	word := before[start:]
	if len(word) < 3 || word[0] != ':' || word[len(word)-1] != ':' {
		return
	}
	for _, e := range emojiTable() {
		if strings.EqualFold(word[1:len(word)-1], e.name) {
			c.replaceInInput(before, value[:start]+e.glyph)
			return
		}
	}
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

func (c *composer) pressSelection(at cell) {
	c.textarea.ClearSelection()
	c.sel.press(at, c.contentLines())
}

func (c *composer) dragSelection(at cell) { c.sel.drag(at, c.contentLines()) }

func (c *composer) clearSelection() {
	c.sel.clear()
	c.textarea.ClearSelection()
}

func (c *composer) insertText(text string) {
	c.forgetNamed(text)
	c.sel.clear()
	c.textarea.DeleteSelection()
	c.textarea.InsertString(text)
	c.textarea, _ = c.textarea.Update(nil)
}

func (c *composer) collapseSelection(right bool) bool {
	start, end, ok := c.textarea.Selection()
	if !ok {
		return false
	}
	pos := start
	if right {
		pos = end
	}
	c.clearSelection()
	c.textarea.MoveToBegin()
	for c.textarea.Line() < pos.Row {
		c.textarea.CursorEnd()
		c.textarea.CursorDown()
	}
	c.textarea.SetCursorColumn(pos.Col)
	c.textarea, _ = c.textarea.Update(nil)
	return true
}

// releaseSelection ends a drag: a bare click places the caret, and a drag returns the text it copies.
func (c *composer) releaseSelection() string {
	lines := c.contentLines()
	clicked, _ := c.sel.release(lines, true)
	if clicked {
		c.moveCaretTo(c.sel.cursor)
		return ""
	}
	c.textarea.BeginSelection(inputSelectionColumn(lines, c.sel.anchor), c.sel.anchor.row)
	c.textarea.ExtendSelection(inputSelectionColumn(lines, c.sel.cursor), c.sel.cursor.row)
	c.textarea.EndSelection()
	return c.textarea.SelectedText()
}

func (c composer) highlightSelection(body string) string {
	if c.textarea.HasSelection() {
		return body
	}
	a, b := orderCells(c.sel.anchor, c.sel.cursor)
	// An edit since selecting makes the highlight stale; mid-drag its text is not set yet.
	if !c.sel.dragging && selectionTextLines(c.contentLines(), a, b) != c.sel.text {
		return body
	}
	rows := strings.Split(body, "\n")
	paintSelection(rows, a, b, inputPromptWidth, selectionOn, func(row int) int {
		return ansi.StringWidth(ansi.Strip(rows[row]))
	})
	return strings.Join(rows, "\n")
}

// The textarea maps columns rune-by-rune rather than by grapheme width.
func inputSelectionColumn(lines []string, at cell) int {
	col := at.col
	if at.row >= 0 && at.row < len(lines) {
		prefix := ansi.Truncate(lines[at.row], col, "")
		col += runeCols(prefix) - ansi.StringWidth(prefix)
	}
	return inputPromptWidth + col
}

func (c *composer) moveCaretTo(at cell) {
	c.textarea.BeginSelection(inputSelectionColumn(c.contentLines(), at), at.row)
	c.textarea.EndSelection()
	c.textarea, _ = c.textarea.Update(nil)
}

// contentLines strips the prompt prefix and padding so selection columns hit typed text.
func (c composer) contentLines() []string {
	if strings.TrimSpace(c.textarea.Value()) == "" {
		return nil
	}
	raw := strings.Split(c.textarea.View(), "\n")
	out := make([]string, len(raw))
	for i, ln := range raw {
		out[i] = strings.TrimRight(sliceCols(ansi.Strip(ln), inputPromptWidth, -1), " ")
	}
	return out
}
