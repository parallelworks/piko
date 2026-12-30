package tui

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/piko/serverapi"
)

const (
	// A paste taller than the input box, or this long, collapses to a placeholder.
	pasteCollapseMinBytes = 1000
	MaxPasteTextBytes     = serverapi.MaxPasteBytes
	// Leave room below the OS limit for the single argument passed to shell -c.
	maxShellPasteBytes = 64 << 10
)

// TextAttachment is a paste the daemon saved for the session. The daemon
// numbers pastes, so windows sharing a session never reuse a placeholder.
type TextAttachment = serverapi.TextUploadResponse

// PasteView is one placeholder in a user message and how the model received
// it: inline (Text is what it got) or as a pointer to the saved file.
type PasteView = serverapi.PasteView

// pasteSavedMsg delivers a paste's upload, which runs off the UI thread: over
// the attach relay a 16MiB paste takes more than a minute.
type pasteSavedMsg struct {
	standIn string
	saved   TextAttachment
	err     error
}

func shouldCollapsePaste(content string) bool {
	return len(content) >= pasteCollapseMinBytes || strings.Count(serverapi.NormalizeNewlines(content), "\n") >= maxInputHeight
}

// attachPastedText inserts a stand-in for a large paste at the cursor, so the
// textarea never holds (or truncates) the pasted text itself, and returns the
// command uploading it.
func (c *composer) attachPastedText(r AgentRunner, content string) (tea.Cmd, error) {
	content = serverapi.NormalizeNewlines(content)
	if len(content) > MaxPasteTextBytes {
		return nil, fmt.Errorf("paste is larger than %d MiB", MaxPasteTextBytes>>20)
	}
	c.uploadSeq++
	standIn := uploadingPlaceholder(c.uploadSeq, content)
	if c.uploads == nil {
		c.uploads = map[string]bool{}
	}
	c.uploads[standIn] = true
	c.insertText(standIn + " ")
	c.noteBufferEdited()
	return func() tea.Msg {
		saved, err := r.SaveTextAttachment(content)
		return pasteSavedMsg{standIn: standIn, saved: saved, err: err}
	}, nil
}

// uploadingPlaceholder stands in for a paste until the daemon numbers it. It
// never matches PastePlaceholderRe, so it is never sent as a paste reference.
func uploadingPlaceholder(n int, text string) string {
	return strings.Replace(serverapi.PastePlaceholder(n, text), "[Pasted text #", "[Uploading paste ", 1)
}

// uploadingPaste returns a stand-in in text for a paste still uploading, which
// the message cannot be sent without.
func (c *composer) uploadingPaste(text string) (string, bool) {
	for standIn := range c.uploads {
		if strings.Contains(text, standIn) {
			return standIn, true
		}
	}
	return "", false
}

// replaceInInput swaps the first old in the draft for new, keeping the cursor
// beside the same text.
func (c *composer) replaceInInput(old, new string) bool {
	if c.browsingHistory() {
		next := strings.Replace(c.historyDraft.text, old, new, 1)
		changed := next != c.historyDraft.text
		c.historyDraft.text = next
		return changed
	}
	value := c.textarea.Value()
	at := strings.Index(value, old)
	if at < 0 {
		return false
	}
	cursor := c.cursorOffset()
	start, end, selected := c.textarea.Selection()
	selectionStart, selectionEnd := 0, 0
	reverse := false
	if selected {
		selectionStart = inputPositionOffset(value, start)
		selectionEnd = inputPositionOffset(value, end)
		reverse = cursor == selectionStart
		selected = (reverse || cursor == selectionEnd) && (selectionEnd <= at || selectionStart >= at+len(old))
		if selected && selectionStart >= at+len(old) {
			delta := len(new) - len(old)
			selectionStart += delta
			selectionEnd += delta
		}
	}
	before, after := value[:cursor], value[cursor:]
	switch {
	case at+len(old) <= cursor:
		before = value[:at] + new + value[at+len(old):cursor]
	case at >= cursor:
		after = value[cursor:at] + new + value[at+len(old):]
	default:
		before, after = value[:at]+new, value[at+len(old):]
	}
	// Inserting before at the start leaves the cursor right after it.
	c.textarea.SetValue(after)
	c.textarea.MoveToBegin()
	c.textarea.InsertString(before)
	c.sel.clear()
	if selected {
		value = c.textarea.Value()
		start = inputOffsetPosition(value, selectionStart)
		end = inputOffsetPosition(value, selectionEnd)
		if reverse {
			start, end = end, start
		}
		startX, startY := c.selectionCoordinates(value, start)
		endX, endY := c.selectionCoordinates(value, end)
		c.textarea.BeginSelection(startX, startY)
		c.textarea.ExtendSelection(endX, endY)
		c.textarea.EndSelection()
		c.textarea, _ = c.textarea.Update(nil)
	}
	return true
}

func inputPositionOffset(value string, pos textarea.Position) int {
	lines := strings.Split(value, "\n")
	offset := 0
	for _, line := range lines[:pos.Row] {
		offset += len(line) + 1
	}
	return offset + len(string([]rune(lines[pos.Row])[:pos.Col]))
}

func inputOffsetPosition(value string, offset int) textarea.Position {
	before := value[:offset]
	row := strings.Count(before, "\n")
	return textarea.Position{Row: row, Col: len([]rune(before[strings.LastIndexByte(before, '\n')+1:]))}
}

func (c *composer) selectionCoordinates(value string, pos textarea.Position) (int, int) {
	offset := c.textarea.ScrollYOffset()
	lo, hi := 0, len([]rune(value))+1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		p := c.textarea.PositionAt(inputPromptWidth, mid-offset)
		if p.Row < pos.Row || (p.Row == pos.Row && p.Col <= pos.Col) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	y := lo - offset
	p := c.textarea.PositionAt(inputPromptWidth, y)
	line := []rune(strings.Split(value, "\n")[pos.Row])
	return inputPromptWidth + runeCols(string(line[p.Col:pos.Col])), y
}

// cursorOffset is the cursor's byte offset into the input's value.
func (c *composer) cursorOffset() int {
	lines := strings.Split(c.textarea.Value(), "\n")
	row := min(c.textarea.Line(), len(lines)-1)
	offset := 0
	for _, line := range lines[:row] {
		offset += len(line) + 1
	}
	runes := []rune(lines[row])
	return offset + len(string(runes[:min(c.textarea.Column(), len(runes))]))
}

// resetPastes drops pending uploads and every binding no text in keep shows.
func (c *composer) resetPastes(keep ...string) {
	c.uploads = nil
	c.pasteSendWaiting = false
	maps.DeleteFunc(c.pastes, func(label string, _ serverapi.PasteRef) bool {
		return !slices.ContainsFunc(keep, func(text string) bool { return strings.Contains(text, label) })
	})
}

// pasteRefs names the pastes text's placeholders are bound to here; any other placeholder goes as text.
func (c *composer) pasteRefs(text string) []serverapi.PasteRef {
	var refs []serverapi.PasteRef
	for _, label := range serverapi.PastePlaceholderRe.FindAllString(text, -1) {
		if ref, ok := c.pastes[label]; ok && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}

// bindEntry binds a recalled or shared entry's pastes and returns its text as
// this window labels them. A placeholder whose label already names another
// paste here is renumbered, so it neither sends that paste nor loses its own.
func (c *composer) bindEntry(e InputEntry) string {
	next := c.pasteNumbersAbove(e.Text)
	labels := map[string]string{}
	for _, label := range serverapi.PastePlaceholderRe.FindAllString(e.Text, -1) {
		if _, done := labels[label]; done {
			continue
		}
		// An untagged ref is from a daemon that predates sessions on pastes, so it could name any session's paste.
		i := slices.IndexFunc(e.Pastes, func(p serverapi.PasteRef) bool { return p.Placeholder == label && p.Id > 0 && p.Session != "" })
		_, taken := c.pastes[label]
		switch {
		case i >= 0:
			labels[label] = c.bindPaste(e.Pastes[i], "", next)
		case taken:
			labels[label] = renumberPaste(label, next())
		default:
			labels[label] = label
		}
	}
	return serverapi.PastePlaceholderRe.ReplaceAllStringFunc(e.Text, func(label string) string { return labels[label] })
}

// bindRewound is bindEntry for the message a rewind of session gave back. The answer names only the pastes the message recorded, so this window's own stand for the labels it leaves out.
func (c *composer) bindRewound(r RewindResult, session string) string {
	refs := savedPasteRefs(r.Pastes, session)
	for _, ref := range c.pasteRefs(r.Typed) {
		named := slices.ContainsFunc(refs, func(n serverapi.PasteRef) bool { return n.Placeholder == ref.Placeholder })
		if !named && ref.Session == session && !strings.Contains(r.Typed, ref.Placeholder+serverapi.PasteGone) {
			refs = append(refs, ref)
		}
	}
	return c.bindEntry(InputEntry{Text: r.Typed, Pastes: refs})
}

// bindPaste returns the label ref shows here: the one it already has, its
// own, or a new number when its own names another paste or shows in text.
func (c *composer) bindPaste(ref serverapi.PasteRef, text string, next func() int) string {
	if ref.Session != "" {
		for label, bound := range c.pastes {
			if bound.Session == ref.Session && bound.Id == ref.Id {
				return label
			}
		}
	}
	label := ref.Placeholder
	if _, taken := c.pastes[label]; taken || strings.Contains(text, label) {
		label = renumberPaste(label, next())
	}
	if c.pastes == nil {
		c.pastes = map[string]serverapi.PasteRef{}
	}
	ref.Placeholder = label
	c.pastes[label] = ref
	return label
}

// pasteNumbersAbove counts up from the highest number a bound label or text shows.
func (c *composer) pasteNumbersAbove(text string) func() int {
	n := 0
	for _, label := range append(slices.Collect(maps.Keys(c.pastes)), serverapi.PastePlaceholderRe.FindAllString(text, -1)...) {
		v, _ := strconv.Atoi(serverapi.PastePlaceholderRe.FindStringSubmatch(label)[1])
		n = max(n, v)
	}
	return func() int {
		n++
		return n
	}
}

func renumberPaste(label string, n int) string {
	loc := serverapi.PastePlaceholderRe.FindStringSubmatchIndex(label)
	return label[:loc[2]] + strconv.Itoa(n) + label[loc[3]:]
}

func (c *composer) pasteIsShell(content string) bool {
	if c.shell {
		return true
	}
	if !isShellPrefix(content) {
		return false
	}
	value := c.textarea.Value()
	at := c.cursorOffset()
	if start, _, selected := c.textarea.Selection(); selected {
		at = inputPositionOffset(value, start)
	}
	return strings.TrimSpace(value[:at]) == ""
}

func (m FSModel) pasteShellText(content string) (tea.Model, tea.Cmd) {
	content = serverapi.NormalizeNewlines(content)
	c := &m.composer
	selected := c.textarea.SelectedText()
	rows := c.textarea.LineCount() - strings.Count(selected, "\n") + strings.Count(content, "\n")
	size := len(c.textarea.Value()) - len(selected) + len(content)
	var reason string
	switch {
	case size > maxShellPasteBytes || rows > maxTextareaRows:
		reason = "Shell paste is too large"
	case strings.ContainsFunc(content, func(r rune) bool { return r != '\n' && (unicode.IsControl(r) || r == utf8.RuneError) }):
		// The textarea expands tabs and strips other control characters.
		reason = "The shell editor cannot preserve tabs or other special characters in this paste"
	}
	if reason != "" {
		m.addNotice(reason+". Save it to a file and run the file instead.", errorStyle)
		m.rebuild()
		return m, nil
	}
	// Soft wrapping must not cut off part of a script that will be executed.
	limit := c.textarea.MaxContentHeight
	c.textarea.MaxContentHeight = 0
	c.insertText(content)
	c.enterShellMode()
	c.textarea.MaxContentHeight = limit
	c.noteBufferEdited()
	m.refreshCompletions()
	return m, nil
}

func (m FSModel) pasteText(content string) (tea.Model, tea.Cmd) {
	upload, err := m.composer.attachPastedText(m.agent, content)
	if err != nil {
		m.addNotice("Could not paste: "+err.Error(), errorStyle)
		m.rebuild()
		return m, nil
	}
	m.refreshCompletions()
	return m, upload
}

// pasteSaved swaps a finished upload's stand-in for the placeholder the daemon
// numbered; a failed upload's stand-in leaves the input.
func (m FSModel) pasteSaved(msg pasteSavedMsg) (tea.Model, tea.Cmd) {
	if !m.composer.uploads[msg.standIn] {
		return m, nil
	}
	delete(m.composer.uploads, msg.standIn)
	placeholder := msg.saved.Placeholder
	if msg.err != nil {
		if !m.composer.replaceInInput(msg.standIn+" ", "") {
			m.composer.replaceInInput(msg.standIn, "")
		}
		m.addNotice("Could not paste: "+msg.err.Error(), errorStyle)
		m.rebuild()
		return m, nil
	}
	input := m.composer.value()
	if m.composer.browsingHistory() {
		input = m.composer.historyDraft.text
	}
	placeholder = m.composer.bindPaste(serverapi.PasteRef{Placeholder: placeholder, Id: msg.saved.Id, Session: msg.saved.Session}, input, m.composer.pasteNumbersAbove(input))
	m.composer.replaceInInput(msg.standIn, placeholder)
	if _, waiting := m.composer.uploadingPaste(m.composer.textarea.Value()); m.composer.pasteSendWaiting && !waiting {
		m.composer.pasteSendWaiting = false
		m.addNotice("("+placeholder+" uploaded; press Enter to send)", dimStyle)
		m.rebuild()
	}
	return m, nil
}

// failedBeforeReply reports whether only notices follow the session's last message: the turn died before a reply.
func failedBeforeReply(s *agentSession) bool {
	for _, it := range slices.Backward(s.items) {
		switch it.(type) {
		case *userItem:
			return true
		case *noticeItem, *taskNoticeItem:
			continue
		default:
			return false
		}
	}
	return false
}
