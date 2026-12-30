package piko

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// steerImage uploads the test PNG to the session as the TUI and web composers do and steers it into the running turn.
func steerImage(t *testing.T, runner *ClientRunner) {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(claudeTestPNG)
	require.NoError(t, err)
	path, err := runner.SaveImageAttachment(1, data, "image/png")
	require.NoError(t, err)
	_, delivered, err := runner.Steer(t.Context(), "look at [Image #1]", nil, []tui.ImageAttachment{{Placeholder: "[Image #1]", Path: path, Mime: "image/png"}})
	require.NoError(t, err)
	require.True(t, delivered)
}

func requireSteeredImageSaved(t *testing.T, id string) {
	t.Helper()
	_, messages, _, err := LoadSession(id)
	require.NoError(t, err)
	for _, message := range slices.Backward(messages) {
		if message.Role == "user" {
			require.True(t, messagesHaveImages([]ChatMessageAlias{message}), "the steered message lost its image")
			return
		}
	}
	t.Fatal("no user message was saved")
}

// A model known to refuse images gets them as a turn of their own, which rolls them back, not in its history.
func TestSteeringLeavesImagesAModelRefusesForATurn(t *testing.T) {
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient("http://127.0.0.1:1"), Model: "glm-5", DisableTools: true})
	agent.SetModelCatalog([]parallelworks.ModelEntry{{ID: "glm-5", SupportsVision: new(false)}})
	agent.turnMu.Lock()
	agent.turnDone = make(chan struct{})
	agent.turnMu.Unlock()
	t.Cleanup(func() { close(agent.turnDone) })

	image := modelimage.Attachment{Placeholder: "[Image #1]", Mime: "image/png", Data: []byte("fakepng")}
	_, delivered := agent.steer(userNote{text: "look at [Image #1]", images: []modelimage.Attachment{image}})
	require.False(t, delivered)
	require.False(t, agent.hasPendingNotes())
	_, delivered = agent.steer(userNote{text: "look again"})
	require.True(t, delivered)
}

func TestSteeredImagesReachTheModel(t *testing.T) {
	t.Run("native", func(t *testing.T) {
		held := make(chan struct{})
		var mu sync.Mutex
		var bodies []string
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			mu.Lock()
			bodies = append(bodies, string(body))
			first := len(bodies) == 1
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			if first {
				<-held
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"seen\"}}]}\n\ndata: [DONE]\n\n")
		}))
		t.Cleanup(model.Close)
		// Registered after Close so it runs first: a failure before the release would leave Close waiting on the held request.
		release := sync.OnceFunc(func() { close(held) })
		t.Cleanup(release)
		rig := newClientTestRigWithModel(t, model.URL)
		ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "me:test/model"}, false, false)
		require.NoError(t, err)
		suppressAutoName(ls.agent)
		runner := rig.runner(t, ls.id)
		events := runner.RunTurnStreaming(t.Context(), "start the work", nil)
		testwait.For(t, "the first model call", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(bodies) == 1
		})
		steerImage(t, runner)
		release()
		_, done := drainTurn(t, events)
		require.NotNil(t, done)
		mu.Lock()
		require.Len(t, bodies, 2)
		require.Contains(t, bodies[1], claudeTestPNG)
		mu.Unlock()
		requireSteeredImageSaved(t, ls.id)
	})

	t.Run("claude", func(t *testing.T) {
		rig := newClientTestRig(t)
		installClaudeTestBinary(t)
		logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
		t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
		streamedPath := filepath.Join(t.TempDir(), "streamed.jsonl")
		t.Setenv("PW_CLAUDE_STREAMED_LOG", streamedPath)
		t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Slow","input":{}}]`)
		t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "once"))
		ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
		require.NoError(t, err)
		slow := slowTool{started: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(slow.release) })
		t.Cleanup(release)
		ls.agent.currentTools().register(slow)
		runner := rig.runner(t, ls.id)
		events := runner.RunTurnStreaming(t.Context(), "start the work", nil)
		select {
		case <-slow.started:
		case <-time.After(10 * time.Second):
			t.Fatal("the PW tool did not start")
		}
		steerImage(t, runner)
		release()
		_, done := drainTurn(t, events)
		require.NotNil(t, done)
		require.Len(t, readClaudeExchangeLog(t, logPath), 1)
		streamed, err := os.ReadFile(streamedPath)
		require.NoError(t, err)
		require.Contains(t, string(streamed), claudeTestPNG)
		requireSteeredImageSaved(t, ls.id)
	})
}

// A message to an idle subagent starts its turn, and the images it names go with it.
func TestSubagentMessageImagesReachTheModel(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"seen\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(model.Close)
	rig := newClientTestRigWithModel(t, model.URL)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "me:test/model"}, false, false)
	require.NoError(t, err)
	suppressAutoName(ls.agent)
	child := ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", model: "me:test/model", workspace: rig.ws, mode: ls.agent.engine.Mode()})
	require.True(t, ls.agent.registerSubagent(t.Context(), "task-1", child, func() {}, ls.agent.currentSubagentEpoch()))
	runner := rig.runner(t, ls.id)
	data, err := base64.StdEncoding.DecodeString(claudeTestPNG)
	require.NoError(t, err)
	path, err := runner.SaveImageAttachment(1, data, "image/png")
	require.NoError(t, err)
	events := runner.Subagent("task-1").RunTurnStreaming(t.Context(), "look at [Image #1]", nil, tui.ImageAttachment{Placeholder: "[Image #1]", Path: path, Mime: "image/png"})
	_, done := drainTurn(t, events)
	require.NotNil(t, done)
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, bodies)
	require.Contains(t, bodies[len(bodies)-1], claudeTestPNG)
}
