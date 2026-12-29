package claudecode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUserFrameSendsTextWithAnAtAsWritten(t *testing.T) {
	text := func(texts ...string) []map[string]any {
		var blocks []map[string]any
		for _, text := range texts {
			blocks = append(blocks, map[string]any{"type": "text", "text": text})
		}
		return blocks
	}
	for _, c := range []struct {
		name    string
		content any
		marked  bool
	}{
		{"no at", "see notes.txt & <b>", false},
		{"the character spelled out as a code", `see \u0040notes.txt`, false},
		{"plain string", "see @notes.txt", true},
		{"first block", text("see @notes.txt", "closing words"), true},
		{"last block", text("typed words", "<hook-context>\nsee @notes.txt</hook-context>"), true},
		{"quoted path", `see @"with space.txt"`, true},
		{"line range after other text", "\u770b\u3002@notes.txt#L1-5", true},
	} {
		for _, fromPerson := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/from a person=%t", c.name, fromPerson), func(t *testing.T) {
				data, err := userFrame("session", UserMessage{UUID: "id", Content: c.content}, fromPerson)
				require.NoError(t, err)
				var frame struct {
					ClientComposed bool              `json:"client_composed"`
					Origin         map[string]string `json:"origin"`
					Message        struct {
						Content any `json:"content"`
					} `json:"message"`
				}
				require.NoError(t, json.Unmarshal(data, &frame))
				require.Equal(t, c.marked, frame.ClientComposed)
				if c.marked && fromPerson {
					require.Equal(t, map[string]string{"kind": "human"}, frame.Origin)
				} else {
					require.Nil(t, frame.Origin)
				}
				want, err := json.Marshal(c.content)
				require.NoError(t, err)
				got, err := json.Marshal(frame.Message.Content)
				require.NoError(t, err)
				require.JSONEq(t, string(want), string(got))
			})
		}
	}
}

// nativeRequests records what a synthetic model receives; its first reply calls tool, if any.
type nativeRequests struct {
	mu     sync.Mutex
	bodies []string
	tool   string
}

func (n *nativeRequests) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/messages" {
		_, _ = io.WriteString(w, `{"input_tokens":10}`)
		return
	}
	body, _ := io.ReadAll(r.Body)
	n.mu.Lock()
	n.bodies = append(n.bodies, string(body))
	count := len(n.bodies)
	n.mu.Unlock()
	if n.tool == "" || count > 1 {
		nativeHistoryReply(w, fmt.Sprintf("msg_%d", count))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"` + n.tool + `","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":1}}`,
		`{"type":"message_stop"}`,
	} {
		var head struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(event), &head)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", head.Type, event)
	}
}

// roleOf is the role of the message in the last request that holds text.
func (n *nativeRequests) roleOf(t *testing.T, text string) string {
	t.Helper()
	n.mu.Lock()
	defer n.mu.Unlock()
	var request struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(n.bodies[len(n.bodies)-1]), &request))
	for _, message := range request.Messages {
		if strings.Contains(string(message.Content), text) {
			return message.Role
		}
	}
	return ""
}

func TestNativeClaudeAddsNoReferencedFile(t *testing.T) {
	const inside, outside = "workspace-file-contents", "outside-file-contents"
	for _, scenario := range []string{"turn", "streamed at a batch", "streamed into a prompt of its own", "helper"} {
		t.Run(scenario, func(t *testing.T) {
			requests := &nativeRequests{}
			model := httptest.NewServer(requests)
			defer model.Close()
			cfg := nativeProtocolConfig(t, model.URL)
			require.NoError(t, os.WriteFile(filepath.Join(cfg.Workspace, "notes.txt"), []byte(inside), 0600))
			other := filepath.Join(t.TempDir(), "other.txt")
			require.NoError(t, os.WriteFile(other, []byte(outside), 0600))
			text := "reference-marker: compare @notes.txt with @" + other + " please"
			blocks := func(text string) []map[string]any { return []map[string]any{{"type": "text", "text": text}} }
			plain := UserMessage{UUID: uuid.NewString(), Content: blocks("plain-marker: go on")}
			direction := UserMessage{UUID: uuid.NewString(), Content: blocks(text)}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			echoed := map[string]bool{}
			emit := func(event Event) error {
				if event.Type == "user" && event.IsReplay {
					echoed[event.UUID] = true
				}
				return nil
			}
			want := 1
			switch scenario {
			case "turn":
				require.NoError(t, runCLI(ctx, cfg, append(blocks("typed words"), blocks(text)...), emit))
			case "helper":
				require.NoError(t, runCompletion(ctx, cfg, text, emit))
			case "streamed at a batch":
				want = 2
				requests.tool = ToolPrefix + "Echo"
				cfg.MCPTools = []Tool{{Name: "Echo", Description: "Echo", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}, Execute: func(context.Context, ToolRequest) (ToolResult, error) {
					return ToolResult{Text: "echoed"}, nil
				}}}
				cfg.Authorize = func(_ context.Context, request ToolRequest) (Decision, error) {
					return Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
				}
				cfg.Boundary = func(ctx context.Context, request BoundaryRequest) (Decision, error) {
					if request.Event == "PostToolBatch" {
						assert.NoError(t, request.Send(ctx, []UserMessage{plain, direction}))
					}
					return Decision{}, nil
				}
				require.NoError(t, runCLI(ctx, cfg, "use the tool", emit))
				require.True(t, echoed[plain.UUID] && echoed[direction.UUID], "Claude Code did not echo the messages it was handed")
				if requests.roleOf(t, "plain-marker") == "user" {
					require.Equal(t, "user", requests.roleOf(t, "reference-marker"), "a person's words arrived as a system note")
				}
			case "streamed into a prompt of its own":
				want = 2
				first, err := userFrame(cfg.SessionID, UserMessage{Content: "say hello"}, false)
				require.NoError(t, err)
				live, stdin := newLiveInput(cfg.SessionID, append(first, '\n'))
				defer live.close()
				args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--replay-user-messages", "--setting-sources", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`, "--tools", "", "--disable-slash-commands", "--no-session-persistence", "--model", cfg.Model}
				results, sent := 0, make(chan error, 1)
				// Without live, streamCLI leaves Claude Code running after the first result, where piko would end it.
				require.NoError(t, streamCLI(ctx, cfg, args, stdin, nil, func(event Event) error {
					switch event.Type {
					case "control_response":
						live.acknowledge(event.Response.RequestID)
					case "result":
						if results++; results == 1 {
							go func() { sent <- live.Send(ctx, []UserMessage{direction}) }()
						} else {
							live.close()
						}
					}
					return emit(event)
				}))
				require.NoError(t, <-sent)
				require.True(t, echoed[direction.UUID], "Claude Code did not echo the message it was handed")
			}
			requests.mu.Lock()
			bodies := requests.bodies
			requests.mu.Unlock()
			require.Len(t, bodies, want)
			require.Contains(t, bodies[want-1], "reference-marker: compare @notes.txt with @")
			for _, body := range bodies {
				require.NotContains(t, body, inside, "Claude Code added a file from the workspace")
				require.NotContains(t, body, outside, "Claude Code added a file from outside the workspace")
			}
		})
	}
}
