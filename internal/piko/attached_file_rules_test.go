package piko

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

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
				require.Contains(t, got.notices, "piko didn't attach "+name+": a deny rule covers it.")
			}
			for _, name := range []string{"alias.txt", "alias.png"} {
				require.Contains(t, got.notices, "piko didn't attach "+name+": a deny rule covers where it leads through a symbolic link.")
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
				require.Contains(t, got.notices, "piko didn't attach "+name+": it leads outside the workspace through a symbolic link.")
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

// The terminal reads an image dropped into it and sends only its bytes, so it checks the session's rules first.
func TestTerminalChecksASessionsDenyRules(t *testing.T) {
	rig, ls := workflowRig(t, "native", func(workflowRequest) workflowReply { return workflowReply{Text: "done"} }, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
		writeFileContents(t, rig.ws, map[string]string{".agents/settings.local.json": `{"permissions":{"deny":["ReadFile(hidden.png)"],"ask":["ReadFile(asked.png)"]}}`})
		writeTestPNG(t, filepath.Join(rig.ws, "hidden.png"))
		require.NoError(t, os.Symlink(filepath.Join(rig.ws, "hidden.png"), filepath.Join(rig.ws, "alias.png")))
	})
	runner := rig.runner(t, ls.id)
	for name, want := range map[string]bool{"hidden.png": true, "alias.png": true, "asked.png": false, "open.png": false} {
		denied, err := runner.DeniesRead(filepath.Join(rig.ws, name))
		require.NoError(t, err)
		require.Equal(t, want, denied, name)
	}
	runner.remote = true
	denied, err := runner.DeniesRead(filepath.Join(rig.ws, "hidden.png"))
	require.NoError(t, err)
	require.False(t, denied, "a session on another machine has rules for the files there")
}
