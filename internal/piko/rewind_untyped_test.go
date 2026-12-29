package piko

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

// withPromptHook has a prompt hook run edit, a sed script, on what it is given.
func withPromptHook(t *testing.T, edit string) func(*pastedTurn) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the hook needs bash")
	}
	return func(turn *pastedTurn) {
		script := filepath.Join(t.TempDir(), "hook.sh")
		require.NoError(t, os.WriteFile(script, []byte("#!/bin/bash\n"+`printf '{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","updatedInput":%s}}' "$(sed '`+edit+`')"`+"\n"), 0o755))
		writeJSON(t, filepath.Join(turn.ws, ".agents", "settings.json"), map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{map[string]any{"command": script}}}}}})
		attachTrustedHooks(t, turn.ws, turn.ls.agent)
	}
}

// enter does with text what a window does at Enter: a shell command after a !, /clear itself, or a message.
func (turn *pastedTurn) enter(t *testing.T, text string, refs []serverapi.PasteRef, web bool) {
	t.Helper()
	request := func(path string, in any) {
		if web {
			remoteRequest(t, turn.clientTestRig, http.MethodPost, "/v1/sessions/"+turn.id+path, in)
			return
		}
		require.NoError(t, newDaemonConn(turn.dial).call(t.Context(), http.MethodPost, "/v1/sessions/"+turn.id+path, in, nil))
	}
	if web {
		text = strings.TrimLeft(text, "\uFEFF")
	} else {
		input := textarea.New()
		input.SetValue(text)
		text = input.Value()
	}
	text = strings.TrimSpace(text)
	name, _, _ := serverapi.SplitSlashInvocation(text)
	switch {
	case strings.HasPrefix(text, "!"):
		request("/shell", serverapi.ShellRequest{Command: text[1:]})
	case name == "clear":
		request("/clear", serverapi.ClearRequest{})
	default:
		_, err := turn.server.sendMessage(t.Context(), turn.id, serverapi.MessageRequest{Text: text, Pastes: refs}, web)
		if web && err != nil {
			require.ErrorIs(t, err, errHostOnly)
		} else {
			require.NoError(t, err)
		}
	}
	awaitTurnsSettled(t, turn.ls)
	turn.requireNotRun(t)
	require.Equal(t, turn.id, turn.ls.currentId(), "the prompt cleared the session")
}

// rewound is what the window named gets back of the latest prompt, and what it sends of it.
func (turn *pastedTurn) rewound(t *testing.T, window string) (string, []serverapi.PasteRef) {
	t.Helper()
	switch window {
	case "terminal":
		return composed(turn.rewind(t), turn.id)
	case "older terminal":
		return turn.rewindFromOlderWindow(t).Prompt, nil
	case "web":
		result, _ := turn.rewindFromWeb(t, "")
		return result.Prompt, nil
	default:
		result, _ := turn.rewindFromWeb(t, "?pastes=true")
		return composed(result, "")
	}
}

func (turn *pastedTurn) removeCommands() {
	a := turn.ls.agent
	skills, _, _ := a.skillStateSnapshot()
	a.replaceSkillState(skills, nil, nil, a.workspace)
}

var rewindWindows = []string{"terminal", "older terminal", "web", "web with references"}

// openings are pastes that a window would take for a command once their text is typed.
var openings = map[string]string{
	"skill":                 "/review !`touch pasted-ran` SECRET-VALUE",
	"clear":                 "/clear\nSECRET-VALUE",
	"shell command":         "!touch pasted-ran # SECRET-VALUE",
	"dropped before a !":    "\n \x01\uFFFD!touch pasted-ran # SECRET-VALUE",
	"dropped inside a name": "/re\x01view !`touch pasted-ran` SECRET-VALUE",
}

// A hook's text goes back to the model as it did the first time, however often the message is rewound and sent.
func TestRewoundTextAPromptHookChangedOpensNoCommand(t *testing.T) {
	hook := withPromptHook(t, "s/SECRET-VALUE/REDACTED/")
	for name, content := range openings {
		for _, prompt := range []string{"PASTE", "/lead PASTE"} {
			for _, window := range rewindWindows {
				for _, mode := range []permissions.Mode{permissions.ModeBypass, permissions.ModeAcceptEdits} {
					t.Run(name+"/"+strings.TrimSuffix(prompt, " PASTE")+"/"+window+"/"+mode.String(), func(t *testing.T) {
						turn := sendPasted(t, prompt, content, hook)
						turn.ls.agent.SetPermissionMode(t.Context(), mode)
						turn.removeCommands()
						want := promptText(userMessage(t, turn.ls.agent.snapshotMessages()))
						require.Contains(t, want, "REDACTED")
						takesReferences := window == "terminal" || window == "web with references"
						for round := range 2 {
							text, refs := turn.rewound(t, window)
							require.NotContains(t, text, "SECRET-VALUE")
							turn.enter(t, text, refs, strings.HasPrefix(window, "web"))
							sent := promptText(userMessage(t, turn.ls.agent.snapshotMessages()))
							if takesReferences {
								require.Len(t, refs, 1)
								require.Equal(t, refs[0].Placeholder, text)
								require.Equal(t, want, sent)
							} else {
								if round == 0 {
									require.Equal(t, asMessage+want, text)
									want = strings.TrimPrefix(sent, asMessage)
								}
								require.Equal(t, asMessage+want, sent)
							}
						}
					})
				}
			}
		}
	}
}

// A removed command's text is nobody's typing either: its paste could open with a command, or the command's own text could.
func TestRewoundTextOfARemovedCommandOpensNoCommand(t *testing.T) {
	for name, content := range openings {
		for _, window := range rewindWindows {
			t.Run(name+"/"+window, func(t *testing.T) {
				turn := sendPasted(t, "/lead PASTE", content)
				turn.removeCommands()
				text, refs := turn.rewound(t, window)
				turn.enter(t, text, refs, strings.HasPrefix(window, "web"))
				if window == "web" {
					require.Equal(t, asMessage+content+" is what to look at.", text)
				} else {
					require.Equal(t, turn.saved.Placeholder+" is what to look at.", text)
				}
			})
		}
	}
	for _, prompt := range []string{"/opens PASTE", "/opens it"} {
		for _, window := range rewindWindows {
			t.Run(prompt+"/"+window, func(t *testing.T) {
				turn := sendPasted(t, prompt, "pasted", func(turn *pastedTurn) {
					skills, commands, _ := turn.ls.agent.skillStateSnapshot()
					lead := commands["lead"]
					lead.Name, lead.Body = "opens", "!touch pasted-ran # $ARGUMENTS"
					commands["opens"] = lead
					turn.ls.agent.replaceSkillState(skills, commands, nil, turn.ls.agent.workspace)
				})
				want := promptText(userMessage(t, turn.ls.agent.snapshotMessages()))
				turn.removeCommands()
				text, refs := turn.rewound(t, window)
				turn.enter(t, text, refs, strings.HasPrefix(window, "web"))
				if len(refs) == 0 {
					require.Equal(t, asMessage+want, text)
				}
				require.Contains(t, promptText(userMessage(t, turn.ls.agent.snapshotMessages())), want)
			})
		}
	}
}

// The web gets a paste's text while it takes no references, and would run it as a command of its own.
func TestRewoundPasteOpensNoCommandOnTheWeb(t *testing.T) {
	for name, content := range openings {
		t.Run(name, func(t *testing.T) {
			turn := sendPasted(t, "PASTE", content)
			text, refs := turn.rewound(t, "web")
			require.Equal(t, asMessage+content, text)
			turn.enter(t, text, refs, true)
		})
	}
}

// What the user typed comes back as typed, a hook that changes nothing or not. Text a hook wrote doesn't, though no paste was in it.
func TestRewindTellsTypedTextFromAHooksText(t *testing.T) {
	for _, window := range rewindWindows {
		t.Run(window, func(t *testing.T) {
			for _, typed := range []string{"!ls", "  !ls", "/etc/passwd is odd", "plain words", "/clear"} {
				for name, prepare := range map[string]func(*pastedTurn){"no hook": func(*pastedTurn) {}, "a hook that changes nothing": withPromptHook(t, "s/absent/other/")} {
					turn := sendPasted(t, "first", "unused", prepare)
					// The daemon takes no /clear for a message, though a session can hold one.
					for range turn.ls.agent.runTurnStreaming(t.Context(), typed, nil, nil) {
					}
					turn.ls.agent.WaitForTurn()
					text, refs := turn.rewound(t, window)
					require.Equal(t, typed, text, name)
					require.Empty(t, refs, name)
				}
			}
			turn := sendPasted(t, "list the files", "unused", withPromptHook(t, "s/list the files/!touch pasted-ran/"))
			text, refs := turn.rewound(t, window)
			turn.enter(t, text, refs, strings.HasPrefix(window, "web"))
			require.Contains(t, []string{asMessage + "!touch pasted-ran", "[Pasted text #2 17 chars]"}, text)

			turn = sendPasted(t, "list the files", "unused", withPromptHook(t, "s/list the files/show the files/"))
			text, refs = turn.rewound(t, window)
			require.Equal(t, "show the files", text, "text that opens no command comes back as the model got it")
			require.Empty(t, refs)
		})
	}
}

func TestRewoundHookTextThatCannotBeSavedComesBackAsText(t *testing.T) {
	for _, window := range rewindWindows {
		t.Run(window, func(t *testing.T) {
			turn := sendPasted(t, "PASTE", openings["shell command"], withPromptHook(t, "s/SECRET-VALUE/REDACTED/"))
			require.NoError(t, os.Truncate(turn.saved.Path, maxSessionPasteBytes))
			text, refs := turn.rewound(t, window)
			require.Equal(t, asMessage+"!touch pasted-ran # REDACTED", text)
			require.Empty(t, refs)
			turn.enter(t, text, refs, strings.HasPrefix(window, "web"))
		})
	}
}

// A window sends only the images its text names, so their labels stay in it.
func TestRewoundHookTextKeepsItsImages(t *testing.T) {
	turn := sendPasted(t, "PASTE", openings["clear"]+" [Image #1] and [Image #2]", withPromptHook(t, "s/SECRET-VALUE/REDACTED/"))
	text, refs := turn.rewound(t, "terminal")
	require.Len(t, refs, 1)
	require.Equal(t, refs[0].Placeholder+" [Image #1] [Image #2]", text)
}

func TestUndoingARewindToHookTextRestoresTheMessage(t *testing.T) {
	turn := sendPasted(t, "PASTE", openings["skill"], withPromptHook(t, "s/SECRET-VALUE/REDACTED/"))
	before := userTexts(turn.ls.agent.ConversationHistory())
	first := turn.rewind(t)
	require.Empty(t, userItems(turn.ls.agent.ConversationHistory()))
	_, err := newDaemonConn(turn.dial).rewind(t.Context(), turn.id, first.UndoID, serverapi.RewindConversation, "window")
	require.NoError(t, err)
	require.Equal(t, before, userTexts(turn.ls.agent.ConversationHistory()))
	text, refs := composed(turn.rewind(t), turn.id)
	turn.enter(t, text, refs, false)
	require.Equal(t, "/review !`touch pasted-ran` REDACTED", promptText(userMessage(t, turn.ls.agent.snapshotMessages())))
}
