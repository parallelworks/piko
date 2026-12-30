package piko

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/ossandbox"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// These tests run a session's own tools, so each fails when a tool or its guard loses what the session connects to it.

// Send now lets go of a running command, subagent, skill run as a subagent and fetch: the turn reads the message at once, and the call's own result arrives later.
func TestSendNowLetsGoOfEachToolThatCanFinishLater(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args func(page, started, release string) any
		// The turn reads letGo in place of the result, and the later message holds later.
		letGo, later string
	}{
		{
			tool: "Bash",
			args: func(_, started, release string) any {
				return map[string]any{"command": fmt.Sprintf("touch %q; for _ in {1..1200}; do [ -e %q ] && break; sleep 0.05; done", started, release)}
			},
			letGo: "moved to the background with ID: bash-1",
			later: "bash-1",
		},
		{
			tool: "Task",
			args: func(string, string, string) any {
				return map[string]any{"description": "callers", "prompt": "Find the callers.", "background": false}
			},
			letGo: "moved to the background and keeps working",
			later: "found 3 callers",
		},
		{
			tool:  "Skill",
			args:  func(string, string, string) any { return map[string]any{"name": "survey"} },
			letGo: "moved to the background and keeps working",
			later: "found 3 callers",
		},
		{
			tool:  "WebFetch",
			args:  func(page, _, _ string) any { return map[string]any{"url": page} },
			letGo: "The WebFetch call keeps going",
			later: "found 3 callers",
		},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			if tc.tool == "Bash" && runtime.GOOS == "windows" {
				t.Skip("send now tests need bash")
			}
			allowLoopbackFetches(t)
			dir := t.TempDir()
			started, release := filepath.Join(dir, "started"), filepath.Join(dir, "release")
			released := make(chan struct{})
			finish := sync.OnceFunc(func() {
				testhome.WriteFile(t, release, "")
				close(released)
			})
			// answerLate stands in for the page or the subagent's model, which answers once the test lets it.
			answerLate := func(w http.ResponseWriter, r *http.Request, answer string) {
				if err := os.WriteFile(started, nil, 0o600); err != nil {
					t.Error(err)
				}
				select {
				case <-released:
					fmt.Fprint(w, answer)
				case <-r.Context().Done():
				}
			}
			page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answerLate(w, r, "found 3 callers")
			}))
			t.Cleanup(page.Close)
			args := tc.args(page.URL, started, release)
			var called atomic.Bool
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				switch {
				case strings.Contains(string(body), taskFromMainMarker):
					answerLate(w, r, sseText("found 3 callers"))
				case called.CompareAndSwap(false, true):
					fmt.Fprint(w, sseToolCall(tc.tool, args))
				default:
					fmt.Fprint(w, sseText("on it"))
				}
			}))
			t.Cleanup(model.Close)
			a := NewAgent(AgentConfig{
				Client: parallelworks.NewClient(model.URL), Model: "m", Workspace: t.TempDir(), Mode: permissions.ModeBypass,
				Skills: map[string]skilldef.Skill{"survey": {
					Name: "survey", Description: "Survey the callers.", Body: "Find the callers.", UserInvocable: true,
					Fork: true, ForegroundFork: true, Source: skilldef.SourceUser,
				}},
			})
			t.Cleanup(func() { a.Close(t.Context()) })
			skipModelMetadata(a)
			// A subagent moves only in a session with a window to report to.
			a.SetUISend(func(any) bool { return true })
			// A session the daemon hosts runs on the tools a rebuild wires.
			a.rebuildTools()
			t.Cleanup(finish)

			sendNowDuring(t, a, started, "check the logs too")

			if got := toolResultThenNote(t, a, "check the logs too"); !strings.Contains(got, tc.letGo) {
				t.Errorf("tool result = %q, want it to say %q", got, tc.letGo)
			}
			finish()
			testwait.For(t, "the call's own result", a.PendingSubagentWork)
			a.deliverPendingSubagentResults()
			msgs := a.Messages()
			if got := chatcontent.Text(msgs[len(msgs)-1].Content); !strings.Contains(got, tc.later) {
				t.Errorf("the message after the call ended = %q, want %q in it", got, tc.later)
			}
		})
	}
}

// A FileChanged hook hears of each file WriteFile and EditFile change.
func TestFileChangedHooksHearOfTheFileToolsChanges(t *testing.T) {
	for _, tc := range []struct {
		tool, file, change string
		args               map[string]string
	}{
		{"WriteFile", "made.txt", "created", map[string]string{"path": "made.txt", "content": "new"}},
		{"EditFile", "notes.txt", "modified", map[string]string{"path": "notes.txt", "old_string": "old", "new_string": "new"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			setTestHome(t)
			ws := fspath.Canonicalize(t.TempDir())
			testhome.WriteFile(t, filepath.Join(ws, "notes.txt"), "old")
			a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
			heard := filepath.Join(t.TempDir(), "heard")
			// Renamed into place, so the test never reads half of it.
			attachUserHooks(t, a, map[hooks.Event]string{hooks.FileChanged: fmt.Sprintf("cat > %[1]q.part && mv %[1]q.part %[1]q", heard)})

			out := callTool(t, a, tc.tool, tc.args)

			var raw []byte
			if !testwait.Reached(t, "the FileChanged hook to hear of the change", func() bool {
				var err error
				raw, err = os.ReadFile(heard)
				return err == nil
			}) {
				t.Fatalf("%s answered %q", tc.tool, out)
			}
			type change struct {
				Path   string `json:"file_path"`
				Change string `json:"change_type"`
				Tool   string `json:"tool_name"`
			}
			var got change
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if want := (change{filepath.Join(ws, tc.file), tc.change, tc.tool}); got != want {
				t.Errorf("the hook heard %+v, want %+v", got, want)
			}
		})
	}
}

// A PermissionRequest hook answers for the person about a command, a file outside the workspace and a tool an ask rule covers: a call it denies doesn't run, and the model reads why; one it allows runs unasked; one it leaves open is asked about. What it says, and why another fails, shows in the turn each time.
func TestAPermissionRequestHookAnswersForEachTool(t *testing.T) {
	write := func(path string) string {
		return sseToolCall("WriteFile", map[string]string{"path": path, "content": "x"})
	}
	for name, tc := range map[string]struct {
		call    func(path string) string
		outside bool
		rules   []permissions.Rule
	}{
		"a command":                    {call: func(path string) string { return sseBashCall("touch " + path) }},
		"a file outside the workspace": {call: write, outside: true},
		"a tool an ask rule covers":    {call: write, rules: []permissions.Rule{askRule("WriteFile")}},
	} {
		for _, answer := range []string{"deny", "allow", ""} {
			t.Run(name+"/"+cmp.Or(answer, "no answer"), func(t *testing.T) {
				path := "made"
				if tc.outside {
					path = filepath.Join(t.TempDir(), path)
				}
				env := scriptedEnv(t, permissions.ModeAcceptEdits,
					`echo '{"systemMessage":"heads up","hookSpecificOutput":{"hookEventName":"PermissionRequest","permissionDecision":"`+answer+`","permissionDecisionReason":"not on a Friday"}}'`,
					`{"PermissionRequest":[{"hooks":[{"command":"SCRIPT"},{"command":"echo 'policy server unreachable' >&2; exit 1"}]}]}`,
					tc.call(path), sseText("done"))
				env.agent.engine.SetRules(tc.rules)
				asked := recordPrompts(env.agent, true)
				var notices strings.Builder
				env.agent.SetCallbacks(AgentCallbacks{OnNotice: func(notice string) { notices.WriteString(notice) }})

				if _, err := env.agent.RunTurn(t.Context(), "make it"); err != nil {
					t.Fatal(err)
				}

				if got, want := len(*asked) > 0, answer == ""; got != want {
					t.Errorf("the person was asked %q, want a prompt: %v", *asked, want)
				}
				if !filepath.IsAbs(path) {
					path = filepath.Join(env.ws, path)
				}
				if _, err := os.Stat(path); (err == nil) != (answer != "deny") {
					t.Errorf("the call made its file: %v, want %v", err == nil, answer != "deny")
				}
				if last := (*env.requests)[len(*env.requests)-1]; strings.Contains(last, "not on a Friday") != (answer == "deny") {
					t.Errorf("the model read the hook's reason: %v, want %v", answer != "deny", answer == "deny")
				}
				for _, want := range []string{"heads up", "policy server unreachable"} {
					if got := notices.String(); !strings.Contains(got, want) {
						t.Errorf("the turn's notices = %q, want %q", got, want)
					}
				}
			})
		}
	}
}

// A session reads its own saved paste without asking, from its first turn and after a settings change rebuilds its tools.
func TestASessionReadsItsSavedPasteUnasked(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId(),
		ConfirmDangerous: func(_ context.Context, _, command, reason string) approval.Answer {
			t.Errorf("asked to approve %s: %s", command, reason)
			return approval.Answer{}
		},
	})
	saved, err := a.SaveTextAttachment("pasted line")
	if err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"as the session starts", "after a rebuild"} {
		if got := callTool(t, a, "ReadFile", map[string]string{"path": saved.Path}); !strings.Contains(got, "pasted line") {
			t.Errorf("ReadFile %s = %q, want the paste", when, got)
		}
		a.rebuildTools()
	}
}

// addedFolder is a folder outside the ones every sandboxed command may write, which hold t.TempDir's.
func addedFolder(t *testing.T) string {
	t.Helper()
	if tmp := fspath.Canonicalize(os.TempDir()); tmp == fspath.Canonicalize("/var/tmp") {
		t.Skip("every sandboxed command may write in /var/tmp here")
	}
	dir, err := os.MkdirTemp("/var/tmp", "piko-added-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return fspath.Canonicalize(dir)
}

func TestASandboxedCommandWritesInAnAddedFolder(t *testing.T) {
	a, _, _ := sandboxedAgent(t)
	requireProtectedPaths(t)
	dir := addedFolder(t)
	file := filepath.Join(dir, "notes.txt")
	write := func() string {
		return callTool(t, a, "Bash", map[string]any{"command": fmt.Sprintf("echo x > %q", file)})
	}
	if got := write(); !strings.Contains(got, "Exit code") {
		t.Fatalf("a sandboxed command wrote in a folder the session hasn't added: %q", got)
	}

	a.AddDirectory(t.Context(), dir, false)

	got := write()
	if content, err := os.ReadFile(file); err != nil || string(content) != "x\n" {
		t.Errorf("a sandboxed command couldn't write in the folder the session added: %q, %v", got, err)
	}
}

// The sandbox refuses a PATH folder that is itself one of those commands may write, so its refusal shows, on a machine with no sandbox too, that an added folder is one of them.
func TestTheSandboxIsToldOfAnAddedFolder(t *testing.T) {
	setTestHome(t)
	stubSandboxProbe(t, ossandbox.MethodSeatbelt, nil)
	writeUserCode(t, `{"sandbox":{"enabled":true}}`)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	t.Cleanup(func() { a.Close(t.Context()) })
	dir := fspath.Canonicalize(t.TempDir())
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	refusal := "PATH searches " + dir
	if got := callTool(t, a, "Bash", map[string]any{"command": "true"}); strings.Contains(got, refusal) {
		t.Fatalf("the sandbox had the folder before the session added it: %q", got)
	}

	a.AddDirectory(t.Context(), dir, false)

	if got := callTool(t, a, "Bash", map[string]any{"command": "true"}); !strings.Contains(got, refusal) {
		t.Errorf("Bash = %q, want the sandbox refused for the added folder on PATH", got)
	}
}
