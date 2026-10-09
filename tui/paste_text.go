package tui

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

const (
	// A paste taller than the input box, or this long, collapses to a placeholder.
	pasteCollapseMinBytes = 1000
	// Larger pastes go to a session file the model reads, keeping the message small for the daemon and context.
	pasteInlineMaxBytes = 64 << 10
	MaxPasteTextBytes   = serverapi.MaxPasteBytes
)

// pastedText carries an inline paste's text, or the session file a saved one went to.
type pastedText struct {
	text      string
	path      string
	uploading bool
	lines     int
	chars     int
	bytes     int
}

// pasteSavedMsg ends an upload run off the loop, as a 16MiB paste takes over a minute over the attach relay.
type pasteSavedMsg struct {
	gen         int
	placeholder string
	path        string
	err         error
}

var pastePlaceholderRe = regexp.MustCompile(`\[Pasted text #(\d+)[^\]]*\]`)

func shouldCollapsePaste(content string) bool {
	return len(content) >= pasteCollapseMinBytes || strings.Count(normalizeNewlines(content), "\n") >= maxInputHeight
}

// normalizeNewlines turns the CR line endings terminals such as iTerm2 send in a bracketed paste into LF.
func normalizeNewlines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// attachPastedText inserts a placeholder the textarea can't truncate; a large paste uploads in the returned command.
func (c *composer) attachPastedText(r AgentRunner, content string) (tea.Cmd, error) {
	content = normalizeNewlines(content)
	if len(content) > MaxPasteTextBytes {
		return nil, fmt.Errorf("paste is larger than %d MiB", MaxPasteTextBytes>>20)
	}
	c.pasteSeq++
	paste := pastedText{
		lines: strings.Count(strings.TrimSuffix(content, "\n"), "\n") + 1,
		chars: utf8.RuneCountInString(content),
		bytes: len(content),
	}
	placeholder := pastePlaceholder(c.pasteSeq, paste)
	var upload tea.Cmd
	if len(content) > pasteInlineMaxBytes {
		paste.uploading = true
		upload = saveTextCmd(r, c.pasteGen, c.pasteSeq, placeholder, content)
	} else {
		paste.text = content
	}
	if c.pastes == nil {
		c.pastes = map[string]pastedText{}
	}
	c.pastes[placeholder] = paste
	c.textarea.InsertString(placeholder + " ")
	c.noteBufferEdited()
	return upload, nil
}

func saveTextCmd(agent AgentRunner, gen, seq int, placeholder, text string) tea.Cmd {
	return func() tea.Msg {
		path, err := agent.SaveTextAttachment(seq, text)
		return pasteSavedMsg{gen: gen, placeholder: placeholder, path: path, err: err}
	}
}

// uploadingPaste returns a placeholder in text whose paste is still uploading, which blocks the send.
func (c *composer) uploadingPaste(text string) (string, bool) {
	for _, ph := range pastePlaceholderRe.FindAllString(text, -1) {
		if c.pastes[ph].uploading {
			return ph, true
		}
	}
	return "", false
}

func pastePlaceholder(seq int, p pastedText) string {
	if p.lines > 1 {
		return fmt.Sprintf("[Pasted text #%d +%d lines]", seq, p.lines)
	}
	return fmt.Sprintf("[Pasted text #%d %d chars]", seq, p.chars)
}

// expandPastes swaps each placeholder for its text, or for a pointer to the file a large paste was saved to.
func (c *composer) expandPastes(text string) string {
	if len(c.pastes) == 0 {
		return text
	}
	return pastePlaceholderRe.ReplaceAllStringFunc(text, func(ph string) string {
		p, ok := c.pastes[ph]
		if !ok {
			return ph
		}
		if p.path == "" {
			return p.text
		}
		return fmt.Sprintf("%s (too large to include inline: %d lines, %d bytes; saved to %s — use ReadFile with offset/limit or GrepSearch on that path, which need no approval, rather than shell commands)", ph, p.lines, p.bytes, p.path)
	})
}

// prunePastes drops pastes no text in keep references; callers keep the last sent so a failed send can restore it.
func (c *composer) prunePastes(keep ...string) {
	if len(c.pastes) == 0 {
		return
	}
	live := map[string]bool{}
	for _, text := range keep {
		for _, ph := range pastePlaceholderRe.FindAllString(text, -1) {
			live[ph] = true
		}
	}
	for ph := range c.pastes {
		if !live[ph] {
			delete(c.pastes, ph)
		}
	}
}

func (c *composer) resetPastes() {
	c.pastes = nil
	c.pasteSeq = 0
	c.pasteGen++
	c.pasteSendWaiting = false
}

// seedPasteCounter numbers past resumed history's placeholders, so a new paste never reuses a shown one.
func (c *composer) seedPasteCounter(items []HistoryItem) {
	for _, it := range items {
		for _, match := range pastePlaceholderRe.FindAllStringSubmatch(it.Text, -1) {
			if n, err := strconv.Atoi(match[1]); err == nil && n > c.pasteSeq {
				c.pasteSeq = n
			}
		}
	}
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

// pasteSaved records where an upload saved its paste, or takes a failed paste's placeholder back out of the input.
func (m FSModel) pasteSaved(msg pasteSavedMsg) (tea.Model, tea.Cmd) {
	p, ok := m.composer.pastes[msg.placeholder]
	if msg.gen != m.composer.pasteGen || !ok || !p.uploading {
		return m, nil
	}
	if msg.err != nil {
		delete(m.composer.pastes, msg.placeholder)
		value := m.composer.textarea.Value()
		next := strings.Replace(value, msg.placeholder+" ", "", 1)
		if next == value {
			next = strings.Replace(value, msg.placeholder, "", 1)
		}
		if next != value {
			m.composer.setInputCursorAtEnd(next)
		}
		m.addNotice("Could not paste: "+msg.err.Error(), errorStyle)
		m.rebuild()
		return m, nil
	}
	p.path, p.uploading = msg.path, false
	m.composer.pastes[msg.placeholder] = p
	if _, waiting := m.composer.uploadingPaste(m.composer.textarea.Value()); m.composer.pasteSendWaiting && !waiting {
		m.composer.pasteSendWaiting = false
		m.addNotice("  ("+msg.placeholder+" uploaded; press Enter to send)", dimStyle)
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
