package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNativeClaudeResumeAcrossProfiles(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_PROTOCOL") != "1" {
		t.Skip("set PW_TEST_CLAUDE_PROTOCOL=1 to exercise installed Claude")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	requests := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/messages" {
			fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		requests++
		if requests > 1 && !bytes.Contains(body, []byte("first-profile-marker")) {
			t.Error("resumed request lost the original conversation")
		}
		if requests > 2 && !bytes.Contains(body, []byte("second-profile-marker")) {
			t.Error("switching back lost the second profile's turn")
		}
		nativeHistoryReply(w, fmt.Sprintf("msg_%d", requests))
	}))
	defer model.Close()
	environment := []string{}
	for _, v := range os.Environ() {
		k, _, _ := strings.Cut(v, "=")
		if !strings.HasPrefix(k, "ANTHROPIC_") && !strings.HasPrefix(k, "CLAUDE_") && k != "CLAUDECODE" {
			environment = append(environment, v)
		}
	}
	environment = append(environment, "ANTHROPIC_API_KEY=profile-test-dummy", "ANTHROPIC_BASE_URL="+model.URL, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "PW_CLAUDE_LIVE_HOOK=1")
	dirs := []string{t.TempDir(), t.TempDir()}
	cfg := Config{Policy: allowClaude, Binary: binary, Workspace: t.TempDir(), Model: "haiku", SessionID: "96ba0c65-19ee-4fd4-85d1-2ba827e7ef47", Tools: []string{}, HookCommand: "'" + executable + "' -test.run=TestHookSubprocess", Authorize: func(context.Context, ToolRequest) (Decision, error) { return Decision{Behavior: "deny"}, nil }}
	path := ""
	cfg.SessionStarted = func(id, p string) {
		mu.Lock()
		defer mu.Unlock()
		if id != cfg.SessionID {
			t.Errorf("session changed: %s", id)
		}
		path = TranscriptPath(cfg, p)
	}
	for i, prompt := range []string{"first-profile-marker", "second-profile-marker", "third-profile-marker"} {
		cfg.Env = append(append([]string{}, environment...), "CLAUDE_CONFIG_DIR="+dirs[i%2])
		if i > 0 {
			mu.Lock()
			cfg.TranscriptPath = path
			mu.Unlock()
			cfg.Resume = true
		}
		ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
		err := runCLI(ctx, cfg, prompt, func(e Event) error {
			if e.IsError {
				return fmt.Errorf("native error: %s %v", e.Result, e.Errors)
			}
			return nil
		})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		p := path
		mu.Unlock()
		if !filepath.IsAbs(p) || filepath.Ext(p) != ".jsonl" {
			t.Fatalf("missing native transcript path: %q", p)
		}
		data, err := os.ReadFile(p)
		if err != nil || !bytes.Contains(data, []byte(prompt)) {
			t.Fatalf("turn missing from transcript %s: %v", p, err)
		}
		t.Logf("turn %d profile %d transcript %s", i+1, i%2, p)
	}
}

func nativeHistoryReply(w http.ResponseWriter, id string) {
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(name string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
	}
	send("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": id, "type": "message", "role": "assistant", "model": "claude-haiku-4-5-20251001", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 10, "output_tokens": 1}}})
	send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "remembered"}})
	send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 1}})
	send("message_stop", map[string]any{"type": "message_stop"})
}
