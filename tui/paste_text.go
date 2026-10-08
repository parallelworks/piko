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
	// Larger pastes are saved to a session file the model reads with its tools,
	// keeping the message small enough for the daemon and the context window.
	pasteInlineMaxBytes = 64 << 10
	MaxPasteTextBytes   = serverapi.MaxPasteBytes
)

// pastedText is one collapsed paste waiting in the composer: inline pastes
// carry their text, saved ones the session file holding it.
type pastedText struct {
	text      string
	path      string
	uploading bool
	lines     int
	chars     int
	bytes     int
}

// pasteSavedMsg delivers a saved paste's upload, which runs off the UI thread:
// over the attach relay a 16MiB paste takes more than a minute.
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

// normalizeNewlines converts CR line endings, which terminals such as iTerm2
// send for newlines in a bracketed paste, to LF.
func normalizeNewlines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// attachPastedText stores a large paste and inserts its placeholder at the
// cursor, so the textarea never holds (or truncates) the pasted text itself.
// A paste too large to send inline uploads in the returned command.
func (c *composer) attachPastedText(content string) (tea.Cmd, error) {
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
		upload = saveTextCmd(c.agent, c.pasteGen, c.pasteSeq, placeholder, content)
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

// uploadingPaste returns a placeholder in text whose paste has not finished
// uploading, which the message cannot be sent without.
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

// expandPastes swaps each placeholder for what the model should see: the text
// itself, or a pointer to the file a large paste was saved to.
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

// prunePastes drops pastes whose placeholder appears in none of the given
// texts. Callers keep the last sent message so a failed send can restore it.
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

// seedPasteCounter advances numbering past placeholders in resumed history so
// a new paste never reuses a number the transcript already shows.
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
	upload, err := m.attachPastedText(content)
	if err != nil {
		m.addNotice("Could not paste: "+err.Error(), errorStyle)
		m.rebuild()
		return m, nil
	}
	if m.state == stateReady {
		m.refreshCompletions()
	}
	return m, upload
}

// pasteSaved records where an upload saved its paste, or takes a failed
// paste's placeholder back out of the input.
func (m FSModel) pasteSaved(msg pasteSavedMsg) (tea.Model, tea.Cmd) {
	p, ok := m.pastes[msg.placeholder]
	if msg.gen != m.pasteGen || !ok || !p.uploading {
		return m, nil
	}
	if msg.err != nil {
		delete(m.pastes, msg.placeholder)
		value := m.textarea.Value()
		next := strings.Replace(value, msg.placeholder+" ", "", 1)
		if next == value {
			next = strings.Replace(value, msg.placeholder, "", 1)
		}
		if next != value {
			m.setInputCursorAtEnd(next)
		}
		m.addNotice("Could not paste: "+msg.err.Error(), errorStyle)
		m.rebuild()
		return m, nil
	}
	p.path, p.uploading = msg.path, false
	m.pastes[msg.placeholder] = p
	if _, waiting := m.uploadingPaste(m.textarea.Value()); m.pasteSendWaiting && !waiting {
		m.pasteSendWaiting = false
		m.addNotice("  ("+msg.placeholder+" uploaded; press Enter to send)", dimStyle)
		m.rebuild()
	}
	return m, nil
}

// failedBeforeReply reports whether nothing but notices follows the session's
// last message, i.e. the turn died before the model answered.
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
