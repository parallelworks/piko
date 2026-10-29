package claudecode

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
)

type HistoryMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// WriteHistory imports portable messages into the transcript format accepted by --resume.
func WriteHistory(path string, cfg Config, messages []HistoryMessage) (err error) {
	if _, err := uuid.Parse(cfg.SessionID); err != nil {
		return fmt.Errorf("invalid Claude session identity: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	encoder := json.NewEncoder(f)
	var parent *string
	for _, message := range messages {
		if message.Role != "user" && message.Role != "assistant" {
			return fmt.Errorf("unsupported Claude history role %q", message.Role)
		}
		id := uuid.NewString()
		record := map[string]any{
			"type": message.Role, "message": message, "uuid": id, "parentUuid": parent,
			"sessionId": cfg.SessionID, "cwd": cfg.Workspace, "isSidechain": false, "timestamp": time.Now(),
		}
		if message.Role == "assistant" {
			record["message"] = map[string]any{"role": message.Role, "content": message.Content,
				"id": "msg_pw_" + id, "type": "message", "model": cfg.Model,
				"stop_reason": "end_turn", "stop_sequence": nil, "usage": map[string]int{"input_tokens": 0, "output_tokens": 0}}
		}
		if err := encoder.Encode(record); err != nil {
			return err
		}
		parent = &id
	}
	return f.Sync()
}
