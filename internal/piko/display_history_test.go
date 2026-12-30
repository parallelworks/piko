package piko

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func rejectedDisplayTurn(t *testing.T, a *Agent) (string, string) {
	t.Helper()
	a.maxRetries = 1
	t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "You've hit your limit")
	pasteText := "failed-turn-only pasted text\nsecond pasted line\n"
	saved, err := a.SaveTextAttachment(pasteText)
	require.NoError(t, err)
	typed := "inspect " + saved.Placeholder + " and [Image #1] before doing anything"
	pastes, err := a.sessionPastes([]serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id}}, typed, false)
	require.NoError(t, err)
	resolved, err := a.resolvePastes(pastes)
	require.NoError(t, err)
	expanded, records := a.expandTurnPastes(typed, resolved)
	image, err := base64.StdEncoding.DecodeString(claudeTestPNG)
	require.NoError(t, err)
	var closing []AgentStreamEvent
	for event := range a.runTurnStreaming(t.Context(), expanded, records, []modelimage.Attachment{{Placeholder: "[Image #1]", Mime: "image/png", Data: image}}) {
		if event, ok := event.(AgentStreamEvent); ok && (event.Type == "error" || event.Type == "done") {
			closing = append(closing, event)
		}
	}
	a.WaitForTurn()
	require.Len(t, closing, 1)
	require.Equal(t, "error", closing[0].Type)
	require.Contains(t, closing[0].Content, "You've hit your limit")
	require.False(t, closing[0].Interrupted)
	require.True(t, a.promptDropped)
	return typed, pasteText
}

func displayHistoryServers(a *Agent) map[string]*appServer {
	return map[string]*appServer{
		"saved":  {},
		"hosted": {sessions: map[string]*liveSession{a.SessionId(): {id: a.SessionId(), agent: a, approvals: map[string]*pendingApproval{}}}},
	}
}

func requireDisplayHistoryRefetch(t *testing.T, a *Agent, expected []serverapi.HistoryItem) {
	t.Helper()
	for name, server := range displayHistoryServers(a) {
		detail, err := server.sessionDetail(a.SessionId())
		require.NoError(t, err, name)
		require.Equal(t, expected, detail.History, name)
	}
}

func TestDisplayHistoryClaudeRejectedTurnSurvivesModelSwitchAndResume(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	typed, pasteText := rejectedDisplayTurn(t, a)
	expected := a.ConversationHistory()
	require.Len(t, expected, 2)
	require.Equal(t, "user", expected[0].Kind)
	require.Equal(t, typed, expected[0].Text)
	require.Len(t, expected[0].Pastes, 1)
	require.True(t, expected[0].Pastes[0].Inline)
	require.Equal(t, pasteText, expected[0].Pastes[0].Text)
	require.Len(t, expected[0].Images, 1)
	require.Equal(t, "image/png", expected[0].Images[0].Mime)
	require.NotEmpty(t, expected[0].Images[0].Data)
	require.Equal(t, "error", expected[1].Kind)
	require.Contains(t, expected[1].Text, "You've hit your limit")
	require.Empty(t, a.snapshotMessages())
	requireDisplayHistoryRefetch(t, a, expected)

	a.SetModel("o:p/platform")
	require.Equal(t, expected, a.ConversationHistory())
	requireDisplayHistoryRefetch(t, a, expected)

	header, messages, activations, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Empty(t, messages, "the failed prompt must never enter resumed provider context")
	resumed := NewAgent(AgentConfig{Client: a.currentClient(), Model: header.Model, Workspace: a.workspace, SessionId: a.SessionId()})
	suppressAutoName(resumed)
	t.Cleanup(func() { resumed.Close(t.Context()) })
	resumed.SetMessages(messages, activations)
	resumed.SeedSessionHeader(header)
	require.Empty(t, resumed.snapshotMessages())
	require.Equal(t, expected, resumed.ConversationHistory())
	requireDisplayHistoryRefetch(t, resumed, expected)

	t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "")
	inputLog := filepath.Join(t.TempDir(), "corrected-input.json")
	t.Setenv("PW_CLAUDE_INPUT_LOG", inputLog)
	resumed.SetModel("claude-code/sonnet")
	_, err = resumed.RunTurn(t.Context(), "a corrected request with no attachments")
	require.NoError(t, err)
	input, err := os.ReadFile(inputLog)
	require.NoError(t, err)
	require.Contains(t, string(input), "a corrected request with no attachments")
	transcript, err := os.ReadFile(headerCopy(resumed).ClaudeTranscriptPath)
	require.NoError(t, err)
	for _, forbidden := range []string{typed, "failed-turn-only", claudeTestPNG, "You've hit your limit"} {
		require.NotContains(t, string(input), forbidden)
		require.NotContains(t, string(transcript), forbidden)
	}
	provider, err := json.Marshal(resumed.snapshotMessages())
	require.NoError(t, err)
	for _, forbidden := range []string{"failed-turn-only", claudeTestPNG, "You've hit your limit", displayKindProperty} {
		require.NotContains(t, string(provider), forbidden)
	}
	requireDisplayHistoryRefetch(t, resumed, resumed.ConversationHistory())
}

func TestDisplayHistoryShowsARejectedSkillTurnAsTyped(t *testing.T) {
	for _, kind := range []string{"inline", "forked", "mcp-prompt"} {
		for _, refusal := range []string{"claude-code-disabled", "usage-limit"} {
			t.Run(kind+"/"+refusal, func(t *testing.T) {
				a, _ := claudeCompletionAgent(t)
				if refusal == "claude-code-disabled" {
					a.clientMu.Lock()
					a.client = orgSettingsServer(t, http.StatusOK, `{"settings":{"disableClaudeCode":true}}`)
					a.clientMu.Unlock()
				} else {
					a.maxRetries = 1
					t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "You've hit your limit")
				}
				ctx, typed, prompt := t.Context(), "/code-review xhigh pr107 --fix", ""
				if kind == "mcp-prompt" {
					typed, prompt = "/mcp__catalog__review auth", "review auth"
					ctx = withTurnLabel(ctx, turnLabel{text: typed, typed: true})
				} else {
					// An agent type that doesn't exist keeps the fork from starting a subagent; its turn still runs.
					skill := skilldef.Skill{Name: "code-review", UserInvocable: true, Description: "d", Body: "Review $ARGUMENTS.", Fork: kind == "forked", Agent: "missing", Source: skilldef.SourceUser, Dir: skilldef.CanonicalDir(t.TempDir())}
					a.replaceSkillState(map[string]skilldef.Skill{skill.Name: skill}, nil, nil, a.workspace)
					var ok bool
					prompt, ok = a.ResolveSkill(t.Context(), skill.Name, "xhigh pr107 --fix")
					require.True(t, ok)
				}
				for range a.runTurnStreaming(ctx, prompt, nil, nil) {
				}
				a.WaitForTurn()
				require.True(t, a.promptDropped)
				history := a.ConversationHistory()
				require.Equal(t, []string{typed}, userTexts(history))
				requireDisplayHistoryRefetch(t, a, history)
			})
		}
	}
}

// submitWatched submits text as a turn and waits for its user_message.
func submitWatched(t *testing.T, ls *liveSession, text string) (serverapi.StreamEvent, func(kind string) serverapi.StreamEvent) {
	t.Helper()
	events, _, unwatch := ls.watch(0, false)
	t.Cleanup(unwatch)
	turnId := newTurnId()
	await := func(kind string) serverapi.StreamEvent {
		t.Helper()
		var event serverapi.StreamEvent
		testwait.For(t, "the turn's "+kind+" event", func() bool {
			for {
				select {
				case ev := <-events:
					if ev.Type == kind && ev.TurnId == turnId {
						event = ev
						return true
					}
				default:
					return false
				}
			}
		})
		return event
	}
	_, err := ls.submit(turnPrompt{text: text, turnId: turnId})
	require.NoError(t, err)
	return await(serverapi.EventUserMessage), await
}

// A page opened after the feed announced a turn's prompt resumes the feed past
// that event, so its history must carry the prompt Claude has yet to read, and
// carry it once after.
func TestDisplayHistoryServesTheAnnouncedPromptUntilClaudeReadsIt(t *testing.T) {
	for _, read := range []bool{false, true} {
		t.Run(map[bool]string{false: "unread", true: "read"}[read], func(t *testing.T) {
			installClaudeTestBinary(t)
			rig := newClientTestRig(t)
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
			require.NoError(t, err)
			suppressAutoName(ls.agent)
			t.Setenv("PW_CLAUDE_INPUT_PARTIAL", "1")
			started := filepath.Join(t.TempDir(), "started")
			if !read {
				t.Setenv("PW_CLAUDE_PARTIAL_STARTED", started)
			}
			announced, await := submitWatched(t, ls, "thats merged.")
			if read {
				await(serverapi.EventPromptRead)
			} else {
				testwait.For(t, "Claude to start its reply", func() bool { _, err := os.Stat(started); return err == nil })
			}
			conn := newDaemonConn(rig.dial)
			detail, err := conn.sessionDetail(t.Context(), ls.id)
			require.NoError(t, err)
			require.GreaterOrEqual(t, detail.LastSeq, announced.Seq)
			users := userItems(detail.History)
			require.Len(t, users, 1)
			require.Equal(t, "thats merged.", users[0].Text)
			if read {
				require.Empty(t, users[0].TurnId, "only the transient prompt carries its live turn ID")
			} else {
				require.Equal(t, announced.TurnId, users[0].TurnId)
			}
			require.Equal(t, []string{echoedMessageId(t, ls)}, userMessageIds(detail.History))
			require.Equal(t, userMessageIds(detail.History), userReplyIds(detail.History), "the announced prompt opens its own reply")

			ls.interrupt()
			ended := await("error")
			require.True(t, ended.Interrupted)
			detail, err = conn.sessionDetail(t.Context(), ls.id)
			require.NoError(t, err)
			require.GreaterOrEqual(t, detail.LastSeq, ended.Seq)
			require.Empty(t, detail.TurnId)
			if read {
				require.Equal(t, []string{"thats merged."}, userTexts(detail.History))
				require.Equal(t, []string{echoedMessageId(t, ls)}, userMessageIds(detail.History))
			} else {
				require.Empty(t, userTexts(detail.History), "a prompt stopped before Claude read it is not kept")
			}
		})
	}
}

// The native loop stages the prompt in the conversation before the model call,
// so the history carries it from there and never twice.
func TestDisplayHistoryServesAStagedPromptOnce(t *testing.T) {
	release := make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	var requests atomic.Int32
	_, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
		if requests.Add(1) == 1 {
			select {
			case <-release:
			case <-request.Context.Done():
			}
		}
		return workflowReply{Text: "the answer"}
	})
	t.Cleanup(open)
	announced, _ := submitWatched(t, ls, "thats merged.")
	testwait.For(t, "the model request", func() bool { return requests.Load() > 0 })
	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	require.GreaterOrEqual(t, detail.LastSeq, announced.Seq)
	require.Equal(t, []string{"thats merged."}, userTexts(detail.History))
	require.Equal(t, []string{echoedMessageId(t, ls)}, userMessageIds(detail.History))

	open()
	awaitTurnsSettled(t, ls)
	detail, err = ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	require.Equal(t, []string{"thats merged."}, userTexts(detail.History))
	require.Equal(t, []string{echoedMessageId(t, ls)}, userMessageIds(detail.History))
}

// An image sent without words is the turn's message, which watchers see named as the history names it.
func TestAnImageSentAloneIsTheTurnsMessage(t *testing.T) {
	_, ls := workflowRig(t, "native", func(workflowRequest) workflowReply { return workflowReply{Text: "a cat"} })
	image := modelimage.Attachment{Placeholder: "[Image #1]", Mime: "image/png", Data: []byte("fakepng")}
	if _, err := ls.submit(turnPrompt{images: []modelimage.Attachment{image}}); err != nil {
		t.Fatal(err)
	}
	awaitTurnsSettled(t, ls)

	ls.mu.Lock()
	var opened []string
	for _, ev := range ls.events {
		if ev.Type == serverapi.EventUserMessage || ev.Type == serverapi.EventTurnStart {
			opened = append(opened, ev.Type)
		}
	}
	ls.mu.Unlock()
	require.Equal(t, []string{serverapi.EventUserMessage}, opened)
	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	require.Equal(t, []string{echoedMessageId(t, ls)}, userMessageIds(detail.History))
}

// echoedMessageId is what the turn's user_message named its prompt.
func echoedMessageId(t *testing.T, ls *liveSession) string {
	t.Helper()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for _, ev := range ls.events {
		if ev.Type == serverapi.EventUserMessage {
			require.NotEmpty(t, ev.MessageId)
			return ev.MessageId
		}
	}
	t.Fatal("the turn echoed no user_message")
	return ""
}

func userReplyIds(items []serverapi.HistoryItem) []string {
	var ids []string
	for _, item := range items {
		if item.Kind == "user" {
			ids = append(ids, item.ReplyId)
		}
	}
	return ids
}

func userMessageIds(items []serverapi.HistoryItem) []string {
	var ids []string
	for _, item := range items {
		if item.Kind == "user" {
			ids = append(ids, item.MessageId)
		}
	}
	return ids
}

// A prompt the turn kept out of the conversation reads back named as its user_message named it.
func TestDisplayHistoryNamesADroppedPromptAsItsEcho(t *testing.T) {
	ctx := withPromptMessageId(t.Context(), "msg_typed")
	a := &Agent{}
	a.recordDroppedPrompt(ctx, "typed", "", nil, nil)
	require.Equal(t, []string{"msg_typed"}, userMessageIds(messagesToHistory(a.snapshotTranscript(), nil)))

	child := &Agent{parentRoot: a}
	child.recordDroppedPrompt(ctx, "the main session's task", "", nil, nil)
	require.Equal(t, []string{""}, userMessageIds(messagesToHistory(child.snapshotTranscript(), nil)), "the main session's prompt names no message of a child's")
}

func TestDisplayHistoryRejectedTurnStaysBeforeLaterMessages(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	typed, _ := rejectedDisplayTurn(t, a)
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "a later accepted prompt"})
	a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "the later answer"})
	history := a.ConversationHistory()
	require.Len(t, history, 4)
	require.Equal(t, "user", history[0].Kind)
	require.Equal(t, typed, history[0].Text)
	require.Equal(t, "error", history[1].Kind)
	require.Equal(t, "a later accepted prompt", history[2].Text)
	require.Equal(t, "the later answer", history[3].Text)
	require.Len(t, a.snapshotMessages(), 2)
	requireDisplayHistoryRefetch(t, a, history)
}

func TestDisplayHistoryCompactionKeepsRejectedTurnOutOfProviderContext(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	typed, pasteText := rejectedDisplayTurn(t, a)
	kept := []parallelworks.ChatMessage{
		{Role: "user", Content: "a kept prompt"},
		{Role: "assistant", Content: "a kept answer"},
	}
	for _, message := range kept {
		a.appendMessage(message)
	}
	compacted := append([]parallelworks.ChatMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: compactSummaryMarker + "\n\nsummary"},
	}, kept...)
	PersistCompaction(a.SessionId(), compacted, SessionCompaction{Summary: "summary", OriginalCount: 3}, nil)
	header, messages, activations, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Len(t, messages, 3)
	a.SetMessages(messages, activations)
	a.SeedSessionHeader(header)
	for name, server := range displayHistoryServers(a) {
		detail, err := server.sessionDetail(a.SessionId())
		require.NoError(t, err, name)
		require.Len(t, detail.History, 5, name)
		require.Equal(t, "user", detail.History[0].Kind, name)
		require.Equal(t, typed, detail.History[0].Text, name)
		require.Equal(t, pasteText, detail.History[0].Pastes[0].Text, name)
		require.Equal(t, "error", detail.History[1].Kind, name)
		require.Contains(t, detail.History[1].Text, "You've hit your limit", name)
		require.Equal(t, "a kept prompt", detail.History[2].Text, name)
		require.Equal(t, "a kept answer", detail.History[3].Text, name)
		require.Equal(t, "compaction", detail.History[4].Kind, name)
	}
	provider, err := json.Marshal(a.snapshotMessages())
	require.NoError(t, err)
	require.NotContains(t, string(provider), "failed-turn-only")
	require.NotContains(t, string(provider), claudeTestPNG)
	require.NotContains(t, string(provider), "You've hit your limit")
}

func TestDisplayHistoryClaudeErrorAfterOutputDoesNotDuplicatePrompt(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.maxRetries = 1
	t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "terminal failure after an answer")
	t.Setenv("PW_CLAUDE_STREAM_ONCE", filepath.Join(t.TempDir(), "output-once"))
	t.Setenv("PW_CLAUDE_STREAM_EVENTS", `[{"type":"stream_event","event":{"type":"message_start","message":{"id":"partial-answer"}}},{"type":"assistant","message":{"id":"partial-answer","content":[{"type":"text","text":"some completed output"}]}}]`)
	var errors int
	for event := range a.RunTurnStreaming(t.Context(), "an accepted prompt") {
		if event, ok := event.(AgentStreamEvent); ok && event.Type == "error" {
			errors++
			require.Contains(t, event.Content, "terminal failure after an answer")
		}
	}
	a.WaitForTurn()
	require.Equal(t, 1, errors)
	require.False(t, a.promptDropped)
	history := a.ConversationHistory()
	require.Len(t, history, 3)
	require.Equal(t, "user", history[0].Kind)
	require.Equal(t, "an accepted prompt", history[0].Text)
	require.Equal(t, "assistant", history[1].Kind)
	require.Equal(t, "some completed output", history[1].Text)
	require.Equal(t, "error", history[2].Kind)
	require.Contains(t, history[2].Text, "terminal failure after an answer")
	require.Len(t, a.snapshotMessages(), 2)
	requireDisplayHistoryRefetch(t, a, history)
}

func TestDisplayHistoryRejectedOnlyForkKeepsAttachmentsOutOfProviderContext(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, pasteText := rejectedDisplayTurn(t, a)
	expected := a.ConversationHistory()
	forked, err := forkSavedSession(a.SessionId(), "")
	require.NoError(t, err)
	header, messages, activations, err := LoadSession(forked.Id)
	require.NoError(t, err)
	require.Empty(t, messages)
	fork := NewAgent(AgentConfig{Client: a.currentClient(), Model: header.Model, Workspace: a.workspace, SessionId: forked.Id})
	suppressAutoName(fork)
	t.Cleanup(func() { fork.Close(t.Context()) })
	fork.SetMessages(messages, activations)
	fork.SeedSessionHeader(header)
	require.NoError(t, deleteSession(a.SessionId()))
	require.Empty(t, fork.snapshotMessages())
	require.Equal(t, expected, fork.ConversationHistory())
	requireDisplayHistoryRefetch(t, fork, expected)
	pastePath, err := appdirs.CachePath("code-pastes", forked.Id, "paste-1.txt")
	require.NoError(t, err)
	paste, err := os.ReadFile(pastePath)
	require.NoError(t, err)
	require.Equal(t, pasteText, string(paste))
	for name, server := range displayHistoryServers(fork) {
		image, mime, err := server.sessionImage(forked.Id, expected[0].Images[0].Ref)
		require.NoError(t, err, name)
		require.Equal(t, "image/png", mime, name)
		require.Equal(t, claudeTestPNG, base64.StdEncoding.EncodeToString(image), name)
	}
}

func TestDisplayHistoryRewindRetainsEarlierErrorsAndDropsLaterErrors(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, err := a.RunTurn(t.Context(), "accepted before the error")
	require.NoError(t, err)
	rejectedDisplayTurn(t, a)
	beforeLaterTurn := a.ConversationHistory()
	require.Len(t, beforeLaterTurn, 4)
	t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "")
	_, err = a.RunTurn(t.Context(), "accepted after the error")
	require.NoError(t, err)
	require.Len(t, a.ConversationHistory(), 6)

	_, err = a.Rewind(t.Context(), checkpointFor(t, a, "accepted after the error"), serverapi.RewindConversation)
	require.NoError(t, err)
	require.Equal(t, beforeLaterTurn, a.ConversationHistory())
	requireDisplayHistoryRefetch(t, a, beforeLaterTurn)
	_, messages, _, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Len(t, messages, 2)

	_, err = a.Rewind(t.Context(), checkpointFor(t, a, "accepted before the error"), serverapi.RewindConversation)
	require.NoError(t, err)
	require.Empty(t, a.ConversationHistory())
	requireDisplayHistoryRefetch(t, a, []serverapi.HistoryItem{})
	_, messages, _, err = LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Empty(t, messages)
}

func TestDisplayHistoryCompactedRewindDropsProviderTurnsWithTrailingErrors(t *testing.T) {
	for _, tc := range []struct {
		name           string
		rejectedBefore bool
		rejectedAfter  bool
	}{
		{name: "accepted prompt error"},
		{name: "rejected prompt error", rejectedAfter: true},
		{name: "earlier rejected turn survives", rejectedBefore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			_, err := a.RunTurn(t.Context(), "earlier accepted prompt")
			require.NoError(t, err)
			if tc.rejectedBefore {
				rejectedDisplayTurn(t, a)
				t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "")
			}
			expected := a.ConversationHistory()
			_, err = a.RunTurn(t.Context(), "kept accepted prompt")
			require.NoError(t, err)
			if tc.rejectedAfter {
				rejectedDisplayTurn(t, a)
			} else {
				a.recordTurnError(t.Context(), "kept accepted prompt", "", nil, nil, errors.New("failure after output"))
			}
			provider := a.snapshotMessages()
			compacted := append([]parallelworks.ChatMessage{{Role: "user", Content: compactSummaryMarker + "\n\nsummary"}}, provider[len(provider)-2:]...)
			PersistCompaction(a.SessionId(), compacted, SessionCompaction{Summary: "summary", OriginalCount: len(provider)}, nil)
			header, messages, activations, err := LoadSession(a.SessionId())
			require.NoError(t, err)
			a.SetMessages(messages, activations)
			a.SeedSessionHeader(header)

			_, err = a.Rewind(t.Context(), checkpointFor(t, a, "kept accepted prompt"), serverapi.RewindConversation)
			require.NoError(t, err)
			expected = append(expected, serverapi.HistoryItem{Kind: "compaction", Text: "summary", ReplyId: expected[len(expected)-1].ReplyId})
			requireDisplayHistoryRefetch(t, a, expected)
			_, messages, _, err = LoadSession(a.SessionId())
			require.NoError(t, err)
			require.Len(t, messages, 1)
			require.True(t, isCompactSummaryMessage(messages[0]))
		})
	}
}

func TestDisplayHistoryCompactedRewindKeepsNewRejectedTurnOnce(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, err := a.RunTurn(t.Context(), "accepted before compaction")
	require.NoError(t, err)
	expected := a.ConversationHistory()
	provider := a.snapshotMessages()
	compacted := append([]parallelworks.ChatMessage{{Role: "user", Content: compactSummaryMarker + "\n\nsummary"}}, dropLeadingSystem(provider)...)
	PersistCompaction(a.SessionId(), compacted, SessionCompaction{Summary: "summary", OriginalCount: len(provider)}, nil)
	header, messages, activations, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	a.SetMessages(messages, activations)
	a.SeedSessionHeader(header)
	rejectedDisplayTurn(t, a)
	rejected := a.ConversationHistory()[len(expected):]
	expected = append(expected, serverapi.HistoryItem{Kind: "compaction", Text: "summary", ReplyId: expected[len(expected)-1].ReplyId})
	expected = append(expected, rejected...)
	t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "")
	_, err = a.RunTurn(t.Context(), "accepted after rejected turn")
	require.NoError(t, err)
	_, err = a.Rewind(t.Context(), checkpointFor(t, a, "accepted after rejected turn"), serverapi.RewindConversation)
	require.NoError(t, err)
	requireDisplayHistoryRefetch(t, a, expected)
	_, messages, _, err = LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Len(t, messages, len(dropLeadingSystem(provider))+1)
	for _, message := range messages {
		require.Empty(t, messageDisplayKind(message))
		require.NotContains(t, chatcontent.Text(message.Content), "You've hit your limit")
	}
}

func TestDisplayHistoryRejectedOnlyRewindKeepsProviderContextEmpty(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	rejectedDisplayTurn(t, a)
	expected := a.ConversationHistory()
	t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "")
	_, err := a.RunTurn(t.Context(), "accepted after rejection")
	require.NoError(t, err)
	_, err = a.Rewind(t.Context(), checkpointFor(t, a, "accepted after rejection"), serverapi.RewindConversation)
	require.NoError(t, err)
	require.Equal(t, expected, a.ConversationHistory())
	requireDisplayHistoryRefetch(t, a, expected)
	_, messages, _, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Empty(t, messages)
	require.Empty(t, dropLeadingSystem(a.snapshotMessages()))
}

func TestDisplayHistoryRecapFollowsTranscriptTail(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		t.Run(map[bool]string{false: "accepted prompt error", true: "rejected only"}[rejected], func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			if rejected {
				rejectedDisplayTurn(t, a)
			} else {
				_, err := a.RunTurn(t.Context(), "accepted prompt")
				require.NoError(t, err)
				a.recordTurnError(t.Context(), "accepted prompt", "", nil, nil, errors.New("failure after output"))
			}
			require.True(t, a.recordTurnEnd(serverapi.TurnEnd{DurationMs: 1_000, EndedAt: time.Unix(1_700_000_000, 0).UTC()}))
			expected := a.ConversationHistory()
			require.Equal(t, "error", expected[len(expected)-2].Kind)
			require.Equal(t, "turn_end", expected[len(expected)-1].Kind)
			replyId, ok := a.recordRecap("a recap after the error", a.SessionId(), len(a.snapshotMessages()))
			require.True(t, ok)
			require.Equal(t, expected[len(expected)-1].ReplyId, replyId, "the recap names the reply its record is in")
			expected = append(expected, serverapi.HistoryItem{Kind: "recap", Text: "a recap after the error", ReplyId: replyId})
			require.Equal(t, expected, a.ConversationHistory())
			requireDisplayHistoryRefetch(t, a, expected)
			_, ok = a.recordRecap("a duplicate recap", a.SessionId(), len(a.snapshotMessages()))
			require.False(t, ok)
			for _, message := range a.snapshotMessages() {
				require.Empty(t, messageRecap(message))
				require.Empty(t, messageDisplayKind(message))
			}
		})
	}
}

func TestDisplayHistoryHibernatedReloadKeepsRejectedTurnsOutOfProviderContext(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.SetSystemPrompt("system")
	rejectedDisplayTurn(t, a)
	expected := a.ConversationHistory()
	a.hibernate()
	require.True(t, a.hibernated)
	require.Len(t, a.messages, 1)
	require.Equal(t, expected, a.ConversationHistory())
	require.True(t, a.hibernated, "viewing history must not wake the provider buffer")

	header, messages, activations, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	writer := NewAgent(AgentConfig{Client: a.currentClient(), Model: header.Model, Workspace: a.workspace, SessionId: a.SessionId()})
	suppressAutoName(writer)
	t.Cleanup(func() { writer.Close(t.Context()) })
	writer.SetMessages(messages, activations)
	writer.SeedSessionHeader(header)
	rejectedDisplayTurn(t, writer)
	expected = writer.ConversationHistory()
	require.Len(t, expected, 4)
	require.Equal(t, expected, a.ConversationHistory(), "the hibernated peek must reload newly persisted errors")
	require.True(t, a.hibernated)
	require.Len(t, a.messages, 1)
	a.wake()
	require.False(t, a.hibernated)
	require.Empty(t, dropLeadingSystem(a.snapshotMessages()))
	require.Equal(t, expected, a.ConversationHistory())
	requireDisplayHistoryRefetch(t, a, expected)
}

// announced is what the session told every window about itself, in its history's order.
func announced(a *Agent) []string {
	var lines []string
	for _, it := range a.ConversationHistory() {
		if it.Kind == "notice" {
			lines = append(lines, it.Text)
		}
	}
	return lines
}

// A pick and its save are said once, where they happened, and never to the model.
func TestDisplayHistoryAnnouncedChangeStaysWhereItHappened(t *testing.T) {
	ls := newSettingsTestSession(t)
	a := ls.agent
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "an earlier prompt"})
	a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "the earlier answer"})
	for _, p := range []serverapi.SessionSettingsPatch{{Model: new("o:p/next")}, {Model: new("o:p/next"), PersistModel: true}} {
		require.NoError(t, ls.applySettings(t.Context(), p, false))
	}
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "a later prompt"})

	history := a.ConversationHistory()
	var kinds, texts []string
	for _, it := range history {
		kinds, texts = append(kinds, it.Kind), append(texts, it.Text)
	}
	require.Equal(t, []string{"user", "assistant", "notice", "user"}, kinds)
	require.Equal(t, []string{"an earlier prompt", "the earlier answer", "Model: o:p/next", "a later prompt"}, texts)
	requireDisplayHistoryRefetch(t, a, history)
	provider, err := json.Marshal(a.snapshotMessages())
	require.NoError(t, err)
	require.NotContains(t, string(provider), "Model: o:p/next")

	ev, ok := emittedEvent(ls, "notice")
	require.True(t, ok, "the windows were not told")
	require.Equal(t, "Model: o:p/next", ev.Content)
	require.True(t, ev.Recorded)
}

// A command whose change the session announced has nothing left to answer.
func TestDisplayHistoryRenameIsAnnounced(t *testing.T) {
	ls := newSettingsTestSession(t)
	out, err := ls.agent.HandleSlashCommand(t.Context(), "rename", "fix the build")
	require.NoError(t, err)
	require.Empty(t, out)
	require.Equal(t, []string{`Session renamed to "fix the build"`}, announced(ls.agent))
}

// A subagent's change comes back to show in its own window, and the main session never files it.
func TestDisplayHistorySubagentChangeIsNotAnnounced(t *testing.T) {
	ls := newSettingsTestSession(t)
	root := ls.agent
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: root.Model(), workspace: root.workspace, mode: permissions.ModeReadOnly})
	out, err := child.HandleSlashCommand(t.Context(), "model", "o:p/child")
	require.NoError(t, err)
	require.Equal(t, "Model changed to: o:p/child", out)
	require.Empty(t, announced(root))
	require.Empty(t, announced(child))
	_, ok := emittedEvent(ls, "notice")
	require.False(t, ok)
}
