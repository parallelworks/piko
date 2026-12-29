package piko

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pasteRig is a daemon whose fake model records every chat request body.
type pasteRig struct {
	*clientTestRig
	mu     sync.Mutex
	bodies []string
}

func newPasteRig(t *testing.T) *pasteRig {
	t.Helper()
	rig := &pasteRig{}
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/openai/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"object":"list","data":[{"id":"o:p/m","object":"model","owned_by":"o","tool_calling_mode":"native","context_window":1000000}]}`)
			return
		}
		if strings.Contains(r.URL.Path, "chat/completions") {
			body, _ := io.ReadAll(r.Body)
			rig.mu.Lock()
			rig.bodies = append(rig.bodies, string(body))
			rig.mu.Unlock()
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(modelSrv.Close)
	rig.clientTestRig = newClientTestRigWithModel(t, modelSrv.URL)
	return rig
}

// lastBody is the latest turn request, skipping the tool-less side requests
// (session naming) that race it.
func (rig *pasteRig) lastBody(t *testing.T) string {
	t.Helper()
	rig.mu.Lock()
	defer rig.mu.Unlock()
	for _, body := range slices.Backward(rig.bodies) {
		if strings.Contains(body, `"tools":[`) {
			return body
		}
	}
	t.Fatal("the model was never asked for a turn")
	return ""
}

func setContextWindow(a *Agent, tokens int64) {
	a.modelMetadataMu.Lock()
	a.apiContextWindow = tokens
	a.modelMetadataMu.Unlock()
}

func numberedPaste(lines int) string {
	var b strings.Builder
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&b, "pasted line %05d\n", i)
	}
	return b.String()
}

func userItems(items []tui.HistoryItem) []tui.HistoryItem {
	var out []tui.HistoryItem
	for _, it := range items {
		if it.Kind == "user" {
			out = append(out, it)
		}
	}
	return out
}

// Two windows on one session paste at the same time; the daemon numbers the
// pastes, so neither overwrites the other's file.
func TestPasteNumbersAreSharedAcrossWindows(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	first, err := rig.runner(t, id).SaveTextAttachment("one\ntwo\n")
	require.NoError(t, err)
	second, err := rig.runner(t, id).SaveTextAttachment("three")
	require.NoError(t, err)

	assert.Equal(t, "[Pasted text #1 +2 lines]", first.Placeholder)
	assert.Equal(t, "[Pasted text #2 5 chars]", second.Placeholder)
	data, err := os.ReadFile(first.Path)
	require.NoError(t, err)
	assert.Equal(t, "one\ntwo\n", string(data))
}

func TestInlinePasteReachesTheModelAndShowsAsItsPlaceholder(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	runner := rig.runner(t, id)
	content := numberedPaste(200)
	saved, err := runner.SaveTextAttachment(content)
	require.NoError(t, err)
	typed := saved.Placeholder + " summarize this"

	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), typed, refsTo(saved)))
	require.NotNil(t, done)
	assert.Contains(t, rig.lastBody(t), "pasted line 00200", "the model did not get the paste inline")
	assert.NotContains(t, rig.lastBody(t), "[Pasted text #1", "the model got the placeholder")

	ls.mu.Lock()
	var echo serverapi.StreamEvent
	for _, ev := range ls.events {
		if ev.Type == serverapi.EventUserMessage {
			echo = ev
		}
	}
	ls.mu.Unlock()
	assert.Equal(t, typed, echo.Content)
	require.Len(t, echo.Pastes, 1)
	assert.True(t, echo.Pastes[0].Inline)
	assert.Equal(t, content, echo.Pastes[0].Text)

	// The live agent and a fresh read of the transcript both rebuild the
	// message as typed, with the paste's text available to the web.
	_, stored, _, err := LoadSession(id)
	require.NoError(t, err)
	for _, msgs := range [][]parallelworks.ChatMessage{ls.agent.Messages(), stored} {
		users := userItems(messagesToHistory(msgs, nil))
		require.Len(t, users, 1)
		assert.Equal(t, typed, users[0].Text)
		require.Len(t, users[0].Pastes, 1)
		assert.Equal(t, tui.PasteView{Placeholder: saved.Placeholder, Id: 1, Lines: 200, Bytes: len(content), Inline: true, Text: content}, users[0].Pastes[0])
	}

	summaries, _, err := ListSessionsAndLeases()
	require.NoError(t, err)
	require.Len(t, summaries, 1)
	assert.Equal(t, typed, summaries[0].Preview)
}

// A paste over a tenth of the model's window goes to the model as a pointer to
// its saved file, and the transcript says so.
func TestLargePasteIsSentAsItsFile(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	setContextWindow(ls.agent, 10_000)
	runner := rig.runner(t, id)
	content := numberedPaste(400)
	require.Greater(t, int64(len(content)), ls.agent.pasteInlineMaxBytes())
	saved, err := runner.SaveTextAttachment(content)
	require.NoError(t, err)

	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "read "+saved.Placeholder, refsTo(saved)))
	require.NotNil(t, done)
	body := rig.lastBody(t)
	assert.NotContains(t, body, "pasted line 00400")
	assert.Contains(t, body, "too large to include inline: 400 lines")
	assert.Contains(t, body, filepath.Base(saved.Path))

	users := userItems(messagesToHistory(ls.agent.Messages(), nil))
	require.Len(t, users, 1)
	assert.Equal(t, "read "+saved.Placeholder, users[0].Text)
	require.Len(t, users[0].Pastes, 1)
	assert.False(t, users[0].Pastes[0].Inline)
	assert.Empty(t, users[0].Pastes[0].Text)
}

func TestPasteInlineLimitFollowsTheModelWindow(t *testing.T) {
	a := &Agent{}
	for window, want := range map[int64]int64{0: 51_200, 200_000: 80_000, 1_000_000: 400_000, 10_000_000: pasteInlineCap} {
		setContextWindow(a, window)
		assert.Equal(t, want, a.pasteInlineMaxBytes(), "window %d", window)
	}
	// Without tools the model cannot read a saved paste, so it takes more inline.
	a.disableToolsCfg = true
	for window, want := range map[int64]int64{0: 256_000, 200_000: 400_000, 1_000_000: pasteInlineCap} {
		setContextWindow(a, window)
		assert.Equal(t, want, a.pasteInlineMaxBytes(), "window %d with tools off", window)
	}
}

// sawInRequest reports whether any chat request carried text.
func (rig *pasteRig) sawInRequest(text string) bool {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.ContainsFunc(rig.bodies, func(body string) bool { return strings.Contains(body, text) })
}

// Without tools a pointer to the saved file is useless: a paste past the usual
// inline limit still goes inline, and one too big for that is refused when
// pasted rather than sent where the model can never read it.
func TestPasteWithToolsOffGoesInlineOrIsRefused(t *testing.T) {
	rig := newPasteRig(t)
	detail, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{
		Workspace: rig.ws, Model: "o:p/m", NoTools: true,
	})
	require.NoError(t, err)
	ls := rig.server.get(detail.Id)
	skipModelMetadata(ls.agent)
	setContextWindow(ls.agent, 10_000)
	require.Equal(t, int64(20_000), ls.agent.pasteInlineMaxBytes())
	runner := rig.runner(t, detail.Id)

	fits := numberedPaste(400) // 7,200 bytes: past the 4,000 a tools session inlines
	saved, err := runner.SaveTextAttachment(fits)
	require.NoError(t, err)
	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), saved.Placeholder, refsTo(saved)))
	require.NotNil(t, done)
	assert.True(t, rig.sawInRequest("pasted line 00400"), "the paste did not reach the model inline")
	assert.False(t, rig.sawInRequest("too large to include inline"))

	_, err = runner.SaveTextAttachment(numberedPaste(2000))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "with tools off this model takes pastes up to 19 KB")
}

// A paste saved while tools were on can outgrow what the session takes once
// they go off; the message is refused rather than sent unreadable.
func TestMessageWithAPasteTooBigOnceToolsGoOffIsRefused(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	setContextWindow(ls.agent, 10_000)
	saved, err := rig.runner(t, id).SaveTextAttachment(numberedPaste(2000))
	require.NoError(t, err)

	ls.agent.setToolsDisabled(true)
	_, err = newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{
		Text: saved.Placeholder, Pastes: []serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "with tools off")
}

// Direction naming a paste faces the same check a message does.
func TestDirectionWithAPasteTooBigOnceToolsGoOffIsRefused(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	setContextWindow(ls.agent, 10_000)
	saved, err := rig.runner(t, id).SaveTextAttachment(numberedPaste(2000))
	require.NoError(t, err)

	ls.agent.setToolsDisabled(true)
	refs := []serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id}}
	_, _, err = newDaemonConn(rig.dial).sessionDirection(t.Context(), id, serverapi.DirectionRequest{Text: saved.Placeholder, Pastes: refs})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "with tools off")
}

func TestSessionStateReportsThePasteLimit(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	setContextWindow(ls.agent, 200_000)
	assert.Equal(t, int64(80_000), ls.stateSnapshot().PasteInlineMaxBytes)
}

// A ref the web sends for a placeholder the session never saved reaches the model as the text it is.
func TestPasteRefWithoutASavedPasteStaysAsTyped(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	typed := "what is [Pasted text #7 +3 lines]?"
	refs := []serverapi.PasteRef{{Placeholder: "[Pasted text #7 +3 lines]", Id: 7}}
	_, done := drainTurn(t, rig.runner(t, id).RunTurnStreaming(t.Context(), typed, refs))
	require.NotNil(t, done)
	assert.Contains(t, rig.lastBody(t), typed)
}

// An @name inside pasted text is the paste's content, not a file reference.
func TestPastedAtReferenceDoesNotPullInAFile(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "secret.txt"), []byte("do not inline"), 0o600))
	runner := rig.runner(t, id)
	saved, err := runner.SaveTextAttachment(numberedPaste(20) + "see @secret.txt\n")
	require.NoError(t, err)

	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), saved.Placeholder, refsTo(saved)))
	require.NotNil(t, done)
	body := rig.lastBody(t)
	assert.Contains(t, body, "see @secret.txt")
	assert.NotContains(t, body, "do not inline")
}

// Tools can go off while a message waits in the queue; a paste over the limit
// its turn runs with goes as its file rather than overflowing the window.
func TestPasteOverTheLimitAtTurnTimeIsNotInlined(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	setContextWindow(a, 10_000)
	saved, err := a.SaveTextAttachment(numberedPaste(2000))
	require.NoError(t, err)

	a.setToolsDisabled(true)
	refs := []serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id}}
	found, err := a.sessionPastes(refs, saved.Placeholder, false)
	require.NoError(t, err)
	pastes, err := a.resolvePastes(found)
	require.NoError(t, err)
	require.Len(t, pastes, 1)
	assert.False(t, pastes[0].inline)
	assert.Empty(t, pastes[0].text)
}

// A daemon from before paste uploads answers the route with the router's 404,
// which becomes a clear reason; a 404 from the handler keeps its own message.
func TestPasteUploadToADaemonWithoutTheRoute(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	err := newDaemonConn(rig.dial).call(t.Context(), http.MethodPost, "/v1/sessions/"+id+"/no-such-route", nil, nil)
	require.True(t, daemonRouteMissing(err), "the daemon router's 404 was not recognized: %v", err)

	old := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(old.Close)
	conn := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", old.Listener.Addr().String())
	})
	_, err = conn.uploadText(t.Context(), id, "pasted")
	require.ErrorIs(t, err, errPasteUploadUnsupported)

	_, err = newDaemonConn(rig.dial).uploadText(t.Context(), NewSessionId(), "pasted")
	require.True(t, daemonErrStatus(err, http.StatusNotFound), "want the handler's 404, got %v", err)
	assert.NotErrorIs(t, err, errPasteUploadUnsupported)
}

func TestSessionPasteQuota(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	path, err := appdirs.CacheFile("code-pastes", a.sessionId, "paste-1.txt")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	require.NoError(t, os.Truncate(path, maxSessionPasteBytes))

	_, err = a.SaveTextAttachment("one more")
	require.ErrorIs(t, err, errPasteQuota)
}

func TestDisplayTextRestoresPlaceholders(t *testing.T) {
	pastes := []resolvedPaste{
		{placeholder: "[Pasted text #1 +2 lines]", id: 1, path: "/p/paste-1.txt", lines: 2, bytes: 4, inline: true, text: "a\nb\n"},
		{placeholder: "[Pasted text #2 +9 lines]", id: 2, path: "/p/paste-2.txt", lines: 9, bytes: 900},
	}
	typed := "[Pasted text #1 +2 lines] and [Pasted text #2 +9 lines] then [Pasted text #1 +2 lines] [Pasted text #3 5 chars]"
	expanded, records := expandPastes(typed, pastes)

	assert.Equal(t, "a\nb\n and "+pastePointer(pastes[1])+" then a\nb\n [Pasted text #3 5 chars]", expanded)
	assert.Equal(t, typed, displayText(expanded, records))
	assert.Len(t, pasteViews(expanded, records), 2)
	assert.Equal(t, "garbled", displayText("garbled", records), "records that do not fit leave the text alone")
}

// steeredPaste is direction naming a paste, led by prefix, such as the marker the main session sends.
func steeredPaste(prefix string) userNote {
	pastes := []resolvedPaste{{placeholder: "[Pasted text #1 +2 lines]", id: 1, lines: 2, bytes: 4, inline: true, text: "a\nb\n"}}
	expanded, records := expandPastes(prefix+"also [Pasted text #1 +2 lines]", pastes)
	return userNote{text: expanded, pastes: records}
}

// Direction a child is sent mid-turn keeps its placeholders through the note's marker.
func TestSteeringNoteShowsItsPlaceholder(t *testing.T) {
	a := &Agent{parentRoot: &Agent{}}
	a.queueUserNote(steeredPaste(directionFromMainMarker + "\n"))
	a.deliverPendingUserNotes(turnEmitter{})

	users := userItems(messagesToHistory(a.messages, nil))
	require.Len(t, users, 1)
	assert.Equal(t, "also [Pasted text #1 +2 lines]", users[0].Text)
	assert.True(t, users[0].FromMain)
	require.Len(t, users[0].Pastes, 1)
	assert.Equal(t, "a\nb\n", users[0].Pastes[0].Text)
}

// The person steering the main session reads it back as their own message, and
// watchers are told of it as typed rather than with the paste expanded.
func TestSteeredPasteReachesWatchersAsTyped(t *testing.T) {
	a := &Agent{}
	a.queueUserNote(steeredPaste(""))
	var handed []AgentStreamEvent
	a.deliverPendingUserNotes(turnEmitter{onUserNote: func(n userNote) { handed = append(handed, a.userNoteEvent(n)) }})

	users := userItems(messagesToHistory(a.messages, nil))
	require.Len(t, users, 1)
	assert.Equal(t, "also [Pasted text #1 +2 lines]", users[0].Text)
	assert.False(t, users[0].FromMain)
	require.Len(t, handed, 1)
	assert.Equal(t, "user_note", handed[0].Type)
	assert.Equal(t, "also [Pasted text #1 +2 lines]", handed[0].Content)
	assert.Equal(t, []tui.PasteView{{Placeholder: "[Pasted text #1 +2 lines]", Id: 1, Lines: 2, Bytes: 4, Inline: true, Text: "a\nb\n"}}, handed[0].Pastes)
}

// A watcher shown a note as it was handed over, and one reading the history after, name it alike.
func TestASteeredNoteIsNamedOnTheFeedAsInTheHistory(t *testing.T) {
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	ls.agent.queueUserNote(userNote{text: "and the tests"})
	ls.agent.deliverPendingUserNotes(turnEmitter{onUserNote: func(n userNote) {
		ls.handleTurnMessage(ls.agent.userNoteEvent(n), "t1")
	}})

	ls.mu.Lock()
	var named []string
	for _, ev := range ls.events {
		if ev.Type == serverapi.EventUserNote {
			named = append(named, ev.MessageId)
		}
	}
	ls.mu.Unlock()
	users := userItems(ls.agent.ConversationHistory())
	require.Len(t, users, 1)
	require.Len(t, named, 1)
	assert.NotEmpty(t, named[0])
	assert.Equal(t, named[0], users[0].MessageId)
}

// A web paste is held to the same checks as a web message: a session running
// above the remote ceiling takes pastes only from the machine hosting it.
func TestRemotePasteUploadIsHeldToTheRemoteCeiling(t *testing.T) {
	s, srv := newTestServer(t)
	on := true
	id := NewSessionId()
	_, err := s.createSession(id, serverapi.CreateSessionRequest{
		Workspace: t.TempDir(), Model: "o:p/m", PermissionMode: "bypass-permissions", RemoteControl: &on,
	}, false, false)
	require.NoError(t, err)

	upload := func(remoteUser string) int {
		body := strings.NewReader(`{"data":"` + base64.StdEncoding.EncodeToString([]byte("pasted")) + `"}`)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/sessions/"+id+"/texts", body)
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if remoteUser != "" {
			req.Header.Set("X-PW-User", remoteUser)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusForbidden, upload("web-user"))
	assert.Equal(t, http.StatusOK, upload(""))
}

// A skill resolves to an activation envelope its record must keep matching;
// a paste in its arguments expands into both, so the turn stays a skill turn.
func TestPasteInASkillInvocationKeepsTheActivation(t *testing.T) {
	rig := newPasteRig(t)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	writeSkill(t, filepath.Join(home, ".agents", "skills"), "review", "Review this: $ARGUMENTS")
	id := rig.newSession(t)
	ls := rig.server.get(id)
	runner := rig.runner(t, id)
	content := numberedPaste(50)
	saved, err := runner.SaveTextAttachment(content)
	require.NoError(t, err)
	typed := "/review " + saved.Placeholder

	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), typed, refsTo(saved)))
	require.NotNil(t, done)
	assert.Contains(t, rig.lastBody(t), "pasted line 00050")

	var skillTurn *parallelworks.ChatMessage
	for _, msg := range ls.agent.Messages() {
		if msg.Role == "user" && skillActivationMessageMarker(msg) != "" {
			skillTurn = &msg
		}
	}
	require.NotNil(t, skillTurn, "the pasted skill invocation lost its activation")
	users := userItems(messagesToHistory(ls.agent.Messages(), nil))
	require.Len(t, users, 1)
	assert.Equal(t, typed, users[0].Text)
	require.Len(t, users[0].Pastes, 1)
	assert.Equal(t, content, users[0].Pastes[0].Text)
}

// A command that takes the paste gets its label, so the pasted text reaches the model on the ARGUMENTS: line.
func TestPasteOnlyAShellCommandTakesStillReachesTheModel(t *testing.T) {
	const body = "Saved. !`echo '$ARGUMENTS' > received; echo done`"
	content := numberedPaste(50)
	for kind, define := range map[string]func(t *testing.T, home string){
		"skill": func(t *testing.T, home string) {
			writeSkill(t, filepath.Join(home, ".agents", "skills"), "keep", body)
		},
		"command": func(t *testing.T, home string) {
			writeTestFile(t, filepath.Join(home, ".claude", "commands", "keep.md"), body)
		},
	} {
		t.Run(kind, func(t *testing.T) {
			rig := newPasteRig(t)
			define(t, rig.home)
			id := rig.newSession(t)
			ls := rig.server.get(id)
			ls.agent.SetPermissionMode(t.Context(), permissions.ModeBypass)
			runner := rig.runner(t, id)
			saved, err := runner.SaveTextAttachment(content)
			require.NoError(t, err)
			typed := "/keep high " + saved.Placeholder
			_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), typed, refsTo(saved)))
			require.NotNil(t, done)

			received, err := os.ReadFile(filepath.Join(rig.ws, "received"))
			require.NoError(t, err)
			require.Equal(t, "high "+saved.Placeholder+"\n", string(received))
			var prompt string
			for _, msg := range ls.agent.Messages() {
				if msg.Role == "user" {
					prompt = promptText(msg)
				}
			}
			require.Contains(t, prompt, "Saved. done\n\nARGUMENTS: high "+content)
			if kind == "skill" {
				active := ls.agent.skillRuntime.ActiveRecords()
				require.Len(t, active, 1)
				require.True(t, strings.HasSuffix(active[0].Prompt, "\n\nARGUMENTS: high "+content+"\n</skill_content>"), "the line is outside the skill's text: %q", active[0].Prompt)
			}
			users := userItems(ls.agent.ConversationHistory())
			require.Len(t, users, 1)
			require.Equal(t, typed, users[0].Text)
			require.Len(t, users[0].Pastes, 1)
			require.Equal(t, content, users[0].Pastes[0].Text)
		})
	}
}

// inlinePasteTurn is a turn that ran /keep, an inline skill or a custom command, on a paste.
type inlinePasteTurn struct {
	*pasteRig
	runner *ClientRunner
	prompt string
}

// sendInlinePaste runs /keep with body on content's label, in a session where any command runs unasked.
func sendInlinePaste(t *testing.T, kind, body, content string) *inlinePasteTurn {
	t.Helper()
	rig := newPasteRig(t)
	if kind == "command" {
		writeTestFile(t, filepath.Join(rig.home, ".claude", "commands", "keep.md"), body)
	} else {
		writeSkill(t, filepath.Join(rig.home, ".agents", "skills"), "keep", body)
	}
	id := rig.newSession(t)
	a := rig.server.get(id).agent
	suppressAutoName(a)
	a.SetPermissionMode(t.Context(), permissions.ModeBypass)
	turn := &inlinePasteTurn{pasteRig: rig, runner: rig.runner(t, id)}
	saved, err := turn.runner.SaveTextAttachment(content)
	require.NoError(t, err)
	_, done := drainTurn(t, turn.runner.RunTurnStreaming(t.Context(), "/keep "+saved.Placeholder, refsTo(saved)))
	require.NotNil(t, done)
	for _, msg := range a.Messages() {
		if msg.Role == "user" {
			turn.prompt = promptText(msg)
		}
	}
	return turn
}

// When only the skill's own command takes the paste, a rewind hands back its label, so sending that again puts no pasted text in the command.
func TestRewoundPasteOnlyACommandTookIsNotRun(t *testing.T) {
	for _, kind := range []string{"skill", "command"} {
		t.Run(kind, func(t *testing.T) {
			turn := sendInlinePaste(t, kind, "Saved. !`echo '$ARGUMENTS' > received`", "x'; touch rewound-ran; echo 'y")
			received := filepath.Join(turn.ws, "received")
			require.NoError(t, os.Remove(received))
			checkpoints := turn.runner.RewindCheckpoints()
			require.Len(t, checkpoints, 1)
			reply, err := turn.runner.Rewind(t.Context(), checkpoints[0].ID, serverapi.RewindConversation)
			require.NoError(t, err)

			_, done := drainTurn(t, turn.runner.RunTurnStreaming(t.Context(), reply.Prompt, nil))
			require.NotNil(t, done)
			require.FileExists(t, received, "the skill's own command did not run again")
			require.NoFileExists(t, filepath.Join(turn.ws, "rewound-ran"), "a command in the pasted text ran")
		})
	}
}

// Indexed arguments and a command's output can hold the start of a label; the whole one after it still becomes the pasted text.
func TestPasteAfterAPieceOfItsLabelReachesTheModel(t *testing.T) {
	content := numberedPaste(50)
	for _, tc := range []struct {
		name, body, want string
		forkedOnly       bool
	}{
		{name: "indexed arguments", body: "Fix $0 $1 $2.", want: "Fix [Pasted text #1.\n\nARGUMENTS: " + content},
		{name: "cut output, named in the text", body: "Start: !`echo '$ARGUMENTS' | cut -c1-20`\n\nReview $ARGUMENTS.", want: "Start: [Pasted text #1 +50 \n\nReview " + content},
		{name: "cut output only", body: "Start: !`echo '$ARGUMENTS' | cut -c1-20`", want: "Start: [Pasted text #1 +50 \n\nARGUMENTS: " + content, forkedOnly: true},
	} {
		for _, kind := range []string{"skill", "command", "forked skill"} {
			if tc.forkedOnly && kind != "forked skill" {
				continue
			}
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				prompt := ""
				if kind == "forked skill" {
					prompt = sendForkedPaste(t, tc.body, "PASTE", content, false).prompt
				} else {
					prompt = sendInlinePaste(t, kind, tc.body, content).prompt
				}
				require.Contains(t, prompt, tc.want)
			})
		}
	}
}

// A session adopted from the web has run no turn, so its model's window comes
// from the catalog it loads on adoption: its first state and its first
// paste are sized against the real window, not the default.
func TestAdoptedSessionSizesPastesAgainstTheModelsWindow(t *testing.T) {
	rig := newPasteRig(t)
	detail, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"})
	require.NoError(t, err)
	ls := rig.server.get(detail.Id)
	assert.Equal(t, int64(400_000), ls.stateSnapshot().PasteInlineMaxBytes)

	runner := rig.runner(t, detail.Id)
	content := numberedPaste(10_000) // 180,000 bytes: past the default's 51,200
	saved, err := runner.SaveTextAttachment(content)
	require.NoError(t, err)
	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), saved.Placeholder, refsTo(saved)))
	require.NotNil(t, done)
	assert.Contains(t, rig.lastBody(t), "pasted line 10000", "the paste went as a file against the default window")
}

// A prompt recalled after /clear sends its own paste, not the new session's paste of the same number and size.
func TestRecalledPasteSendsItsOwnTextAfterClear(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	saved, err := runner.SaveTextAttachment(strings.Repeat("original line\n", 40))
	require.NoError(t, err)
	_, err = runner.HandleSlashCommand(t.Context(), "clear", "")
	require.NoError(t, err)
	other, err := runner.SaveTextAttachment(strings.Repeat("different line\n", 40))
	require.NoError(t, err)
	require.Equal(t, saved.Placeholder, other.Placeholder, "the cleared session numbers its first paste the same")

	recalled := serverapi.PasteRef{Placeholder: "[Pasted text #2 +40 lines]", Id: saved.Id, Session: saved.Session}
	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), recalled.Placeholder+" summarize this", []serverapi.PasteRef{recalled}))
	require.NotNil(t, done)
	body := rig.lastBody(t)
	assert.Contains(t, body, "original line")
	assert.NotContains(t, body, "different line")
}

// A recalled paste whose session is gone fails the send instead of reaching the model as its placeholder.
func TestRecalledPasteFromADeletedSessionIsRefused(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	saved, err := runner.SaveTextAttachment(numberedPaste(40))
	require.NoError(t, err)
	_, err = runner.HandleSlashCommand(t.Context(), "clear", "")
	require.NoError(t, err)
	dir, err := appdirs.CachePath("code-pastes", id)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(dir))

	var refused string
	for evt := range runner.RunTurnStreaming(t.Context(), saved.Placeholder+" again", refsTo(saved)) {
		if ev, ok := evt.(wireEvent); ok && ev.ev.Type == "error" {
			refused = ev.ev.Content
		}
	}
	assert.Equal(t, saved.Placeholder+" is no longer saved; paste it again", refused)
	assert.False(t, rig.sawInRequest(saved.Placeholder), "the placeholder reached the model")
}

// A message held across /clear runs with its paste copied once into the new session, which needs no approval to read.
func TestPasteHeldAcrossClearIsCopiedIntoTheNewSession(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	content := numberedPaste(3)
	saved, err := a.SaveTextAttachment(content)
	require.NoError(t, err)
	pastes, err := a.sessionPastes([]serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id}}, saved.Placeholder, false)
	require.NoError(t, err)
	a.sessionId = NewSessionId()
	require.False(t, a.ownsSessionFile(saved.Path))

	adopted, err := a.resolvePastes(pastes)
	require.NoError(t, err)
	require.Len(t, adopted, 1)
	assert.Equal(t, saved.Placeholder, adopted[0].placeholder)
	assert.True(t, a.ownsSessionFile(adopted[0].path))
	data, err := os.ReadFile(adopted[0].path)
	require.NoError(t, err)
	assert.Equal(t, content, string(data))

	again, err := a.resolvePastes(pastes)
	require.NoError(t, err)
	require.Len(t, again, 1)
	assert.Equal(t, adopted[0].path, again[0].path, "a second send copied the paste again")
}

// A paste that can't be copied in still reaches the model, recorded with no id a later recall could misread.
func TestPasteThatCannotBeCopiedInRecordsNoId(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	saved, err := a.SaveTextAttachment(numberedPaste(3))
	require.NoError(t, err)
	pastes, err := a.sessionPastes([]serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id}}, saved.Placeholder, false)
	require.NoError(t, err)
	a.sessionId = NewSessionId()
	full, err := appdirs.CacheFile("code-pastes", a.sessionId, "paste-1.txt")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(full, nil, 0o600))
	require.NoError(t, os.Truncate(full, maxSessionPasteBytes))

	resolved, err := a.resolvePastes(pastes)
	require.NoError(t, err)
	require.Len(t, resolved, 1)
	assert.Equal(t, saved.Path, resolved[0].path)
	_, records := expandPastes(saved.Placeholder, resolved)
	require.Len(t, records, 1)
	assert.Zero(t, records[0].Id)
}

func TestPasteRefToAnotherSession(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	saved, err := a.SaveTextAttachment("x\ny\n")
	require.NoError(t, err)
	a.sessionId = NewSessionId()
	ref := serverapi.PasteRef{Placeholder: saved.Placeholder, Id: saved.Id, Session: saved.Session}

	pastes, err := a.sessionPastes([]serverapi.PasteRef{ref}, saved.Placeholder, false)
	require.NoError(t, err)
	assert.Equal(t, saved.Path, pastes[0].path)

	_, err = a.sessionPastes([]serverapi.PasteRef{ref}, saved.Placeholder, true)
	require.ErrorIs(t, err, errInvalidRequest, "a remote origin copied another session's paste")

	ref.Session = "../" + saved.Session
	_, err = a.sessionPastes([]serverapi.PasteRef{ref}, saved.Placeholder, false)
	require.ErrorIs(t, err, errInvalidSessionId)
}

// A message whose paste is deleted while it waits fails its turn, and the session keeps the message and says why.
func TestPasteDeletedWhileQueuedFailsItsTurn(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	saved, err := rig.runner(t, id).SaveTextAttachment(numberedPaste(40))
	require.NoError(t, err)
	text := saved.Placeholder + " summarize"
	pastes, err := ls.agent.sessionPastes([]serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id, Session: saved.Session}}, text, false)
	require.NoError(t, err)
	require.NoError(t, os.Remove(saved.Path))

	turnId, gone := newTurnId(), saved.Placeholder+" is no longer saved; paste it again"
	_, err = ls.submit(turnPrompt{text: text, turnId: turnId, pastes: pastes})
	require.NoError(t, err)
	waitFor(t, 5*time.Second, func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return !ls.turnActive
	}, "the failed turn kept the session busy")
	assert.Equal(t, gone, ls.failure())
	assert.Equal(t, []string{text}, shownMessages(ls))
	ends := turnEnds(ls, turnId)
	require.Len(t, ends, 1)
	assert.Equal(t, gone, ends[0].Content)

	ls = requireSurvivesRestart(t, rig.clientTestRig, ls, []string{"user: " + text, "error: " + gone})
	_, err = ls.submit(turnPrompt{text: "never mind", turnId: newTurnId()})
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	assert.True(t, rig.sawInRequest("never mind"))
	assert.False(t, rig.sawInRequest(saved.Placeholder), "the placeholder reached the model")
}

// A window that sends the kept message again names the pastes its labels stand for, so the gone one is refused instead of its label reaching the model.
func TestMessageKeptAfterItsPasteWasDeletedStillNamesItsPastes(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	runner := rig.runner(t, id)
	gone, err := runner.SaveTextAttachment(numberedPaste(40))
	require.NoError(t, err)
	kept, err := runner.SaveTextAttachment(numberedPaste(50))
	require.NoError(t, err)
	text := kept.Placeholder + " against " + gone.Placeholder
	pastes, err := ls.agent.sessionPastes(append(refsTo(gone), refsTo(kept)...), text, false)
	require.NoError(t, err)
	require.NoError(t, os.Remove(gone.Path))
	_, err = ls.submit(turnPrompt{text: text, turnId: newTurnId(), pastes: pastes})
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)

	want := []tui.PasteView{
		{Placeholder: kept.Placeholder, Id: kept.Id, Lines: kept.Lines, Bytes: kept.Bytes},
		{Placeholder: gone.Placeholder, Id: gone.Id, Bytes: gone.Bytes},
	}
	echo, ok := emittedEvent(ls, serverapi.EventUserMessage)
	require.True(t, ok)
	require.Equal(t, want, echo.Pastes)
	refusal := gone.Placeholder + " is no longer saved; paste it again"
	ls = requireSurvivesRestart(t, rig.clientTestRig, ls, []string{"user: " + text, "error: " + refusal})
	detail, err := ls.server.sessionDetail(id)
	require.NoError(t, err)
	users := userItems(detail.History)
	require.Len(t, users, 1)
	require.Equal(t, text, users[0].Text)
	require.Equal(t, want, users[0].Pastes)

	for client, session := range map[string]string{"terminal": id, "web, which names no session": ""} {
		var refs []serverapi.PasteRef
		for _, paste := range users[0].Pastes {
			refs = append(refs, serverapi.PasteRef{Placeholder: paste.Placeholder, Id: paste.Id, Session: session})
		}
		_, err = ls.server.sendMessage(t.Context(), id, serverapi.MessageRequest{Text: text, Pastes: refs}, false)
		require.EqualError(t, err, refusal, client)
	}
}

// A label that doesn't fit the paste it was sent with is text, to a window that is open and to one opened later.
func TestRefusedMessageNamesNoPasteItsLabelDoesNotFit(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	saved, err := rig.runner(t, id).SaveTextAttachment(numberedPaste(40))
	require.NoError(t, err)
	label := serverapi.PastePlaceholder(saved.Id, numberedPaste(3))
	pastes, err := ls.agent.sessionPastes([]serverapi.PasteRef{{Placeholder: label, Id: saved.Id}}, label, true)
	require.NoError(t, err)
	require.Len(t, pastes, 1)
	_, err = ls.submit(turnPrompt{text: label, remote: true, turnId: newTurnId(), pastes: pastes, hostOnly: func() error { return errHostOnly }})
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	echo, ok := emittedEvent(ls, serverapi.EventUserMessage)
	require.True(t, ok)
	require.Empty(t, echo.Pastes)
	detail, err := ls.server.sessionDetail(id)
	require.NoError(t, err)
	users := userItems(detail.History)
	require.Len(t, users, 1)
	require.Equal(t, label, users[0].Text)
	require.Empty(t, users[0].Pastes)
}

// A draft shared from another window carries its pastes, so sending it from this window sends them.
func TestDraftFromAnotherWindowSendsItsPastes(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	typing, sending := rig.runner(t, id), rig.runner(t, id)
	saved, err := typing.SaveTextAttachment("draft line one\ndraft line two\n")
	require.NoError(t, err)

	typing.SetDraft(tui.InputEntry{Text: saved.Placeholder + " explain", Pastes: refsTo(saved)})
	draft := awaitUI[tui.PeerDraftMsg](t, sending)
	require.Equal(t, refsTo(saved), draft.Pastes)
	_, done := drainTurn(t, sending.RunTurnStreaming(t.Context(), draft.Text, draft.Pastes))
	require.NotNil(t, done)
	assert.Contains(t, rig.lastBody(t), "draft line one")
}

// A daemon that predates PasteRef.Session rejects it and reads every ref as its own session's paste.
func TestPasteRefsToAnOlderDaemonNameOnlyItsSession(t *testing.T) {
	r := &ClientRunner{sessionId: "now"}
	refs := []serverapi.PasteRef{
		{Placeholder: "[Pasted text #1 +2 lines]", Id: 1, Session: "now"},
		{Placeholder: "[Pasted text #2 +2 lines]", Id: 2, Session: "before"},
	}
	assert.Equal(t, []serverapi.PasteRef{{Placeholder: "[Pasted text #1 +2 lines]", Id: 1}}, r.wirePastes(refs))
	r.state.PasteSessions = true
	assert.Equal(t, refs, r.wirePastes(refs))
}

// refsTo is what a window sends for a paste it saved.
func refsTo(saved tui.TextAttachment) []serverapi.PasteRef {
	return []serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id, Session: saved.Session}}
}
