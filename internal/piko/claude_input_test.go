package piko

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

const claudeTestPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aWQAAAABJRU5ErkJggg=="

func TestClaudeImageInputAndFileReferences(t *testing.T) {
	for _, scenario := range []string{"attachment", "image only", "file reference"} {
		t.Run(scenario, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			inputLog := filepath.Join(t.TempDir(), "input.json")
			t.Setenv("PW_CLAUDE_INPUT_LOG", inputLog)
			data, err := base64.StdEncoding.DecodeString(claudeTestPNG)
			require.NoError(t, err)
			prompt := "describe [Image #1]"
			images := []modelimage.Attachment{{Placeholder: "[Image #1]", Mime: "image/png", Data: data}}
			switch scenario {
			case "image only":
				prompt = ""
			case "file reference":
				prompt, images = "describe @image.png", nil
				require.NoError(t, os.WriteFile(filepath.Join(a.workspace, "image.png"), data, 0600))
			}
			_, err = a.RunTurn(t.Context(), prompt, images...)
			require.NoError(t, err)
			require.False(t, a.promptDropped)
			wire, err := os.ReadFile(inputLog)
			require.NoError(t, err)
			require.Contains(t, string(wire), claudeTestPNG)
			require.Contains(t, string(wire), `"media_type":"image/png"`)
			require.NotContains(t, string(wire), `"text":""`)
			_, messages, _, err := LoadSession(a.SessionId())
			require.NoError(t, err)
			require.True(t, messagesHaveImages(messages))
			require.NotEmpty(t, messageId(messages[0]))
			blocks, err := claudeHistoryContent(messages[0].Content)
			require.NoError(t, err)
			expected, err := json.Marshal(blocks)
			require.NoError(t, err)
			require.JSONEq(t, string(expected), string(wire))
			a.ResumeLoadedSession(t.Context(), headerCopy(a), messages, nil)
			_, err = a.RunTurn(t.Context(), "what did you see?")
			require.NoError(t, err)
			require.True(t, messagesHaveImages(a.snapshotMessages()))
			a.SetModel("o:p/platform")
			a.SetModel("claude-code/sonnet")
			_, err = a.RunTurn(t.Context(), "continue after switching models")
			require.NoError(t, err)
			transcript, err := os.ReadFile(headerCopy(a).ClaudeTranscriptPath)
			require.NoError(t, err)
			require.Contains(t, string(transcript), claudeTestPNG)
		})
	}
}

func TestClaudeRejectedImageIsNotAcceptedOrResumed(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	t.Setenv("PW_CLAUDE_INPUT_ERROR", "1")
	var read int
	emit := turnEmitter{onPromptRead: func() { read++ }}
	_, err := a.runClaudeTurn(t.Context(), "look at this", nil, emit, []modelimage.Attachment{{Mime: "image/png", Data: []byte("image")}})
	require.ErrorContains(t, err, "image rejected")
	require.True(t, a.promptDropped)
	require.Zero(t, read)
	require.Empty(t, a.snapshotMessages())
	require.Empty(t, headerCopy(a).ClaudeSessionID)
	t.Setenv("PW_CLAUDE_INPUT_ERROR", "")
	_, err = a.runClaudeTurn(t.Context(), "a corrected prompt", nil, emit, nil)
	require.NoError(t, err)
	require.Equal(t, 1, read)
	require.False(t, messagesHaveImages(a.snapshotMessages()))
}

func TestClaudeDaemonUploadedImageUsesTheSharedClientProtocol(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	inputLog := filepath.Join(t.TempDir(), "input.json")
	t.Setenv("PW_CLAUDE_INPUT_LOG", inputLog)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	require.NoError(t, err)
	runner := rig.runner(t, ls.id)
	data, err := base64.StdEncoding.DecodeString(claudeTestPNG)
	require.NoError(t, err)
	path, err := runner.SaveImageAttachment(1, data, "image/png")
	require.NoError(t, err)
	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "", nil, tui.ImageAttachment{Placeholder: "[Image #1]", Path: path, Mime: "image/png"}))
	require.NotNil(t, done)
	wire, err := os.ReadFile(inputLog)
	require.NoError(t, err)
	require.Contains(t, string(wire), claudeTestPNG)
	_, messages, _, err := LoadSession(ls.id)
	require.NoError(t, err)
	require.True(t, messagesHaveImages(messages))
}

func TestClaudeImageCancellationBeforeOutputPreservesHistory(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, err := a.RunTurn(t.Context(), "accepted before the interruption")
	require.NoError(t, err)
	before := a.snapshotMessages()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = a.runClaudeTurn(ctx, "unread image prompt", nil, turnEmitter{onProgress: cancel}, []modelimage.Attachment{{Mime: "image/png", Data: []byte("image")}})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, before, a.snapshotMessages())
	require.True(t, a.promptDropped)
	require.Empty(t, headerCopy(a).ClaudeSessionID)
	_, err = a.RunTurn(t.Context(), "continue safely")
	require.NoError(t, err)
	transcript, err := os.ReadFile(headerCopy(a).ClaudeTranscriptPath)
	require.NoError(t, err)
	require.Contains(t, string(transcript), "accepted before the interruption")
	require.NotContains(t, string(transcript), "unread image prompt")
}

func TestClaudeUnreadPromptIsNotResumedAfterACrash(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, err := a.RunTurn(t.Context(), "accepted earlier")
	require.NoError(t, err)
	t.Setenv("PW_CLAUDE_INPUT_PARTIAL", "1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events := 0
	var saved *Session
	var persisted string
	emit := turnEmitter{onProgress: func() {
		if events++; events == 2 {
			header, messages, _, err := LoadSession(a.SessionId())
			require.NoError(t, err)
			saved, persisted = header, claudeHistoryDigest(messages)
			cancel()
		}
	}}
	_, err = a.runClaudeTurn(ctx, "unread image prompt", nil, emit, []modelimage.Attachment{{Mime: "image/png", Data: []byte("image")}})
	require.ErrorIs(t, err, context.Canceled)
	require.NotEmpty(t, saved.ClaudeSessionID)
	require.NotEqual(t, persisted, saved.ClaudeHistoryDigest)
}

func TestClaudeImageCancellationAfterOutputKeepsThePartialAnswer(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	t.Setenv("PW_CLAUDE_INPUT_PARTIAL", "1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.SetCallbacks(AgentCallbacks{OnContent: func(string) { cancel() }})
	_, err := a.RunTurn(ctx, "describe the image", modelimage.Attachment{Mime: "image/png", Data: []byte("image")})
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, a.promptDropped)
	_, messages, _, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Len(t, messages, 2)
	require.True(t, messagesHaveImages(messages[:1]))
	require.Equal(t, "assistant", messages[1].Role)
	require.Equal(t, "partial answer", messages[1].Content)
	require.Empty(t, headerCopy(a).ClaudeSessionID)
}
