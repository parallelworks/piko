package piko

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// followedChild is task-1 as a page over the platform reads it, its conversation added to by hand.
type followedChild struct {
	t       *testing.T
	session *liveSession
	child   *Agent
	url     string
}

func followChild(t *testing.T) *followedChild {
	t.Helper()
	rig, ls := promptedChildRig(t, func(http.ResponseWriter, *http.Request) {})
	require.NoError(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{RemoteControl: new(true)}, false))
	daemon := httptest.NewServer(rig.server.handler())
	t.Cleanup(daemon.Close)
	return &followedChild{t: t, session: ls, child: ls.agent.subagentById("task-1"), url: newTestRemoteBridge(t, daemon).URL + "/v1/sessions/" + ls.id + "/subagents/task-1"}
}

func (f *followedChild) say(role string, texts ...string) {
	for _, text := range texts {
		f.child.appendMessage(parallelworks.ChatMessage{Role: role, Content: text})
	}
}

// talk adds turns of one answer and one prompt.
func (f *followedChild) talk(from, turns int) {
	for i := from; i < from+turns; i++ {
		f.say("user", "question "+strconv.Itoa(i))
		f.say("assistant", "answer "+strconv.Itoa(i))
	}
}

func (f *followedChild) get(suffix string, query url.Values, into any) (status int, code string) {
	f.t.Helper()
	status, _, body := readRemotely(f.t, f.url+suffix+"?"+query.Encode(), "")
	if status != http.StatusOK {
		var problem struct{ Code string }
		require.NoError(f.t, json.Unmarshal(body, &problem), "%s", body)
		return status, problem.Code
	}
	require.NoError(f.t, json.Unmarshal(body, into))
	return status, ""
}

func (f *followedChild) whole() serverapi.SubagentDetail {
	f.t.Helper()
	var detail serverapi.SubagentDetail
	status, _ := f.get("", nil, &detail)
	require.Equal(f.t, http.StatusOK, status)
	return detail
}

// end reads the last ten items or so, and from where held had settled when it is given.
func (f *followedChild) end(held *serverapi.HistoryMark) (serverapi.SubagentDetail, int, string) {
	f.t.Helper()
	query := url.Values{"tail": {"10"}, "older": {"omit"}}
	if held != nil {
		query.Set("since", strconv.Itoa(held.At))
		query.Set("prefix", held.Prefix)
	}
	var detail serverapi.SubagentDetail
	status, code := f.get("", query, &detail)
	return detail, status, code
}

func (f *followedChild) mustEnd(held *serverapi.HistoryMark) serverapi.SubagentDetail {
	f.t.Helper()
	detail, status, code := f.end(held)
	require.Equal(f.t, http.StatusOK, status, code)
	return detail
}

// joined is the history a reader holds from start once it puts what a later read sent it after what stands of its own.
func joined(held []serverapi.HistoryItem, start int, read serverapi.SubagentDetail) []serverapi.HistoryItem {
	from := read.HistoryStart - start
	return slices.Concat(held[:max(from, 0)], read.History[max(-from, 0):])
}

// A reader of a long subagent is sent its end, then only what is recent, which goes after what it holds.
func TestASubagentIsFollowedFromItsEnd(t *testing.T) {
	f := followChild(t)
	f.talk(0, 20)
	whole := f.whole()
	assert.Zero(t, whole.HistoryStart)
	assert.Empty(t, whole.HistoryPrefix, "a reader that asks for it whole is sent it as ever")
	assert.Nil(t, whole.Settled)

	opened := f.mustEnd(nil)
	at := opened.HistoryStart
	require.Equal(t, serverapi.TailStart(whole.History, 10), at)
	require.Positive(t, at)
	assert.Equal(t, whole.History[at:], opened.History)
	assert.Equal(t, serverapi.HistoryPrefix(whole.History[:at]), opened.HistoryPrefix)
	assert.Equal(t, serverapi.Earlier(whole.History, at), opened.Earlier)
	require.NotNil(t, opened.Settled)
	assert.Equal(t, len(whole.History)-1, opened.Settled.At, "the last item may be added to still")
	assert.Equal(t, serverapi.HistoryPrefix(whole.History[:opened.Settled.At]), opened.Settled.Prefix)

	held, settled := opened.History, opened.Settled
	for turn := 20; turn < 60; turn++ {
		f.talk(turn, 1)
		next := f.mustEnd(settled)
		assert.LessOrEqual(t, len(next.History), 11, "a read is of what is recent however long the subagent has run")
		held, settled = joined(held, at, next), next.Settled
	}
	assert.Equal(t, f.whole().History[at:], held)
}

// More than an end's worth added since the last read, as while a tab was in the background, is all sent.
func TestASubagentsReaderMissesNothingAfterAGap(t *testing.T) {
	f := followChild(t)
	f.talk(0, 20)
	opened := f.mustEnd(nil)
	f.talk(20, 50)
	next := f.mustEnd(opened.Settled)
	assert.Equal(t, opened.Settled.At, next.HistoryStart)
	assert.Equal(t, f.whole().History[opened.HistoryStart:], joined(opened.History, opened.HistoryStart, next))
}

// A call may finish after more than an end's worth has followed it: all of a batch's calls run at once.
func TestASubagentsLongCallStaysInWhatIsReadAgain(t *testing.T) {
	f := followChild(t)
	f.talk(0, 20)
	const calls = 30
	ids := make([]string, calls)
	batch := parallelworks.ChatMessage{Role: "assistant"}
	for i := range calls {
		ids[i] = "call_" + strconv.Itoa(i)
		batch.ToolCalls = append(batch.ToolCalls, parallelworks.ToolCall{ID: &ids[i], Function: parallelworks.FunctionCall{Name: "Bash", Arguments: fmt.Sprintf(`{"command":"run %d"}`, i)}})
	}
	f.child.appendMessage(batch)
	first := len(f.whole().History) - calls
	result := func(i int) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "tool", ToolCallID: &ids[i], Content: "result " + strconv.Itoa(i)}
	}
	for i := 1; i < calls; i++ {
		f.child.holdSettled(ids[i], result(i))
	}
	opened := f.mustEnd(nil)
	require.Len(t, opened.History[first-opened.HistoryStart:], 2*calls-1, "every call but the first has its result")
	assert.LessOrEqual(t, opened.Settled.At, first, "a call still running has not settled")

	f.child.appendMessage(result(0))
	for i := 1; i < calls; i++ {
		f.child.appendMessage(result(i))
	}
	f.child.dropSettledCalls()
	f.talk(20, 1)
	next := f.mustEnd(opened.Settled)
	held := joined(opened.History, opened.HistoryStart, next)
	assert.Equal(t, f.whole().History[opened.HistoryStart:], held)
	assert.True(t, slices.ContainsFunc(held, func(item serverapi.HistoryItem) bool {
		return item.Kind == "tool_result" && item.CallId == ids[0] && item.Text == "result 0"
	}))
}

// What a reader holds of a history rewritten since no longer lines up with it, so it is told to read afresh.
func TestAReaderOfARewrittenSubagentIsToldSo(t *testing.T) {
	f := followChild(t)
	f.talk(0, 20)
	opened := f.mustEnd(nil)

	f.child.messagesMu.Lock()
	f.child.messages[3].Content = "compacted"
	f.child.messagesMu.Unlock()
	_, status, code := f.end(opened.Settled)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "history_changed", code)

	fresh := f.mustEnd(nil)
	assert.Equal(t, f.whole().History[fresh.HistoryStart:], fresh.History)
	f.child.messagesMu.Lock()
	f.child.messages = f.child.messages[:6]
	f.child.messagesMu.Unlock()
	_, status, code = f.end(fresh.Settled)
	assert.Equal(t, http.StatusConflict, status, "a history shorter than the reader holds was rewritten")
	assert.Equal(t, "history_changed", code)
	short := f.mustEnd(nil)
	assert.Zero(t, short.HistoryStart)
	assert.Nil(t, short.Earlier)
	assert.Equal(t, serverapi.HistoryPrefix(nil), short.HistoryPrefix, "a reader of the whole of it still learns it can follow it")
}

// Pages and searches before a subagent's end answer as a session's do.
func TestASubagentsHistoryIsPagedAndSearched(t *testing.T) {
	f := followChild(t)
	f.talk(0, 20)
	opened := f.mustEnd(nil)
	whole := f.whole().History
	f.talk(20, 2)

	at := opened.HistoryStart
	query := url.Values{"before": {strconv.Itoa(at)}, "prefix": {opened.HistoryPrefix}, "limit": {"7"}}
	var page serverapi.HistoryPage
	status, code := f.get("/history/page", query, &page)
	require.Equal(t, http.StatusOK, status, code)
	assert.Equal(t, at-7, page.Start)
	assert.Equal(t, whole[page.Start:at], page.Items)
	assert.Equal(t, serverapi.HistoryPrefix(whole[:page.Start]), page.Prefix)

	query.Set("q", "ANSWER 3")
	var found serverapi.HistorySearch
	status, code = f.get("/search", query, &found)
	require.Equal(t, http.StatusOK, status, code)
	require.Len(t, found.Matches, 1)
	assert.Equal(t, "answer 3", whole[found.Matches[0]].Text)

	query.Set("prefix", "another")
	for _, route := range []string{"/history/page", "/search"} {
		status, code = f.get(route, query, nil)
		assert.Equal(t, http.StatusConflict, status, route)
		assert.Equal(t, "history_changed", code, route)
	}
	var terminal []serverapi.HistoryItem
	status, _ = f.get("/history", nil, &terminal)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, terminal, len(f.whole().History), "a terminal is still sent the whole of it there")
}

// An edit in what is read again is numbered as one read whole is.
func TestASubagentsEndNumbersItsEdits(t *testing.T) {
	f := followChild(t)
	f.talk(0, 20)
	require.NoError(t, os.WriteFile(filepath.Join(f.child.cwd(), "main.go"), []byte("package main\n\nfunc main() {\n\tprintln(\"hi\")\n}\n"), 0o600))
	id := "call_1"
	f.child.appendMessage(parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: &id, Function: parallelworks.FunctionCall{
		Name: "EditFile", Arguments: `{"path":"main.go","old_string":"println(\"hello\")","new_string":"println(\"hi\")"}`,
	}}}})
	end := f.mustEnd(nil).History
	assert.Equal(t, 4, end[len(end)-1].StartLine)
}

// The names kept of a running subagent's history go with its conversation as it idles.
func TestASubagentsHistoryNamesGoWithItsConversation(t *testing.T) {
	f := followChild(t)
	f.child.sessionId = SubagentSessionId(f.session.id, "task-1")
	f.talk(0, 20)
	opened := f.mustEnd(nil)
	require.NotNil(t, f.child.named)
	f.child.hibernate()
	require.Nil(t, f.child.named)
	next := f.mustEnd(opened.Settled)
	assert.Equal(t, opened.Settled, next.Settled)
	assert.Nil(t, f.child.named, "a subagent that idles keeps none")
}

// A page or a search of a subagent is refused from the web wherever its transcript is.
func TestASubagentsHistoryIsRefusedWhereItsSessionIsClosed(t *testing.T) {
	f := followChild(t)
	f.talk(0, 20)
	opened := f.mustEnd(nil)
	require.NoError(t, f.session.applySettings(t.Context(), serverapi.SessionSettingsPatch{RemoteControl: new(false)}, false))
	query := url.Values{"before": {strconv.Itoa(opened.HistoryStart)}, "prefix": {opened.HistoryPrefix}, "q": {"answer"}}
	for _, route := range []string{"", "/history/page", "/search"} {
		status, code := f.get(route, query, nil)
		assert.Equal(t, http.StatusForbidden, status, route)
		assert.Equal(t, "remote_control_off", code, route)
	}
}

// A reply being written is recorded anew once it is whole, so none of it has settled.
func TestASubagentsReplyBeingWrittenHasNotSettled(t *testing.T) {
	f := followChild(t)
	f.talk(0, 20)
	recorded := len(f.whole().History)
	replies := f.child.replies.Load()
	f.session.emitReplyChunk(serverapi.StreamEvent{Type: "reasoning", Id: "task-1", Content: "Look at the build"}, replies)
	f.session.emitReplyChunk(serverapi.StreamEvent{Type: "chunk", Id: "task-1", Content: "The build "}, replies)
	opened := f.mustEnd(nil)
	require.Equal(t, []string{"thinking", "assistant"}, []string{opened.History[len(opened.History)-2].Kind, opened.History[len(opened.History)-1].Kind})
	assert.Less(t, opened.Settled.At, recorded)

	f.say("assistant", "The build passes")
	next := f.mustEnd(opened.Settled)
	assert.Equal(t, f.whole().History[opened.HistoryStart:], joined(opened.History, opened.HistoryStart, next))
}

// A result whose call is gone does not stand in for one still to come, so the end reaches back to the call that waits.
func TestASubagentsEndReachesBackToACallThatWaits(t *testing.T) {
	f := followChild(t)
	f.talk(0, 5)
	waits, gone := "waits", "gone"
	f.child.appendMessage(parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: &waits, Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"make"}`}}}})
	f.child.appendMessage(parallelworks.ChatMessage{Role: "tool", ToolCallID: &gone, Content: "another's"})
	f.talk(5, 20)
	call := slices.IndexFunc(f.whole().History, func(item serverapi.HistoryItem) bool { return item.CallId == waits })
	opened := f.mustEnd(nil)
	assert.LessOrEqual(t, opened.HistoryStart, call)
	assert.LessOrEqual(t, opened.Settled.At, call)
}
