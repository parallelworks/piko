package code

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
}

// SessionMessage is a single message entry in the session JSONL file.
type SessionMessage struct {
	Type       string                     `json:"type"` // "session", "message", "compaction"
	Session    *Session                   `json:"session,omitempty"`
	Message    *parallelworks.ChatMessage `json:"message,omitempty"`
	Compaction *SessionCompaction         `json:"compaction,omitempty"`
	Timestamp  time.Time                  `json:"timestamp"`
	// IsCompactSummary marks a synthetic summary injected by compaction; it has Role "user" but is not a message the user sent.
	IsCompactSummary bool `json:"isCompactSummary,omitempty"`
}

// SessionCompaction records when a compaction occurred.
type SessionCompaction struct {
	Summary       string `json:"summary"`
	OriginalCount int    `json:"original_count"`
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

// SessionDir returns the sessions directory, migrating the legacy
// ~/pw/code-sessions on first access.
func SessionDir() (string, error) {
	base, err := paths.StateDir()
	if err != nil {
		return "", fmt.Errorf("get state dir: %w", err)
	}
	dir := filepath.Join(base, "code-sessions")
	if home, herr := os.UserHomeDir(); herr == nil {
		_, _ = paths.MigrateDir(filepath.Join(home, "pw", "code-sessions"), dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create session dir: %w", err)
	}
	return dir, nil
}

func sessionFilePath(sessionId string) (string, error) {
	dir, err := SessionDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, sessionId+".jsonl"), nil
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

// AppendMessage appends a message to the session file.
func AppendMessage(sessionId string, msg parallelworks.ChatMessage) error {
	return appendMessage(sessionId, msg, false)
}

func appendMessage(sessionId string, msg parallelworks.ChatMessage, isCompactSummary bool) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}

	entry := SessionMessage{
		Type:             "message",
		Message:          &msg,
		Timestamp:        time.Now(),
		IsCompactSummary: isCompactSummary,
	}

	return appendJSONL(path, entry)
}

// PersistCompaction writes the compaction marker then re-appends the surviving history; messages must come after the marker so a resume sees them.
func PersistCompaction(sessionId string, compacted []parallelworks.ChatMessage, summary string, originalCount int) {
	if sessionId == "" {
		return
	}
	_ = AppendCompaction(sessionId, SessionCompaction{Summary: summary, OriginalCount: originalCount})
	for _, msg := range compacted {
		if msg.Role == "system" {
			continue
		}
		_ = appendMessage(sessionId, msg, isCompactSummaryMessage(msg))
	}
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
func loadSessionEntries(sessionId string) (*Session, []SessionMessage, bool, error) {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return nil, nil, false, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, false, fmt.Errorf("read session file: %w", err)
	}

	var session *Session
	var messages []SessionMessage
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
			// On compaction, the messages after it are the preserved ones.
			// Reset messages to just keep what follows.
			messages = nil
			hasContent = true
		}
	}

	if session == nil {
		if !hasContent {
			return nil, nil, false, errors.New("session file has no header")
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

	return session, messages, hasContent, nil
}

// LoadSession reads all messages from a session file.
func LoadSession(sessionId string) (*Session, []parallelworks.ChatMessage, error) {
	session, entries, _, err := loadSessionEntries(sessionId)
	if err != nil {
		return nil, nil, err
	}

	messages := make([]parallelworks.ChatMessage, 0, len(entries))
	for _, entry := range entries {
		messages = append(messages, *entry.Message)
	}

	return session, repairToolCallPairing(messages), nil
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
		session, entries, hasContent, err := loadSessionEntries(sessionId)
		if err != nil {
			continue
		}

		// Header-only files are launches where nothing was ever sent; hide them
		// unless the user explicitly named one.
		if !hasContent && session.Name == "" {
			continue
		}

		preview := ""
		userMessages := 0
		for _, entry := range entries {
			msg := *entry.Message
			if msg.Role != "user" || entry.IsCompactSummary || isCompactSummaryMessage(msg) {
				continue
			}
			userMessages++
			if s := contentText(msg.Content); s != "" {
				// Collapse newlines and indentation into single spaces so a
				// multi-line first message reads as one clean preview line.
				preview = strings.Join(strings.Fields(s), " ")
				if len(preview) > 80 {
					preview = preview[:80] + "..."
				}
			}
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

// appendJSONL appends v as one JSON line.
func appendJSONL(path string, v any) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open jsonl file: %w", err)
	}
	defer f.Close()

	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal jsonl entry: %w", err)
	}
	data = append(data, '\n')

	_, err = f.Write(data)
	return err
}
