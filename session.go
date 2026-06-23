package code

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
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
	ConvId    string    `json:"conv_id,omitempty"`
}

// SessionMessage is a single message entry in the session JSONL file.
type SessionMessage struct {
	Type       string                     `json:"type"` // "session", "message", "compaction"
	Session    *Session                   `json:"session,omitempty"`
	Message    *parallelworks.ChatMessage `json:"message,omitempty"`
	Compaction *SessionCompaction         `json:"compaction,omitempty"`
	Timestamp  time.Time                  `json:"timestamp"`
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

// NewSessionId generates a session ID from a timestamp plus a random suffix.
// The suffix uses crypto/rand rather than the clock, so two sessions created in
// the same second don't collide on a filename and merge their JSONL via the
// append-mode writes.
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
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}

	entry := SessionMessage{
		Type:      "message",
		Message:   &msg,
		Timestamp: time.Now(),
	}

	return appendJSONL(path, entry)
}

// PersistCompaction records a compaction marker and then re-appends the
// post-compaction history. LoadSession resets the loaded messages when it sees a
// compaction entry, so the surviving summary and preserved tail must be written
// after the marker or a resumed session loses everything before it. The system
// message is rebuilt on resume and is intentionally not persisted.
func PersistCompaction(sessionId string, compacted []parallelworks.ChatMessage, summary string, originalCount int) {
	if sessionId == "" {
		return
	}
	_ = AppendCompaction(sessionId, SessionCompaction{Summary: summary, OriginalCount: originalCount})
	for _, msg := range compacted {
		if msg.Role == "system" {
			continue
		}
		_ = AppendMessage(sessionId, msg)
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

// LoadSession reads all messages from a session file.
func LoadSession(sessionId string) (*Session, []parallelworks.ChatMessage, error) {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return nil, nil, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read session file: %w", err)
	}

	var session *Session
	var messages []parallelworks.ChatMessage

	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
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
				messages = append(messages, *entry.Message)
			}
		case "compaction":
			// On compaction, the messages after it are the preserved ones.
			// Reset messages to just keep what follows.
			messages = nil
		}
	}

	if session == nil {
		return nil, nil, fmt.Errorf("session file has no header")
	}

	return session, repairToolCallPairing(messages), nil
}

// repairToolCallPairing drops dangling tool-call references so a resumed history
// is a valid request. Interrupting a turn (Ctrl+C) persists the assistant
// tool_calls message before the matching tool results are written, leaving an
// assistant message whose tool_calls have no responses; the OpenAI-compatible
// API then rejects every subsequent request. It strips assistant tool_calls that
// have no following tool message, and drops tool messages no surviving
// assistant call references (e.g. from truncated/malformed lines).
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
		session, messages, err := LoadSession(sessionId)
		if err != nil {
			continue
		}

		preview := ""
		userMessages := 0
		for _, msg := range messages {
			if msg.Role == "user" {
				userMessages++
				if s, ok := msg.Content.(string); ok {
					preview = s
					if len(preview) > 80 {
						preview = preview[:80] + "..."
					}
				}
			}
		}

		summaries = append(summaries, SessionSummary{
			Id:        session.Id,
			Name:      session.Name,
			Model:     session.Model,
			Workspace: session.Workspace,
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

func appendJSONL(path string, entry SessionMessage) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open session file: %w", err)
	}
	defer f.Close()

	data, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("marshal session entry: %w", err)
	}
	data = append(data, '\n')

	_, err = f.Write(data)
	return err
}
