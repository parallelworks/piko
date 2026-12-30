package piko

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/piko/internal/fakeagy"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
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
		window              string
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
		{name: "name behind a character only the terminal drops", prompt: "PASTE", paste: "SECRET-VALUE\f@pasted.txt", files: []string{"pasted.txt"}, window: "web with references", want: "LABEL"},
		{name: "command that still exists", prompt: "/lead PASTE and @typed.txt", paste: "SECRET-VALUE", files: []string{"typed.txt"}, hook: "s/ and @typed.txt//", want: "/lead LABEL and @typed.txt"},
		{name: "text that opens a command", prompt: "PASTE and @typed.txt", paste: "/clear SECRET-VALUE", files: []string{"typed.txt"}, want: "LABEL @typed.txt", attached: []string{"typed.txt"}},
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
			window := cmp.Or(tc.window, "terminal")
			text, refs := turn.rewound(t, window)
			turn.enter(t, text, refs, window != "terminal")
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

// Text nobody typed that opens a command comes back as a paste, which attaches nothing itself, so the files its turn attached follow it.
func TestRewoundTextThatOpensACommandKeepsItsFiles(t *testing.T) {
	files := withFiles(t, "typed.txt", "pasted.txt", "added.txt", "shot.png")
	message := func(prompt, edit string) func(*testing.T) *pastedTurn {
		return func(t *testing.T) *pastedTurn {
			turn := sendPasted(t, "first", "unused", files, withPromptHook(t, edit))
			turn.send(t, prompt, nil, false)
			return turn
		}
	}
	removed := func(prompt string) func(*testing.T) *pastedTurn {
		return func(t *testing.T) *pastedTurn {
			turn := sendPasted(t, prompt, "see @pasted.txt", files, withCommands)
			turn.removeCommands()
			return turn
		}
	}
	for _, tc := range []struct {
		name   string
		send   func(*testing.T) *pastedTurn
		want   string
		files  []string
		images int
	}{
		{name: "a hook's text", send: message("SECRET-VALUE in @typed.txt", "s|SECRET-VALUE|/clear|"), want: "LABEL @typed.txt", files: []string{"typed.txt"}},
		{name: "a hook's text with an image", send: message("SECRET-VALUE in @shot.png", "s|SECRET-VALUE|!touch pasted-ran|"), want: "LABEL @shot.png", images: 1},
		{name: "a hook's text with a file it named", send: message("SECRET-VALUE", "s|SECRET-VALUE|/clear @added.txt|"), want: "LABEL @added.txt", files: []string{"added.txt"}},
		{name: "a removed command", send: removed("/opens @typed.txt"), want: "LABEL @typed.txt", files: []string{"typed.txt"}},
		{name: "a removed command given a paste", send: removed("/opens PASTE @typed.txt"), want: "LABEL @typed.txt", files: []string{"typed.txt"}},
		{name: "a schedule's text", send: func(t *testing.T) *pastedTurn {
			turn := sendPasted(t, "first", "unused", files)
			require.True(t, turn.ls.enqueueScheduled("job", "/clear @typed.txt", false))
			testwait.For(t, "the scheduled turn", func() bool { return len(turn.ls.agent.RewindCheckpoints()) == 2 })
			awaitTurnsSettled(t, turn.ls)
			return turn
		}, want: "LABEL @typed.txt", files: []string{"typed.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := tc.send(t)
			requireAttached := func(t *testing.T) {
				t.Helper()
				files, images := turn.attached(t)
				require.Equal(t, tc.files, files)
				require.Equal(t, tc.images, images)
			}
			requireAttached(t)
			turn.inEachWindow(t, func(t *testing.T, window string, references, web bool) {
				text, refs := turn.rewound(t, window)
				turn.enter(t, text, refs, web)
				if references {
					require.Len(t, refs, 1)
					require.Equal(t, strings.ReplaceAll(tc.want, "LABEL", refs[0].Placeholder), text)
					requireAttached(t)
				}
			})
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
	forget := func(t *testing.T, turn *pastedTurn) {
		checkpoints, err := turn.ls.agent.checkpoints.load()
		require.NoError(t, err)
		require.NotNil(t, checkpoints[0].TypedRefs)
		checkpoints[0].TypedRefs = nil
		require.NoError(t, turn.ls.agent.checkpoints.save(checkpoints))
	}
	fill := func(t *testing.T, turn *pastedTurn) {
		require.NoError(t, os.Truncate(turn.saved.Path, maxSessionPasteBytes))
	}
	for _, tc := range []struct {
		name, paste string
		prepare     func(*testing.T, *pastedTurn)
		want        string
	}{
		{"names not saved", "SECRET-VALUE see @pasted.txt", forget, "REDACTED see @pasted.txt and @typed.txt"},
		{"no room for a paste", "SECRET-VALUE see @pasted.txt", fill, "REDACTED see @pasted.txt and @typed.txt"},
		{"no room for a paste that opens a command", "/clear SECRET-VALUE @pasted.txt", fill, asMessage + "/clear REDACTED @pasted.txt and @typed.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := sendPasted(t, "PASTE and @typed.txt", tc.paste, withFiles(t, "typed.txt", "pasted.txt"), withPromptHook(t, redactingHook))
			tc.prepare(t, turn)
			result := turn.rewind(t)
			require.Equal(t, serverapi.RewindResponse{UndoID: result.UndoID, UndoMode: result.UndoMode, Mode: result.Mode, Prompt: tc.want}, result)
		})
	}
}

// A paste sent as its file keeps its label in the text, so the text comes back with a reference already.
func TestRewoundHookTextWithALargePasteAttachesOnlyWhatTheUserTyped(t *testing.T) {
	for name, room := range map[string]bool{"room for a paste": true, "no room for a paste": false} {
		t.Run(name, func(t *testing.T) {
			turn := sendPasted(t, "first", "unused", withFiles(t, "typed.txt", "pasted.txt"), withPromptHook(t, redactingHook))
			large, err := turn.ls.agent.SaveTextAttachment(numberedPaste(30_000))
			require.NoError(t, err)
			small, err := turn.ls.agent.SaveTextAttachment("SECRET-VALUE see @pasted.txt")
			require.NoError(t, err)
			turn.send(t, "/lead "+large.Placeholder+" and "+small.Placeholder+" with @typed.txt", slices.Concat(refsTo(large), refsTo(small)), false)
			require.Contains(t, turn.latest(t), "too large to include inline")
			files, _ := turn.attached(t)
			require.Equal(t, []string{"typed.txt"}, files)
			shown, _, _ := strings.Cut(turn.latest(t), fileRefContentsMarker)
			turn.removeCommands()
			if !room {
				require.NoError(t, os.Truncate(turn.saved.Path, maxSessionPasteBytes))
			}
			text, refs := turn.rewound(t, "terminal")
			require.Len(t, refs, 1)
			if !room {
				require.Equal(t, shown, text)
				require.Equal(t, large.Id, refs[0].Id)
				return
			}
			require.Equal(t, refs[0].Placeholder+" @typed.txt", text)
			turn.enter(t, text, refs, false)
			files, _ = turn.attached(t)
			require.Equal(t, []string{"typed.txt"}, files)
			require.Contains(t, turn.latest(t), shown)
		})
	}
}

func TestRewindReadsNoMoreFilesThanItNeeds(t *testing.T) {
	turn := sendPasted(t, "first", "unused")
	var text strings.Builder
	for i := range 60 {
		name := fmt.Sprintf("log-%d.txt", i)
		require.NoError(t, os.WriteFile(filepath.Join(turn.ws, name), make([]byte, 1<<20), 0o600))
		fmt.Fprintf(&text, "@%s ", name)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	require.True(t, turn.ls.agent.attachesMore(text.String(), nil))
	runtime.ReadMemStats(&after)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(5<<20), "it read files past the first that attaches")
}

// Preparing a deny rule walks its folders. Done again for each name, that takes seconds for a paste of code with thousands of decorators.
func TestRewindPreparesTheDenyRulesOnce(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	var text strings.Builder
	for i := range 200 {
		fmt.Fprintf(&text, "@decorator_%d ", i)
	}
	allocated := func(rules ...string) float64 {
		a := &Agent{workspace: ws, engine: denyEngine(rules...)}
		return testing.AllocsPerRun(3, func() { require.False(t, a.attachesMore(text.String(), nil)) })
	}
	rules := make([]string, 50)
	for i := range rules {
		rules[i] = fmt.Sprintf("ReadFile(secret-%d/**)", i)
	}
	// Matching each name against the rules takes about twice as many, and preparing the rules for each name over 20 times.
	require.Less(t, allocated(rules...), 6*allocated(), "it prepared the deny rules for each name")
}

// A name that is no file isn't passed over sooner than a denied file, or the time a rewind takes would tell a remote client plainly which denied files exist.
func TestRewindChecksAMissingNameAsItDoesADeniedFile(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	testhome.WriteFile(t, filepath.Join(ws, "hidden-here.txt"), "here")
	a := &Agent{workspace: ws, engine: denyEngine("ReadFile(hidden*)")}
	allocated := func(name string) float64 {
		var text strings.Builder
		for i := range 100 {
			fmt.Fprintf(&text, "@%s%s ", strings.Repeat("./", i), name)
		}
		return testing.AllocsPerRun(3, func() { require.False(t, a.attachesMore(text.String(), nil)) })
	}
	// The denied file takes about 0.7 times as many, and at least 1.4 times as many once each name is first checked to be a file.
	require.Less(t, allocated("hidden-here.txt"), 1.2*allocated("hidden-gone.txt"), "it passed over the missing name")
}

func TestRewindFindsTheFilesThatSendingAttaches(t *testing.T) {
	setTestHome(t)
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	for _, name := range []string{"open.txt", "hidden.txt", "folder/in.txt", "../outside.txt", "../other/dir/in.txt"} {
		testhome.WriteFile(t, filepath.Join(ws, name), name)
	}
	for _, name := range []string{"shot.png", "hidden.png", "../outside.png"} {
		require.NoError(t, os.WriteFile(filepath.Join(ws, name), encodedPNG(t, 10, 10), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(ws, "broken.png"), []byte("no image"), 0o600))
	attaches := map[string]bool{
		"@open.txt": true, "@./folder/../open.txt": true, "@" + filepath.Join(ws, "open.txt"): true, "@shot.png": true, "@../outside.png": true, filepath.Join(ws, "shot.png"): true,
		"@missing.txt": false, "@missing.png": false, "@missing/open.txt": false, "@open.txt/x": false, "@folder": false, "@": false, "@.": false,
		"@hidden.txt": false, "@hidden.png": false, "@hidden-missing.txt": false, "@../outside.txt": false, "@broken.png": false,
	}
	if runtime.GOOS != "windows" {
		for link, target := range map[string]string{"link.txt": "open.txt", "link.png": "shot.png", "dangling.txt": "missing.txt", "to-hidden.txt": "hidden.txt", "to-outside.txt": "../outside.txt", "to-dir": "../other/dir"} {
			require.NoError(t, os.Symlink(filepath.Join(ws, target), filepath.Join(ws, link)))
		}
		maps.Copy(attaches, map[string]bool{
			"@link.txt": true, "@link.png": true, "@dangling.txt": false, "@to-hidden.txt": false, "@to-outside.txt": false,
			// The path is cleaned before its links are followed, and beside the linked folder there is no such image.
			"@" + ws + "/to-dir/../shot.png": true,
		})
		// Longer than the system takes in one call, but opened a folder at a time.
		deep := strings.Repeat(strings.Repeat("d", 200)+"/", 25) + "deep.txt"
		root, err := os.OpenRoot(ws)
		require.NoError(t, err)
		defer root.Close()
		require.NoError(t, root.MkdirAll(filepath.Dir(deep), 0o700))
		require.NoError(t, root.WriteFile(deep, []byte("deep"), 0o600))
		attaches["@"+deep] = true
	}
	inWorkspace := &Agent{workspace: ws, engine: denyEngine("ReadFile(hidden*)")}
	// The names and the rules are read from the folder the session works in.
	inWorktree := &Agent{workspace: t.TempDir(), engine: denyEngine("ReadFile(hidden*)")}
	inWorktree.worktree.Store(&activeWorktree{Dir: ws, Root: ws})
	for where, a := range map[string]*Agent{"the workspace": inWorkspace, "a worktree": inWorktree} {
		for text, want := range attaches {
			sent, images := a.resolveFileRefs(text)
			require.Equal(t, want, sent != text || len(images) > 0, "sending %s in %s", text, where)
			require.Equal(t, want, a.attachesMore(text, nil), "rewinding %s in %s", text, where)
		}
	}
}

// window is a terminal on the session, run as its program runs it.
type window struct {
	model tea.Model
	msgs  chan tea.Msg
}

func (w *window) run(t *testing.T, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	go func() {
		select {
		case w.msgs <- cmd():
		case <-t.Context().Done():
		}
	}()
}

func (w *window) update(t *testing.T, msgs ...tea.Msg) {
	t.Helper()
	for _, msg := range msgs {
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, cmd := range batch {
				w.run(t, cmd)
			}
			continue
		}
		var cmd tea.Cmd
		w.model, cmd = w.model.Update(msg)
		w.run(t, cmd)
	}
}

func (w *window) awaits(t *testing.T, text string) {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for !strings.Contains(w.model.View().Content, text) {
		select {
		case msg := <-w.msgs:
			w.update(t, msg)
		case <-deadline:
			t.Fatalf("the window never showed %q:\n%s", text, w.model.View().Content)
		}
	}
}

// The terminal attaches an image whose path its input holds at the next key, and skips a quote with no partner on its line.
func TestTerminalAttachesNoImageThatOnlyARewoundPasteNames(t *testing.T) {
	for name, paste := range map[string]string{
		"quotes on other lines":    "SECRET-VALUE it's here:\nIMAGE\nand it's odd",
		"quoted text of two lines": "SECRET-VALUE \"IMAGE\nand more\"",
		"quote with no partner":    "SECRET-VALUE see 'IMAGE",
	} {
		t.Run(name, func(t *testing.T) {
			image := filepath.Join(t.TempDir(), "pasted.png")
			require.NoError(t, os.WriteFile(image, encodedPNG(t, 30, 10), 0o600))
			turn := sendPasted(t, "PASTE", strings.ReplaceAll(paste, "IMAGE", image), withPromptHook(t, redactingHook))
			_, images := turn.attached(t)
			require.Zero(t, images)

			w := &window{msgs: make(chan tea.Msg), model: tui.NewFullscreenModel(tui.Config{Ctx: t.Context(), Agent: turn.runner(t, turn.id), ResumeHistory: true})}
			w.update(t, tea.WindowSizeMsg{Width: 120, Height: 40}, tea.KeyPressMsg{Code: tea.KeyEscape}, tea.KeyPressMsg{Code: tea.KeyEscape})
			w.awaits(t, "Rewind")
			w.update(t, tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeyEnter})
			w.awaits(t, "Conversation restored")
			w.update(t, tea.KeyPressMsg{Code: '?', Text: "?"}, tea.KeyPressMsg{Code: tea.KeyEnter})
			w.awaits(t, "answer")
			awaitTurnsSettled(t, turn.ls)
			require.Contains(t, turn.latest(t), "REDACTED")
			require.Contains(t, turn.latest(t), "?")
			_, images = turn.attached(t)
			require.Zero(t, images)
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

func TestCheckpointSavesFileNamesOnlyForTextARewindCanHandBackAsAPaste(t *testing.T) {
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
		{"text that opens a command", "SECRET-VALUE and @typed.txt", withPromptHook(t, "s|SECRET-VALUE|/clear|"), `"typedRefs":["typed.txt"]`},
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
