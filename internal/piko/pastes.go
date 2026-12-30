package piko

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const (
	maxSessionPasteBytes = 256 << 20
	// pasteInlineCap keeps an inline paste inside the message body limit whatever the window.
	pasteInlineCap = 1 << 20
	pastesProperty = "pw_pastes"
)

var (
	errPasteQuota = pasteRefused("this session's pastes already hold %d MiB; start a new session to paste more", maxSessionPasteBytes>>20)
	pasteFileRe   = regexp.MustCompile(`^paste-(\d+)\.txt$`)
)

// pasteRefused is a paste the caller can fix, answered 422 rather than as a daemon failure.
func pasteRefused(format string, args ...any) error {
	return problem.Status(http.StatusUnprocessableEntity, fmt.Sprintf(format, args...)).WithCause(errInvalidRequest)
}

// errPasteGone fails the send, since the placeholder would otherwise reach the model as text.
func errPasteGone(placeholder string) error {
	return pasteRefused("%s is no longer saved; paste it again", placeholder)
}

// pasteRecord locates one paste in a message's text: what its placeholder expanded to, or the placeholder itself in a message no model read.
type pasteRecord struct {
	Placeholder string `json:"placeholder"`
	Id          int    `json:"id"`
	Lines       int    `json:"lines"`
	Bytes       int    `json:"bytes"`
	Inline      bool   `json:"inline,omitempty"`
	Offset      int    `json:"offset"`
	Length      int    `json:"length"`
}

// These are the Offset of a paste the message's command names and its text doesn't hold. They are negative so that a version
// without them fails its bounds checks and leaves the text as it is; it still lists the paste, as one sent as its file.
const (
	// pasteNotInText is a paste that went elsewhere, as to a skill's subagent.
	pasteNotInText = -1
	// pasteRewritten is a paste in a prompt a hook changed. No rewind's answer carries its text, which the hook may have taken out.
	pasteRewritten = -2
)

// within reports whether r locates a span of text.
func (r pasteRecord) within(text string) bool {
	return r.Offset >= 0 && r.Offset+r.Length <= len(text)
}

// pastesNotInText is records for a message whose command still names their pastes once its text no longer holds them, which why says.
func pastesNotInText(records []pasteRecord, why int) []pasteRecord {
	out := slices.Clone(records)
	for i := range out {
		out[i].Inline, out[i].Offset, out[i].Length = false, why, 0
	}
	return out
}

// relabelPastes is rewritten, what a hook made of text, with each paste it left as it was shown as its label.
func relabelPastes(rewritten, text string, records []pasteRecord) string {
	for _, r := range records {
		if r.within(text) {
			rewritten = strings.Replace(rewritten, text[r.Offset:r.Offset+r.Length], r.Placeholder, 1)
		}
	}
	return rewritten
}

// sessionPaste is found at submit and adopted when its turn starts, so a message queued across /clear keeps its paste.
type sessionPaste struct {
	placeholder string
	id          int
	session     string
	path        string
	size        int64
}

type adoptedPaste struct {
	into, from string
	id         int
}

// resolvedPaste is a paste sized for its turn's model; text is kept only when inline.
type resolvedPaste struct {
	sessionPaste
	lines, bytes int
	inline       bool
	text         string
}

func (a *Agent) pasteSession() string { return cmp.Or(a.SessionId(), "unsaved") }

// ownsSessionFile reports whether path is a saved paste, image or attached file of the root session, which any origin may read.
func (a *Agent) ownsSessionFile(path string) bool {
	session := a.subagentRoot().pasteSession()
	for _, cache := range []string{"code-pastes", "code-images", "code-files"} {
		dir, err := appdirs.CachePath(cache, session)
		if err == nil && fspath.Within(fspath.Canonicalize(dir), fspath.Canonicalize(path)) {
			return true
		}
	}
	return false
}

// SaveTextAttachment saves a collapsed paste under the session's next paste number.
func (a *Agent) SaveTextAttachment(text string) (tui.TextAttachment, error) {
	return a.saveTextIn(a.pasteSession(), text)
}

// saveTextIn is SaveTextAttachment for an upload to session, which /clear can have left since.
func (a *Agent) saveTextIn(session, text string) (tui.TextAttachment, error) {
	text = serverapi.NormalizeNewlines(text)
	if err := a.checkPasteSize(int64(len(text))); err != nil {
		return tui.TextAttachment{}, err
	}
	a.pasteMu.Lock()
	defer a.pasteMu.Unlock()
	dir, err := appdirs.CachePath("code-pastes", session)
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
	path, err := appdirs.CacheFile("code-pastes", session, fmt.Sprintf("paste-%d.txt", id))
	if err != nil {
		return tui.TextAttachment{}, err
	}
	if err := writeNewFile(path, []byte(text)); err != nil {
		return tui.TextAttachment{}, err
	}
	return tui.TextAttachment{
		Id: id, Placeholder: serverapi.PastePlaceholder(id, text), Path: path, Session: session,
		Lines: serverapi.PasteLines(text), Bytes: len(text),
	}, nil
}

func writeNewFile(path string, data []byte) error {
	return writeNewFileFrom(path, bytes.NewReader(data))
}

func writeNewFileFrom(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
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
		return pasteRefused("this paste is %d KB, and with tools off this model takes pastes up to %d KB; turn tools on or pick a model with a larger context window", bytes>>10, limit>>10)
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

// sessionPastes finds the saved pastes refs name; a tagged ref, or one the history records, must resolve, so a recalled paste is never swapped or dropped.
func (a *Agent) sessionPastes(refs []serverapi.PasteRef, text string, remote bool) ([]sessionPaste, error) {
	current := a.pasteSession()
	var out []sessionPaste
	for _, ref := range refs {
		if ref.Id < 1 || !strings.Contains(text, ref.Placeholder) || slices.ContainsFunc(out, func(p sessionPaste) bool { return p.placeholder == ref.Placeholder }) {
			continue
		}
		session := cmp.Or(ref.Session, current)
		if session != current {
			if remote {
				return nil, pasteRefused("%s was pasted in another session; paste it again here", ref.Placeholder)
			}
			if err := checkSessionId(session); err != nil {
				return nil, err
			}
		}
		path, err := appdirs.CachePath("code-pastes", session, fmt.Sprintf("paste-%d.txt", ref.Id))
		var info fs.FileInfo
		if err == nil {
			info, err = os.Stat(path)
		}
		if err != nil || !info.Mode().IsRegular() {
			if ref.Session != "" || a.recordsPaste(ref) {
				return nil, errPasteGone(ref.Placeholder)
			}
			continue
		}
		out = append(out, sessionPaste{placeholder: ref.Placeholder, id: ref.Id, session: session, path: path, size: info.Size()})
	}
	return out, nil
}

// recordsPaste reports whether a message in the history names ref, which the web sends without its session.
func (a *Agent) recordsPaste(ref serverapi.PasteRef) bool {
	return slices.ContainsFunc(a.snapshotTranscript(), func(msg parallelworks.ChatMessage) bool {
		return slices.ContainsFunc(messagePasteRecords(msg), func(r pasteRecord) bool { return r.Id == ref.Id && r.Placeholder == ref.Placeholder })
	})
}

// adoptPaste copies another session's paste into this one, so the model's pointer outlives the session it came from.
func (a *Agent) adoptPaste(p sessionPaste, text string) sessionPaste {
	key := adoptedPaste{into: a.pasteSession(), from: p.session, id: p.id}
	if key.from == key.into {
		return p
	}
	a.adoptMu.Lock()
	defer a.adoptMu.Unlock()
	if prev, ok := a.adoptedPastes[key]; ok {
		prev.placeholder = p.placeholder
		return prev
	}
	saved, err := a.SaveTextAttachment(text)
	if err != nil {
		// The original still holds the right text, though reading it may ask
		// first; no id, so a resumed recall can't name this session's paste by it.
		p.id = 0
		return p
	}
	adopted := sessionPaste{placeholder: p.placeholder, id: saved.Id, session: key.into, path: saved.Path, size: int64(saved.Bytes)}
	if a.adoptedPastes == nil {
		a.adoptedPastes = map[adoptedPaste]sessionPaste{}
	}
	a.adoptedPastes[key] = adopted
	return adopted
}

// labelFits reports whether placeholder describes text whatever number a window relabeled it to.
func labelFits(placeholder, text string) bool {
	m := serverapi.PastePlaceholderRe.FindStringSubmatch(placeholder)
	if m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && serverapi.PastePlaceholder(n, text) == placeholder
}

// resolvePastes adopts each paste and picks inline or pointer against the limit now, which tools or a model change can lower after submit; a deleted one fails, a mismatched label stays as typed.
func (a *Agent) resolvePastes(pastes []sessionPaste) ([]resolvedPaste, error) {
	if len(pastes) == 0 {
		return nil, nil
	}
	limit := a.pasteInlineMaxBytes()
	root := a.subagentRoot()
	out := make([]resolvedPaste, 0, len(pastes))
	for _, p := range pastes {
		data, err := os.ReadFile(p.path)
		if err != nil {
			return nil, errPasteGone(p.placeholder)
		}
		text := string(data)
		if !labelFits(p.placeholder, text) {
			continue
		}
		r := resolvedPaste{sessionPaste: root.adoptPaste(p, text), lines: serverapi.PasteLines(text), bytes: len(text), inline: int64(len(text)) <= limit}
		if r.inline {
			r.text = text
		}
		out = append(out, r)
	}
	return out, nil
}

// pasteNote expands the session's saved pastes refs name into direction for target, sized for target's model.
func (a *Agent) pasteNote(target *Agent, text string, refs []serverapi.PasteRef, images []modelimage.Attachment, remote bool) (userNote, error) {
	pastes, err := a.sessionPastes(refs, text, remote)
	if err != nil {
		return userNote{}, err
	}
	if err := target.checkPasteSizes(pastes); err != nil {
		return userNote{}, err
	}
	resolved, err := target.resolvePastes(pastes)
	if err != nil {
		return userNote{}, err
	}
	expanded, records := expandPastes(text, resolved)
	return userNote{text: expanded, pastes: records, images: images, remote: remote}, nil
}

// userNoteEvent shows watchers direction as it was typed, pastes collapsed.
func (a *Agent) userNoteEvent(note userNote) AgentStreamEvent {
	return AgentStreamEvent{Type: "user_note", Content: displayText(note.text, note.pastes), Pastes: pasteViews(note.text, note.pastes), NoteID: note.id, MessageID: note.messageId, Before: a.leadingPrompt(), Images: a.echoedImages.previews(note.images)}
}

func pastePointer(p resolvedPaste) string {
	return fmt.Sprintf("%s (too large to include inline: %d lines, %d bytes; saved to %s — use ReadFile with offset/limit or GrepSearch on that path, which need no approval, rather than shell commands)", p.placeholder, p.lines, p.bytes, p.path)
}

// expandTurnPastes runs after skill expansion (keeping pastes out of its shell) and rewrites the envelope's record to match. A forked skill expands later, so it keeps the pastes to put in then.
func (a *Agent) expandTurnPastes(prompt string, pastes []resolvedPaste) (string, []pasteRecord) {
	expanded, records := expandPastes(prompt, pastes)
	if len(records) > 0 {
		a.skillRuntime.expandPendingEnvelope(prompt, expanded)
		a.keepForkPastes(prompt, pastes)
	}
	return expanded, records
}

// keepPastes puts the paste labels in args that only a shell command took back into expanded, so the model still gets the pasted text. resolved is the prompt before its shell placeholders ran.
func keepPastes(resolved, expanded, args string) string {
	return skilldef.KeepArguments(resolved, expanded, args, serverapi.PastePlaceholderRe.FindAllString(args, -1))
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
		if r.Inline && r.within(text) {
			v.Text = text[r.Offset : r.Offset+r.Length]
		}
		out = append(out, v)
	}
	return out
}

// waitingPasteViews describes the pastes of a message whose turn has not started; only the turn decides which go inline.
func waitingPasteViews(pastes []sessionPaste) []serverapi.PasteView {
	var out []serverapi.PasteView
	for _, p := range pastes {
		data, err := os.ReadFile(p.path)
		if err != nil {
			continue
		}
		out = append(out, serverapi.PasteView{Placeholder: p.placeholder, Id: p.id, Lines: serverapi.PasteLines(string(data)), Bytes: len(data)})
	}
	return out
}

// labelRecords names the pastes text shows only by label, so a window that sends the message again sends them too, or is told which one is gone. It leaves out another session's paste, whose id means nothing in this one, and a label that doesn't fit its paste, which stays as typed.
func (a *Agent) labelRecords(text string, pastes []sessionPaste) []pasteRecord {
	session := a.pasteSession()
	var records []pasteRecord
	for _, loc := range serverapi.PastePlaceholderRe.FindAllStringIndex(text, -1) {
		label := text[loc[0]:loc[1]]
		i := slices.IndexFunc(pastes, func(p sessionPaste) bool { return p.placeholder == label && p.session == session })
		if i < 0 {
			continue
		}
		r := pasteRecord{Placeholder: label, Id: pastes[i].id, Bytes: int(pastes[i].size), Offset: loc[0], Length: len(label)}
		if data, err := os.ReadFile(pastes[i].path); err == nil {
			if !labelFits(label, string(data)) {
				continue
			}
			r.Lines = serverapi.PasteLines(string(data))
		}
		records = append(records, r)
	}
	return records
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
	if parts := chatcontent.TextParts(msg.Content); len(parts) > 0 {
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
	return mapTextParts(msg, func(text string, prompt bool) string {
		if prompt {
			return shown
		}
		return text
	})
}

// mapTextParts is msg with fn applied to each text part; prompt marks the one paste records index into.
func mapTextParts(msg parallelworks.ChatMessage, fn func(text string, prompt bool) string) parallelworks.ChatMessage {
	switch c := msg.Content.(type) {
	case string:
		msg.Content = fn(c, true)
	case []chatcontent.Part:
		parts := slices.Clone(c)
		prompt := true
		for i := range parts {
			if parts[i].Type == "text" {
				parts[i].Text = fn(parts[i].Text, prompt)
				prompt = false
			}
		}
		msg.Content = parts
	case []any:
		parts := slices.Clone(c)
		prompt := true
		for i, part := range parts {
			pm, ok := part.(map[string]any)
			text, isText := pm["text"].(string)
			if !ok || pm["type"] != "text" || !isText {
				continue
			}
			mapped := maps.Clone(pm)
			mapped["text"] = fn(text, prompt)
			parts[i] = mapped
			prompt = false
		}
		msg.Content = parts
	}
	return msg
}

type branchAttachments map[string]bool

func (keep branchAttachments) include(msg parallelworks.ChatMessage) {
	for _, paste := range messagePasteRecords(msg) {
		keep[fmt.Sprintf("paste-%d.txt", paste.Id)] = true
	}
	if msg.Role == "user" {
		keep.includePaths(promptText(msg))
		// What an MCP prompt or a command expands to need not repeat its arguments.
		keep.includePaths(skillInvocationMessageText(msg))
	}
}

// includePaths keeps the images and attached files text names by path.
func (keep branchAttachments) includePaths(text string) {
	for _, path := range droppedImagePaths(text) {
		keep[path] = true
	}
	keep.includeFiles(text)
}

// includeFiles keeps the attached files text names by path.
func (keep branchAttachments) includeFiles(text string) {
	for _, m := range attachedFilePathRe.FindAllStringSubmatch(text, -1) {
		keep[m[1]+"/"+m[2]] = true
	}
}

// keptName is the key include records a paste or session's attached file under; it records images by path.
func keptName(cache, session, name string) string {
	switch cache {
	case "code-pastes":
		return name
	case "code-files":
		if number := attachedFileRe.FindString(name); number != "" {
			return session + "/" + number
		}
	}
	return ""
}

func copySessionAttachments(cache, parent, fork string, keep branchAttachments) (fromDir, toDir string, err error) {
	src, err := appdirs.CachePath(cache, parent)
	if err != nil {
		return "", "", err
	}
	entries, err := os.ReadDir(src)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	dst, err := appdirs.CachePath(cache, fork)
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return "", "", err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if keep != nil && !keep[from] && !keep[keptName(cache, parent, e.Name())] {
			continue
		}
		// A partial file is still arriving, or was cut short.
		if cache == "code-files" && !attachedFileRe.MatchString(e.Name()) {
			continue
		}
		// Saved pastes and files are immutable; image sequence numbers can be reused.
		if cache != "code-images" && os.Link(from, to) == nil {
			continue
		}
		if err := copyNewFile(from, to); err != nil {
			return "", "", err
		}
	}
	return src, dst, nil
}

// copyNewFile streams from into a new file at to, so an attached file is never held in memory whole.
func copyNewFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	return writeNewFileFrom(to, src)
}

// rebasePastes points msg's paths under fromDir at toDir and reports whether any moved, leaving a prompt's typed text alone.
func rebasePastes(msg parallelworks.ChatMessage, fromDir, toDir string) (parallelworks.ChatMessage, bool) {
	from, to := fromDir+string(filepath.Separator), toDir+string(filepath.Separator)
	changed := false
	swap := func(text, old, repl string) string {
		if !strings.Contains(text, old) {
			return text
		}
		changed = true
		return strings.ReplaceAll(text, old, repl)
	}
	records := messagePasteRecords(msg)
	msg = mapTextParts(msg, func(text string, prompt bool) string {
		if !prompt || len(records) == 0 || records[0].Offset < 0 {
			return swap(text, from, to)
		}
		text, moved, ok := rebasePointers(text, from, to, records, filepath.Base(filepath.Dir(fromDir)) != "code-pastes")
		if ok {
			records = moved
			changed = true
		}
		return text
	})
	// Arguments are JSON, which doubles each backslash in a Windows path.
	jsonFrom, jsonTo := strings.ReplaceAll(from, `\`, `\\`), strings.ReplaceAll(to, `\`, `\\`)
	msg.ToolCalls = slices.Clone(msg.ToolCalls)
	for i := range msg.ToolCalls {
		msg.ToolCalls[i].Function.Arguments = swap(msg.ToolCalls[i].Function.Arguments, jsonFrom, jsonTo)
	}
	if msg.ReasoningContent != nil {
		reasoning := swap(*msg.ReasoningContent, from, to)
		msg.ReasoningContent = &reasoning
	}
	// Output items would replay the parent's paths; the rewritten chat shape stands in, as after a model switch.
	if msg.ResponsesOutput != nil {
		msg.ResponsesOutput = nil
		changed = true
	}
	// The command as typed, which the transcript shows and a branch at the message hands back.
	invocation := swap(skillInvocationMessageText(msg), from, to)
	skills := skillActivationMessageRecords(msg)
	for i := range skills {
		skills[i] = rebaseSkillPrompt(skills[i], fromDir, toDir)
	}
	if changed {
		msg.AdditionalProperties = maps.Clone(msg.AdditionalProperties)
		markPasteRecords(&msg, records)
		markSkillActivationRecords(&msg, skills)
		markSkillInvocationMessage(&msg, invocation)
	}
	return msg, changed
}

// rebaseSkillPrompt points rec's prompt at toDir as rebasePastes does the envelope it must match byte for byte.
func rebaseSkillPrompt(rec skilldef.Activation, fromDir, toDir string) skilldef.Activation {
	rec.Prompt = rebaseDir(rec.Prompt, fromDir, toDir)
	return rec
}

// rebaseDir points text's paths under fromDir at toDir.
func rebaseDir(text, fromDir, toDir string) string {
	return strings.ReplaceAll(text, fromDir+string(filepath.Separator), toDir+string(filepath.Separator))
}

// rebasePointers points each pointer record in text from from to to, moving the records after it.
func rebasePointers(text, from, to string, records []pasteRecord, surrounding bool) (string, []pasteRecord, bool) {
	var b strings.Builder
	out := slices.Clone(records)
	last, changed := 0, false
	for i, r := range records {
		if r.Offset < last || r.Offset+r.Length > len(text) {
			return text, records, false
		}
		prefix := text[last:r.Offset]
		if surrounding && strings.Contains(prefix, from) {
			prefix = strings.ReplaceAll(prefix, from, to)
			changed = true
		}
		b.WriteString(prefix)
		span := text[r.Offset : r.Offset+r.Length]
		if !r.Inline && strings.Contains(span, from) {
			span = strings.Replace(span, from, to, 1)
			changed = true
		}
		out[i].Offset, out[i].Length = b.Len(), len(span)
		b.WriteString(span)
		last = r.Offset + r.Length
	}
	tail := text[last:]
	if surrounding && strings.Contains(tail, from) {
		tail = strings.ReplaceAll(tail, from, to)
		changed = true
	}
	b.WriteString(tail)
	return b.String(), out, changed
}

// rebaseTranscriptPastes rewrites a copied transcript's lines that point under each pair's first directory to point under its second.
func rebaseTranscriptPastes(path string, dirs [][2]string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := bytes.Split(data, []byte("\n"))
	rewrote := false
	for i, line := range lines {
		var entry SessionMessage
		if len(line) == 0 || json.Unmarshal(line, &entry) != nil {
			continue
		}
		switch {
		case entry.Message != nil:
			markPasteRecords(entry.Message, entry.Pastes)
			markSkillActivationRecords(entry.Message, entry.SkillActivations)
			msg, changed := *entry.Message, false
			for _, d := range dirs {
				var moved bool
				msg, moved = rebasePastes(msg, d[0], d[1])
				changed = changed || moved
			}
			if !changed {
				continue
			}
			entry.Message, entry.Pastes, entry.SkillActivations = &msg, messagePasteRecords(msg), skillActivationMessageRecords(msg)
		case entry.SkillActivation != nil:
			rec := *entry.SkillActivation
			for _, d := range dirs {
				rec = rebaseSkillPrompt(rec, d[0], d[1])
			}
			if rec.Prompt == entry.SkillActivation.Prompt {
				continue
			}
			entry.SkillActivation = &rec
		default:
			continue
		}
		if lines[i], err = json.Marshal(entry); err != nil {
			return err
		}
		rewrote = true
	}
	if !rewrote {
		return nil
	}
	return atomicfile.WriteFile(path, bytes.Join(lines, []byte("\n")), 0o600)
}

// retypedPrompt is msg as it was typed, with the pastes its labels send again; empty for one that recorded none.
func (a *Agent) retypedPrompt(msg parallelworks.ChatMessage) (typed string, pastes []serverapi.PasteView) {
	typed = cmp.Or(skillInvocationMessageText(msg), stripFileRefContents(userVisibleText(msg)))
	named := false
	for _, v := range userMessagePastes(msg) {
		if !strings.Contains(typed, v.Placeholder) {
			continue
		}
		named = true
		if v, ok := a.savedPaste(v); ok {
			pastes = append(pastes, v)
			continue
		}
		typed = strings.ReplaceAll(typed, v.Placeholder, v.Placeholder+serverapi.PasteGone)
	}
	if !named {
		return "", nil
	}
	return typed, pastes
}

// savedPaste is v as the session holds it. When its file is gone or holds another paste, it is saved again from the text the model got; ok is false without that text or room for it.
func (a *Agent) savedPaste(v serverapi.PasteView) (serverapi.PasteView, bool) {
	path, err := appdirs.CachePath("code-pastes", a.pasteSession(), fmt.Sprintf("paste-%d.txt", v.Id))
	if err == nil && v.Id > 0 {
		data, err := os.ReadFile(path)
		if text := string(data); err == nil && len(text) == v.Bytes && labelFits(v.Placeholder, text) && (v.Text == "" || v.Text == text) {
			return v, true
		}
	}
	if v.Text == "" {
		return v, false
	}
	saved, err := a.savePasteOnce(v.Text)
	v.Id = saved.Id
	return v, err == nil
}

// asMessage opens a prompt handed back as text that a window would otherwise take for a command. Windows trim the text, so a space would not do.
const asMessage = "Message: "

// pastedPrompt is text as a paste, for a prompt nobody typed that a window would take for a command or that names files nobody typed. A label attaches none, so the files in refs follow it. It is empty when the text can't be saved.
func (a *Agent) pastedPrompt(text string, refs []string) (typed string, pastes []serverapi.PasteView) {
	saved, err := a.savePasteOnce(text)
	if err != nil {
		return "", nil
	}
	typed = strings.TrimSpace(saved.Placeholder + " " + refText(refs))
	return typed, []serverapi.PasteView{{Placeholder: saved.Placeholder, Id: saved.Id, Lines: saved.Lines, Bytes: saved.Bytes}}
}

// attachesMore reports whether sending text would attach a file besides those typed names, which a terminal does itself for an image its input holds.
func (a *Agent) attachesMore(text string, typed []string) bool {
	input := terminalInput(text)
	// The web keeps what a terminal's input drops, and a form feed there sets a name apart.
	refs := append(fileRefs(text), fileRefs(input)...)
	for _, token := range tui.PromptTokens(input) {
		refs = append(refs, droppedImagePaths(token)...)
	}
	seen := map[string]bool{}
	for _, ref := range typed {
		seen[ref] = true
	}
	// Prepared once, as that is slow and a paste can hold thousands of names. Each name is checked, file or not, or the time taken would tell which denied files exist.
	cwd := a.cwd()
	denials := pathguard.Denials(a.engine, cwd)
	return slices.ContainsFunc(refs, func(ref string) bool {
		if seen[ref] {
			return false
		}
		seen[ref] = true
		named := refText([]string{ref})
		expanded, images := a.attachFileRefsUnder(regularfile.NoWait, cwd, denials, named, fileRefs(named), func(string) {})
		return expanded != named || len(images) > 0
	})
}

// fileRefsIn are those of refs, the files a skill's text names, that the arguments in line name. The text can hold them as written, or a single one without its quotes and backslashes.
func fileRefsIn(refs []string, line string) []string {
	_, args, _ := serverapi.SplitSlashInvocation(line)
	// A stray quote leaves no single ones.
	values, _ := skilldef.ParseArgs(args)
	held := map[string]bool{}
	for _, value := range append(values, args) {
		// The skill can have put the @ before it or quotes around it, and a stray quote in the skill's text pairs with the first one here.
		for _, text := range []string{value, "@" + value, `"` + value + `"`, "'" + value + "'", `"` + value, "'" + value} {
			for _, ref := range fileRefs(text) {
				held[ref] = true
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(refs), func(ref string) bool { return !held[ref] })
}

// refText is refs as text that fileRefs reads them back from. Only an image's path holds a space; it goes in quotes, first, or a quote in another name could pair with them.
func refText(refs []string) string {
	seen := map[string]bool{"": true}
	var quoted, plain []string
	for _, ref := range refs {
		switch {
		case seen[ref]:
		case !strings.ContainsFunc(ref, unicode.IsSpace):
			plain = append(plain, "@"+ref)
		case strings.Contains(ref, `"`):
			quoted = append(quoted, "'"+ref+"'")
		default:
			quoted = append(quoted, `"`+ref+`"`)
		}
		seen[ref] = true
	}
	return strings.Join(append(quoted, plain...), " ")
}

// savePasteOnce is SaveTextAttachment, naming the paste that already holds text when the session has one: a message can be rewound any number of times.
func (a *Agent) savePasteOnce(text string) (tui.TextAttachment, error) {
	text = serverapi.NormalizeNewlines(text)
	// A paste saved while tools were on can be too large to send once they are off.
	if err := a.checkPasteSize(int64(len(text))); err != nil {
		return tui.TextAttachment{}, err
	}
	dir, err := appdirs.CachePath("code-pastes", a.pasteSession())
	if err != nil {
		return tui.TextAttachment{}, err
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		m := pasteFileRe.FindStringSubmatch(e.Name())
		info, err := e.Info()
		if m == nil || err != nil || info.Size() != int64(len(text)) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if data, err := os.ReadFile(path); err == nil && string(data) == text {
			id, _ := strconv.Atoi(m[1])
			return tui.TextAttachment{Id: id, Placeholder: serverapi.PastePlaceholder(id, text), Path: path, Session: a.pasteSession(), Lines: serverapi.PasteLines(text), Bytes: len(text)}, nil
		}
	}
	return a.SaveTextAttachment(text)
}

// terminalInput is text once a terminal's input has dropped the characters it doesn't take, which can leave a command.
func terminalInput(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !strings.ContainsRune("\t\r\n", r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, text)
}

// opensCommand reports whether a window could take text for a shell command or a slash command, its own, a skill's or one added later, rather than a message.
func opensCommand(text string) bool {
	// The web splits a command at a U+FEFF.
	web := strings.ReplaceAll(text, "\uFEFF", " ")
	return slices.ContainsFunc([]string{terminalInput(text), web}, func(text string) bool {
		name, _, ok := serverapi.SplitSlashInvocation(text)
		// A custom command is named for its file, so only a / rules a name out, or not even that for an MCP prompt.
		named := ok && name != "" && (!strings.Contains(name, "/") || strings.HasPrefix(name, "mcp__"))
		return named || strings.HasPrefix(strings.TrimSpace(text), "!")
	})
}

// shellCommandsOf is the shell commands sending typed from a terminal would run: a window's own after a !, or those of the skill or custom command it names.
func (a *Agent) shellCommandsOf(typed string) []string {
	typed = terminalInput(typed)
	if command, ok := strings.CutPrefix(strings.TrimSpace(typed), "!"); ok {
		return []string{command}
	}
	name, args, _ := serverapi.SplitSlashInvocation(typed)
	skills, custom, _ := a.skillStateSnapshot()
	prompt := ""
	if s, ok := skills[name]; ok {
		s, args, _ = withCodeReviewDefaults(s, args, a.Effort())
		prompt = skilldef.ResolvePrompt(s, args)
	} else if c, ok := custom[name]; ok {
		prompt = skilldef.ResolveCommandPrompt(c, args)
	}
	var commands []string
	skilldef.MapShell(prompt, func(command string) string {
		commands = append(commands, command)
		return ""
	})
	return commands
}

// scheduledCommandsOf is the shell commands a schedule that sends typed runs: only those of the skill's own text.
func (a *Agent) scheduledCommandsOf(typed string) (commands []string) {
	name, args, _ := serverapi.SplitSlashInvocation(terminalInput(typed))
	if s, ok := a.skillsSnapshot()[name]; ok {
		s, args, _ = withCodeReviewDefaults(s, args, a.Effort())
		skilldef.ExpandPrompt(s, args, func(command string) string {
			commands = append(commands, command)
			return ""
		})
	}
	return commands
}

// pastedInto is typed with the text of the pastes its labels name, or a pointer to one too large.
func (a *Agent) pastedInto(typed string, pastes []serverapi.PasteView) string {
	refs := make([]serverapi.PasteRef, len(pastes))
	for i, p := range pastes {
		refs[i] = serverapi.PasteRef{Placeholder: p.Placeholder, Id: p.Id}
	}
	saved, err := a.sessionPastes(refs, typed, false)
	if err != nil {
		return typed
	}
	resolved, err := a.resolvePastes(saved)
	if err != nil {
		return typed
	}
	expanded, _ := expandPastes(typed, resolved)
	return expanded
}

// userMessagePastes describes the pastes a transcript's user message shows.
func userMessagePastes(msg parallelworks.ChatMessage) []tui.PasteView {
	records := messagePasteRecords(msg)
	if len(records) == 0 {
		return nil
	}
	return pasteViews(promptText(msg), records)
}
