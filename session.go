package code

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/parallelworks/core/internal/paths"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// Session represents a persistent agent session stored as JSONL.
type Session struct {
	Id        string    `json:"id"`
	Name      string    `json:"name,omitempty"` // user-assigned label via /rename
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Model     string    `json:"model"`
	Workspace string    `json:"workspace"`
	// PlanPath is this session's plan file. It rides the header so a resumed
	// session reuses the file it was planning into instead of minting a second.
	PlanPath string `json:"plan_path,omitempty"`
	// Set only on subagent transcripts (stored under the parent session's
	// directory): the task label and the agent type that spawned the child.
	Description string `json:"description,omitempty"`
	AgentType   string `json:"agent_type,omitempty"`
	// Depth is the child's nesting level (1 = spawned directly by the session).
	// Children persist flat under the root, so a revived depth>1 child has no way
	// to recover its intermediate parent's narrower scope and is failed safe.
	Depth int `json:"depth,omitempty"`
}

// SessionMessage is a single message entry in the session JSONL file.
type SessionMessage struct {
	Type            string                     `json:"type"` // "session", "message", "compaction", "skill_activation"
	Session         *Session                   `json:"session,omitempty"`
	Message         *parallelworks.ChatMessage `json:"message,omitempty"`
	Compaction      *SessionCompaction         `json:"compaction,omitempty"`
	SkillActivation *SessionSkillActivation    `json:"skillActivation,omitempty"`
	Timestamp       time.Time                  `json:"timestamp"`
	// IsCompactSummary marks a synthetic summary injected by compaction; it has Role "user" but is not a message the user sent.
	IsCompactSummary bool `json:"isCompactSummary,omitempty"`
	// SkillActivationMarker authenticates a slash-expanded user message against
	// its structured activation record; ordinary user messages leave it empty.
	SkillActivationMarker string `json:"skillActivationMarker,omitempty"`
	// SkillActivationName lets lifecycle scrubbing identify tool-result
	// activations even after the SDK message's local metadata is serialized.
	SkillActivationName string `json:"skillActivationName,omitempty"`
	// SkillActivations identifies activation envelopes preserved inside a
	// compacted summary so later lifecycle changes can remove exact bodies.
	SkillActivations []SessionSkillActivation `json:"skillActivations,omitempty"`
	// SkillInvocation is the original slash text shown in history and previews;
	// Message still contains the expanded prompt sent to the model.
	SkillInvocation string `json:"skillInvocation,omitempty"`
	// Author is the platform username that typed a user-role message; empty for
	// harness- or model-authored ones, so future multi-user sessions can tell
	// people apart.
	Author string `json:"author,omitempty"`
}

// SessionCompaction records when a compaction occurred.
type SessionCompaction struct {
	Summary       string `json:"summary"`
	OriginalCount int    `json:"original_count"`
}

// SessionSkillActivation is a structured record of a skill activation, so
// resume restores active-skill state from these entries instead of scanning
// conversation text that any tool result could forge.
type SessionSkillActivation struct {
	Name        string      `json:"name"`
	Prompt      string      `json:"prompt"`
	Marker      string      `json:"marker,omitempty"`
	Invocation  string      `json:"invocation,omitempty"`
	Dir         string      `json:"dir,omitempty"`
	ContentHash string      `json:"contentHash,omitempty"`
	Source      SkillSource `json:"source,omitempty"`
	Feedback    string      `json:"-"`
}

// SessionSummary is a compact representation for listing sessions.
type SessionSummary struct {
	Id        string    `json:"id"`
	Name      string    `json:"name,omitempty"`
	Model     string    `json:"model"`
	Workspace string    `json:"workspace"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Messages  int       `json:"messages"`
	Preview   string    `json:"preview"`
}

// SessionDir returns the sessions directory.
func SessionDir() (string, error) {
	base, err := paths.StateDir()
	if err != nil {
		return "", fmt.Errorf("get state dir: %w", err)
	}
	dir := filepath.Join(base, "code-sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create session dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("restrict session dir: %w", err)
	}
	return dir, nil
}

func migrateSessionDir(ctx context.Context) {
	base, err := paths.StateDir()
	if err != nil {
		return
	}
	dir := filepath.Join(base, "code-sessions")
	if home, herr := os.UserHomeDir(); herr == nil {
		_, _ = paths.MigrateDirContext(ctx, filepath.Join(home, "pw", "code-sessions"), dir)
	}
}

func sessionFilePath(sessionId string) (string, error) {
	dir, err := SessionDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, sessionId+".jsonl"), nil
}

// SubagentSessionId is the compound id storing a child's transcript under its
// parent session's directory. The subdirectory keeps children out of
// ListSessions (which reads only top-level .jsonl files) and ties their
// lifetime to the parent session.
func SubagentSessionId(parentId, taskId string) string {
	return filepath.Join(parentId, "subagents", "agent-"+taskId)
}

// ListSubagentSessionIds returns the task ids with persisted transcripts under
// a parent session, in spawn order.
func ListSubagentSessionIds(parentId string) []string {
	if parentId == "" {
		return nil
	}
	dir, err := SessionDir()
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(dir, parentId, "subagents"))
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "agent-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".jsonl"))
	}
	slices.SortFunc(ids, compareTaskIds)
	return ids
}

// sessionFileExists reports whether the session's JSONL file is on disk. A
// non-ErrNotExist stat error is returned so callers can tell "absent" apart
// from "couldn't tell".
func sessionFileExists(sessionId string) (bool, error) {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// NewSessionId generates a session ID; crypto/rand suffix prevents same-second collisions that would merge JSONL files.
func NewSessionId() string {
	prefix := time.Now().Format("20060102-150405")
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s-%08x", prefix, time.Now().UnixNano()&0xFFFFFFFF)
	}
	return fmt.Sprintf("%s-%x", prefix, b[:])
}

// CleanupOldSessions deletes session transcripts (and their subagent
// transcripts) untouched within the retention window. Zero or negative keeps
// everything forever — the default; the sweep is opt-in via /settings. keepId
// — the session being resumed — is never swept.
func CleanupOldSessions(retentionDays int, keepId string) {
	if retentionDays <= 0 {
		return
	}
	dir, err := SessionDir()
	if err != nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".jsonl")
		// filepath.Join cleans "", "." and ".." so the RemoveAll below would
		// target the store itself (Join(dir, "") == Join(dir, ".") == dir) or its
		// parent (Join(dir, "..")); a stray dot-named transcript must never be able
		// to wipe the whole store.
		if id == keepId || slices.Contains([]string{"", ".", ".."}, id) {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		// Subagent dir first: the sweep is keyed on the transcript, so dying
		// between the two deletes must leave the transcript for a retry, not
		// an unreachable orphaned dir.
		_ = os.RemoveAll(filepath.Join(dir, id))
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
	// A dir without its transcript is unreachable by the pass above (a sweep
	// killed between deletes); reclaim it once it ages out.
	for _, e := range entries {
		if !e.IsDir() || e.Name() == keepId {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name()+".jsonl")); err == nil {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}

// fileStamp identifies a session file's on-disk version for cache validation.
type fileStamp struct {
	size  int64
	mtime time.Time
}

func statSessionFile(sessionId string) (fileStamp, bool) {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return fileStamp{}, false
	}
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, false
	}
	return fileStamp{size: info.Size(), mtime: info.ModTime()}, true
}

// TouchSession refreshes a session file's mtime so adopting an old session
// (resume) restarts its retention clock; children ride the parent's file.
func TouchSession(sessionId string) {
	if path, err := sessionFilePath(sessionId); err == nil {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
	}
}

// RenameSession relabels a saved session by id. Headers are append-only and
// last-write-wins on load, so this appends a fresh header; UpdatedAt is left
// untouched so a rename doesn't reorder the list.
func RenameSession(id, name string) error {
	session, _, _, _, err := loadSessionEntries(id)
	if err != nil {
		return err
	}
	session.Name = name
	return SaveSession(session)
}

// SaveSession writes/updates the session header.
func SaveSession(session *Session) error {
	path, err := sessionFilePath(session.Id)
	if err != nil {
		return err
	}

	entry := SessionMessage{
		Type:      "session",
		Session:   session,
		Timestamp: time.Now(),
	}

	return appendJSONL(path, entry)
}

// AppendMessagesBulk writes many messages in one file open, for seeding a
// fork's inherited history without per-message open/close cycles.
func AppendMessagesBulk(sessionId string, msgs []parallelworks.ChatMessage) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	entries := make([]any, len(msgs))
	now := time.Now()
	for i := range msgs {
		entries[i] = SessionMessage{
			Type:                  "message",
			Message:               &msgs[i],
			Timestamp:             now,
			SkillActivationMarker: skillActivationMessageMarker(msgs[i]),
			SkillActivationName:   skillActivationMessageName(msgs[i]),
			SkillActivations:      skillActivationMessageRecords(msgs[i]),
			SkillInvocation:       skillInvocationMessageText(msgs[i]),
		}
	}
	return appendJSONL(path, entries...)
}

// AppendMessageAs appends a message stamped with the human author's username.
func AppendMessageAs(sessionId string, msg parallelworks.ChatMessage, author string) error {
	return appendMessageEntry(
		sessionId, msg, false,
		skillActivationMessageMarker(msg), skillActivationMessageName(msg), skillInvocationMessageText(msg), author,
	)
}

func appendSkillMessageAs(sessionId string, msg parallelworks.ChatMessage, marker, invocation, author string) error {
	return appendMessageEntry(sessionId, msg, false, marker, skillActivationMessageName(msg), invocation, author)
}

func appendMessage(sessionId string, msg parallelworks.ChatMessage, isCompactSummary bool) error {
	return appendMessageEntry(
		sessionId, msg, isCompactSummary,
		skillActivationMessageMarker(msg), skillActivationMessageName(msg), skillInvocationMessageText(msg), "",
	)
}

func appendMessageEntry(sessionId string, msg parallelworks.ChatMessage, isCompactSummary bool, skillActivationMarker, skillActivationName, skillInvocation, author string) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}

	entry := SessionMessage{
		Type:                  "message",
		Message:               &msg,
		Timestamp:             time.Now(),
		IsCompactSummary:      isCompactSummary,
		SkillActivationMarker: skillActivationMarker,
		SkillActivationName:   skillActivationName,
		SkillActivations:      skillActivationMessageRecords(msg),
		SkillInvocation:       skillInvocation,
		Author:                author,
	}

	return appendJSONL(path, entry)
}

// PersistCompaction writes the compaction marker, then the live activation
// records before the surviving history. Both must follow the marker, and the
// record-first order makes a partial write fail closed: resume ignores an
// activation whose authenticated envelope never landed.
func PersistCompaction(sessionId string, compacted []parallelworks.ChatMessage, summary string, originalCount int, activations []SessionSkillActivation) {
	if sessionId == "" {
		return
	}
	_ = AppendCompaction(sessionId, SessionCompaction{Summary: summary, OriginalCount: originalCount})
	for _, act := range activations {
		appendSkillActivation(sessionId, act)
	}
	for _, msg := range compacted {
		if msg.Role == "system" {
			continue
		}
		_ = appendMessageEntry(
			sessionId, msg, isCompactSummaryMessage(msg),
			skillActivationMessageMarker(msg), skillActivationMessageName(msg), skillInvocationMessageText(msg), "",
		)
	}
}

// appendSkillActivation records a skill activation as a structured entry;
// a later record for the same name supersedes earlier ones on load.
func appendSkillActivation(sessionId string, activation SessionSkillActivation) {
	if sessionId == "" {
		return
	}
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return
	}
	_ = appendJSONL(path, SessionMessage{
		Type:            "skill_activation",
		SkillActivation: &activation,
		Timestamp:       time.Now(),
	})
}

// AppendCompaction records a compaction event.
func AppendCompaction(sessionId string, compaction SessionCompaction) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}

	entry := SessionMessage{
		Type:       "compaction",
		Compaction: &compaction,
		Timestamp:  time.Now(),
	}

	return appendJSONL(path, entry)
}

// loadSessionEntries reads the session header and the surviving message entries
// (those after the last compaction), preserving each entry's flags. hasContent
// reports whether the file ever held a message or compaction line — surviving
// entries alone can't distinguish an untouched stub from a file whose tail is a
// compaction marker.
func loadSessionEntries(sessionId string) (*Session, []SessionMessage, []SessionSkillActivation, bool, error) {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return nil, nil, nil, false, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("read session file: %w", err)
	}

	var session *Session
	var messages []SessionMessage
	var activations []SessionSkillActivation
	hasContent := false

	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var entry SessionMessage
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue // skip malformed lines
		}

		switch entry.Type {
		case "session":
			session = entry.Session
		case "message":
			if entry.Message != nil {
				messages = append(messages, entry)
				hasContent = true
			}
		case "compaction":
			// On compaction, the entries after it are the preserved ones. Reset
			// messages and activations to just keep what follows; PersistCompaction
			// re-appends the live activations so skills stay active across compaction.
			// (Older files without re-appended records lose activation state here,
			// which fails closed: the skill just needs re-invoking.)
			messages = nil
			activations = nil
			hasContent = true
		case "skill_activation":
			if entry.SkillActivation != nil {
				activations = append(activations, *entry.SkillActivation)
			}
		}
	}
	activations = latestActivationsPerName(activations)

	if session == nil {
		if !hasContent {
			return nil, nil, nil, false, errors.New("session file has no header")
		}
		// A failed or interrupted header write must not strand the transcript;
		// synthesize a header so the session stays loadable and listed. The file
		// mtime is the best available stand-in for both timestamps.
		session = &Session{Id: sessionId}
		if info, err := os.Stat(path); err == nil {
			session.CreatedAt = info.ModTime()
			session.UpdatedAt = info.ModTime()
		}
	}

	return session, messages, activations, hasContent, nil
}

// latestActivationsPerName keeps only each skill's most recent activation
// (ordered by last occurrence) and caps the result at maxActiveSkillPrompts,
// so a long or externally edited activation log can't bloat resume replay.
func latestActivationsPerName(activations []SessionSkillActivation) []SessionSkillActivation {
	if len(activations) == 0 {
		return activations
	}
	seen := make(map[string]bool, len(activations))
	deduped := make([]SessionSkillActivation, 0, len(activations))
	for _, act := range slices.Backward(activations) {
		if seen[act.Name] {
			continue
		}
		seen[act.Name] = true
		deduped = append(deduped, act)
	}
	if len(deduped) > maxActiveSkillPrompts {
		deduped = deduped[:maxActiveSkillPrompts]
	}
	// Restore oldest-first activation order after the reverse scan.
	slices.Reverse(deduped)
	return deduped
}

// LoadSession reads all messages and skill activation records from a session file.
func LoadSession(sessionId string) (*Session, []parallelworks.ChatMessage, []SessionSkillActivation, error) {
	session, entries, activations, _, err := loadSessionEntries(sessionId)
	if err != nil {
		return nil, nil, nil, err
	}

	messages := make([]parallelworks.ChatMessage, 0, len(entries))
	for _, entry := range entries {
		message := *entry.Message
		if entry.SkillActivationMarker != "" {
			markSkillActivationMessage(&message, entry.SkillActivationMarker)
		}
		if entry.SkillActivationName != "" {
			markSkillActivationName(&message, entry.SkillActivationName)
		}
		if len(entry.SkillActivations) > 0 {
			markSkillActivationRecords(&message, entry.SkillActivations)
		}
		if entry.SkillInvocation != "" {
			markSkillInvocationMessage(&message, entry.SkillInvocation)
		}
		messages = append(messages, message)
	}

	return session, repairToolCallPairing(messages), activations, nil
}

// repairToolCallPairing drops unmatched tool calls and orphaned tool results left by a Ctrl+C interrupt, which would cause the API to reject every subsequent request.
func repairToolCallPairing(messages []parallelworks.ChatMessage) []parallelworks.ChatMessage {
	answered := map[string]bool{}
	for _, m := range messages {
		if m.Role == "tool" && m.ToolCallID != nil && *m.ToolCallID != "" {
			answered[*m.ToolCallID] = true
		}
	}

	referenced := map[string]bool{}
	pruned := make([]parallelworks.ChatMessage, 0, len(messages))
	for _, m := range messages {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			kept := make([]parallelworks.ToolCall, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				if tc.ID != nil && answered[*tc.ID] {
					kept = append(kept, tc)
					referenced[*tc.ID] = true
				}
			}
			m.ToolCalls = kept
		}
		pruned = append(pruned, m)
	}

	out := make([]parallelworks.ChatMessage, 0, len(pruned))
	for _, m := range pruned {
		if m.Role == "tool" && (m.ToolCallID == nil || !referenced[*m.ToolCallID]) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// ListSessions returns summaries of all saved sessions, newest first.
func ListSessions() ([]SessionSummary, error) {
	dir, err := SessionDir()
	if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read session dir: %w", err)
	}

	var summaries []SessionSummary
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}

		sessionId := strings.TrimSuffix(entry.Name(), ".jsonl")
		session, entries, _, hasContent, err := loadSessionEntries(sessionId)
		if err != nil {
			continue
		}

		// Header-only files are launches where nothing was ever sent; hide them
		// unless the user explicitly named one.
		if !hasContent && session.Name == "" {
			continue
		}

		preview := ""
		commandFallback := ""
		userMessages := 0
		for _, entry := range entries {
			msg := *entry.Message
			if msg.Role != "user" || entry.IsCompactSummary || isCompactSummaryMessage(msg) {
				continue
			}
			s := entry.SkillInvocation
			if s == "" {
				s = contentText(msg.Content)
			}
			if isSyntheticUserMessage(s) {
				// A session with no typed prompt at all still previews as
				// "/status" rather than empty.
				if commandFallback == "" {
					commandFallback = recordedCommandLabel(s)
				}
				continue
			}
			userMessages++
			if preview == "" && s != "" {
				preview = s
			}
		}
		if preview == "" {
			preview = commandFallback
		}
		// Collapse newlines and indentation into single spaces so a multi-line
		// message reads as one preview line.
		preview = strings.Join(strings.Fields(preview), " ")
		if len(preview) > 80 {
			// ToValidUTF8 drops the rune the byte cut lands inside, so a
			// multi-byte preview truncates without a mojibake tail.
			preview = strings.ToValidUTF8(preview[:80], "") + "..."
		}

		summaries = append(summaries, SessionSummary{
			Id:        session.Id,
			Name:      session.Name,
			Model:     session.Model,
			Workspace: session.Workspace,
			CreatedAt: session.CreatedAt,
			UpdatedAt: session.UpdatedAt,
			Messages:  userMessages,
			Preview:   preview,
		})
	}

	sort.Slice(summaries, func(i, j int) bool {
		return summaries[i].UpdatedAt.After(summaries[j].UpdatedAt)
	})

	return summaries, nil
}

// LatestSessionId returns the most recent session ID, or "" if none.
func LatestSessionId() string {
	sessions, err := ListSessions()
	if err != nil || len(sessions) == 0 {
		return ""
	}
	return sessions[0].Id
}

// appendJSONL appends each value as one JSON line in a single open; the parent
// directory is created only on the first write's failure, not per append.
func appendJSONL(path string, vs ...any) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		if mkErr := os.MkdirAll(filepath.Dir(path), 0o700); mkErr != nil {
			return fmt.Errorf("create jsonl dir: %w", mkErr)
		}
		if f, err = os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err != nil {
			return fmt.Errorf("open jsonl file: %w", err)
		}
	}
	defer f.Close()

	// Network homes (NFS, SMB, some FUSE mounts) can reject chmod outright, and
	// losing the transcript there is worse than leaving a loose mode.
	if info, err := f.Stat(); err == nil && info.Mode().Perm() != 0o600 {
		_ = f.Chmod(0o600)
	}

	var buf []byte
	for _, v := range vs {
		data, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("marshal jsonl entry: %w", err)
		}
		buf = append(buf, data...)
		buf = append(buf, '\n')
	}
	_, err = f.Write(buf)
	return err
}
