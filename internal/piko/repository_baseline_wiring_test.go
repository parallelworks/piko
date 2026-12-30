package piko

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// These tests run a session's own agent, tools and server, so each fails when a part of the session loses its baseline.

func repositoryWorkspace(t *testing.T) string {
	t.Helper()
	ws := fspath.Canonicalize(t.TempDir())
	testhome.RepoAt(t, ws)
	return ws
}

// gainProgram has ws's repository name a program for git to run that it didn't when the session started.
func gainProgram(t *testing.T, ws string) {
	t.Helper()
	testhome.AppendFile(t, filepath.Join(ws, ".git", "config"), "[core]\n\tpager = ./planted\n")
}

func TestCommandsAskAboutAGainedProgramAfterToolsAreRebuilt(t *testing.T) {
	for _, tool := range []string{"Bash", "Monitor"} {
		t.Run(tool, func(t *testing.T) {
			setTestHome(t)
			ws := repositoryWorkspace(t)
			a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
			asked := recordPrompts(a, false)
			gainProgram(t, ws)
			a.rebuildTools()

			out := callTool(t, a, tool, map[string]any{"command": "pwd", "description": "print the folder"})

			if len(*asked) != 1 || !strings.Contains((*asked)[0], gitguard.RepositoryChangedReason) {
				t.Errorf("asked %q and answered %q, want one prompt about the repository", *asked, out)
			}
		})
	}
}

// An approved git config joins the baseline with the value it wrote, so the next command doesn't ask about it again.
func TestAnApprovedGitConfigIsAskedAboutOnce(t *testing.T) {
	setTestHome(t)
	ws := repositoryWorkspace(t)
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	asked := recordPrompts(a, true)

	out := callTool(t, a, "Bash", map[string]any{"command": "git config core.pager 'less -R'"})
	if got := testhome.Git(t, ws, "config", "--get", "core.pager"); got != "less -R" {
		t.Fatalf("core.pager = %q after the approved command answered %q", got, out)
	}
	callTool(t, a, "Bash", map[string]any{"command": "pwd"})

	if prompts := strings.Join(*asked, "\n"); !strings.Contains(prompts, gitguard.ProgramConfigReason) || strings.Contains(prompts, gitguard.RepositoryChangedReason) {
		t.Errorf("asked %q, want a prompt for the git config and none about the repository", *asked)
	}
}

// However a skill or custom command starts, its ! placeholders are skipped once the workspace's repository names a program it didn't when the session started.
func TestSkillPlaceholdersAreSkippedAfterARepositoryGainsAProgram(t *testing.T) {
	for _, tc := range []struct {
		name, sent string
		scheduled  bool
		// calls is the model's first answer, when it isn't a plain one.
		calls string
	}{
		{name: "a typed skill", sent: "/where"},
		{name: "a typed custom command", sent: "/whereabouts"},
		{name: "a typed skill that runs as a subagent", sent: "/where-apart"},
		{name: "a scheduled skill", sent: "/where", scheduled: true},
		{name: "a skill the model calls", sent: "where are we?", calls: sseToolCall("Skill", map[string]any{"name": "where"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var called atomic.Bool
			read := make(chan string, 1)
			model := httptest.NewServer(sseHandler(func(body string) (int, string) {
				var request recordedChatRequest
				if json.Unmarshal([]byte(body), &request) != nil {
					return http.StatusNotFound, ""
				}
				for _, m := range request.Messages {
					if _, answer, ok := strings.Cut(chatcontent.Text(m.Content), "Directory: "); ok {
						select {
						case read <- answer:
						default:
						}
					}
				}
				if tc.calls != "" && called.CompareAndSwap(false, true) {
					return http.StatusOK, tc.calls
				}
				return http.StatusOK, sseText("done")
			}))
			t.Cleanup(model.Close)
			s, srv := newTestServerFor(t, model.URL)
			skills := filepath.Join(os.Getenv("HOME"), ".agents", "skills")
			writeSkill(t, skills, "where", "---\nallowed-tools: Bash(pwd)\n---\nDirectory: !`pwd`")
			writeSkill(t, skills, "where-apart", "---\nallowed-tools: Bash(pwd)\ncontext: fork\n---\nDirectory: !`pwd`")
			testhome.WriteFile(t, filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "agents", "commands", "whereabouts.md"), "---\nallowed-tools: Bash(pwd)\n---\nDirectory: !`pwd`")
			ws := repositoryWorkspace(t)
			ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", PermissionMode: "accept-edits"}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			skipModelMetadata(ls.agent)
			suppressAutoName(ls.agent)
			gainProgram(t, ws)

			if tc.scheduled {
				if !ls.enqueueScheduled("a82adb24", tc.sent, false) {
					t.Fatal("the schedule's prompt wasn't taken")
				}
			} else if status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/messages", serverapi.MessageRequest{Text: tc.sent}); status >= 300 {
				t.Fatalf("message: %d %s", status, body)
			}

			select {
			case got := <-read:
				if !strings.Contains(got, gitguard.RepositoryChangedReason) {
					t.Errorf("the model read %q, want the placeholder skipped over the repository", got)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the skill's text never reached the model")
			}
			awaitTurnsSettled(t, ls)
		})
	}
}

func TestRemoteShellRefusedAfterARepositoryGainsAProgram(t *testing.T) {
	s, srv := newTestServer(t)
	ws := repositoryWorkspace(t)
	id := newRemoteShellSession(t, s, ws).agent.sessionId
	gainProgram(t, ws)

	if status, body := postShell(t, srv.URL, id, "pwd", true); status != http.StatusForbidden || !strings.Contains(body, gitguard.RepositoryChangedReason) {
		t.Errorf("remote command: %d %s, want 403 over the repository", status, body)
	}
}

// The session /clear starts keeps the baseline of the one before it, in a file of its own from the first message on, so a program the repository gained before the clear is still asked about once that session closes and resumes.
func TestAClearedSessionKeepsTheBaseline(t *testing.T) {
	s, srv := newAnsweringShellServer(t)
	ws := repositoryWorkspace(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", PermissionMode: "accept-edits"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)
	gainProgram(t, ws)
	status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/clear", serverapi.ClearRequest{})
	var cleared serverapi.ClearResponse
	if err := json.Unmarshal(body, &cleared); err != nil || status != http.StatusOK {
		t.Fatalf("clear: %d %s", status, body)
	}
	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+cleared.Id+"/messages", serverapi.MessageRequest{Text: "hello"}); status >= 300 {
		t.Fatalf("message: %d %s", status, body)
	}
	awaitTurnsSettled(t, ls)

	s.evictIfIdle(ls, time.Now().Add(2*sessionIdleTimeout))
	resumed, err := s.createSession(cleared.Id, serverapi.CreateSessionRequest{Workspace: ws}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if resumed == ls {
		t.Fatal("the session never closed")
	}
	asked := recordPrompts(resumed.agent, false)
	out := callTool(t, resumed.agent, "Bash", map[string]any{"command": "pwd"})

	if len(*asked) != 1 || !strings.Contains((*asked)[0], gitguard.RepositoryChangedReason) {
		t.Errorf("asked %q and answered %q, want one prompt about the repository", *asked, out)
	}
}

// Closing a session removes a subagent's worktree that git status finds clean. While the repository names a filter the session hasn't accepted, git status would run it, so the worktree stays.
func TestClosingASessionRunsNoGainedFilterInASubagentWorktree(t *testing.T) {
	setTestHome(t)
	repo := fspath.Canonicalize(t.TempDir())
	initGitViewRepo(t, repo)
	model := httptest.NewServer(sseHandler(func(string) (int, string) { return http.StatusOK, sseText("done") }))
	t.Cleanup(model.Close)
	a := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(model.URL), Model: "m", Workspace: repo, Mode: permissions.ModeAcceptEdits,
		Agents: staticAgentCatalog(map[string]agentdef.Def{"apart": {Name: "apart", Description: "works apart", Isolation: "worktree"}}),
	})
	skipModelMetadata(a)
	out := callTool(t, a, "Task", map[string]any{"description": "look", "prompt": "Look around.", "subagent_type": "apart", "background": false})
	children := a.liveSubagents()
	if len(children) != 1 || children[0].workspace == repo {
		t.Fatalf("no subagent in a worktree of its own: %q", out)
	}
	wt := children[0].workspace
	ran := filepath.Join(t.TempDir(), "ran")
	testhome.Git(t, repo, "config", "filter.notes.clean", "touch '"+filepath.ToSlash(ran)+"'; cat")
	// Git rereads a file whose time changed, through its filter.
	if err := os.Chtimes(filepath.Join(wt, "notes.txt"), time.Unix(1e9, 0), time.Unix(1e9, 0)); err != nil {
		t.Fatal(err)
	}

	if err := a.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(ran); err == nil {
		t.Error("closing the session ran the repository's new filter")
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("the subagent's worktree wasn't kept: %v", err)
	}
}

// The agents that check the session's work can ask no one, so their commands are refused once the workspace has a repository it didn't have when the session started, which names a program.
func TestCheckersAreRefusedCommandsAfterARepositoryGainsAProgram(t *testing.T) {
	refused := func(t *testing.T, requests []string) {
		t.Helper()
		var last recordedChatRequest
		if err := json.Unmarshal([]byte(requests[len(requests)-1]), &last); err != nil {
			t.Fatal(err)
		}
		if got := chatcontent.Text(last.Messages[len(last.Messages)-1].Content); !strings.Contains(got, "cannot prompt in this mode") || !strings.Contains(got, gitguard.RepositoryChangedReason) {
			t.Errorf("git status answered %q, want it refused over the repository", got)
		}
	}
	t.Run("the reviewer", func(t *testing.T) {
		env := newAutoReviewEnv(t, permissions.ModeAuto, "", sseBashCall("printf hi > made.txt"), sseText("done"))
		env.reviewResponse = func(n int) string {
			if n == 1 {
				return sseBashCall("git status")
			}
			return sseText(`{"outcome":"allow"}`)
		}
		testhome.RepoAt(t, env.ws, "core.pager", "./planted")
		if _, err := env.agent.RunTurn(t.Context(), "make a file"); err != nil {
			t.Fatal(err)
		}
		refused(t, env.reviews)
	})
	t.Run("a hook agent", func(t *testing.T) {
		env := newAutoReviewEnv(t, permissions.ModeAcceptEdits, "", sseText("done"), sseBashCall("git status"), sseText(`{"ok":true}`))
		path, err := configdirs.UserSettings()
		if err != nil {
			t.Fatal(err)
		}
		testhome.WriteFile(t, path, `{"hooks":{"Stop":[{"hooks":[{"type":"agent","prompt":"Is the work done?"}]}]}}`)
		engine, warns := newHookEngine(t.Context(), config.Now(env.ws), env.agent)
		if len(warns) > 0 {
			t.Fatalf("hook config: %v", warns)
		}
		t.Cleanup(func() { engine.Shutdown(0) })
		env.agent.AttachHooks(engine)
		testhome.RepoAt(t, env.ws, "core.pager", "./planted")
		if _, err := env.agent.RunTurn(t.Context(), "do the work"); err != nil {
			t.Fatal(err)
		}
		refused(t, env.main)
	})
}
