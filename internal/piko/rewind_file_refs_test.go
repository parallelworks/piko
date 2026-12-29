package piko

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/fakeagy"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

// redactingHook leaves every name in what it is given.
const redactingHook = "s/SECRET-VALUE/REDACTED/"

// withFiles writes files of the workspace, each holding its own name, and images in the home folder.
func withFiles(t *testing.T, names ...string) func(*pastedTurn) {
	return func(turn *pastedTurn) {
		for _, name := range names {
			turn.writeNamed(t, name)
		}
	}
}

func (turn *pastedTurn) writeNamed(t *testing.T, name string) {
	t.Helper()
	path := filepath.Join(turn.ws, name)
	if home, ok := strings.CutPrefix(name, "~/"); ok {
		dir, err := os.UserHomeDir()
		require.NoError(t, err)
		path = filepath.Join(dir, home)
	}
	if filepath.Ext(name) == ".png" {
		require.NoError(t, os.WriteFile(path, encodedPNG(t, 10+len(name), 10), 0o600))
		return
	}
	testhome.WriteFile(t, path, "body of "+name)
}

// attached is the workspace files the latest message holds, and how many images.
func (turn *pastedTurn) attached(t *testing.T) (files []string, images int) {
	t.Helper()
	messages := turn.ls.agent.snapshotMessages()
	slices.Reverse(messages)
	sent := userMessage(t, messages)
	for _, name := range []string{"typed.txt", "pasted.txt", "added.txt", "it's.txt", "../outside.txt"} {
		if strings.Contains(promptText(sent), "--- Contents of @"+name+" ---\nbody of "+name) {
			files = append(files, name)
		}
	}
	return files, int(countImageParts(sent.Content))
}

func TestRewoundHookTextAttachesOnlyWhatTheUserTyped(t *testing.T) {
	for name, prompt := range map[string]string{"message": "PASTE compare with @typed.txt", "removed command": "/lead PASTE compare with @typed.txt"} {
		t.Run(name, func(t *testing.T) {
			turn := sendPasted(t, prompt, "SECRET-VALUE see @pasted.txt", withFiles(t, "typed.txt", "pasted.txt"), withPromptHook(t, redactingHook))
			files, _ := turn.attached(t)
			require.Equal(t, []string{"typed.txt"}, files)
			shown, _, _ := strings.Cut(turn.latest(t), fileRefContentsMarker)
			turn.removeCommands()
			saved := func() int {
				entries, err := os.ReadDir(filepath.Dir(turn.saved.Path))
				require.NoError(t, err)
				return len(entries)
			}
			for _, window := range []string{"older terminal", "web"} {
				turn.rewound(t, window)
				turn.undo(t)
				require.Equal(t, 1, saved(), "a paste nothing sends was saved for the %s", window)
			}
			sendAgain := func(t *testing.T, window string, web bool) {
				t.Helper()
				text, refs := turn.rewound(t, window)
				require.Len(t, refs, 1)
				require.Equal(t, refs[0].Placeholder+" @typed.txt", text)
				turn.enter(t, text, refs, web)
				files, _ := turn.attached(t)
				require.Equal(t, []string{"typed.txt"}, files)
				require.True(t, strings.HasPrefix(turn.latest(t), shown+" @typed.txt"))
			}
			turn.inEachWindow(t, func(t *testing.T, window string, references, web bool) {
				if references {
					sendAgain(t, window, web)
					return
				}
				text, _ := turn.rewound(t, window)
				require.Equal(t, shown, text, "a client that takes no references gets what it always got")
			})
			// The message a rewind sent is rewound in its turn.
			sendAgain(t, "terminal", false)
			sendAgain(t, "terminal", false)
			require.Equal(t, 2, saved(), "each rewind saved a paste of its own")
		})
	}
}

// Files come and go between a message and its rewind. LABEL stands for the paste a rewind hands back; without it the text comes back as it is.
func TestRewoundHookTextWhoseFilesChangedSince(t *testing.T) {
	remove := func(name string) func(*testing.T, *pastedTurn) {
		return func(t *testing.T, turn *pastedTurn) { require.NoError(t, os.Remove(filepath.Join(turn.ws, name))) }
	}
	write := func(name string) func(*testing.T, *pastedTurn) {
		return func(t *testing.T, turn *pastedTurn) { turn.writeNamed(t, name) }
	}
	for _, tc := range []struct {
		name, prompt, paste string
		files               []string
		hook                string
		since               func(*testing.T, *pastedTurn)
		want                string
		attached            []string
		images              int
	}{
		{name: "typed file written since", prompt: "PASTE and @typed.txt", paste: "SECRET-VALUE @pasted.txt", files: []string{"pasted.txt"}, since: write("typed.txt"), want: "LABEL @typed.txt", attached: []string{"typed.txt"}},
		{name: "typed file deleted since", prompt: "PASTE and @typed.txt", paste: "SECRET-VALUE @pasted.txt", files: []string{"typed.txt", "pasted.txt"}, since: remove("typed.txt"), want: "LABEL @typed.txt"},
		{name: "pasted file written since", prompt: "PASTE", paste: "SECRET-VALUE @pasted.txt", since: write("pasted.txt"), want: "LABEL"},
		{name: "pasted file deleted since", prompt: "PASTE", paste: "SECRET-VALUE @pasted.txt", files: []string{"pasted.txt"}, since: remove("pasted.txt"), want: "REDACTED @pasted.txt"},
		{name: "file named by both", prompt: "@typed.txt, PASTE and @typed.txt", paste: "SECRET-VALUE @typed.txt @pasted.txt", files: []string{"typed.txt", "pasted.txt"}, want: "LABEL @typed.txt", attached: []string{"typed.txt"}},
		{name: "file the hook named", prompt: "PASTE", paste: "SECRET-VALUE", files: []string{"added.txt"}, hook: "s/SECRET-VALUE/see @added.txt/", want: "LABEL"},
		{name: "no file by that name", prompt: "PASTE thanks @alice", paste: "SECRET-VALUE\n@property\ndef x(self): ...", want: "REDACTED\n@property\ndef x(self): ... thanks @alice"},
		{name: "typed file alone", prompt: "PASTE and @typed.txt", paste: "SECRET-VALUE", files: []string{"typed.txt"}, want: "REDACTED and @typed.txt", attached: []string{"typed.txt"}},
		{name: "no paste", prompt: "SECRET-VALUE in @typed.txt", files: []string{"typed.txt"}, want: "REDACTED in @typed.txt", attached: []string{"typed.txt"}},
		{name: "pasted text that holds a file's heading", prompt: "PASTE", paste: "SECRET-VALUE @pasted.txt\n\n--- Contents of @pasted.txt ---\nold", files: []string{"pasted.txt"}, want: "LABEL"},
		{name: "typed image changed since", prompt: "PASTE and @shot.png", paste: "SECRET-VALUE @pasted.txt", files: []string{"shot.png", "pasted.txt"}, since: func(t *testing.T, turn *pastedTurn) {
			require.NoError(t, os.WriteFile(filepath.Join(turn.ws, "shot.png"), encodedPNG(t, 50, 50), 0o600))
		}, want: "LABEL @shot.png", images: 1},
		{name: "typed image alone", prompt: "PASTE and @shot.png", paste: "SECRET-VALUE", files: []string{"shot.png"}, want: "REDACTED and @shot.png", images: 1},
		{name: "typed path with a space", prompt: "PASTE and '~/my shot.png'", paste: "SECRET-VALUE @pasted.txt", files: []string{"~/my shot.png", "pasted.txt"}, want: `LABEL "~/my shot.png"`, images: 1},
		{name: "typed path with a space and a quote", prompt: `PASTE and "~/don't shoot.png"`, paste: "SECRET-VALUE @pasted.txt", files: []string{"~/don't shoot.png", "pasted.txt"}, want: `LABEL "~/don't shoot.png"`, images: 1},
		{name: "typed path with a space and a double quote", prompt: `PASTE and '~/a "good" shot.png'`, paste: "SECRET-VALUE @pasted.txt", files: []string{`~/a "good" shot.png`, "pasted.txt"}, want: `LABEL '~/a "good" shot.png'`, images: 1},
		{name: "typed quotes that could pair", prompt: `PASTE and "~/don't shoot.png" and @it's.txt`, paste: "SECRET-VALUE @pasted.txt", files: []string{"~/don't shoot.png", "it's.txt", "pasted.txt"}, want: `LABEL "~/don't shoot.png" @it's.txt`, attached: []string{"it's.txt"}, images: 1},
		{name: "typed file outside the workspace", prompt: "PASTE and @../outside.txt", paste: "SECRET-VALUE @pasted.txt", files: []string{"../outside.txt", "pasted.txt"}, want: "LABEL @../outside.txt"},
		{name: "pasted file outside the workspace", prompt: "PASTE", paste: "SECRET-VALUE @../outside.txt", files: []string{"../outside.txt"}, want: "REDACTED @../outside.txt"},
		{name: "name behind a character the terminal drops", prompt: "PASTE", paste: "SECRET-VALUE \x01@pasted.txt", files: []string{"pasted.txt"}, want: "LABEL"},
		{name: "image only in the paste", prompt: "PASTE and @shot.png", paste: "SECRET-VALUE '~/my shot.png'", files: []string{"~/my shot.png", "shot.png"}, want: "LABEL @shot.png", images: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hook := tc.hook
			if hook == "" {
				hook = redactingHook
			}
			turn := sendPasted(t, tc.prompt, tc.paste, withFiles(t, tc.files...), withPromptHook(t, hook))
			if tc.since != nil {
				tc.since(t, turn)
			}
			text, refs := turn.rewound(t, "terminal")
			turn.enter(t, text, refs, false)
			files, images := turn.attached(t)
			want := tc.want
			if len(refs) > 0 {
				want = strings.ReplaceAll(want, "LABEL", refs[0].Placeholder)
			}
			require.Equal(t, want, text)
			require.Equal(t, tc.attached, files)
			require.Equal(t, tc.images, images)
		})
	}
}

// What the user typed is never handed back as a paste, whatever files it names.
func TestRewoundTypedTextThatNamesFilesComesBackAsTyped(t *testing.T) {
	for name, prepare := range map[string]func(*pastedTurn){"no hook": func(*pastedTurn) {}, "a hook that changes nothing": withPromptHook(t, "s/absent/other/")} {
		t.Run(name, func(t *testing.T) {
			turn := sendPasted(t, "PASTE compare with @typed.txt", "see @pasted.txt", withFiles(t, "typed.txt", "pasted.txt"), prepare)
			text, refs := turn.rewound(t, "terminal")
			require.Equal(t, turn.typed, text)
			require.Len(t, refs, 1)
			const typed = "read @typed.txt and @pasted.txt"
			turn.send(t, typed, nil, false)
			text, refs = turn.rewound(t, "terminal")
			require.Equal(t, typed, text)
			require.Empty(t, refs)
		})
	}
}

// A session saved without the names, and one with no room for another paste, hand the text back as it is.
func TestRewoundHookTextThatCannotBeToldApartComesBackAsText(t *testing.T) {
	send := func(t *testing.T) *pastedTurn {
		return sendPasted(t, "PASTE", "SECRET-VALUE see @pasted.txt", withFiles(t, "pasted.txt"), withPromptHook(t, redactingHook))
	}
	for name, prepare := range map[string]func(*testing.T, *pastedTurn){
		"names not saved": func(t *testing.T, turn *pastedTurn) {
			checkpoints, err := turn.ls.agent.checkpoints.load()
			require.NoError(t, err)
			require.NotNil(t, checkpoints[0].TypedRefs)
			checkpoints[0].TypedRefs = nil
			require.NoError(t, turn.ls.agent.checkpoints.save(checkpoints))
		},
		"no room for a paste": func(t *testing.T, turn *pastedTurn) {
			require.NoError(t, os.Truncate(turn.saved.Path, maxSessionPasteBytes))
		},
	} {
		t.Run(name, func(t *testing.T) {
			turn := send(t)
			prepare(t, turn)
			result := turn.rewind(t)
			require.Equal(t, serverapi.RewindResponse{UndoID: result.UndoID, UndoMode: result.UndoMode, Mode: result.Mode, Prompt: "REDACTED see @pasted.txt"}, result)
		})
	}
}

// savedCheckpoints is a session's checkpoint index as its file holds it.
func savedCheckpoints(t *testing.T, id string) string {
	t.Helper()
	dir, err := newCheckpointStore(id, "").dirPath()
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(dir, "index.json"))
	require.NoError(t, err)
	return string(data)
}

func TestCheckpointSavesTypedFileNamesOnlyOnceAHookChangedAPastesMessage(t *testing.T) {
	const paste = "SECRET-VALUE see @pasted.txt"
	unchanged := withPromptHook(t, "s/absent/other/")
	for _, tc := range []struct {
		name, prompt string
		hook         func(*pastedTurn)
		want         string
	}{
		{"no hook", "PASTE and @typed.txt", func(*pastedTurn) {}, ""},
		{"a hook that changes nothing", "PASTE and @typed.txt", unchanged, ""},
		{"no paste", "SECRET-VALUE and @typed.txt", withPromptHook(t, redactingHook), ""},
		{"typed name", "PASTE and @typed.txt", withPromptHook(t, redactingHook), `"typedRefs":["typed.txt"]`},
		{"no typed name", "PASTE", withPromptHook(t, redactingHook), `"typedRefs":[]`},
		{"typed name the hook took out", "PASTE and @typed.txt", withPromptHook(t, "s/ and @typed.txt//"), `"typedRefs":[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := savedCheckpoints(t, sendPasted(t, tc.prompt, paste, tc.hook).id)
			if tc.want == "" {
				require.NotContains(t, saved, "typedRefs")
				return
			}
			require.Contains(t, saved, tc.want)
			require.Equal(t, strings.Contains(tc.want, "typed.txt"), strings.Contains(saved, "typed.txt"), "the hook took the name out")
		})
	}
}

// A resumed session, a fork and a branch are read back from their files.
func TestTypedFileNamesOutliveAResumeAndACopy(t *testing.T) {
	for prompt, want := range map[string]string{"PASTE compare with @typed.txt": " @typed.txt", "PASTE": ""} {
		turn := sendPasted(t, prompt, "SECRET-VALUE see @pasted.txt", withFiles(t, "typed.txt", "pasted.txt"), withPromptHook(t, redactingHook))
		forked, err := forkSavedSession(turn.id, "")
		require.NoError(t, err)
		branched, _, err := turn.server.copyBranch(turn.id, nil, false)
		require.NoError(t, err)
		turn.server.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
		require.Nil(t, turn.server.get(turn.id))
		for _, id := range []string{turn.id, forked.Id, branched.Id} {
			ls, err := turn.server.adopt(id, serverapi.CreateSessionRequest{}, false)
			require.NoError(t, err)
			result, err := newDaemonConn(turn.dial).rewind(t.Context(), id, ls.agent.RewindCheckpoints()[0].ID, serverapi.RewindConversation, "window")
			require.NoError(t, err)
			require.Len(t, result.Pastes, 1)
			require.Equal(t, result.Pastes[0].Placeholder+want, result.Typed)
		}
	}
}

// Each backend begins its turn's checkpoint itself.
func TestClaudeCodeAndAntigravityTurnsSaveTypedFileNames(t *testing.T) {
	run := func(t *testing.T, a *Agent) {
		saved, err := a.SaveTextAttachment("SECRET-VALUE see @pasted.txt")
		require.NoError(t, err)
		typed := saved.Placeholder + " and @typed.txt"
		found, err := a.sessionPastes(refsTo(saved), typed, false)
		require.NoError(t, err)
		pastes, err := a.resolvePastes(found)
		require.NoError(t, err)
		text, records := a.expandTurnPastes(typed, pastes)
		for range a.runTurnStreaming(t.Context(), text, records, nil) {
		}
		a.WaitForTurn()
		checkpoints, err := a.checkpoints.load()
		require.NoError(t, err)
		require.Len(t, checkpoints, 1)
		require.Equal(t, "REDACTED see @pasted.txt and @typed.txt", checkpoints[0].Prompt)
		require.Equal(t, []string{"typed.txt"}, checkpoints[0].TypedRefs)
	}
	t.Run("claude", func(t *testing.T) {
		env, _ := promptLifecycleEnv(t, "claude", "exit 0", "{}")
		a := env.agent
		a.checkpoints = newCheckpointStore(a.sessionId, a.workspace)
		withPromptHook(t, redactingHook)(&pastedTurn{pasteRig: &pasteRig{clientTestRig: &clientTestRig{ws: env.ws}}, ls: &liveSession{agent: a}})
		run(t, a)
	})
	t.Run("antigravity", func(t *testing.T) {
		installAgyTestBinary(t, fakeagy.Script{})
		rig := newClientTestRig(t)
		ls := newAntigravitySession(t, rig, "accept-edits")
		withPromptHook(t, redactingHook)(&pastedTurn{pasteRig: &pasteRig{clientTestRig: rig}, ls: ls})
		run(t, ls.agent)
	})
}
