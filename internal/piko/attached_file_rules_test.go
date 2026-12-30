package piko

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

// resolveFileRefs is prompt with the files it names attached. It doesn't wait for a file another program holds a lease on.
func (a *Agent) resolveFileRefs(prompt string) (string, []modelimage.Attachment) {
	return a.attachFileRefs(regularfile.NoWait, prompt, fileRefs(prompt), func(string) {})
}

// attachRoute is one way text that names files becomes a turn's prompt.
type attachRoute struct {
	name string
	// home holds the user's skill or command for a route that runs one.
	home func(text string) map[string]string
	// task has the model start a subagent with the text as its prompt.
	task bool
	send func(t *testing.T, rig *clientTestRig, ls *liveSession, text string) []serverapi.StreamEvent
}

func attachRoutes() []attachRoute {
	type sender = func(t *testing.T, rig *clientTestRig, ls *liveSession, text string) []serverapi.StreamEvent
	terminal := func(message func(text string) string) sender {
		return func(t *testing.T, rig *clientTestRig, ls *liveSession, text string) []serverapi.StreamEvent {
			var events []serverapi.StreamEvent
			for event := range rig.runner(t, ls.id).RunTurnStreaming(t.Context(), message(text), nil) {
				if event, ok := event.(wireEvent); ok {
					require.NotEqual(t, "error", event.ev.Type, event.ev.Content)
					events = append(events, event.ev)
				}
			}
			return events
		}
	}
	as := func(message string) func(string) string { return func(string) string { return message } }
	return []attachRoute{
		{name: "terminal", send: terminal(func(text string) string { return text })},
		{name: "web", send: func(t *testing.T, rig *clientTestRig, ls *liveSession, text string) []serverapi.StreamEvent {
			ls.agent.engine.SetMode(permissions.ModeReadOnly)
			ls.agent.SetRemoteControl(true)
			status, body := remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/messages", serverapi.MessageRequest{Text: text})
			require.Equal(t, http.StatusOK, status, "%s", body)
			return nil
		}},
		{name: "schedule", send: func(t *testing.T, _ *clientTestRig, ls *liveSession, text string) []serverapi.StreamEvent {
			require.True(t, ls.enqueueScheduled("nightly", text, false))
			return nil
		}},
		{name: "skill arguments", home: func(string) map[string]string {
			return map[string]string{".agents/skills/compare/SKILL.md": "---\nname: compare\ndescription: Compare files.\n---\nCompare the files: $ARGUMENTS"}
		}, send: terminal(func(text string) string { return "/compare " + text })},
		{name: "forked skill", home: func(text string) map[string]string {
			return map[string]string{".agents/skills/compare/SKILL.md": "---\nname: compare\ndescription: Compare files.\ncontext: fork\nbackground: false\n---\n" + text}
		}, send: terminal(as("/compare"))},
		{name: "custom command", home: func(text string) map[string]string {
			return map[string]string{".claude/commands/compare.md": text}
		}, send: terminal(as("/compare"))},
		{name: "Task prompt", task: true, send: terminal(as("delegate the comparison"))},
	}
}

// attached is what a route's model requests held, and what the person was told.
type attached struct {
	bodies  []string
	notices string
}

// sendByRoute sends text by route in a session whose workspace prepare fills first.
func sendByRoute(t *testing.T, route attachRoute, prepare func(ws string) (text string)) attached {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	var text string
	rig, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, request.Body)
		if route.task && len(bodies) == 1 {
			arguments, err := json.Marshal(map[string]any{"description": "Compare", "prompt": text, "background": false})
			if err != nil {
				t.Error(err)
			}
			return workflowReply{Tool: "Task", Arguments: string(arguments)}
		}
		return workflowReply{Text: "compared"}
	}, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
		text = prepare(fspath.Canonicalize(rig.ws))
		if route.home != nil {
			writeFileContents(t, rig.home, route.home(text))
		}
	})
	events := route.send(t, rig, ls, text)
	testwait.Within(t, 15*time.Second, "the turn to finish", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(bodies) > 0 && ls.agent.MessageCount() >= 2 && !ls.goalBusy() && !ls.agent.PendingSubagentWork()
	})
	var notices []string
	for _, item := range ls.agent.ConversationHistory() {
		if item.Kind == "notice" {
			notices = append(notices, item.Text)
		}
	}
	for _, event := range events {
		if event.Type == "subagent_action" {
			notices = append(notices, event.Content)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	return attached{bodies: bodies, notices: strings.Join(notices, "\n")}
}

// requestWith is the first model request that holds text.
func (a attached) requestWith(t *testing.T, text string) string {
	t.Helper()
	for _, body := range a.bodies {
		if strings.Contains(body, text) {
			return body
		}
	}
	require.Fail(t, "no model request holds "+text)
	return ""
}

func TestAttachedFilesFollowDenyRules(t *testing.T) {
	for _, route := range attachRoutes() {
		t.Run(route.name, func(t *testing.T) {
			var dropped, quoted string
			got := sendByRoute(t, route, func(ws string) string {
				writeFileContents(t, ws, map[string]string{
					".agents/settings.local.json": `{"permissions":{"deny":["ReadFile(.env)","ReadFile(named.txt)","ReadFile(hidden/**)"]}}`,
					".env":                        "denied-contents",
					"open.txt":                    "open-contents",
					"hidden/keep":                 "",
				})
				dropped, quoted = filepath.Join(ws, "hidden", "dropped.png"), filepath.Join(ws, "hidden", "with space.png")
				for _, path := range []string{filepath.Join(ws, "open.png"), filepath.Join(ws, "hidden", "typed.png"), dropped, quoted} {
					writeTestPNG(t, path)
				}
				require.NoError(t, os.Symlink(filepath.Join(ws, ".env"), filepath.Join(ws, "alias.txt")))
				require.NoError(t, os.Symlink(filepath.Join(ws, "open.txt"), filepath.Join(ws, "named.txt")))
				require.NoError(t, os.Symlink(filepath.Join(ws, "hidden", "typed.png"), filepath.Join(ws, "alias.png")))
				return "compare @.env @alias.txt @named.txt @hidden/typed.png @alias.png " + dropped + " '" + quoted + "' with @open.txt and @open.png"
			})
			body := got.requestWith(t, "open-contents")
			require.Equal(t, 1, strings.Count(body, "data:image/"), "only the image no rule covers is attached")
			for _, body := range got.bodies {
				require.NotContains(t, body, "denied-contents")
				require.NotContains(t, body, "Contents of @named.txt")
				require.LessOrEqual(t, strings.Count(body, "data:image/"), 1)
			}
			for _, name := range []string{".env", "named.txt", "hidden/typed.png", dropped, quoted} {
				require.Contains(t, got.notices, "piko didn't attach `"+name+"`: a deny rule covers it.")
			}
			for _, name := range []string{"alias.txt", "alias.png"} {
				require.Contains(t, got.notices, "piko didn't attach `"+name+"`: a deny rule covers where it leads through a symbolic link.")
			}
			require.NotContains(t, got.notices, "open.")
		})
	}
}

func TestAttachedTextStaysInTheWorkspace(t *testing.T) {
	for _, route := range attachRoutes() {
		t.Run(route.name, func(t *testing.T) {
			var direct string
			got := sendByRoute(t, route, func(ws string) string {
				outside := t.TempDir()
				direct = filepath.Join(outside, "other.txt")
				writeFileContents(t, outside, map[string]string{"other.txt": "outside-contents"})
				writeFileContents(t, ws, map[string]string{"open.txt": "open-contents", "sub/kept.txt": "kept-contents"})
				for name, target := range map[string]string{"link.txt": direct, "linked": outside, "inside.txt": filepath.Join(ws, "sub", "kept.txt")} {
					require.NoError(t, os.Symlink(target, filepath.Join(ws, name)))
				}
				return "compare @link.txt @linked/other.txt @" + direct + " with @open.txt and @inside.txt"
			})
			require.Contains(t, got.requestWith(t, "open-contents"), "kept-contents", "a link that stays inside the workspace is attached")
			for _, body := range got.bodies {
				require.NotContains(t, body, "outside-contents")
			}
			for _, name := range []string{"link.txt", "linked/other.txt"} {
				require.Contains(t, got.notices, "piko didn't attach `"+name+"`: it leads outside the workspace through a symbolic link.")
			}
			require.NotContains(t, got.notices, direct)
			require.NotContains(t, got.notices, "inside.txt")
		})
	}
}

// The workspace may itself be reached through a link, and a file may be named by either path to it.
func TestFilesAttachInALinkedWorkspace(t *testing.T) {
	real := t.TempDir()
	writeFileContents(t, real, map[string]string{"open.txt": "open-contents", "sub/kept.txt": "kept-contents", ".env": "denied-contents"})
	linked := filepath.Join(t.TempDir(), "linked")
	require.NoError(t, os.Symlink(real, linked))
	for _, cwd := range []string{linked, real} {
		a := &Agent{workspace: cwd, engine: permissions.NewEngine(permissions.ModeReadOnly, nil)}
		a.engine.SetRules([]permissions.Rule{denyRule("ReadFile(.env)")})
		text, _ := a.resolveFileRefs("see @open.txt, @" + filepath.Join(linked, "sub", "kept.txt") + " and @.env")
		require.Contains(t, text, "open-contents", "workspace %s", cwd)
		require.Contains(t, text, "kept-contents", "workspace %s", cwd)
		require.NotContains(t, text, "denied-contents", "workspace %s", cwd)
	}
}

// The terminal reads an image dropped into it and sends only its bytes, so it checks the session's rules first, as the session would.
func TestTerminalChecksASessionsDenyRules(t *testing.T) {
	outside := t.TempDir()
	rig, ls := workflowRig(t, "native", func(workflowRequest) workflowReply { return workflowReply{Text: "done"} }, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
		writeUserSettings(t, rig.home, map[string]any{"permissions": map[string]any{"deny": []string{"ReadFile(~/private/**)", "ReadFile(/" + filepath.ToSlash(outside) + "/**)"}}})
		writeFileContents(t, rig.ws, map[string]string{
			".agents/settings.json":       `{"permissions":{"deny":["ReadFile(shots/a.png)","WriteFile(written.png)"]}}`,
			".agents/settings.local.json": `{"permissions":{"deny":["ReadFile(hidden.png)"],"ask":["ReadFile(asked.png)"]}}`,
		})
		writeTestPNG(t, filepath.Join(rig.ws, "hidden.png"))
		require.NoError(t, os.Symlink(filepath.Join(rig.ws, "hidden.png"), filepath.Join(rig.ws, "alias.png")))
	})
	runner := rig.runner(t, ls.id)
	check := func(want map[string]bool) {
		t.Helper()
		for path, want := range want {
			denied, err := runner.DeniesRead(path)
			require.NoError(t, err)
			require.Equal(t, want, denied, path)
			session := pathguard.Denials(ls.agent.engine, ls.agent.cwd()).RefRefused(ls.agent.cwd(), path, fspath.CanonicalizeAncestor(path))
			require.Equal(t, want, session != "", path)
		}
	}
	in := func(name string) string { return filepath.Join(rig.ws, name) }
	want := map[string]bool{
		filepath.Join(rig.home, "private", "a.png"): true, filepath.Join(rig.home, "a.png"): false, filepath.Join(outside, "a.png"): true,
		in("shots/a.png"): true, in("sub/shots/a.png"): false, in("written.png"): false,
		in("hidden.png"): true, in("sub/hidden.png"): true, in("alias.png"): true, in("asked.png"): false, in("open.png"): false,
	}
	require.False(t, settings.LoadCode().WorkspaceTrusted(ls.agent.workspace))
	check(want)
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(ls.agent.workspace, true))
	ls.agent.ReloadPermissionRules()
	check(want)

	_, err := runner.HandleSlashCommand(t.Context(), "permissions", "add deny local ReadFile(open.png)")
	require.NoError(t, err)
	check(map[string]bool{in("open.png"): true, in("hidden.png"): true})

	runner.remote = true
	denied, err := runner.DeniesRead(in("hidden.png"))
	require.NoError(t, err)
	require.False(t, denied, "a session on another machine has rules for the files there")
}

// A .. after a link leaves the folder the link leads to when the system follows the path, but the folder that holds the link when it's read as written.
func TestAttachedFileIsTheOneThatWasChecked(t *testing.T) {
	base := t.TempDir()
	ws, beside := filepath.Join(base, "ws"), filepath.Join(base, "beside")
	writeFileContents(t, ws, map[string]string{"same.txt": "checked-contents"})
	writeFileContents(t, beside, map[string]string{"same.txt": "other-contents", "folder/keep": ""})
	writeTestPNG(t, filepath.Join(ws, "same.png"))
	require.NoError(t, os.WriteFile(filepath.Join(beside, "same.png"), []byte("not an image"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(beside, "folder"), filepath.Join(ws, "linked")))
	a := &Agent{workspace: ws, engine: permissions.NewEngine(permissions.ModeReadOnly, nil)}

	text, images := a.resolveFileRefs("see @" + ws + "/linked/../same.txt and @" + ws + "/linked/../same.png")

	require.Contains(t, text, "checked-contents")
	require.NotContains(t, text, "other-contents")
	require.Len(t, images, 1)
}

// ReadFile opens a folder /add-dir added without asking, so a link in the workspace that leads there is attached.
func TestLinkIntoAnAddedFolderIsAttached(t *testing.T) {
	ws, added := t.TempDir(), t.TempDir()
	writeFileContents(t, added, map[string]string{"notes.txt": "added-contents", ".env": "denied-contents"})
	require.NoError(t, os.Symlink(added, filepath.Join(ws, "added")))
	a := &Agent{workspace: ws, engine: permissions.NewEngine(permissions.ModeReadOnly, nil), approvedReadDirs: newApprovedDirectories(nil)}
	a.engine.SetRules([]permissions.Rule{denyRule("ReadFile(" + filepath.ToSlash(added) + "/.env)")})
	var notices []string
	attach := func(prompt string) string {
		notices = nil
		text, _ := a.attachFileRefs(t.Context(), prompt, fileRefs(prompt), func(notice string) { notices = append(notices, notice) })
		return text
	}

	require.NotContains(t, attach("see @added/notes.txt"), "added-contents")
	require.Len(t, notices, 1)

	a.approvedReadDirs.add(added, true)
	require.Contains(t, attach("see @added/notes.txt"), "added-contents")
	require.Empty(t, notices)
	require.NotContains(t, attach("see @added/.env"), "denied-contents")
	require.Len(t, notices, 1)
	require.NotContains(t, attach("see @"+filepath.Join(added, "notes.txt")), "added-contents", "a path straight into the folder")
	require.Empty(t, notices)
}

// Only the start of a large file is attached, so the rest isn't read either.
func TestAttachedTextIsReadUpToItsLimit(t *testing.T) {
	const limit, large = 50 * 1024, 64 << 20
	ws := t.TempDir()
	a := &Agent{workspace: ws}
	// The limit falls inside a character, as é takes two bytes.
	contents := "x" + strings.Repeat("é", limit)
	path := filepath.Join(ws, "log.txt")
	for _, size := range []int64{0, limit - 1, limit, limit + 1, large} {
		require.NoError(t, os.WriteFile(path, []byte(contents[:min(size, int64(len(contents)))]), 0o600))
		require.NoError(t, os.Truncate(path, size))
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		text, _ := a.resolveFileRefs("see @log.txt")
		runtime.ReadMemStats(&after)
		require.Equal(t, "see @log.txt"+fileRefContentsMarker+"log.txt ---\n"+contents[:min(size, limit)], text, "a file of %d bytes", size)
		require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(large/8), "a file of %d bytes", size)
	}
}

func TestUnattachedNoticeShowsTheNameAsWritten(t *testing.T) {
	a := &Agent{workspace: t.TempDir(), engine: permissions.NewEngine(permissions.ModeReadOnly, nil)}
	a.engine.SetRules([]permissions.Rule{denyRule("ReadFile(**)")})
	for ref, want := range map[string]string{
		"a*b_c.txt":                    "`a*b_c.txt`",
		"[x](https://example.com).txt": "`[x](https://example.com).txt`",
		"a`b.txt":                      "`` a`b.txt ``",
	} {
		var notices []string
		a.attachFileRefs(t.Context(), "", []string{ref}, func(notice string) { notices = append(notices, notice) })
		require.Equal(t, []string{"*piko didn't attach " + want + ": a deny rule covers it.*\n"}, notices)
	}
	var notices []string
	a.attachFileRefs(t.Context(), "", fileRefs("@a.txt @./a.txt @"+a.workspace+"/a.txt @b.txt"), func(notice string) { notices = append(notices, notice) })
	require.Len(t, notices, 2, "one for each file")
}

// checkedEnv is a session whose workspace denies reading .env in settings the person hasn't approved, so the agents that check its actions don't hold the rule.
func checkedEnv(t *testing.T, mode permissions.Mode, script ...string) *autoReviewEnv {
	t.Helper()
	env := newAutoReviewEnv(t, mode, `{"outcome":"allow"}`, script...)
	writeFileContents(t, env.ws, map[string]string{".env": "denied-contents", "open.txt": "open-contents", "rules.txt": "rules-contents", "quoted.txt": "quoted-contents"})
	env.agent.engine.SetRules([]permissions.Rule{{Raw: "ReadFile(.env)", Source: permissions.SourceLocal, Kind: permissions.KindDeny}})
	require.Empty(t, env.agent.checkerRules())
	return env
}

func TestReviewerAttachesNothingItQuotes(t *testing.T) {
	env := checkedEnv(t, permissions.ModeAuto, sseBashCall("echo see @quoted.txt > made.txt; echo see @quoted.txt"), sseBashCall("printf hi > second.txt"), sseText("done"))
	writeTestPNG(t, filepath.Join(env.ws, "open.png"))

	_, err := env.agent.RunTurn(t.Context(), "summarize @.env, @open.txt and "+filepath.Join(env.ws, "open.png"))

	require.NoError(t, err)
	require.Len(t, env.reviews, 2)
	require.Contains(t, env.main[0], "open-contents")
	for _, body := range env.reviews {
		require.Contains(t, body, "@.env", "the reviewer reads the person's message")
		require.NotContains(t, body, "denied-contents")
		require.NotContains(t, body, "quoted-contents")
		require.NotContains(t, body, "data:image/")
	}
	require.Contains(t, env.reviews[1], "see @quoted.txt")
}

func TestHookAgentAttachesOnlyWhatItsOwnPromptNames(t *testing.T) {
	for name, prompt := range map[string]string{
		"input filled in":  "Follow @rules.txt. Is this message fine? $ARGUMENTS",
		"input at the end": "Follow @rules.txt. Is this message fine?",
	} {
		t.Run(name, func(t *testing.T) {
			env := checkedEnv(t, permissions.ModeAcceptEdits, sseText(`{"ok":true}`), sseText("done"))
			path, err := configdirs.UserSettings()
			require.NoError(t, err)
			hook, err := json.Marshal(prompt)
			require.NoError(t, err)
			testhome.WriteFile(t, path, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"agent","prompt":`+string(hook)+`}]}]}}`)
			engine, warns := newHookEngine(t.Context(), config.Now(env.ws), env.agent)
			require.Empty(t, warns)
			t.Cleanup(func() { engine.Shutdown(0) })
			env.agent.AttachHooks(engine)

			_, err = env.agent.RunTurn(t.Context(), "summarize @.env and @open.txt please")

			require.NoError(t, err)
			require.Len(t, env.main, 2)
			require.Contains(t, env.main[0], "@.env and @open.txt please", "the hook reads the message")
			require.Contains(t, env.main[0], "rules-contents")
			require.NotContains(t, env.main[0], "denied-contents")
			require.NotContains(t, env.main[0], "open-contents")
			require.Contains(t, env.main[1], "open-contents")
			require.NotContains(t, env.main[1], "denied-contents")
		})
	}
}

// A subagent may work in a worktree of its own, where the rules start from its folder.
func TestTerminalChecksASubagentsDenyRulesWhereItWorks(t *testing.T) {
	rig, ls := workflowRig(t, "native", func(workflowRequest) workflowReply { return workflowReply{Text: "done"} }, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
		writeFileContents(t, rig.ws, map[string]string{".agents/settings.local.json": `{"permissions":{"deny":["ReadFile(shots/hidden.png)"]}}`})
	})
	elsewhere := t.TempDir()
	child := ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", workspace: elsewhere})
	ls.agent.subagentsMu.Lock()
	ls.agent.subagents = map[string]*Agent{"task-1": child}
	ls.agent.subagentsMu.Unlock()
	runner := rig.runner(t, ls.id)
	for agent, folder := range map[tui.AgentRunner]string{runner: rig.ws, &childRunner{root: runner, subId: "task-1"}: elsewhere} {
		for _, ws := range []string{rig.ws, elsewhere} {
			denied, err := agent.DeniesRead(filepath.Join(ws, "shots", "hidden.png"))
			require.NoError(t, err)
			require.Equal(t, ws == folder, denied)
		}
	}
}

// The terminal asks for the rules as a key is handled, so a daemon that never answers must not hold up typing.
func TestTerminalGivesUpOnRulesThatNeverCome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var held []net.Conn
		conn := newDaemonConn(func(context.Context) (net.Conn, error) {
			client, daemon := net.Pipe()
			held = append(held, daemon)
			return client, nil
		})
		runner := &ClientRunner{ctx: t.Context(), conn: conn, sessionId: "s1"}
		start := time.Now()
		denied, err := runner.DeniesRead("/work/shot.png")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.False(t, denied)
		require.LessOrEqual(t, time.Since(start), 3*time.Second)
		for _, c := range held {
			c.Close()
		}
		synctest.Wait()
	})
}

func TestLoopReadsItsPromptFromTheWorkspaceOnly(t *testing.T) {
	builtIn := builtInLoopPrompt[:40]
	const leadsOutside, denied = "it leads outside the workspace through a symbolic link", "a deny rule covers it"
	for name, tc := range map[string]struct {
		// args follow /loop, which uses loop.md only when they hold no prompt.
		args string
		// shared and own are what the workspace's and the user's loop.md are: "" for none, "file", or the file each is a link to.
		shared, own string
		// folder has the workspace's .claude be a link to the folder of shared.
		folder bool
		// added opens the folder outside with /add-dir, and home has the session work in the home folder.
		added, home      bool
		rules            string
		contents, notice string
	}{
		"a file":                            {shared: "file", contents: "workspace-contents"},
		"a link inside":                     {shared: "notes/loop.md", contents: "inside-contents"},
		"a link outside":                    {shared: "outside", contents: builtIn, notice: leadsOutside},
		"a folder outside":                  {shared: "outside", folder: true, contents: builtIn, notice: leadsOutside},
		"a link into an added folder":       {shared: "outside", added: true, contents: "outside-contents"},
		"a denied file":                     {shared: "file", rules: "ReadFile(.claude/loop.md)", contents: builtIn, notice: denied},
		"a link to a denied file":           {shared: "notes/loop.md", rules: "ReadFile(notes/**)", contents: builtIn, notice: "a deny rule covers where it leads through a symbolic link"},
		"the user's file":                   {own: "file", contents: "user-contents"},
		"the user's link":                   {own: "outside", contents: "outside-contents"},
		"the user's link at home":           {own: "outside", home: true, contents: "outside-contents"},
		"the user's denied file at home":    {own: "file", home: true, rules: "ReadFile(~/.claude/loop.md)", contents: builtIn, notice: denied},
		"an interval":                       {args: " 5m", shared: "outside", contents: builtIn, notice: leadsOutside},
		"an interval in words":              {args: " every 2 hours", shared: "outside", contents: builtIn, notice: leadsOutside},
		"a prompt":                          {args: " check the build", shared: "outside", contents: "check the build"},
		"an interval and a prompt":          {args: " 5m check the build", shared: "outside", contents: "5m check the build"},
		"a prompt and an interval in words": {args: " check the build every 2 hours", shared: "outside", contents: "check the build every 2 hours"},
		"a prompt with a denied file":       {args: " 5m check the build", shared: "file", rules: "ReadFile(.claude/loop.md)", contents: "5m check the build"},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies []string
			var refused string
			rig, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
				mu.Lock()
				defer mu.Unlock()
				bodies = append(bodies, request.Body)
				return workflowReply{Text: "looping"}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				outside := t.TempDir()
				writeFileContents(t, outside, map[string]string{"loop.md": "outside-contents"})
				writeFileContents(t, rig.ws, map[string]string{"notes/loop.md": "inside-contents"})
				writeUserSettings(t, rig.home, map[string]any{"permissions": map[string]any{"deny": []string{tc.rules}}})
				place := func(root, kind, contents string) {
					target := filepath.Join(root, kind)
					switch kind {
					case "":
						return
					case "file":
						writeFileContents(t, root, map[string]string{".claude/loop.md": contents})
						return
					case "outside":
						target = filepath.Join(outside, "loop.md")
					}
					link := filepath.Join(root, ".claude", "loop.md")
					if tc.folder {
						target, link = filepath.Dir(target), filepath.Dir(link)
					}
					require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o700))
					require.NoError(t, os.Symlink(target, link))
				}
				place(rig.ws, tc.shared, "workspace-contents")
				place(rig.home, tc.own, "user-contents")
				refused = filepath.Join(fspath.Canonicalize(rig.ws), ".claude", "loop.md")
				if tc.home {
					request.Workspace = rig.home
					refused = filepath.Join(rig.home, ".claude", "loop.md")
				}
				if tc.added {
					request.AddDirs = []string{outside}
				}
			})
			drainTurn(t, rig.runner(t, ls.id).RunTurnStreaming(t.Context(), "/loop"+tc.args, nil))
			mu.Lock()
			defer mu.Unlock()
			require.NotEmpty(t, bodies)
			require.Contains(t, bodies[0], tc.contents)
			for _, contents := range []string{"workspace-contents", "inside-contents", "outside-contents", "user-contents"} {
				if contents != tc.contents {
					require.NotContains(t, bodies[0], contents)
				}
			}
			var want, notices []string
			if tc.notice != "" {
				want = []string{"*piko didn't attach `" + refused + "`: " + tc.notice + ".*"}
			}
			for _, item := range ls.agent.ConversationHistory() {
				if item.Kind == "notice" {
					notices = append(notices, item.Text)
				}
			}
			require.Equal(t, want, notices)
		})
	}
}
