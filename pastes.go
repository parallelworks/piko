package code

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/internal/paths"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

const (
	maxSessionPasteBytes = 256 << 20
	// pasteInlineCap keeps an inline paste inside the message body limit whatever the window.
	pasteInlineCap = 1 << 20
	pastesProperty = "pw_pastes"
)

var (
	errPasteQuota = fmt.Errorf("%w: this session's pastes already hold %d MiB; start a new session to paste more", errInvalidRequest, maxSessionPasteBytes>>20)
	pasteFileRe   = regexp.MustCompile(`^paste-(\d+)\.txt$`)
)

// pasteRecord locates one expanded placeholder in the text the model got.
type pasteRecord struct {
	Placeholder string `json:"placeholder"`
	Id          int    `json:"id"`
	Lines       int    `json:"lines"`
	Bytes       int    `json:"bytes"`
	Inline      bool   `json:"inline,omitempty"`
	Offset      int    `json:"offset"`
	Length      int    `json:"length"`
}

// sessionPaste is found at submit, so a message queued across /clear keeps its session's folder.
type sessionPaste struct {
	placeholder string
	id          int
	path        string
	size        int64
}

// resolvedPaste is a paste sized for its turn's model; text is kept only when inline.
type resolvedPaste struct {
	sessionPaste
	lines, bytes int
	inline       bool
	text         string
}

func (a *Agent) pasteSession() string {
	if a.sessionId == "" {
		return "unsaved"
	}
	return a.sessionId
}

// ownsSavedPaste reports whether path is one of the root session's saved pastes, which any origin may read.
func (a *Agent) ownsSavedPaste(path string) bool {
	dir, err := paths.CachePath("code-pastes", a.subagentRoot().pasteSession())
	if err != nil {
		return false
	}
	return pathWithin(canonicalizePath(dir), canonicalizePath(path))
}

// SaveTextAttachment saves a collapsed paste under the session's next paste number.
func (a *Agent) SaveTextAttachment(text string) (tui.TextAttachment, error) {
	text = serverapi.NormalizeNewlines(text)
	if err := a.checkPasteSize(int64(len(text))); err != nil {
		return tui.TextAttachment{}, err
	}
	a.pasteMu.Lock()
	defer a.pasteMu.Unlock()
	session := a.pasteSession()
	dir, err := paths.CachePath("code-pastes", session)
	if err != nil {
		return tui.TextAttachment{}, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return tui.TextAttachment{}, err
	}
	last, held := 0, int64(0)
	for _, e := range entries {
		m := pasteFileRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		if n, _ := strconv.Atoi(m[1]); n > last {
			last = n
		}
		if info, err := e.Info(); err == nil {
			held += info.Size()
		}
	}
	if held+int64(len(text)) > maxSessionPasteBytes {
		return tui.TextAttachment{}, errPasteQuota
	}
	id := last + 1
	path, err := paths.CacheFile("code-pastes", session, fmt.Sprintf("paste-%d.txt", id))
	if err != nil {
		return tui.TextAttachment{}, err
	}
	if err := writeNewFile(path, []byte(text)); err != nil {
		return tui.TextAttachment{}, err
	}
	return tui.TextAttachment{
		Id: id, Placeholder: serverapi.PastePlaceholder(id, text), Path: path,
		Lines: serverapi.PasteLines(text), Bytes: len(text),
	}, nil
}

func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		// A partial file would hold its number and count against the quota.
		_ = os.Remove(path)
	}
	return err
}

// pasteInlineMaxBytes is a tenth of the window at 4 bytes a token, or half when tools cannot read a saved paste.
func (a *Agent) pasteInlineMaxBytes() int64 {
	window := ContextWindowFor(a.compactionWindow()) * 4
	if a.ToolsEffectivelyDisabled() {
		return min(window/2, pasteInlineCap)
	}
	return min(window/10, pasteInlineCap)
}

// checkPasteSize refuses a paste too big to inline for a model without tools, which cannot read its file.
func (a *Agent) checkPasteSize(bytes int64) error {
	if !a.ToolsEffectivelyDisabled() {
		return nil
	}
	if limit := a.pasteInlineMaxBytes(); bytes > limit {
		return fmt.Errorf("%w: this paste is %d KB, and with tools off this model takes pastes up to %d KB; turn tools on or pick a model with a larger context window", errInvalidRequest, bytes>>10, limit>>10)
	}
	return nil
}

// checkPasteSizes is checkPasteSize for pastes that may have been saved before tools went off.
func (a *Agent) checkPasteSizes(pastes []sessionPaste) error {
	for _, p := range pastes {
		if err := a.checkPasteSize(p.size); err != nil {
			return err
		}
	}
	return nil
}

// sessionPastes finds the saved pastes refs name; a ref naming none, or absent from text, stays as typed.
func (a *Agent) sessionPastes(refs []serverapi.PasteRef, text string) []sessionPaste {
	var out []sessionPaste
	for _, ref := range refs {
		if ref.Id < 1 || !strings.Contains(text, ref.Placeholder) || slices.ContainsFunc(out, func(p sessionPaste) bool { return p.placeholder == ref.Placeholder }) {
			continue
		}
		path, err := paths.CachePath("code-pastes", a.pasteSession(), fmt.Sprintf("paste-%d.txt", ref.Id))
		if err != nil {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		out = append(out, sessionPaste{placeholder: ref.Placeholder, id: ref.Id, path: path, size: info.Size()})
	}
	return out
}

// resolvePastes picks inline or pointer per paste against the limit now, which tools or a model change can lower after submit, leaving any whose placeholder no longer matches its file as typed.
func (a *Agent) resolvePastes(pastes []sessionPaste) []resolvedPaste {
	if len(pastes) == 0 {
		return nil
	}
	limit := a.pasteInlineMaxBytes()
	out := make([]resolvedPaste, 0, len(pastes))
	for _, p := range pastes {
		data, err := os.ReadFile(p.path)
		if err != nil {
			continue
		}
		text := string(data)
		if serverapi.PastePlaceholder(p.id, text) != p.placeholder {
			continue
		}
		r := resolvedPaste{sessionPaste: p, lines: serverapi.PasteLines(text), bytes: len(text), inline: int64(len(text)) <= limit}
		if r.inline {
			r.text = text
		}
		out = append(out, r)
	}
	return out
}

// steerWithPastes is Steer for direction naming saved pastes, held to a message's size checks.
func (a *Agent) steerWithPastes(text string, refs []serverapi.PasteRef) (id string, delivered bool, err error) {
	note, err := a.pasteNote(a, text, refs)
	if err != nil {
		return "", false, err
	}
	id, delivered = a.steer(note)
	return id, delivered, nil
}

// directSubagentWithPastes is DirectSubagent for direction naming saved pastes, sized for the child's model.
func (a *Agent) directSubagentWithPastes(child *Agent, id, text string, refs []serverapi.PasteRef) (noteID string, delivered bool, err error) {
	note, err := a.pasteNote(child, text, refs)
	if err != nil {
		return "", false, err
	}
	noteID, delivered = a.directSubagent(child, id, note)
	return noteID, delivered, nil
}

// pasteNote expands the session's saved pastes refs name into direction for target, sized for target's model.
func (a *Agent) pasteNote(target *Agent, text string, refs []serverapi.PasteRef) (userNote, error) {
	pastes := a.sessionPastes(refs, text)
	if err := target.checkPasteSizes(pastes); err != nil {
		return userNote{}, err
	}
	expanded, records := expandPastes(text, target.resolvePastes(pastes))
	return userNote{text: expanded, pastes: records}, nil
}

// userNoteEvent shows watchers direction as it was typed, pastes collapsed.
func userNoteEvent(note userNote) AgentStreamEvent {
	return AgentStreamEvent{Type: "user_note", Content: displayText(note.text, note.pastes), Pastes: pasteViews(note.text, note.pastes), NoteID: note.id}
}

func pastePointer(p resolvedPaste) string {
	return fmt.Sprintf("%s (too large to include inline: %d lines, %d bytes; saved to %s — use ReadFile with offset/limit or GrepSearch on that path, which need no approval, rather than shell commands)", p.placeholder, p.lines, p.bytes, p.path)
}

// expandTurnPastes runs after skill expansion (keeping pastes out of its shell) and rewrites the envelope's record to match.
func (a *Agent) expandTurnPastes(prompt string, pastes []resolvedPaste) (string, []pasteRecord) {
	expanded, records := expandPastes(prompt, pastes)
	if len(records) > 0 {
		a.skillRuntime.expandPendingEnvelope(prompt, expanded)
	}
	return expanded, records
}

// expandPastes swaps each resolved placeholder for what the model sees, recording where each landed.
func expandPastes(text string, pastes []resolvedPaste) (string, []pasteRecord) {
	if len(pastes) == 0 {
		return text, nil
	}
	byPlaceholder := make(map[string]resolvedPaste, len(pastes))
	for _, p := range pastes {
		byPlaceholder[p.placeholder] = p
	}
	var b strings.Builder
	var records []pasteRecord
	last := 0
	for _, loc := range serverapi.PastePlaceholderRe.FindAllStringIndex(text, -1) {
		p, ok := byPlaceholder[text[loc[0]:loc[1]]]
		if !ok {
			continue
		}
		b.WriteString(text[last:loc[0]])
		replacement := p.text
		if !p.inline {
			replacement = pastePointer(p)
		}
		records = append(records, pasteRecord{
			Placeholder: p.placeholder, Id: p.id, Lines: p.lines, Bytes: p.bytes, Inline: p.inline,
			Offset: b.Len(), Length: len(replacement),
		})
		b.WriteString(replacement)
		last = loc[1]
	}
	b.WriteString(text[last:])
	return b.String(), records
}

// displayText restores recorded placeholders, leaving text as the model saw it when the records do not fit.
func displayText(text string, records []pasteRecord) string {
	if len(records) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, r := range records {
		if r.Offset < last || r.Offset+r.Length > len(text) {
			return text
		}
		b.WriteString(text[last:r.Offset])
		b.WriteString(r.Placeholder)
		last = r.Offset + r.Length
	}
	b.WriteString(text[last:])
	return b.String()
}

// pasteViews describes each distinct paste, taking an inline one's text from the model's text.
func pasteViews(text string, records []pasteRecord) []tui.PasteView {
	var out []tui.PasteView
	for _, r := range records {
		if slices.ContainsFunc(out, func(v tui.PasteView) bool { return v.Placeholder == r.Placeholder }) {
			continue
		}
		v := tui.PasteView{Placeholder: r.Placeholder, Id: r.Id, Lines: r.Lines, Bytes: r.Bytes, Inline: r.Inline}
		if r.Inline && r.Offset >= 0 && r.Offset+r.Length <= len(text) {
			v.Text = text[r.Offset : r.Offset+r.Length]
		}
		out = append(out, v)
	}
	return out
}

func resolvedPasteViews(pastes []resolvedPaste) []serverapi.PasteView {
	if len(pastes) == 0 {
		return nil
	}
	out := make([]serverapi.PasteView, len(pastes))
	for i, p := range pastes {
		out[i] = serverapi.PasteView{Placeholder: p.placeholder, Id: p.id, Lines: p.lines, Bytes: p.bytes, Inline: p.inline, Text: p.text}
	}
	return out
}

func shiftPasteRecords(records []pasteRecord, by int) []pasteRecord {
	out := slices.Clone(records)
	for i := range out {
		out[i].Offset += by
	}
	return out
}

func markPasteRecords(message *ChatMessageAlias, records []pasteRecord) {
	if message == nil || len(records) == 0 {
		return
	}
	if message.AdditionalProperties == nil {
		message.AdditionalProperties = map[string]any{}
	}
	message.AdditionalProperties[pastesProperty] = slices.Clone(records)
}

func messagePasteRecords(message ChatMessageAlias) []pasteRecord {
	records, _ := message.AdditionalProperties[pastesProperty].([]pasteRecord)
	return records
}

// promptText is the first text part, which a user message's paste records index into.
func promptText(msg parallelworks.ChatMessage) string {
	if parts := textParts(msg.Content); len(parts) > 0 {
		return parts[0]
	}
	return ""
}

// displayMessage is msg with its prompt as typed, placeholders in place of the expanded pastes.
func displayMessage(msg parallelworks.ChatMessage) parallelworks.ChatMessage {
	records := messagePasteRecords(msg)
	if len(records) == 0 {
		return msg
	}
	shown := displayText(promptText(msg), records)
	switch c := msg.Content.(type) {
	case string:
		msg.Content = shown
	case []contentPart:
		parts := slices.Clone(c)
		for i := range parts {
			if parts[i].Type == "text" {
				parts[i].Text = shown
				break
			}
		}
		msg.Content = parts
	case []any:
		parts := slices.Clone(c)
		for i, part := range parts {
			if pm, ok := part.(map[string]any); ok && pm["type"] == "text" {
				shownPart := maps.Clone(pm)
				shownPart["text"] = shown
				parts[i] = shownPart
				break
			}
		}
		msg.Content = parts
	}
	return msg
}

// userMessagePastes describes the pastes a transcript's user message shows.
func userMessagePastes(msg parallelworks.ChatMessage) []tui.PasteView {
	records := messagePasteRecords(msg)
	if len(records) == 0 {
		return nil
	}
	return pasteViews(promptText(msg), records)
}
