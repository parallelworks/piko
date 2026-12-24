package piko

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// replies lists each reply in the order it began, with the words drawn in it.
type replies struct {
	order []string
	words map[string]string
}

func (r *replies) note(id, words string) {
	if id == "" {
		return
	}
	if r.words == nil {
		r.words = map[string]string{}
	}
	if _, seen := r.words[id]; !seen {
		r.order = append(r.order, id)
	}
	r.words[id] += words
}

type replySession struct {
	ls     *liveSession
	submit func(turnPrompt)
	wake   func(id string)
}

func newReplySession(t *testing.T) replySession {
	t.Helper()
	var turn atomic.Int32
	_, ls := workflowRig(t, "native", func(workflowRequest) workflowReply {
		return workflowReply{Text: fmt.Sprintf("reply %d. ", turn.Add(1))}
	})
	s := replySession{ls: ls}
	s.submit = func(p turnPrompt) {
		t.Helper()
		_, err := ls.submit(p)
		require.NoError(t, err)
		awaitTurnsSettled(t, ls)
	}
	s.wake = func(id string) {
		t.Helper()
		ls.agent.subagentsMu.Lock()
		if ls.agent.subagents == nil {
			ls.agent.subagents = map[string]*Agent{}
		}
		ls.agent.subagents[id] = NewAgent(AgentConfig{Model: "test", Workspace: t.TempDir()})
		ls.agent.subagentsMu.Unlock()
		ls.agent.queueSubagentOutcome(subagentOutcome{id: id, description: "probe", content: "found " + id}, ls.agent.currentSubagentEpoch())
		s.submit(turnPrompt{wake: true})
	}
	return s
}

// requireFeedNamesRepliesAsTheHistory checks what the client relies on: every frame drawn in a reply names it, the feed
// and a read name the same replies in the same order with the same words, and no reply goes on past what a read draws
// as the person's message.
func requireFeedNamesRepliesAsTheHistory(t *testing.T, ls *liveSession) replies {
	t.Helper()
	var live replies
	var unnamed []string
	for _, ev := range feedFrom(t, ls, 0, "") {
		if drawnInAReply(ev) && ev.ReplyId == "" {
			unnamed = append(unnamed, ev.Type)
		}
		switch ev.Type {
		case serverapi.EventUserMessage, serverapi.EventUserNote:
			live.note(ev.MessageId, "")
		case "chunk":
			live.note(ev.ReplyId, ev.Content)
		default:
			live.note(ev.ReplyId, "")
		}
	}

	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	var read replies
	var closed, reopened []string
	for _, item := range detail.History {
		if drawnAsTheirMessage(item) {
			closed = append(closed, read.order...)
			continue
		}
		if slices.Contains(closed, item.ReplyId) {
			reopened = append(reopened, item.Kind)
		}
		if item.Kind == "assistant" {
			read.note(item.ReplyId, item.Text)
		} else {
			read.note(item.ReplyId, "")
		}
	}

	require.Empty(t, unnamed, "every frame a reader draws in a reply names it")
	require.Empty(t, reopened, "no reply goes on past what a read draws as the person's message")
	require.Equal(t, read.order, live.order)
	require.Equal(t, read.words, live.words)
	return read
}

// feedFrom is the feed after seq with each omitted reply filled in, as a reader does from a read naming named.
func feedFrom(t *testing.T, ls *liveSession, after int64, named string) []serverapi.StreamEvent {
	t.Helper()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	var out []serverapi.StreamEvent
	for _, ev := range ls.events {
		if ev.Seq <= after {
			continue
		}
		switch {
		case ev.Id != "":
		case ev.ReplyId != "":
			named = ev.ReplyId
		case elidesReply(ev.Type):
			require.NotEmpty(t, named, "a %s frame leaves out a reply no frame before it named", ev.Type)
			ev.ReplyId = named
		}
		out = append(out, ev)
	}
	return out
}

// drawnInAReply is a frame a reader draws in a reply, as the client's transcript does.
func drawnInAReply(ev serverapi.StreamEvent) bool {
	switch ev.Type {
	case "chunk", "reasoning", "tool_start", "tool_end", "error", "subagent_delivered", serverapi.EventGoal, serverapi.EventRecap, serverapi.EventApprovalRequest:
		return true
	case "notice", "warning":
		return ev.Recorded
	}
	return false
}

// drawnAsTheirMessage is an item a reader draws as the person's message, which closes the reply before it.
func drawnAsTheirMessage(item serverapi.HistoryItem) bool {
	switch item.Kind {
	case "plan_view", "goal_view", "compaction":
		return item.ToolName != ""
	case "user":
		return item.MessageId == "" && strings.HasPrefix(strings.TrimSpace(item.Text), "<command-input>")
	}
	return false
}

// What the feed draws in a reply, a read of the history draws in the same one: a wake or a goal's line goes on the reply
// before it, a command closes it, and a goal step, whose prompt nobody is shown, begins its own.
func TestTheFeedAndTheHistoryNameEveryReplyAlike(t *testing.T) {
	s := newReplySession(t)
	s.submit(turnPrompt{text: "map the routes"})
	s.wake("task-1")
	require.True(t, s.ls.agent.RecordCommandOutput("fork", "", "Forked as a new session"))
	s.ls.emitGoal(serverapi.GoalProgress{Turns: 1, Condition: "the docs build", Reason: "not yet"})
	// As startGoalTurn starts a step.
	s.submit(turnPrompt{resolve: func(context.Context) string { return goalTurnPrompt("the docs build", "not yet") }})
	s.wake("task-2")
	s.submit(turnPrompt{text: "now the docs"})

	read := requireFeedNamesRepliesAsTheHistory(t, s.ls)
	require.Len(t, read.order, 4, "a prompt's reply goes on through the wake; the command closes it, the goal's line begins the next, and the goal step its own")
	require.Equal(t, "reply 1. reply 2. ", read.words[read.order[0]])
	require.Equal(t, "reply 3. reply 4. ", read.words[read.order[2]])
}

// A /compact, which a read draws as the person's message, closes the reply it kept: a wake after it begins another.
func TestATypedCompactClosesTheReplyItKept(t *testing.T) {
	s := newReplySession(t)
	s.submit(turnPrompt{text: "map the routes"})
	s.submit(turnPrompt{text: "now the docs"})
	s.submit(turnPrompt{text: "and the tests"})
	_, compacted, err := s.ls.agent.compactConversation(t.Context(), "manual", "")
	require.NoError(t, err)
	require.True(t, compacted)
	s.wake("task-1")

	read := requireFeedNamesRepliesAsTheHistory(t, s.ls)
	require.Len(t, read.order, 4)
}

// A turn compacted as it runs goes on in the reply the compaction cut through, as a read draws it past the compaction's line.
func TestATurnGoesOnInTheReplyAnAutoCompactionCut(t *testing.T) {
	s := newReplySession(t)
	s.submit(turnPrompt{text: "map the routes"})
	for i := range 2 * DefaultPreserveMessages {
		s.ls.agent.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: fmt.Sprintf("step %d", i)})
	}
	cut := s.ls.agent.endReply()
	_, compacted, err := s.ls.agent.compactConversation(t.Context(), "auto", "")
	require.NoError(t, err)
	require.True(t, compacted)

	require.Equal(t, cut, s.ls.agent.currentReply())
	// The line a read draws for it, which no message records, names that reply too, as the feed's line did.
	detail, err := s.ls.server.sessionDetail(s.ls.id)
	require.NoError(t, err)
	at := slices.IndexFunc(detail.History, func(item serverapi.HistoryItem) bool { return item.Kind == "compaction" })
	require.GreaterOrEqual(t, at, 0)
	require.Equal(t, cut, detail.History[at].ReplyId)
}

// A compaction the turn's first request forces runs before the prompt reaches the history, which a read draws its line
// above; its frame names the reply it cut and the prompt it goes ahead of, though the turn's frames name the prompt's.
func TestAnOverflowCompactionsLineGoesInTheReplyItCut(t *testing.T) {
	var overflowed atomic.Bool
	_, ls := workflowRig(t, "native", func(r workflowRequest) workflowReply {
		switch {
		case strings.Contains(r.Body, "Summarize the following conversation"):
			return workflowReply{Text: "Mapped."}
		case strings.Contains(r.Body, "and the tests") && overflowed.CompareAndSwap(false, true):
			return workflowReply{Status: http.StatusBadRequest, Text: "prompt is too long"}
		}
		return workflowReply{Text: strings.Repeat("a long answer. ", 200)}
	})
	for _, text := range []string{"map the routes", "now the docs", "and the specs", "and the tests"} {
		_, err := ls.submit(turnPrompt{text: text})
		require.NoError(t, err)
		awaitTurnsSettled(t, ls)
	}
	require.True(t, overflowed.Load())

	var line, prompt serverapi.StreamEvent
	for _, ev := range feedFrom(t, ls, 0, "") {
		switch {
		case ev.Type == "notice" && ev.Recorded && ev.Content == autoCompactNotice:
			line = ev
		case ev.Type == serverapi.EventUserMessage:
			prompt = ev
		}
	}
	require.Equal(t, "and the tests", prompt.Content)
	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	at := slices.IndexFunc(detail.History, func(item serverapi.HistoryItem) bool { return item.Kind == "compaction" })
	require.GreaterOrEqual(t, at, 0)
	require.Less(t, at, slices.IndexFunc(detail.History, func(item serverapi.HistoryItem) bool { return item.MessageId == prompt.MessageId }))
	require.Equal(t, detail.History[at].ReplyId, line.ReplyId, "the feed draws the line in the reply a read does")
	require.NotEqual(t, prompt.MessageId, line.ReplyId)
	require.Equal(t, prompt.MessageId, line.Before, "above the prompt it was drawn under")
}

// A compaction that kept nothing hands the reply it cut on through its summary.
func TestACompactionThatKeptNothingHandsItsReplyOn(t *testing.T) {
	compacted := []parallelworks.ChatMessage{
		{Role: "system", Content: "pw code"},
		{Role: "user", Content: compactSummaryMarker + "\nthe routes are mapped"},
	}
	keepReply(compacted, "msg_prompt", false)
	require.Equal(t, "msg_prompt", messageReplyId(compacted[1]))
}

// A notice held for a turn's prompt is recorded in the reply its frame named, though the prompt never reaches the history.
func TestANoticeHeldForAPromptNeverRecordedGoesInTheReplyItsFrameNamed(t *testing.T) {
	a := NewAgent(AgentConfig{Model: "test", Workspace: t.TempDir()})
	a.holdNotices("msg_prompt")
	named := a.fileNotice("notice", "Prompt blocked by a hook", true)
	a.releaseNotices(true)

	var filed []string
	for _, item := range a.ConversationHistory() {
		if item.Kind == "notice" {
			filed = append(filed, item.ReplyId)
		}
	}
	require.Equal(t, "msg_prompt", named)
	require.Equal(t, []string{named}, filed)
}

// A subagent's request that arrives while a turn's prompt is on its way to the history is drawn in that prompt's reply.
func TestARequestWhileThePromptIsHeldNamesThePromptsReply(t *testing.T) {
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	ls.agent.holdNotices("msg_prompt")
	defer ls.agent.releaseNotices(true)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ls.requestApproval(ctx, serverapi.ApprovalRequest{Kind: serverapi.ApprovalKindConfirm, Command: "ls", SubagentId: "task-1"}, nil)
	}()
	testwait.For(t, "the request to be sent", func() bool { return len(ls.pendingApprovals()) > 0 })
	// A read finding it still waiting draws it in that reply too, whatever the feed named since.
	require.Equal(t, "msg_prompt", ls.pendingApprovals()[0].ReplyId)
	cancel()
	<-done

	ls.mu.Lock()
	defer ls.mu.Unlock()
	for _, ev := range ls.events {
		if ev.Type == serverapi.EventApprovalRequest {
			require.Equal(t, "msg_prompt", ev.ReplyId)
			require.Equal(t, "msg_prompt", ev.Approval.ReplyId)
			return
		}
	}
	t.Fatal("no approval_request was sent")
}

// The feed names a reply only where it changes, and a read says which it named last: a frame naming none is drawn in it.
func TestTheFeedNamesAReplyOnlyWhereItChanges(t *testing.T) {
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	ls.mu.Lock()
	base := ls.seq
	ls.mu.Unlock()
	for _, ev := range []serverapi.StreamEvent{
		{Type: "chunk", Content: "Mapping ", ReplyId: "r1"},
		{Type: "chunk", Content: "the routes.", ReplyId: "r1"},
		{Type: "tool_start", Name: "Bash", ReplyId: "r1"},
		{Type: serverapi.EventUserMessage, Content: "now the docs", MessageId: "r2"},
		{Type: "chunk", Content: "Writing.", ReplyId: "r2"},
		{Type: "subagent_delivered", Id: "task-1", ReplyId: "r2"},
		{Type: "reasoning", Content: "hmm", ReplyId: "r2"},
		{Type: "notice", Content: "Compacted", Recorded: true, ReplyId: "r2"},
		{Type: "chunk", Content: " Done.", ReplyId: "r2"},
	} {
		ls.emit(ev)
	}
	detail, err := s.sessionDetail(ls.id)
	require.NoError(t, err)

	var sent []string
	ls.mu.Lock()
	for _, ev := range ls.events {
		if ev.Seq > base {
			sent = append(sent, ev.ReplyId)
		}
	}
	ls.mu.Unlock()
	require.Equal(t, []string{"r1", "", "", "", "r2", "r2", "", "r2", ""}, sent,
		"a subagent's frame names its reply always, and a frame of another kind than the turn's names it always too")
	require.Equal(t, "r2", detail.ReplyId)
}

// A subagent's card is drawn in the reply of the turn that started it; one a background agent started is not this conversation's.
func TestASubagentCardNamesTheReplyOfTheTurnThatStartedIt(t *testing.T) {
	a := NewAgent(AgentConfig{Model: "test", Workspace: t.TempDir()})
	prompt := parallelworks.ChatMessage{Role: "user", Content: "map the routes"}
	opensReply(&prompt, "msg_p")
	a.appendMessage(prompt)
	a.subagentsMu.Lock()
	a.subagents = map[string]*Agent{"task-2": {spawnedBy: &Agent{taskId: "bg-1"}}}
	a.backgroundRuns = map[string]bool{"bg-1": true}
	a.subagentsMu.Unlock()
	named := map[string]string{}
	a.setSubagentEmit(func(ev AgentStreamEvent) bool {
		named[ev.ID] = ev.ReplyID
		return true
	})

	a.emitSubagent(AgentStreamEvent{Type: "subagent_start", ID: "task-1"})
	a.emitSubagent(AgentStreamEvent{Type: "subagent_start", ID: "task-2"})

	require.Equal(t, map[string]string{"task-1": "msg_p", "task-2": ""}, named)
}

// A subagent files none of its lines, so one its prompted turn shows before the prompt is recorded names no reply: a
// reader draws it in that turn, not in the reply the subagent gave before.
func TestASubagentsLineNamesNoReply(t *testing.T) {
	var parents atomic.Int32
	_, ls := workflowRig(t, "native", func(r workflowRequest) workflowReply {
		if strings.Contains(r.Body, "You are a subagent handling one delegated task.") {
			return workflowReply{Text: "mapped. "}
		}
		if parents.Add(1) == 1 {
			return workflowReply{Tool: "Task", Arguments: `{"description":"Map","prompt":"map the routes","background":false}`}
		}
		return workflowReply{Text: "done. "}
	})
	_, err := ls.submit(turnPrompt{text: "delegate the map"})
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	subs := ls.agent.subagentList(true)
	require.Len(t, subs, 1)
	id := subs[0].ID
	child := ls.agent.subagentById(id)
	require.NotNil(t, child)
	read, ok := ls.subagentRead(id)
	require.True(t, ok)
	history := read.detail.History
	require.NotEmpty(t, history)
	before := history[len(history)-1].ReplyId
	require.NotEmpty(t, before)

	child.queueHookNotices("checked the hooks")
	_, err = ls.submitChildTurn(id, "and the tests", nil, nil, false)
	require.NoError(t, err)
	testwait.For(t, "the subagent's turn to end", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return !ls.childTurns[id]
	})

	var line *serverapi.StreamEvent
	ls.mu.Lock()
	for _, ev := range ls.events {
		if ev.Id == id && ev.Type == "notice" && strings.Contains(ev.Content, "checked the hooks") {
			line = &ev
		}
	}
	ls.mu.Unlock()
	require.NotNil(t, line)
	require.False(t, line.Recorded)
	require.Empty(t, line.ReplyId, "it named %s, the reply before the prompt", before)
}

// replyNames is each item a read draws, by the reply it names and the message that opens one.
func replyNames(t *testing.T, ls *liveSession) []string {
	t.Helper()
	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	names := make([]string, len(detail.History))
	for i, item := range detail.History {
		names[i] = item.Kind + " " + item.ReplyId + " " + item.MessageId
	}
	return names
}

// A rewind keeps every reply before the prompt it goes back to under its name, and its undo brings back each one it took
// as it was named, so a reader keeps their rows; a turn after the undo goes on in the reply the restored history ends with.
func TestARewindAndItsUndoKeepEveryReplysName(t *testing.T) {
	s := newReplySession(t)
	s.submit(turnPrompt{text: "map the routes"})
	s.submit(turnPrompt{text: "now the docs"})
	before := replyNames(t, s.ls)

	rewound, err := s.ls.agent.Rewind(t.Context(), checkpointFor(t, s.ls.agent, "now the docs"), serverapi.RewindConversation)
	require.NoError(t, err)
	require.NotEmpty(t, rewound.UndoID)
	kept := replyNames(t, s.ls)
	require.Less(t, len(kept), len(before))
	require.Equal(t, before[:len(kept)], kept)
	s.wake("task-1")

	_, err = s.ls.agent.Rewind(t.Context(), rewound.UndoID, serverapi.RewindConversation)
	require.NoError(t, err)
	require.Equal(t, before, replyNames(t, s.ls))
	detail, err := s.ls.server.sessionDetail(s.ls.id)
	require.NoError(t, err)
	last := detail.History[len(detail.History)-1].ReplyId
	s.wake("task-2")

	var drawn []string
	for _, ev := range feedFrom(t, s.ls, detail.LastSeq, detail.ReplyId) {
		if drawnInAReply(ev) {
			drawn = append(drawn, ev.ReplyId)
		}
	}
	require.NotEmpty(t, drawn)
	after, err := s.ls.server.sessionDetail(s.ls.id)
	require.NoError(t, err)
	require.Greater(t, len(after.History), len(before))
	for _, item := range after.History[len(before):] {
		drawn = append(drawn, item.ReplyId)
	}
	for _, id := range drawn {
		require.Equal(t, last, id, "the feed and a read draw the turn after the undo in the reply the restored history ends with")
	}
}

// A branch copies each item it keeps under the name it had, so a reader of the copy draws the rows above the branch
// point as the session it came from did.
func TestABranchKeepsTheNameOfEveryReplyItCopies(t *testing.T) {
	s := newReplySession(t)
	s.submit(turnPrompt{text: "map the routes"})
	s.wake("task-1")
	s.submit(turnPrompt{text: "now the docs"})
	detail, err := s.ls.server.sessionDetail(s.ls.id)
	require.NoError(t, err)
	names := replyNames(t, s.ls)
	second := slices.IndexFunc(detail.History, func(item serverapi.HistoryItem) bool {
		return item.Kind == "user" && item.Text == "now the docs"
	})
	require.Greater(t, second, 1)
	point := slices.IndexFunc(detail.History, func(item serverapi.HistoryItem) bool { return item.Kind == "assistant" })
	require.GreaterOrEqual(t, point, 0)

	for _, cut := range []struct {
		kind string
		at   int
		kept int
	}{{"assistant", point, point + 1}, {"user", second, second}} {
		copied, err := s.ls.server.branchSession(s.ls.id, serverapi.BranchRequest{HistoryIndex: cut.at, Kind: cut.kind, ExpectedTotal: len(detail.History), HistoryRevision: detail.HistoryRevision}, false)
		require.NoError(t, err)
		branched, err := s.ls.server.sessionDetail(copied.Id)
		require.NoError(t, err)
		var got []string
		for _, item := range branched.History {
			got = append(got, item.Kind+" "+item.ReplyId+" "+item.MessageId)
		}
		require.Equal(t, names[:cut.kept], got, "a branch at the %s item %d", cut.kind, cut.at)
	}
}
