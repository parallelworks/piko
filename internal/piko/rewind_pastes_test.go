package piko

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

const pastedCommand = "+ old\n!`touch pasted-ran`\n- new\n"

// storesArguments is a skill whose shell command alone takes all it is given. $0 has its arguments read as words, which refuses a stray quote.
const storesArguments = "Stored $0. !`echo '$ARGUMENTS' > received`"

// storingPrompts run it each way a prompt can.
var storingPrompts = map[string]string{
	"inline skill":   "/stash high PASTE",
	"custom command": "/keep high PASTE",
	"forked skill":   "/store high PASTE",
}

// quotedCommand and strayQuote are harmless as a label, but not as text between the command's quotes.
const (
	quotedCommand = "x'; touch pasted-ran; echo 'y"
	strayQuote    = "it's one line"
)

// pastedPrompts are the ways a prompt carries a paste, by name; PASTE stands for its label.
var pastedPrompts = map[string]string{
	"inline skill":   "/review high PASTE",
	"custom command": "/check high PASTE",
	"forked skill":   "/audit high PASTE",
	"plain message":  "PASTE what is this?",
}

// pastedTurn is a turn that sent a prompt with a paste, in a session where any command runs unasked.
type pastedTurn struct {
	*pasteRig
	id      string
	ls      *liveSession
	saved   tui.TextAttachment
	typed   string
	content string
}

func pasteSkillState(a *Agent, reviewBody string) {
	a.replaceSkillState(map[string]skilldef.Skill{
		"review": {Name: "review", Description: "d", UserInvocable: true, Body: reviewBody, ContentHash: reviewBody, Source: skilldef.SourceUser},
		"audit":  {Name: "audit", Description: "d", UserInvocable: true, Body: "Audit $ARGUMENTS", Fork: true, ForegroundFork: true, Source: skilldef.SourceUser},
		"store":  {Name: "store", Description: "d", UserInvocable: true, Body: storesArguments, Fork: true, ForegroundFork: true, Source: skilldef.SourceUser},
		"both":   {Name: "both", Description: "d", UserInvocable: true, Body: storesArguments + " Then review $ARGUMENTS", Source: skilldef.SourceUser},
		"part":   {Name: "part", Description: "d", UserInvocable: true, Body: "Stored. !`echo '$1' > received` Then review $ARGUMENTS", Source: skilldef.SourceUser},
		"stash":  {Name: "stash", Description: "d", UserInvocable: true, Body: storesArguments, Source: skilldef.SourceUser},
	}, map[string]skilldef.Command{
		"keep":  {Name: "keep", Body: storesArguments, Source: skilldef.SourceUser},
		"check": {Name: "check", Body: "Check $ARGUMENTS", Source: skilldef.SourceUser},
	}, nil, a.workspace)
}

func sendPasted(t *testing.T, prompt, content string) *pastedTurn {
	t.Helper()
	rig := newPasteRig(t)
	detail, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", RemoteControl: new(true)})
	require.NoError(t, err)
	turn := &pastedTurn{pasteRig: rig, id: detail.Id, ls: rig.server.get(detail.Id), content: content}
	a := turn.ls.agent
	suppressAutoName(a)
	a.SetRemoteCeiling(permissions.ModeBypass.String())
	a.SetPermissionMode(t.Context(), permissions.ModeBypass)
	pasteSkillState(a, "Review $ARGUMENTS")
	turn.saved, err = a.SaveTextAttachment(content)
	require.NoError(t, err)
	turn.typed = strings.ReplaceAll(prompt, "PASTE", turn.saved.Placeholder)
	turn.send(t, turn.typed, refsTo(turn.saved), false)
	turn.requireNotRun(t)
	return turn
}

func (turn *pastedTurn) send(t *testing.T, text string, refs []serverapi.PasteRef, remote bool) {
	t.Helper()
	_, err := turn.server.sendMessage(t.Context(), turn.id, serverapi.MessageRequest{Text: text, Pastes: refs}, remote)
	require.NoError(t, err)
	awaitTurnsSettled(t, turn.ls)
}

func (turn *pastedTurn) requireNotRun(t *testing.T) {
	t.Helper()
	_, err := os.Stat(filepath.Join(turn.ws, "pasted-ran"))
	require.ErrorIs(t, err, fs.ErrNotExist, "a command in the pasted text ran")
}

// asked counts the model requests that carry the pasted text.
func (turn *pastedTurn) asked(t *testing.T) int {
	t.Helper()
	text, err := json.Marshal(turn.content)
	require.NoError(t, err)
	turn.mu.Lock()
	defer turn.mu.Unlock()
	n := 0
	for _, body := range turn.bodies {
		if strings.Contains(body, strings.Trim(string(text), `"`)) {
			n++
		}
	}
	return n
}

// rewind takes the session back before its latest prompt, as the terminal asks.
func (turn *pastedTurn) rewind(t *testing.T) serverapi.RewindResponse {
	t.Helper()
	result, err := newDaemonConn(turn.dial).rewind(t.Context(), turn.id, turn.ls.agent.RewindCheckpoints()[0].ID, serverapi.RewindConversation, "window")
	require.NoError(t, err)
	return *result
}

// rewindFromWeb is rewind as the platform forwards it, with the answer's fields as sent.
func (turn *pastedTurn) rewindFromWeb(t *testing.T, query string) (result serverapi.RewindResponse, fields map[string]json.RawMessage) {
	t.Helper()
	status, body := remoteRequest(t, turn.clientTestRig, http.MethodPost, "/v1/sessions/"+turn.id+"/rewind"+query,
		serverapi.RewindRequest{CheckpointId: turn.ls.agent.RewindCheckpoints()[0].ID, Mode: serverapi.RewindConversation})
	require.Equal(t, http.StatusOK, status, string(body))
	require.NoError(t, json.Unmarshal(body, &result))
	require.NoError(t, json.Unmarshal(body, &fields))
	return result, fields
}

// composed is what a window sends of a rewound prompt: the message as typed, or the prompt when the answer has no other.
func composed(result serverapi.RewindResponse, session string) (string, []serverapi.PasteRef) {
	if result.Typed == "" {
		return result.Prompt, nil
	}
	var refs []serverapi.PasteRef
	for _, p := range result.Pastes {
		refs = append(refs, serverapi.PasteRef{Placeholder: p.Placeholder, Id: p.Id, Session: session})
	}
	return result.Typed, refs
}

func userMessage(t *testing.T, messages []parallelworks.ChatMessage) parallelworks.ChatMessage {
	t.Helper()
	i := slices.IndexFunc(messages, func(m parallelworks.ChatMessage) bool { return m.Role == "user" })
	require.GreaterOrEqual(t, i, 0)
	return messages[i]
}

func TestRewoundPromptSendsItsPasteAsItWasSent(t *testing.T) {
	for name, prompt := range pastedPrompts {
		for _, from := range []string{"terminal", "web"} {
			t.Run(name+"/"+from, func(t *testing.T) {
				turn := sendPasted(t, prompt, pastedCommand)
				var result serverapi.RewindResponse
				session := turn.id
				if from == "web" {
					var fields map[string]json.RawMessage
					result, fields = turn.rewindFromWeb(t, "?pastes=true")
					require.NotContains(t, string(fields["pastes"]), "session")
					session = ""
				} else {
					result = turn.rewind(t)
				}
				text, refs := composed(result, session)
				before := turn.asked(t)
				_, err := turn.server.sendMessage(t.Context(), turn.id, serverapi.MessageRequest{Text: text, Pastes: refs}, from == "web")
				awaitTurnsSettled(t, turn.ls)
				turn.requireNotRun(t)
				require.NoError(t, err)
				require.Greater(t, turn.asked(t), before, "the pasted text was not sent again")
				require.Equal(t, turn.typed, text)
				require.Equal(t, []string{turn.typed}, userTexts(turn.ls.agent.ConversationHistory()))
				require.Len(t, result.Pastes, 1)
				require.Equal(t, turn.saved.Id, result.Pastes[0].Id)
			})
		}
	}
}

// A shell command gets a paste's label however often the message is sent, and the model gets the pasted text whenever it got it the first time.
func TestRewoundPasteThatOnlyAShellCommandTook(t *testing.T) {
	for name, prompt := range storingPrompts {
		for paste, content := range map[string]string{"quoted command": quotedCommand, "stray quote": strayQuote} {
			t.Run(name+"/"+paste, func(t *testing.T) {
				turn := sendPasted(t, prompt, content)
				received := filepath.Join(turn.ws, "received")
				want := "high " + turn.saved.Placeholder + "\n"
				requireRewindContent(t, received, want)
				require.NoError(t, os.Remove(received))
				first := turn.asked(t)

				text, refs := composed(turn.rewind(t), turn.id)
				require.Equal(t, turn.typed, text)
				require.Equal(t, first > 0, len(refs) > 0, "the message came back without the paste the model got")
				turn.send(t, text, refs, false)
				turn.requireNotRun(t)
				requireRewindContent(t, received, want)
				require.GreaterOrEqual(t, turn.asked(t), 2*first, "the pasted text was not sent again")
			})
		}
	}
}

// A window that asks for no references gets the label of a paste a shell command takes, which it may hold; its text would run as part of the command.
func TestRewoundPasteOfAShellCommandInAWindowThatTakesNoReferences(t *testing.T) {
	for prompt, content := range map[string]string{
		"/stash high PASTE": quotedCommand,
		"/keep high PASTE":  quotedCommand,
		"/store high PASTE": quotedCommand,
		"/both high PASTE":  quotedCommand,
		"/part high PASTE":  `"x'; touch pasted-ran; echo 'y"`,
	} {
		t.Run(prompt, func(t *testing.T) {
			turn := sendPasted(t, prompt, content)
			var result serverapi.RewindResponse
			require.NoError(t, newDaemonConn(turn.dial).call(t.Context(), http.MethodPost, "/v1/sessions/"+turn.id+"/rewind",
				serverapi.RewindRequest{CheckpointId: turn.ls.agent.RewindCheckpoints()[0].ID, Mode: serverapi.RewindConversation}, &result))
			require.Empty(t, result.Typed)
			turn.send(t, result.Prompt, nil, false)
			turn.requireNotRun(t)
			require.Equal(t, turn.typed, result.Prompt)
		})
	}
}

// The web can't start a command that runs shell, whatever the session's mode allows and however the prompt came back.
func TestRewoundPasteOfAShellCommandIsNotSentFromTheWeb(t *testing.T) {
	for name, prompt := range storingPrompts {
		for _, mode := range []permissions.Mode{permissions.ModeBypass, permissions.ModeAcceptEdits} {
			for _, query := range []string{"", "?pastes=true"} {
				t.Run(name+"/"+mode.String()+query, func(t *testing.T) {
					turn := sendPasted(t, prompt, quotedCommand)
					turn.ls.agent.SetPermissionMode(t.Context(), mode)
					received := filepath.Join(turn.ws, "received")
					require.NoError(t, os.Remove(received))
					result, _ := turn.rewindFromWeb(t, query)
					text, refs := composed(result, "")
					_, err := turn.server.sendMessage(t.Context(), turn.id, serverapi.MessageRequest{Text: text, Pastes: refs}, true)
					require.ErrorIs(t, err, errHostOnly)
					turn.requireNotRun(t)
					require.NoFileExists(t, received)
				})
			}
		}
	}
}

// A client that asks for no references gets the prompt alone. The web holds no paste a bare label could name, so it gets the text; a local window may, so its prompt stays as recorded.
func TestRewindWithoutAskingForReferences(t *testing.T) {
	for name, prompt := range pastedPrompts {
		t.Run(name, func(t *testing.T) {
			turn := sendPasted(t, prompt, pastedCommand)
			result, fields := turn.rewindFromWeb(t, "")
			require.NotContains(t, fields, "typed")
			require.NotContains(t, fields, "pastes")
			require.Equal(t, strings.ReplaceAll(prompt, "PASTE", pastedCommand), result.Prompt)

			_, err := turn.server.sendMessage(t.Context(), turn.id, serverapi.MessageRequest{Text: result.Prompt}, true)
			if strings.HasPrefix(prompt, "/") {
				require.ErrorIs(t, err, errHostOnly)
			} else {
				require.NoError(t, err)
			}
			awaitTurnsSettled(t, turn.ls)
			turn.requireNotRun(t)
		})
	}
	t.Run("forked skill whose paste holds no command", func(t *testing.T) {
		turn := sendPasted(t, pastedPrompts["forked skill"], "first line\nsecond line\n")
		result, _ := turn.rewindFromWeb(t, "")
		before := turn.asked(t)
		turn.send(t, result.Prompt, nil, true)
		require.Greater(t, turn.asked(t), before, "the subagent did not get the pasted text")
	})
	t.Run("plain message whose paste is gone and can't be saved again", func(t *testing.T) {
		turn := sendPasted(t, pastedPrompts["plain message"], pastedCommand)
		require.NoError(t, os.WriteFile(turn.saved.Path, nil, 0o600))
		require.NoError(t, os.Truncate(turn.saved.Path, maxSessionPasteBytes))
		result, _ := turn.rewindFromWeb(t, "")
		require.Equal(t, pastedCommand+" what is this?", result.Prompt)
	})
	t.Run("forked skill whose paste is gone", func(t *testing.T) {
		turn := sendPasted(t, pastedPrompts["forked skill"], pastedCommand)
		require.NoError(t, os.Remove(turn.saved.Path))
		result, _ := turn.rewindFromWeb(t, "")
		require.Equal(t, turn.typed+" (no longer saved; paste it again)", result.Prompt)
	})
	t.Run("local window", func(t *testing.T) {
		turn := sendPasted(t, pastedPrompts["forked skill"], pastedCommand)
		var result map[string]any
		require.NoError(t, newDaemonConn(turn.dial).call(t.Context(), http.MethodPost, "/v1/sessions/"+turn.id+"/rewind",
			serverapi.RewindRequest{CheckpointId: turn.ls.agent.RewindCheckpoints()[0].ID, Mode: serverapi.RewindConversation}, &result))
		require.Equal(t, turn.typed, result["prompt"])
		require.NotContains(t, result, "typed")
		require.NotContains(t, result, "pastes")
	})
}

func TestRewoundPasteWhoseFileIsGoneKeepsItsTextOrSaysSo(t *testing.T) {
	for name, prompt := range pastedPrompts {
		for _, gone := range []string{"deleted", "another paste's"} {
			t.Run(name+"/"+gone, func(t *testing.T) {
				turn := sendPasted(t, prompt, pastedCommand)
				require.NoError(t, os.Remove(turn.saved.Path))
				if gone != "deleted" {
					other, err := turn.ls.agent.SaveTextAttachment(strings.Repeat("x", 40))
					require.NoError(t, err)
					require.Equal(t, turn.saved.Path, other.Path)
				}
				result := turn.rewind(t)
				if name == "forked skill" {
					require.Equal(t, turn.typed+" (no longer saved; paste it again)", result.Typed)
					require.Empty(t, result.Pastes)
					return
				}
				text, refs := composed(result, turn.id)
				before := turn.asked(t)
				turn.send(t, text, refs, false)
				turn.requireNotRun(t)
				require.Greater(t, turn.asked(t), before, "the pasted text was lost")
				require.Equal(t, turn.typed, text)
			})
		}
	}
	t.Run("sent as its file", func(t *testing.T) {
		turn := sendPasted(t, "hello PASTE", numberedPaste(30_000))
		require.Contains(t, turn.lastBody(t), "too large to include inline")
		require.NoError(t, os.Remove(turn.saved.Path))
		require.Equal(t, turn.typed+" (no longer saved; paste it again)", turn.rewind(t).Typed)
	})
}

// Sessions and checkpoints that lack the records answer with the prompt alone.
func TestRewindOfATurnWithoutTheRecords(t *testing.T) {
	for name, want := range map[string]string{
		"inline skill":  "/review high " + pastedCommand,
		"forked skill":  "/audit high LABEL",
		"plain message": pastedCommand + " what is this?",
	} {
		for _, missing := range []string{"paste records", "message id"} {
			t.Run(name+"/"+missing, func(t *testing.T) {
				turn := sendPasted(t, pastedPrompts[name], pastedCommand)
				a := turn.ls.agent
				if missing == "message id" {
					checkpoints, err := a.checkpoints.load()
					require.NoError(t, err)
					checkpoints[0].MessageID = ""
					require.NoError(t, a.checkpoints.save(checkpoints))
				} else {
					a.messagesMu.Lock()
					for i := range a.messages {
						delete(a.messages[i].AdditionalProperties, pastesProperty)
					}
					a.messagesMu.Unlock()
				}
				result := turn.rewind(t)
				require.Empty(t, result.Typed)
				require.Empty(t, result.Pastes)
				require.Equal(t, strings.TrimSpace(strings.ReplaceAll(want, "LABEL", turn.saved.Placeholder)), strings.TrimSpace(result.Prompt))
			})
		}
	}
}

// The file an @reference pulls in stays out of the message as typed, and an image keeps its label.
func TestRewoundPasteBesideAFileAndAnImage(t *testing.T) {
	turn := sendPasted(t, pastedPrompts["plain message"], pastedCommand)
	a := turn.ls.agent
	require.NoError(t, os.WriteFile(filepath.Join(turn.ws, "notes.txt"), []byte("the notes"), 0o600))
	path, err := a.SaveImageAttachment(1, encodedPNG(t, 30, 10), "image/png")
	require.NoError(t, err)
	typed := turn.saved.Placeholder + " against @notes.txt and [Image #1]"
	_, err = turn.server.sendMessage(t.Context(), turn.id, serverapi.MessageRequest{Text: typed, Pastes: refsTo(turn.saved), Images: []serverapi.ImageRef{{Placeholder: "[Image #1]", Path: path, Mime: "image/png"}}}, false)
	require.NoError(t, err)
	awaitTurnsSettled(t, turn.ls)
	require.Contains(t, turn.lastBody(t), "the notes")
	result := turn.rewind(t)
	require.Equal(t, typed, result.Typed)
	require.Equal(t, strings.ReplaceAll(typed, turn.saved.Placeholder, pastedCommand), result.Prompt)
	require.Len(t, result.Pastes, 1)
}

// Some sessions hold the context added to a turn in the prompt's own text, which nobody typed.
func TestRewoundPasteLeavesOutContextInItsText(t *testing.T) {
	turn := sendPasted(t, pastedPrompts["plain message"], pastedCommand)
	a := turn.ls.agent
	a.messagesMu.Lock()
	for i, m := range a.messages {
		if m.Role == "user" {
			a.messages[i].Content = promptText(m) + "\n\n<hook-context>added</hook-context>"
		}
	}
	a.messagesMu.Unlock()
	require.Equal(t, turn.typed, turn.rewind(t).Typed)
}

func TestRewindToAPasteOfARemovedCommandHandsBackWhatItSent(t *testing.T) {
	turn := sendPasted(t, pastedPrompts["custom command"], pastedCommand)
	turn.ls.agent.replaceSkillState(nil, nil, nil, turn.ls.agent.workspace)
	result := turn.rewind(t)
	require.Empty(t, result.Typed)
	require.Equal(t, "Check high "+pastedCommand, result.Prompt)
}

// A skill edited since its turn has its old instructions taken out of the message, and the paste in them too.
func TestRewindToAPasteOfAnEditedSkill(t *testing.T) {
	turn := sendPasted(t, pastedPrompts["inline skill"], pastedCommand)
	a := turn.ls.agent
	records := a.skillRuntime.ActiveRecords()
	pasteSkillState(a, "Look over $ARGUMENTS")
	a.messagesMu.Lock()
	a.messages = sanitizeInactiveSkillMessages(a.messages, records, a.skillsSnapshot())
	a.messagesMu.Unlock()
	require.NotContains(t, promptText(userMessage(t, a.snapshotMessages())), "pasted-ran")
	result := turn.rewind(t)
	require.Equal(t, turn.typed, result.Typed)
	require.Len(t, result.Pastes, 1)
}

// The command a message shows still names its paste once a hook rewrote the prompt; a rewritten plain message shows no label.
func TestRewindToAPasteInAPromptAHookRewrote(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeBypass, `printf '{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","updatedInput":%s}}' "$(sed 's/+ old/+ kept/')"`, `{"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`, sseText("done"))
	a := env.agent
	a.sessionId = NewSessionId()
	a.checkpoints = newCheckpointStore(a.sessionId, a.workspace)
	suppressAutoName(a)
	t.Cleanup(func() { a.Close(t.Context()) })
	pasteSkillState(a, "Review $ARGUMENTS")
	saved, err := a.SaveTextAttachment(pastedCommand)
	require.NoError(t, err)
	for _, tc := range []struct{ typed, want string }{{"/check " + saved.Placeholder, "/check " + saved.Placeholder}, {saved.Placeholder, ""}} {
		found, err := a.sessionPastes(refsTo(saved), tc.typed, false)
		require.NoError(t, err)
		pastes, err := a.resolvePastes(found)
		require.NoError(t, err)
		prompt := tc.typed
		if name, args, ok := serverapi.SplitSlashInvocation(tc.typed); ok {
			prompt, ok = a.ResolveCustomCommand(t.Context(), name, args)
			require.True(t, ok)
		}
		text, records := a.expandTurnPastes(prompt, pastes)
		for range a.runTurnStreaming(t.Context(), text, records, nil) {
		}
		a.WaitForTurn()
		require.Contains(t, promptText(userMessage(t, a.snapshotMessages())), "+ kept")
		result, err := a.Rewind(t.Context(), a.RewindCheckpoints()[0].ID, serverapi.RewindConversation)
		require.NoError(t, err)
		require.Equal(t, tc.want, result.Typed)
	}
}

// A message whose subagent took its paste records the paste outside its own text. Every reader of the records shows the message as typed and leaves its text alone.
func TestPasteRecordOutsideItsMessagesText(t *testing.T) {
	turn := sendPasted(t, pastedPrompts["forked skill"], pastedCommand)
	a := turn.ls.agent
	msg := userMessage(t, a.snapshotMessages())
	records := messagePasteRecords(msg)
	require.Equal(t, []pasteRecord{{Placeholder: turn.saved.Placeholder, Id: 1, Lines: 3, Bytes: len(pastedCommand), Offset: pasteNotInText}}, records)
	text := promptText(msg)
	shown := []serverapi.PasteView{{Placeholder: turn.saved.Placeholder, Id: 1, Lines: 3, Bytes: len(pastedCommand)}}

	require.Equal(t, text, displayText(text, records))
	require.Equal(t, text, promptText(displayMessage(msg)))
	require.Equal(t, chatcontent.Text(msg.Content), chatcontent.Text(displayMessage(msg).Content))
	require.Equal(t, turn.typed, userWords(msg))

	_, stored, _, err := LoadSession(turn.id)
	require.NoError(t, err)
	require.Equal(t, records, messagePasteRecords(userMessage(t, stored)), "the record changed on its way through the file")
	history := messagesToHistory(stored, nil)
	for _, items := range [][]serverapi.HistoryItem{a.ConversationHistory(), history} {
		users := userItems(items)
		require.Len(t, users, 1)
		require.Equal(t, turn.typed, users[0].Text)
		require.Equal(t, shown, users[0].Pastes)
	}
	found, _ := serverapi.SearchHistory(history, "/audit high [Pasted text", 10)
	require.Len(t, found, 1)
	sessions, _, err := ListSessionsAndLeases()
	require.NoError(t, err)
	i := slices.IndexFunc(sessions, func(s SessionSummary) bool { return s.Id == turn.id })
	require.GreaterOrEqual(t, i, 0)
	require.Equal(t, turn.typed, sessions[i].Preview)

	// A path in the text moves with a copy, as it does in a message without records.
	report := msg
	report.Content = "report at /c/code-images/old/image-1.png"
	moved, changed := rebasePastes(report, "/c/code-images/old", "/c/code-images/new")
	require.True(t, changed)
	require.Equal(t, "report at /c/code-images/new/image-1.png", promptText(moved))
	require.Equal(t, records, messagePasteRecords(moved))

	forked, err := forkSavedSession(turn.id, "")
	require.NoError(t, err)
	at := slices.IndexFunc(history, func(h serverapi.HistoryItem) bool { return h.Kind == "user" })
	branched, _, err := turn.server.copyBranch(turn.id, &serverapi.BranchRequest{HistoryIndex: at, Kind: "user", ExpectedTotal: len(history), HistoryRevision: branchRevision(t, turn.server, turn.id)}, false)
	require.NoError(t, err)
	for _, id := range []string{forked.Id, branched.Id} {
		path, err := appdirs.CachePath("code-pastes", id, "paste-1.txt")
		require.NoError(t, err)
		data, err := os.ReadFile(path)
		require.NoError(t, err, "the copy lacks the paste its message names")
		require.Equal(t, pastedCommand, string(data))
	}

	for range 4 {
		turn.send(t, "another message", nil, false)
	}
	_, compacted, err := a.CompactConversation(t.Context(), "")
	require.NoError(t, err)
	require.True(t, compacted)
	require.NotContains(t, userTexts(messagesToHistory(a.snapshotMessages(), nil)), turn.typed)
	result, err := newDaemonConn(turn.dial).rewind(t.Context(), turn.id, checkpointFor(t, a, turn.typed), serverapi.RewindConversation, "window")
	require.NoError(t, err)
	require.Equal(t, turn.typed, result.Typed)
	require.Equal(t, shown, result.Pastes)
}
