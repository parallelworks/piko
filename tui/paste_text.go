package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

const (
	// A paste taller than the input box, or this long, collapses to a placeholder.
	pasteCollapseMinBytes = 1000
	MaxPasteTextBytes     = serverapi.MaxPasteBytes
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
	c.textarea.InsertString(standIn + " ")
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
		next := strings.Replace(c.historyDraft, old, new, 1)
		changed := next != c.historyDraft
		c.historyDraft = next
		return changed
	}
	value := c.textarea.Value()
	at := strings.Index(value, old)
	if at < 0 {
		return false
	}
	cursor := c.cursorOffset()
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
	return true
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

func (c *composer) resetPastes() {
	c.uploads = nil
	c.pasteSendWaiting = false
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
	m.composer.replaceInInput(msg.standIn, placeholder)
	if _, waiting := m.composer.uploadingPaste(m.composer.textarea.Value()); m.composer.pasteSendWaiting && !waiting {
		m.composer.pasteSendWaiting = false
		m.addNotice("  ("+placeholder+" uploaded; press Enter to send)", dimStyle)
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
		case *noticeItem:
			continue
		default:
			return false
		}
	}
	return false
}
