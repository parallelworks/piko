package piko

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testhome"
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
		"review":  {Name: "review", Description: "d", UserInvocable: true, Body: reviewBody, ContentHash: reviewBody, Source: skilldef.SourceUser},
		"audit":   {Name: "audit", Description: "d", UserInvocable: true, Body: "Audit $ARGUMENTS", Fork: true, ForegroundFork: true, Source: skilldef.SourceUser},
		"store":   {Name: "store", Description: "d", UserInvocable: true, Body: storesArguments, Fork: true, ForegroundFork: true, Source: skilldef.SourceUser},
		"both":    {Name: "both", Description: "d", UserInvocable: true, Body: storesArguments + " Then review $ARGUMENTS", Source: skilldef.SourceUser},
		"seventh": {Name: "seventh", Description: "d", UserInvocable: true, Body: "Stored. !`echo '$7'` Then review $ARGUMENTS", Source: skilldef.SourceUser},
		"part":    {Name: "part", Description: "d", UserInvocable: true, Body: "Stored. !`echo '$1' > received` Then review $ARGUMENTS", Source: skilldef.SourceUser},
		"stash":   {Name: "stash", Description: "d", UserInvocable: true, Body: storesArguments, Source: skilldef.SourceUser},
	}, map[string]skilldef.Command{
		"keep":  {Name: "keep", Body: storesArguments, Source: skilldef.SourceUser},
		"lead":  {Name: "lead", Body: "$ARGUMENTS is what to look at.", Source: skilldef.SourceUser},
		"check": {Name: "check", Body: "Check $ARGUMENTS", Source: skilldef.SourceUser},
	}, nil, a.workspace)
}

// sendPasted sends prompt with content pasted in it, once each prepare has set the session up.
func sendPasted(t *testing.T, prompt, content string, prepare ...func(*pastedTurn)) *pastedTurn {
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
	for _, fn := range prepare {
		fn(turn)
	}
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

// rewindFromOlderWindow is rewind from a terminal that asks for no references.
func (turn *pastedTurn) rewindFromOlderWindow(t *testing.T) serverapi.RewindResponse {
	t.Helper()
	var result serverapi.RewindResponse
	require.NoError(t, newDaemonConn(turn.dial).call(t.Context(), http.MethodPost, "/v1/sessions/"+turn.id+"/rewind",
		serverapi.RewindRequest{CheckpointId: turn.ls.agent.RewindCheckpoints()[0].ID, Mode: serverapi.RewindConversation}, &result))
	require.Empty(t, result.Typed)
	require.Empty(t, result.Pastes)
	return result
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

// A window that asks for no references gets the label, which it may hold, of a paste whose text would run something once it is typed.
func TestRewoundPasteInAWindowThatTakesNoReferences(t *testing.T) {
	for name, tc := range map[string]struct{ prompt, content string }{
		"only an inline skill's command takes it": {"/stash high PASTE", quotedCommand},
		"only a custom command's shell takes it":  {"/keep high PASTE", quotedCommand},
		"only a forked skill's command takes it":  {"/store high PASTE", quotedCommand},
		"a command and the skill take it":         {"/both high PASTE", quotedCommand},
		"a command takes one word of it":          {"/part high PASTE", `"x'; touch pasted-ran; echo 'y"`},
		"a command takes a word the label lacks":  {"/seventh PASTE", `a b c d e f g "x'; touch pasted-ran; echo 'y"`},
		"placeholder in a skill's paste":          {"/review high PASTE", pastedCommand},
		"placeholder in a command's paste":        {"/check high PASTE", pastedCommand},
		"message whose paste names a skill":       {"PASTE", "/review !`touch pasted-ran`"},
		"message whose paste names one later":     {"PASTE what is this?", "\n /review first\n!`touch pasted-ran`\n"},
		"message whose paste is a shell command":  {"PASTE", "!touch pasted-ran"},
		"message whose paste clears the session":  {"PASTE", "/clear\nand start over"},
		"message whose paste allows a command":    {"PASTE what is this?", "/permissions allow Bash(touch *)\n"},
	} {
		for _, mode := range []permissions.Mode{permissions.ModeBypass, permissions.ModeAcceptEdits} {
			t.Run(name+"/"+mode.String(), func(t *testing.T) {
				turn := sendPasted(t, tc.prompt, tc.content)
				turn.ls.agent.SetPermissionMode(t.Context(), mode)
				result := turn.rewindFromOlderWindow(t)
				_, err := turn.server.sendMessage(t.Context(), turn.id, serverapi.MessageRequest{Text: result.Prompt}, false)
				awaitTurnsSettled(t, turn.ls)
				turn.requireNotRun(t)
				require.NoError(t, err)
				require.Equal(t, turn.typed, result.Prompt)
			})
		}
	}
	t.Run("text that runs nothing", func(t *testing.T) {
		turn := sendPasted(t, "/review high PASTE", "first line\nsecond line")
		require.Equal(t, "/review high first line\nsecond line", turn.rewindFromOlderWindow(t).Prompt)
		turn = sendPasted(t, "PASTE", "/etc/passwd is odd")
		require.Equal(t, "/etc/passwd is odd", turn.rewindFromOlderWindow(t).Prompt)
	})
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
	t.Run("forked skill whose paste no longer fits", func(t *testing.T) {
		turn := sendPasted(t, pastedPrompts["forked skill"], numberedPaste(2000))
		setContextWindow(turn.ls.agent, 10_000)
		turn.ls.agent.setToolsDisabled(true)
		result, _ := turn.rewindFromWeb(t, "")
		require.Contains(t, result.Prompt, "too large to include inline", "the web got a bare label and no word of the paste")
	})
	t.Run("local window", func(t *testing.T) {
		turn := sendPasted(t, pastedPrompts["forked skill"], pastedCommand)
		require.Equal(t, turn.typed, turn.rewindFromOlderWindow(t).Prompt)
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

// A removed command hands back what it sent, its paste by reference: the pasted text could open with the name of another.
func TestRewindToAPasteOfARemovedCommandHandsBackWhatItSent(t *testing.T) {
	const content = "/review !`touch pasted-ran`\nand the rest"
	for _, mode := range []permissions.Mode{permissions.ModeBypass, permissions.ModeAcceptEdits} {
		for _, window := range []string{"terminal", "older terminal", "web"} {
			t.Run(mode.String()+"/"+window, func(t *testing.T) {
				turn := sendPasted(t, "/lead PASTE", content)
				a := turn.ls.agent
				a.SetPermissionMode(t.Context(), mode)
				skills, _, _ := a.skillStateSnapshot()
				a.replaceSkillState(skills, nil, nil, a.workspace)
				before, want := turn.asked(t), turn.saved.Placeholder+" is what to look at."
				switch window {
				case "terminal":
					text, refs := composed(turn.rewind(t), turn.id)
					turn.send(t, text, refs, false)
					turn.requireNotRun(t)
					require.Equal(t, want, text)
					require.Greater(t, turn.asked(t), before, "the pasted text was not sent again")
				case "older terminal":
					text := turn.rewindFromOlderWindow(t).Prompt
					turn.send(t, text, nil, false)
					turn.requireNotRun(t)
					require.Equal(t, want, text)
				default:
					result, _ := turn.rewindFromWeb(t, "")
					require.Equal(t, content+" is what to look at.", result.Prompt)
					_, err := turn.server.sendMessage(t.Context(), turn.id, serverapi.MessageRequest{Text: result.Prompt}, true)
					require.ErrorIs(t, err, errHostOnly)
					turn.requireNotRun(t)
				}
			})
		}
	}
}

// A subagent took what a forked skill was given, so its message holds only a notice for the model.
func TestRewindToARemovedForkedSkillHandsBackTheMessageAsTyped(t *testing.T) {
	for name, prompt := range map[string]string{"with a paste": "/audit high PASTE", "without one": "/audit high"} {
		t.Run(name, func(t *testing.T) {
			turn := sendPasted(t, prompt, pastedCommand)
			a := turn.ls.agent
			require.Contains(t, promptText(userMessage(t, a.snapshotMessages())), "[/audit runs as a subagent")
			a.replaceSkillState(nil, nil, nil, a.workspace)
			result := turn.rewind(t)
			require.Equal(t, turn.typed, result.Prompt)
			text, refs := composed(result, turn.id)
			require.Equal(t, turn.typed, text)
			require.Equal(t, strings.Contains(prompt, "PASTE"), len(refs) == 1)
			_, err := turn.server.sendMessage(t.Context(), turn.id, serverapi.MessageRequest{Text: text, Pastes: refs}, false)
			require.ErrorContains(t, err, "unknown command /audit")
		})
	}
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
		if tc.want != "" {
			require.Equal(t, []serverapi.PasteView{{Placeholder: saved.Placeholder, Id: saved.Id, Lines: 3, Bytes: len(pastedCommand)}}, result.Pastes)
		}
	}
}

// What a prompt hook takes out of a paste stays out of the history and a rewind's answer, while the message still sends the paste again, through the hook.
func TestTextAPromptHookTookOutOfAPasteIsNotHandedBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook needs bash")
	}
	const content = "token SECRET-VALUE\nsecond line\n"
	for name, prompt := range pastedPrompts {
		for _, query := range []string{"", "?pastes=true"} {
			t.Run(name+query, func(t *testing.T) {
				turn := sendPasted(t, prompt, content, func(turn *pastedTurn) {
					script := filepath.Join(t.TempDir(), "hook.sh")
					require.NoError(t, os.WriteFile(script, []byte("#!/bin/bash\n"+`printf '{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","updatedInput":%s}}' "$(sed 's/SECRET-VALUE/REDACTED/')"`+"\n"), 0o755))
					testhome.WriteJSON(t, filepath.Join(turn.ws, ".agents", "settings.json"), map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{map[string]any{"command": script}}}}}})
					attachTrustedHooks(t, turn.ws, turn.ls.agent)
				})
				require.True(t, turn.sawInRequest("REDACTED"))
				require.False(t, turn.sawInRequest("SECRET-VALUE"), "the hook did not run")
				answered := func(method, path string, in any) string {
					status, body := remoteRequest(t, turn.clientTestRig, method, "/v1/sessions/"+turn.id+path, in)
					require.Equal(t, http.StatusOK, status, "%s: %s", path, body)
					require.NotContains(t, string(body), "SECRET-VALUE", path)
					return string(body)
				}
				detail, err := turn.server.sessionDetail(turn.id)
				require.NoError(t, err)
				at := slices.IndexFunc(detail.History, func(h serverapi.HistoryItem) bool { return h.Kind == "user" })
				page := fmt.Sprintf("before=%d&prefix=%s", len(detail.History), url.QueryEscape(detail.HistoryRevision))
				answered(http.MethodGet, "", nil)
				answered(http.MethodGet, "/transcript", nil)
				answered(http.MethodGet, "/history?"+page, nil)
				answered(http.MethodGet, "/checkpoints?timelines=true", nil)
				require.NotContains(t, answered(http.MethodGet, "/search?q=answer&"+page, nil), `"matches":[]`)
				require.Contains(t, answered(http.MethodGet, "/search?q=SECRET&"+page, nil), `"matches":[]`)
				answered(http.MethodPost, "/branch", serverapi.BranchRequest{HistoryIndex: at, Kind: "user", ExpectedTotal: len(detail.History), HistoryRevision: detail.HistoryRevision})
				_, stored, _, err := LoadSession(turn.id)
				require.NoError(t, err)
				saved, err := json.Marshal(messagesToHistory(stored, nil))
				require.NoError(t, err)
				require.NotContains(t, string(saved), "SECRET-VALUE")

				answered(http.MethodPost, "/rewind"+query, serverapi.RewindRequest{CheckpointId: turn.ls.agent.RewindCheckpoints()[0].ID, Mode: serverapi.RewindConversation})
			})
		}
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
	for _, why := range []int{pasteNotInText, pasteRewritten} {
		report := msg
		report.AdditionalProperties = maps.Clone(msg.AdditionalProperties)
		markPasteRecords(&report, pastesNotInText(records, why))
		report.Content = "report at /c/code-images/old/image-1.png"
		moved, changed := rebasePastes(report, "/c/code-images/old", "/c/code-images/new")
		require.True(t, changed)
		require.Equal(t, "report at /c/code-images/new/image-1.png", promptText(moved))
		require.Equal(t, pastesNotInText(records, why), messagePasteRecords(moved))
	}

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
