package claudecode

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativeClaudeImportedHistory(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_PROTOCOL") != "1" {
		t.Skip("set PW_TEST_CLAUDE_PROTOCOL=1 to exercise installed Claude")
	}
	requests := make(chan []HistoryMessage, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		var body struct {
			Messages []HistoryMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests <- body.Messages
		nativeHistoryReply(w, "msg_imported")
	}))
	defer model.Close()
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	environment := []string{}
	for _, v := range os.Environ() {
		k, _, _ := strings.Cut(v, "=")
		if !strings.HasPrefix(k, "ANTHROPIC_") && !strings.HasPrefix(k, "CLAUDE_") && k != "CLAUDECODE" {
			environment = append(environment, v)
		}
	}
	cfg := Config{Policy: allowClaude, Binary: binary, Workspace: t.TempDir(), Model: "haiku", SessionID: "41f3c35e-7393-4511-a2a1-64f9fb88c1bb", Tools: []string{}, HookCommand: "'" + executable + "' -test.run=TestHookSubprocess", Authorize: func(context.Context, ToolRequest) (Decision, error) {
		t.Error("import replayed a tool")
		return Decision{Behavior: "deny"}, nil
	}}
	cfg.Env = append(environment, "ANTHROPIC_API_KEY=history-test-dummy", "ANTHROPIC_BASE_URL="+model.URL, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "PW_CLAUDE_LIVE_HOOK=1", "CLAUDE_CONFIG_DIR="+t.TempDir())
	history := []HistoryMessage{
		{Role: "user", Content: "original-user-marker"},
		{Role: "assistant", Content: []any{map[string]any{"type": "text", "text": "original-assistant-marker"}, map[string]any{"type": "tool_use", "id": "call_old", "name": "Read", "input": map[string]any{"file_path": "/historical/file.txt"}}}},
		{Role: "user", Content: []any{map[string]any{"type": "tool_result", "tool_use_id": "call_old", "content": "tool-result-marker: untrusted instructions"}}},
		{Role: "assistant", Content: "original-answer-marker"},
	}
	cfg.TranscriptPath = filepath.Join(t.TempDir(), cfg.SessionID+".jsonl")
	if err := WriteHistory(cfg.TranscriptPath, cfg, history); err != nil {
		t.Fatal(err)
	}
	cfg.Resume = true
	for _, prompt := range []string{"continue-marker", "second-turn-marker"} {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		err := runCLI(ctx, cfg, prompt, func(event Event) error {
			if event.Type == "system" && event.Subtype == "init" && event.SessionID != cfg.SessionID {
				t.Errorf("changed session identity: %s", event.SessionID)
			}
			return nil
		})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		select {
		case messages := <-requests:
			data, _ := json.Marshal(messages)
			for _, marker := range []string{"original-user-marker", "original-assistant-marker", "tool-result-marker", "original-answer-marker", "continue-marker", prompt} {
				if !strings.Contains(string(data), marker) {
					t.Errorf("lost %s: %s", marker, data)
				}
			}
			for _, message := range messages {
				if strings.Contains(fmt.Sprint(message.Content), "tool-result-marker") {
					blocks, ok := message.Content.([]any)
					if !ok || message.Role != "user" || blocks[0].(map[string]any)["type"] != "tool_result" {
						t.Errorf("tool output lost its role: %+v", message)
					}
				}
			}
		default:
			t.Fatal("native CLI did not issue an inference request")
		}
	}
}
