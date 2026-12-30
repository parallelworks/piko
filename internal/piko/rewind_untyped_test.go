package piko

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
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
		testhome.WriteJSON(t, filepath.Join(turn.ws, ".agents", "settings.json"), map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{map[string]any{"command": script}}}}}})
		attachTrustedHooks(t, turn.ws, turn.ls.agent)
	}
}

// withCommands adds custom commands named as files can be, and one whose own text opens a command.
func withCommands(turn *pastedTurn) {
	a := turn.ls.agent
	skills, commands, _ := a.skillStateSnapshot()
	commands = maps.Clone(commands)
	for name, body := range map[string]string{"fix.all": "Fix $ARGUMENTS", "déploie": "Deploy $ARGUMENTS", "opens": "!touch pasted-ran # $ARGUMENTS"} {
		commands[name] = skilldef.Command{Name: name, Body: body, Source: skilldef.SourceUser}
	}
	a.replaceSkillState(skills, commands, nil, a.workspace)
}

// removeCommands removes every custom command until the func it returns is called.
func (turn *pastedTurn) removeCommands() func() {
	a := turn.ls.agent
	skills, commands, _ := a.skillStateSnapshot()
	a.replaceSkillState(skills, nil, nil, a.workspace)
	return func() { a.replaceSkillState(skills, commands, nil, a.workspace) }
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
	read := strings.ReplaceAll(text, "\uFEFF", " ")
	if !web {
		input := textarea.New()
		input.SetValue(text)
		text = input.Value()
		read = text
	}
	read = strings.TrimSpace(read)
	name, _, _ := serverapi.SplitSlashInvocation(read)
	switch {
	case strings.HasPrefix(read, "!"):
		request("/shell", serverapi.ShellRequest{Command: read[1:]})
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

var rewindWindows = []string{"terminal", "older terminal", "web", "web with references"}

// undo goes back to how the session was before its latest rewind.
func (turn *pastedTurn) undo(t *testing.T) {
	t.Helper()
	_, err := newDaemonConn(turn.dial).rewind(t.Context(), turn.id, turn.ls.agent.checkpoints.timelines()[0].ID, serverapi.RewindConversation, "window")
	require.NoError(t, err)
}

// inEachWindow has check rewind to the latest prompt from each window in turn, in one session.
func (turn *pastedTurn) inEachWindow(t *testing.T, check func(t *testing.T, window string, references, web bool)) {
	t.Helper()
	for _, window := range rewindWindows {
		for _, mode := range []permissions.Mode{permissions.ModeBypass, permissions.ModeAcceptEdits} {
			if !t.Run(window+"/"+mode.String(), func(t *testing.T) {
				turn.ls.agent.SetPermissionMode(t.Context(), mode)
				check(t, window, window == "terminal" || window == "web with references", strings.HasPrefix(window, "web"))
				turn.undo(t)
			}) {
				return
			}
		}
	}
}

// latest is the prompt the model read last.
func (turn *pastedTurn) latest(t *testing.T) string {
	t.Helper()
	messages := turn.ls.agent.snapshotMessages()
	slices.Reverse(messages)
	return promptText(userMessage(t, messages))
}

// openings are pastes that a window would take for a command once their text is typed.
var openings = map[string]string{
	"skill":                 "/review !`touch pasted-ran` SECRET-VALUE",
	"clear":                 "/clear\nSECRET-VALUE",
	"shell command":         "!touch pasted-ran # SECRET-VALUE",
	"dropped before a !":    "\n \x01\uFFFD!touch pasted-ran # SECRET-VALUE",
	"dropped inside a name": "/re\x01view !`touch pasted-ran` SECRET-VALUE",
	"dropped after a slash": "/\v\f\u0085review !`touch pasted-ran` SECRET-VALUE",
	"name with a dot":       "/fix.all !`touch pasted-ran` SECRET-VALUE",
	"name with an accent":   "/déploie !`touch pasted-ran` SECRET-VALUE",
	"split by the web":      "/clear\uFEFF/x SECRET-VALUE",
}

func TestOpensCommandReadsTextAsEachWindowDoes(t *testing.T) {
	for text, want := range map[string]bool{
		"/review": true, " /review x": true, "/scope:command": true, "/mcp__gh__a/b x": true, "/fix.all x": true, "/déploie": true, "/later.on": true,
		"!ls": true, "\n !ls": true, "/\vreview": true, "/\freview": true, "/\u0085review": true, "/re\x01view": true, "\x01/review": true, "\xff!ls": true,
		"/clear\uFEFF/x": true, "\uFEFF/clear": true, "\uFEFF!ls": true, "/clear\v/x": true,
		"": false, "/": false, "/ review": false, "// review": false, "/etc/passwd is odd": false, "run /review": false, "wow!": false, asMessage + "/review": false, asMessage + "!ls": false,
	} {
		require.Equal(t, want, opensCommand(text), "%q", text)
	}
}

// A command removed when the message is rewound can be back by the time it is sent.
func TestRewoundTextAPromptHookChangedOpensNoCommand(t *testing.T) {
	hook := withPromptHook(t, "s/SECRET-VALUE/REDACTED/")
	for name, content := range openings {
		for _, prompt := range []string{"PASTE", "/lead PASTE"} {
			t.Run(name+"/"+strings.TrimSuffix(prompt, " PASTE"), func(t *testing.T) {
				turn := sendPasted(t, prompt, content, withCommands, hook)
				want := turn.latest(t)
				require.Contains(t, want, "REDACTED")
				turn.inEachWindow(t, func(t *testing.T, window string, references, web bool) {
					restore := turn.removeCommands()
					text, refs := turn.rewound(t, window)
					restore()
					turn.enter(t, text, refs, web)
					require.NotContains(t, text, "SECRET-VALUE")
					if references {
						require.Len(t, refs, 1)
						require.Equal(t, refs[0].Placeholder, text)
						require.Equal(t, want, turn.latest(t))
					} else {
						require.Equal(t, asMessage+want, text)
					}
				})
			})
		}
	}
}

// A removed command's text is nobody's typing either: its paste could open with a command, or the command's own text could.
func TestRewoundTextOfARemovedCommandOpensNoCommand(t *testing.T) {
	for name, content := range openings {
		t.Run(name, func(t *testing.T) {
			turn := sendPasted(t, "/lead PASTE", content, withCommands)
			turn.inEachWindow(t, func(t *testing.T, window string, _, web bool) {
				restore := turn.removeCommands()
				text, refs := turn.rewound(t, window)
				restore()
				turn.enter(t, text, refs, web)
				want := turn.saved.Placeholder + " is what to look at."
				if window == "web" {
					want = asMessage + content + " is what to look at."
				}
				require.Equal(t, want, text)
			})
		})
	}
	for _, prompt := range []string{"/opens PASTE", "/opens it"} {
		t.Run(prompt, func(t *testing.T) {
			turn := sendPasted(t, prompt, "pasted", withCommands)
			want := turn.latest(t)
			turn.removeCommands()
			turn.inEachWindow(t, func(t *testing.T, window string, references, web bool) {
				text, refs := turn.rewound(t, window)
				turn.enter(t, text, refs, web)
				require.Equal(t, references, len(refs) == 1)
				if !references {
					want := asMessage + want
					require.Equal(t, want, text)
				}
				require.Contains(t, turn.latest(t), want)
			})
		})
	}
}

// The model can write a schedule's text, and the schedule sent it as words whatever it opens with. A skill the schedule ran comes back by name.
func TestRewoundTextOfAScheduleOpensNoCommand(t *testing.T) {
	for text, opens := range map[string]bool{"!touch pasted-ran": true, "/clear": true, "/keep x": true, "/review it": false, "check the build": false} {
		t.Run(text, func(t *testing.T) {
			turn := sendPasted(t, "first", "unused")
			require.True(t, turn.ls.enqueueScheduled("job", text, false))
			testwait.For(t, "the scheduled turn", func() bool { return len(turn.ls.agent.RewindCheckpoints()) == 2 })
			awaitTurnsSettled(t, turn.ls)
			turn.inEachWindow(t, func(t *testing.T, window string, references, web bool) {
				got, refs := turn.rewound(t, window)
				turn.enter(t, got, refs, web)
				require.NoFileExists(t, filepath.Join(turn.ws, "received"), "the text ran as a command")
				switch {
				case !opens:
					require.Equal(t, text, got)
					require.Empty(t, refs)
				case references:
					require.Len(t, refs, 1)
					require.Equal(t, text, turn.latest(t))
				default:
					require.Equal(t, asMessage+text, got)
				}
			})
		})
	}
}

// withScheduledSkills adds skills whose shell commands accept-edits mode allows too, each inline and run as a subagent.
func withScheduledSkills(turn *pastedTurn) {
	skills := map[string]skilldef.Skill{codeReviewSkillName: {Name: codeReviewSkillName, Description: "d", UserInvocable: true, Body: "Review.", AllowedTools: []string{"Bash(touch:*)"}, Fork: true, Source: skilldef.SourceBuiltin}}
	for name, body := range map[string]string{"env": "Env: $ARGUMENTS", "join": "Env: !$ARGUMENTS", "own": "Env: !`touch own-$0`\n$ARGUMENTS"} {
		for kind, fork := range map[string]bool{"": false, "-forked": true} {
			skills[name+kind] = skilldef.Skill{Name: name + kind, Description: "d", UserInvocable: true, Body: body, AllowedTools: []string{"Bash(touch:*)"}, Fork: fork, Source: skilldef.SourceUser}
		}
	}
	turn.ls.agent.replaceSkillState(skills, nil, nil, turn.ls.agent.workspace)
}

// sendScheduled is a session whose latest turn is a schedule's, which sent text.
func sendScheduled(t *testing.T, text string) *pastedTurn {
	t.Helper()
	turn := sendPasted(t, "first", "unused", withScheduledSkills)
	require.True(t, turn.ls.enqueueScheduled("job", text, false))
	testwait.For(t, "the scheduled turn", func() bool { return len(turn.ls.agent.RewindCheckpoints()) == 2 })
	awaitTurnsSettled(t, turn.ls)
	turn.requireNotRun(t)
	return turn
}

// A schedule leaves a shell placeholder in a skill's arguments as text, so a rewind hands back what it sent as text too.
func TestRewoundScheduledSkillRunsNothingInItsArguments(t *testing.T) {
	for _, text := range []string{
		"/env now !`touch pasted-ran`", "/env-forked now !`touch pasted-ran`",
		"/join `touch pasted-ran`", "/join-forked `touch pasted-ran`",
		"/own x !`touch pasted-ran`", "/own-forked x !`touch pasted-ran`",
		// The review reads its flags first, and without them the fence is on a line of its own.
		"/code-review 42\n--max-findings 3 ```!\ntouch pasted-ran\n```\nthen stop",
	} {
		t.Run(text, func(t *testing.T) {
			turn := sendScheduled(t, text)
			turn.inEachWindow(t, func(t *testing.T, window string, references, web bool) {
				got, refs := turn.rewound(t, window)
				turn.enter(t, got, refs, web)
				if references {
					require.Len(t, refs, 1)
					require.Equal(t, refs[0].Placeholder, got)
					require.Equal(t, text, turn.latest(t))
				} else {
					require.Equal(t, asMessage+text, got)
				}
			})
		})
	}
	t.Run("a skill removed until it is sent", func(t *testing.T) {
		text := "/env-forked now !`touch pasted-ran`"
		turn := sendScheduled(t, text)
		turn.inEachWindow(t, func(t *testing.T, window string, references, web bool) {
			turn.ls.agent.replaceSkillState(nil, nil, nil, turn.ls.agent.workspace)
			got, refs := turn.rewound(t, window)
			withScheduledSkills(turn)
			turn.enter(t, got, refs, web)
			require.Equal(t, references, len(refs) == 1)
			require.Contains(t, turn.latest(t), text)
		})
	})
}

// The files such a text names follow it, but for one in a shell placeholder, which the schedule left unattached.
func TestRewoundScheduledSkillKeepsItsFiles(t *testing.T) {
	for _, tc := range []struct {
		name, skill string
		runs        int
		removed     bool
	}{
		{name: "first run, which only activates the skill", skill: "/env", runs: 1},
		{name: "later run, which attaches them", skill: "/env", runs: 2},
		{name: "skill removed since", skill: "/env", runs: 2, removed: true},
		{name: "run by a subagent, which gets them", skill: "/env-forked", runs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := sendPasted(t, "first", "unused", withFiles(t, "typed.txt", "pasted.txt"), withScheduledSkills)
			for run := range tc.runs {
				require.True(t, turn.ls.enqueueScheduled("job", tc.skill+" now !`: @pasted.txt x` in @typed.txt", false))
				testwait.For(t, "the scheduled turn", func() bool { return len(turn.ls.agent.RewindCheckpoints()) == 2+run })
				awaitTurnsSettled(t, turn.ls)
			}
			if tc.removed {
				turn.ls.agent.replaceSkillState(nil, nil, nil, turn.ls.agent.workspace)
			}
			turn.inEachWindow(t, func(t *testing.T, window string, references, web bool) {
				got, refs := turn.rewound(t, window)
				turn.enter(t, got, refs, web)
				if references {
					require.Len(t, refs, 1)
					require.Equal(t, refs[0].Placeholder+" @typed.txt", got)
					files, _ := turn.attached(t)
					require.Equal(t, []string{"typed.txt"}, files)
				}
			})
		})
	}
}

// The paste holds the schedule's line and not the skill's text, so the names only that text holds stay out.
func TestRewoundScheduledSkillLeavesOutTheFilesOfItsOwnText(t *testing.T) {
	for _, tc := range []struct {
		name, body, args string
		want             string
		files            []string
		images           int
	}{
		{name: "a file and words of its own", body: "Follow @added.txt and document each @param and @returns. $ARGUMENTS", args: "in @typed.txt.", want: "LABEL @typed.txt", files: []string{"typed.txt"}},
		{name: "a file both name", body: "Follow @typed.txt and document each @param. $ARGUMENTS", args: "in @typed.txt", want: "LABEL @typed.txt", files: []string{"typed.txt"}},
		{name: "a name the skill takes out of its quotes", body: "Follow @added.txt. Look at $0.", args: `"@typed.txt"`, want: "LABEL @typed.txt", files: []string{"typed.txt"}},
		{name: "a name the skill puts the @ before", body: "Follow @added.txt. Look at @$0.", args: "typed.txt", want: "LABEL @typed.txt", files: []string{"typed.txt"}},
		{name: "a name that holds parts of the skill's", body: "See @typed and @typed.txt.bak. Look at @$0.", args: "typed.txt,", want: "LABEL @typed.txt", files: []string{"typed.txt"}},
		{name: "an apostrophe the skill takes out of quotes", body: "Follow @added.txt and @s.txt. Look at $0.", args: `"@it's.txt"`, want: "LABEL @it's.txt", files: []string{"it's.txt"}},
		{name: "an apostrophe in quotes the skill puts the @ before", body: "Follow @added.txt and @s.txt. Look at @$0.", args: `"it's.txt"`, want: "LABEL @it's.txt", files: []string{"it's.txt"}},
		{name: "an apostrophe after a backslash", body: "Follow @added.txt. Look at @$0.", args: `it\'s.txt`, want: "LABEL @it's.txt", files: []string{"it's.txt"}},
		{name: "a stray apostrophe in all the arguments the skill puts the @ before", body: "Follow @added.txt. Look at @$ARGUMENTS", args: "it's.txt", want: "LABEL @it's.txt", files: []string{"it's.txt"}},
		{name: "an image after a stray quote", body: "Don't follow @added.txt. $ARGUMENTS", args: "it's '~/my shot.png'", want: `LABEL "~/my shot.png"`, images: 1},
		{name: "an image with an apostrophe after a stray one", body: "Don't follow @added.txt. $ARGUMENTS", args: "don't use ~/it's.png", want: "LABEL @~/it's.png", images: 1},
		{name: "a missing image with a double quote after a stray one", body: `Follow @added.txt on a 5" screen. $ARGUMENTS`, args: `the 4" one, ~/a"b.png`, want: `LABEL @~/a"b.png`},
		{name: "an image after backslashes the skill puts in double quotes", body: `Follow @added.txt. Look at "$0".`, args: `~/it\'s\ my\ shot.png`, want: `LABEL "~/it's my shot.png"`, images: 1},
		{name: "a missing image the skill puts in single quotes", body: `Follow @added.txt. Look at '$0'.`, args: `~/a\ 5\"\ shot.png`, want: `LABEL '~/a 5" shot.png'`},
		{name: "no file in the line", body: "Follow @added.txt. $ARGUMENTS", args: "now", want: "LABEL"},
	} {
		for kind, fork := range map[string]bool{"inline": false, "run by a subagent": true} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				turn := sendPasted(t, "first", "unused", withFiles(t, "typed.txt", "added.txt", "it's.txt", "~/my shot.png", "~/it's.png", "~/it's my shot.png"), func(turn *pastedTurn) {
					turn.ls.agent.replaceSkillState(map[string]skilldef.Skill{"own": {Name: "own", Description: "d", UserInvocable: true, Body: tc.body, Dir: turn.ws, Fork: fork, Source: skilldef.SourceUser}}, nil, nil, turn.ls.agent.workspace)
				})
				require.True(t, turn.ls.enqueueScheduled("job", "/own "+tc.args+" !`date`", false))
				testwait.For(t, "the scheduled turn", func() bool { return len(turn.ls.agent.RewindCheckpoints()) == 2 })
				awaitTurnsSettled(t, turn.ls)
				got, refs := turn.rewound(t, "terminal")
				turn.enter(t, got, refs, false)
				require.Len(t, refs, 1)
				require.Equal(t, strings.ReplaceAll(tc.want, "LABEL", refs[0].Placeholder), got)
				files, images := turn.attached(t)
				require.Equal(t, tc.files, files)
				require.Equal(t, tc.images, images)
			})
		}
	}
}

// Any other scheduled skill comes back by name, its own shell commands included, whether or not a subagent ran it.
func TestRewoundScheduledSkillComesBackByName(t *testing.T) {
	for _, text := range []string{"/env now", "/env-forked now", "/own x", "/own-forked x", "/code-review high 42 --max-findings 3"} {
		t.Run(text, func(t *testing.T) {
			turn := sendScheduled(t, text)
			require.Equal(t, text, turn.ls.agent.RewindCheckpoints()[0].Prompt)
			turn.inEachWindow(t, func(t *testing.T, window string, _, web bool) {
				got, refs := turn.rewound(t, window)
				require.Equal(t, text, got)
				require.Empty(t, refs)
				turn.enter(t, got, refs, web)
			})
		})
	}
}

// A client that takes no references gets the label of such a paste in a terminal, and its text on the web.
func TestRewoundPasteOpensNoCommandWithoutReferences(t *testing.T) {
	for name, content := range openings {
		t.Run(name, func(t *testing.T) {
			turn := sendPasted(t, "PASTE", content, withCommands)
			text, refs := turn.rewound(t, "web")
			turn.enter(t, text, refs, true)
			require.Equal(t, asMessage+content, text)
			turn.undo(t)
			text, refs = turn.rewound(t, "older terminal")
			turn.enter(t, text, refs, false)
			require.Equal(t, turn.typed, text)
		})
	}
	// No client reads a command in these, unless one is named for its opening *, and the web starts none that runs shell.
	for _, content := range []string{"/* Copyright */\nint x;", "/**\n * docs\n */", "/*\uFEFFclear", "/*\x01clear", "/* !`touch pasted-ran` */"} {
		t.Run(content, func(t *testing.T) {
			turn := sendPasted(t, "PASTE", content)
			text, refs := turn.rewound(t, "web")
			require.Equal(t, content, text)
			turn.enter(t, text, refs, true)
			require.Equal(t, content, turn.latest(t))
			turn.undo(t)
			skills, _, _ := turn.ls.agent.skillStateSnapshot()
			turn.ls.agent.replaceSkillState(skills, map[string]skilldef.Command{"*": {Name: "*", Body: "Read $ARGUMENTS", Source: skilldef.SourceUser}}, nil, turn.ls.agent.workspace)
			text, refs = turn.rewound(t, "web")
			turn.enter(t, text, refs, true)
			turn.undo(t)
			text, _ = turn.rewound(t, "older terminal")
			require.Equal(t, turn.typed, text)
		})
	}
	t.Run("a placeholder in the terminal's input alone", func(t *testing.T) {
		turn := sendPasted(t, "/review high PASTE", "x !\x01`touch pasted-ran`")
		text, refs := turn.rewound(t, "older terminal")
		turn.enter(t, text, refs, false)
		require.Equal(t, turn.typed, text)
	})
}

// What the user typed comes back as typed, a hook that changes nothing or not. Text a hook wrote doesn't, though no paste was in it.
func TestRewindTellsTypedTextFromAHooksText(t *testing.T) {
	for name, prepare := range map[string]func(*pastedTurn){"no hook": withCommands, "a hook that changes nothing": withPromptHook(t, "s/absent/other/")} {
		t.Run(name, func(t *testing.T) {
			turn := sendPasted(t, "first", "unused", prepare)
			for _, typed := range []string{"!ls", "  !ls", "/etc/passwd is odd", "plain words", "/clear", "/fix.all it"} {
				// The daemon takes some of these for commands, though a session can hold them as messages.
				for range turn.ls.agent.runTurnStreaming(t.Context(), typed, nil, nil) {
				}
				turn.ls.agent.WaitForTurn()
				for _, window := range rewindWindows {
					text, refs := turn.rewound(t, window)
					require.Equal(t, typed, text)
					require.Empty(t, refs)
					turn.undo(t)
				}
			}
		})
	}
	turn := sendPasted(t, "list the files", "unused", withPromptHook(t, "s/list the files/!touch pasted-ran/"))
	turn.inEachWindow(t, func(t *testing.T, window string, references, web bool) {
		text, refs := turn.rewound(t, window)
		turn.enter(t, text, refs, web)
		require.Contains(t, []string{asMessage + "!touch pasted-ran", "[Pasted text #2 17 chars]"}, text)
		require.Equal(t, references, len(refs) == 1)
	})
	turn = sendPasted(t, "list the files", "unused", withPromptHook(t, "s/list the files/show the files/"))
	for _, window := range rewindWindows {
		text, refs := turn.rewound(t, window)
		require.Equal(t, "show the files", text, "text that opens no command comes back as the model got it")
		require.Empty(t, refs)
		turn.undo(t)
	}
}

func TestRewoundHookTextThatCannotBeSavedComesBackAsText(t *testing.T) {
	turn := sendPasted(t, "PASTE", openings["shell command"], withPromptHook(t, "s/SECRET-VALUE/REDACTED/"))
	require.NoError(t, os.Truncate(turn.saved.Path, maxSessionPasteBytes))
	turn.inEachWindow(t, func(t *testing.T, window string, _, web bool) {
		text, refs := turn.rewound(t, window)
		require.Equal(t, asMessage+"!touch pasted-ran # REDACTED", text)
		require.Empty(t, refs)
		turn.enter(t, text, refs, web)
	})
}

func TestRewoundHookTextTooLargeToSendAgainComesBackAsText(t *testing.T) {
	turn := sendPasted(t, "PASTE", openings["clear"]+strings.Repeat("\nline", 6000), withPromptHook(t, "s/SECRET-VALUE/REDACTED/"))
	want := turn.latest(t)
	_, refs := turn.rewound(t, "terminal")
	require.Len(t, refs, 1)
	turn.undo(t)

	setContextWindow(turn.ls.agent, 10_000)
	turn.ls.agent.setToolsDisabled(true)
	text, refs := turn.rewound(t, "terminal")
	require.Equal(t, asMessage+want, text)
	turn.enter(t, text, refs, false)
	require.Equal(t, asMessage+want, turn.latest(t))
}

// The message sent after a rewind can be rewound in its turn, and undoing a rewind brings back the message it went back before.
func TestRewoundHookTextCanBeRewoundAgain(t *testing.T) {
	for _, window := range rewindWindows {
		turn := sendPasted(t, "PASTE", openings["skill"], withPromptHook(t, "s/SECRET-VALUE/REDACTED/"))
		shown := userTexts(turn.ls.agent.ConversationHistory())
		text, refs := turn.rewound(t, window)
		turn.undo(t)
		require.Equal(t, shown, userTexts(turn.ls.agent.ConversationHistory()))
		for range 2 {
			again, againRefs := turn.rewound(t, window)
			require.Equal(t, text, again)
			require.Equal(t, refs, againRefs)
			turn.enter(t, again, againRefs, strings.HasPrefix(window, "web"))
		}
	}
}

// Pastes count toward the session's limit, so a rewind saves one only for a client that sends it, and once.
func TestRewindingAgainSavesNoMorePastes(t *testing.T) {
	saved := func(turn *pastedTurn) int {
		entries, err := os.ReadDir(filepath.Dir(turn.saved.Path))
		require.NoError(t, err)
		return len(entries)
	}
	turn := sendPasted(t, "PASTE", openings["skill"], withPromptHook(t, "s/SECRET-VALUE/REDACTED/"))
	for _, window := range []string{"older terminal", "web"} {
		turn.rewound(t, window)
		turn.undo(t)
		require.Equal(t, 1, saved(turn), window)
	}
	for range 3 {
		turn.rewound(t, "terminal")
		turn.undo(t)
	}
	require.Equal(t, 2, saved(turn))

	turn = sendPasted(t, "PASTE what is this?", pastedCommand)
	_, err := turn.ls.agent.SaveTextAttachment("another")
	require.NoError(t, err)
	require.NoError(t, os.Remove(turn.saved.Path))
	for range 3 {
		turn.rewound(t, "terminal")
		turn.undo(t)
	}
	require.Equal(t, 2, saved(turn), "a paste whose file was gone was saved again each time")
}
