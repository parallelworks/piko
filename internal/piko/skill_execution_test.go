package piko

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestForkSkillAgentType(t *testing.T) {
	defs := slices.Sorted(maps.Keys(agentdef.WithBuiltIn(map[string]agentdef.Def{"reviewer": {Name: "reviewer"}})))
	for agent, want := range map[string]string{"": "", "general-purpose": "", "Explore": "explore", "explore": "explore", "reviewer": "reviewer"} {
		got, err := forkSkillAgentType(agent, defs)
		if err != nil || got != want {
			t.Errorf("forkSkillAgentType(%q) = %q, %v; want %q", agent, got, err, want)
		}
	}
	custom := slices.Sorted(maps.Keys(agentdef.WithBuiltIn(map[string]agentdef.Def{"general-purpose": {Name: "general-purpose"}})))
	if got, err := forkSkillAgentType("general-purpose", custom); err != nil || got != "general-purpose" {
		t.Errorf("forkSkillAgentType(general-purpose) with a custom definition = %q, %v; want the custom type", got, err)
	}
	for _, agent := range []string{"fork", "nope"} {
		if _, err := forkSkillAgentType(agent, defs); err == nil {
			t.Errorf("forkSkillAgentType(%q) succeeded, want an error", agent)
		}
	}
}

type recordedChatRequest struct {
	Effort   string                      `json:"reasoning_effort"`
	Messages []parallelworks.ChatMessage `json:"messages"`
}

func (r recordedChatRequest) text() string {
	var b strings.Builder
	for _, m := range r.Messages {
		b.WriteString(chatcontent.Text(m.Content))
		b.WriteString("\n")
	}
	return b.String()
}

const recordedDoneChunk = `{"choices":[{"delta":{"content":"done"}}]}`

func newRecordingAgent(t *testing.T, skills map[string]skilldef.Skill) (*Agent, func() []recordedChatRequest) {
	t.Helper()
	return newScriptedAgent(t, skills, func(int) string { return recordedDoneChunk })
}

// newScriptedAgent answers the nth request, counted from 1, with reply(n) as its one stream chunk.
func newScriptedAgent(t *testing.T, skills map[string]skilldef.Skill, reply func(int) string) (*Agent, func() []recordedChatRequest) {
	t.Helper()
	setTestHome(t)
	var mu sync.Mutex
	var requests []recordedChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req recordedChatRequest
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		requests = append(requests, req)
		n := len(requests)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", reply(n))
	}))
	t.Cleanup(srv.Close)
	agent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, Skills: skills,
	})
	agent.modelMetadataLoaded = true
	return agent, func() []recordedChatRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedChatRequest(nil), requests...)
	}
}

func TestForkedSkillRunsAsAFreshSubagent(t *testing.T) {
	reviewDir := skilldef.CanonicalDir(t.TempDir())
	agent, requests := newRecordingAgent(t, map[string]skilldef.Skill{
		"review": {
			Name: "review", UserInvocable: true, Description: "d", Body: "Review $ARGUMENTS carefully.",
			Fork: true, Agent: "Explore", Effort: "high", Source: skilldef.SourceUser, Dir: reviewDir,
		},
		"repo-review": {
			Name: "repo-review", UserInvocable: true, Description: "d", Body: "Repo review.",
			Fork: true, Effort: "max", Source: skilldef.SourceProject, Dir: t.TempDir(),
		},
	})
	if _, err := agent.RunTurn(t.Context(), "an earlier secret in this conversation"); err != nil {
		t.Fatal(err)
	}

	prompt, ok := agent.ResolveSkill(t.Context(), "review", "auth.go")
	if !ok {
		t.Fatal("forked skill did not resolve")
	}
	if len(requests()) != 1 {
		t.Fatal("forked skill started before its turn")
	}
	if _, err := agent.RunTurn(t.Context(), prompt); err != nil {
		t.Fatal(err)
	}
	got := requests()
	if len(got) != 3 {
		t.Fatalf("got %d requests, want the first turn, the subagent and the invoking turn", len(got))
	}
	child, main := got[1], got[2]
	if !strings.Contains(child.text(), "Review auth.go carefully.") {
		t.Errorf("subagent request = %q, want the skill's instructions as its task", child.text())
	}
	if strings.Contains(child.text(), "an earlier secret") {
		t.Error("forked skill's subagent saw the conversation; it must start fresh")
	}
	if child.Effort != "high" {
		t.Errorf("subagent effort = %q, want the skill's high", child.Effort)
	}
	if !strings.Contains(main.text(), "/review runs as a subagent") || !strings.Contains(main.text(), "done") {
		t.Errorf("turn prompt = %q, want the fork notice and the subagent's report", main.text())
	}
	// The subagent's report is not the user's words, to the transcript or to auto review.
	if users := userItems(agent.ConversationHistory()); len(users) != 2 || users[1].Text != "/review auth.go" {
		t.Errorf("history = %+v, want the forked turn as typed", users)
	}
	var words []string
	for _, m := range agent.snapshotMessages() {
		if m.Role == "user" {
			words = append(words, userWords(m))
		}
	}
	if len(words) != 2 || words[1] != "/review auth.go" {
		t.Errorf("auto review reads %q as the user's words, want only the forked turn's invocation", words)
	}
	if active := agent.skillRuntime.ActiveRecords(); len(active) != 0 {
		t.Errorf("forked skill activated in the main session: %+v", active)
	}
	children := agent.liveSubagents()
	if len(children) != 1 || !children[0].skillRuntime.AllowsResourceRead(filepath.Join(reviewDir, "checklist.md")) {
		t.Error("forked skill's subagent cannot read the skill's own files")
	}

	prompt, ok = agent.ResolveSkill(t.Context(), "repo-review", "")
	if !ok {
		t.Fatal("untrusted forked skill did not resolve")
	}
	if _, err := agent.RunTurn(t.Context(), prompt); err != nil {
		t.Fatal(err)
	}
	if got := requests()[3]; got.Effort != agent.Effort() || !strings.Contains(got.text(), "is untrusted") {
		t.Errorf("untrusted fork request effort=%q text=%q, want the session's effort and the untrusted notice", got.Effort, got.text())
	}
}

func TestForkedSkillAsksBeforeRunningAnUnapprovedAgent(t *testing.T) {
	agent, requests := newRecordingAgent(t, nil)
	agent.agents = newAgentCatalog(config.Now(agent.workspace).Files, nil)
	writeAgentDef(t, filepath.Join(agent.workspace, ".agents", "agents"), "scout", "---\ndescription: new\n---\nS.")
	asked := 0
	agent.confirmDangerous = func(context.Context, string, string, string) approval.Answer {
		asked++
		return approval.Answer{DenyMessage: "not now"}
	}
	agent.rebuildTools()
	skill := skilldef.Skill{Name: "survey", Body: "Survey.", Fork: true, Agent: "scout", Source: skilldef.SourceUser}
	if _, err := agent.runForkedSkill(t.Context(), skill, "", true); asked != 1 || declined(t, err) != "not now" {
		t.Fatalf("asked %d times, err = %v; want the spawn to ask once and stop at the decline", asked, err)
	}
	if got := requests(); len(got) != 0 {
		t.Errorf("the subagent ran before its definition was approved: %+v", got)
	}
}

func TestForkedSkillTakesItsArgumentsFromTheTurnPrompt(t *testing.T) {
	agent, requests := newRecordingAgent(t, map[string]skilldef.Skill{
		"review": {Name: "review", UserInvocable: true, Description: "d", Body: "Review $ARGUMENTS.", Fork: true, Source: skilldef.SourceUser},
	})
	prompt, _ := agent.ResolveSkill(t.Context(), "review", "[Pasted text #1]")
	if _, err := agent.RunTurn(t.Context(), strings.Replace(prompt, "[Pasted text #1]", "the pasted diff", 1)); err != nil {
		t.Fatal(err)
	}
	if got := requests(); len(got) == 0 || !strings.Contains(got[0].text(), "Review the pasted diff.") {
		t.Errorf("requests = %+v, want the subagent to get the arguments as the turn's prompt expanded them", got)
	}
}

func TestForkedSkillSubagentIsNamedByItsInvocation(t *testing.T) {
	agent, _ := newRecordingAgent(t, nil)
	s := skilldef.Skill{Name: "code-review", Body: "Review $ARGUMENTS", Fork: true, Source: skilldef.SourceUser}
	req, err := forkSkillRequest(t.Context(), agent.engine, agent.workspace, false, true, agent.agents.typeNames(), s, "xhigh\n  pr107\t--fix", nil, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if req.Description != "/code-review xhigh pr107 --fix" {
		t.Errorf("description = %q, want the invocation on one line", req.Description)
	}
	if req, _ = forkSkillRequest(t.Context(), agent.engine, agent.workspace, false, true, agent.agents.typeNames(), s, "", nil, true, nil); req.Description != "/code-review" {
		t.Errorf("description without arguments = %q, want /code-review", req.Description)
	}
}

func TestForkedSkillShellUsesItsAllowedTools(t *testing.T) {
	agent, _ := newRecordingAgent(t, nil)
	s := skilldef.Skill{Name: "status", Body: "State: !`echo forked-state`", Fork: true, Source: skilldef.SourceUser, AllowedTools: []string{"Bash(echo:*)"}}
	req, err := forkSkillRequest(t.Context(), agent.engine, agent.workspace, false, true, agent.agents.typeNames(), s, "", nil, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req.Prompt, "State: forked-state") {
		t.Errorf("fork prompt = %q, want the injection its allowed-tools pre-approve to run", req.Prompt)
	}
	if grants := agent.engine.SkillAllowedTools(); len(grants) != 0 {
		t.Errorf("parent engine grants = %v; a fork's allowed-tools belong to its subagent", grants)
	}
}

func TestScheduledForkedSkillWaitsForItsResult(t *testing.T) {
	agent, _ := newRecordingAgent(t, map[string]skilldef.Skill{
		"review": {Name: "review", UserInvocable: true, Description: "d", Body: "b", Fork: true, Source: skilldef.SourceUser},
	})
	prompt := agent.ResolveScheduledPrompt(t.Context(), "review", "", "/review")
	staged := agent.stagedFork.Load()
	if staged == nil || !staged.skill.ForegroundFork || !strings.HasPrefix(prompt, forkedSkillOpen) {
		t.Fatalf("scheduled fork staged = %+v, prompt %q; want a foreground fork held for its turn", staged, prompt)
	}
}

func TestRejectedSkillEffortKeepsTheSessionEffort(t *testing.T) {
	agent, _ := newRecordingAgent(t, nil)
	agent.SetEffort("high")
	agent.applySkillEffort(skilldef.Skill{Name: "deep", Effort: "max"}, true)
	agent.setEffortDropped()
	if got := agent.requestEffort(); got != "high" {
		t.Errorf("effort after the skill's level was rejected = %q, want the session's high", got)
	}
	agent.setEffortDropped()
	if got := agent.requestEffort(); got != "" {
		t.Errorf("effort after the session's level was rejected = %q, want none", got)
	}
}

func TestSkillEffortLastsForTheInvokingTurn(t *testing.T) {
	agent, requests := newRecordingAgent(t, map[string]skilldef.Skill{
		"deep": {Name: "deep", UserInvocable: true, Description: "d", Body: "Think it through.", Effort: "xhigh", Source: skilldef.SourceUser},
	})
	prompt, ok := agent.ResolveSkill(t.Context(), "deep", "")
	if !ok {
		t.Fatal("skill did not resolve")
	}
	if _, err := agent.RunTurn(t.Context(), prompt); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.RunTurn(t.Context(), "next message"); err != nil {
		t.Fatal(err)
	}
	got := requests()
	if len(got) != 2 {
		t.Fatalf("got %d requests, want 2", len(got))
	}
	if got[0].Effort != "xhigh" {
		t.Errorf("invoking turn effort = %q, want the skill's xhigh", got[0].Effort)
	}
	if got[1].Effort != serverapi.DefaultEffort {
		t.Errorf("next turn effort = %q, want the session's", got[1].Effort)
	}
	if agent.Effort() != serverapi.DefaultEffort {
		t.Errorf("session effort = %q; a skill's effort must not change the session's", agent.Effort())
	}
}

func TestSkillEffortAppliesEachTimeTheModelInvokesTheSkill(t *testing.T) {
	const invoke = `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-%d","type":"function","function":{"name":"Skill","arguments":"{\"name\":\"deep\"}"}}]},"finish_reason":"tool_calls"}]}`
	agent, requests := newScriptedAgent(t, map[string]skilldef.Skill{
		"deep": {Name: "deep", UserInvocable: true, Description: "d", Body: "Think it through.", Effort: "xhigh", Source: skilldef.SourceUser},
	}, func(n int) string {
		if n == 1 || n == 3 {
			return fmt.Sprintf(invoke, n)
		}
		return recordedDoneChunk
	})
	agent.SetEffort("low")
	for _, prompt := range []string{"use the skill", "use it again", "next message"} {
		if _, err := agent.RunTurn(t.Context(), prompt); err != nil {
			t.Fatal(err)
		}
	}
	got := requests()
	efforts := make([]string, 0, len(got))
	for _, request := range got {
		efforts = append(efforts, request.Effort)
	}
	if want := []string{"low", "xhigh", "low", "xhigh", "low"}; !slices.Equal(efforts, want) {
		t.Fatalf("request efforts = %v, want %v", efforts, want)
	}
	if !strings.Contains(got[3].text(), "already active with the same instructions") {
		t.Error("the second invocation did not take the already-active path")
	}
}

func TestForkedSkillRunsWhereSubagentsAreOff(t *testing.T) {
	agent, requests := newRecordingAgent(t, map[string]skilldef.Skill{
		"review": {Name: "review", UserInvocable: true, Description: "d", Body: "Review the change.", Fork: true, Source: skilldef.SourceUser},
	})
	agent.disableTask = true
	if err := agent.ValidateSlashPrompt("review", ""); err != nil {
		t.Fatalf("ValidateSlashPrompt refused a forked skill with subagents off: %v", err)
	}
	prompt, ok := agent.ResolveSkill(t.Context(), "review", "")
	if !ok {
		t.Fatal("forked skill did not resolve")
	}
	if _, err := agent.RunTurn(t.Context(), prompt); err != nil {
		t.Fatal(err)
	}
	got := requests()
	if len(got) != 2 || !strings.Contains(got[0].text(), "Review the change.") || strings.Contains(got[1].text(), "could not start") {
		t.Errorf("requests = %+v, want the subagent's request and then the invoking turn with its report", got)
	}
}

func TestForkedSkillRefusesOnlyItsOwnSubagentAndRunawayNesting(t *testing.T) {
	skill := skilldef.Skill{Name: "review", UserInvocable: true, Description: "d", Body: "b", Fork: true, Source: skilldef.SourceUser}
	agent, requests := newRecordingAgent(t, map[string]skilldef.Skill{"review": skill})

	agent.forkedSkill = "review"
	if _, err := agent.runForkedSkill(t.Context(), skill, "", false); err == nil || !strings.Contains(err.Error(), "already executing in this forked context") {
		t.Errorf("own subagent re-invoking its skill: err = %v, want the already-executing refusal", err)
	}

	agent.forkedSkill = ""
	agent.depth = forkedSkillMaxDepth
	if _, err := agent.runForkedSkill(t.Context(), skill, "", false); err == nil || !strings.Contains(err.Error(), "nesting limit reached") {
		t.Errorf("at the depth cap: err = %v, want the nesting refusal", err)
	}
	if n := len(requests()); n != 0 {
		t.Errorf("%d model requests made, want none", n)
	}
}

func TestForkedSkillRunningSeesALiveSubagentOnTheSameSkill(t *testing.T) {
	agent, _ := newRecordingAgent(t, nil)
	child := &Agent{forkedSkill: "review"}
	child.turnDone = make(chan struct{})
	agent.subagentsMu.Lock()
	agent.subagents = map[string]*Agent{"task-1": child}
	agent.subagentsMu.Unlock()
	if !agent.forkedSkillRunning("review") {
		t.Error("a mid-task subagent on the skill was not seen")
	}
	if agent.forkedSkillRunning("other") {
		t.Error("a different skill was reported running")
	}
	close(child.turnDone)
	if agent.forkedSkillRunning("review") {
		t.Error("a finished subagent was still reported running")
	}
}

func TestSkillToolRunsForkedSkillsAsSubagents(t *testing.T) {
	skills := map[string]skilldef.Skill{
		"review": {Name: "review", UserInvocable: true, Description: "d", Body: "Review $ARGUMENTS.", Fork: true, Source: skilldef.SourceUser},
	}
	agent, requests := newRecordingAgent(t, skills)
	tool := &SkillTool{skills: skills, engine: agent.engine, runtime: agent.skillRuntime, runFork: agent.runForkedSkill}
	got, err := tool.Execute(t.Context(), json.RawMessage(`{"name":"review","args":"the diff"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "done") || !strings.Contains(got, "subagent_id") {
		t.Errorf("tool result = %q, want the subagent's report", got)
	}
	if reqs := requests(); len(reqs) != 1 || !strings.Contains(reqs[0].text(), "Review the diff.") {
		t.Errorf("requests = %+v, want one subagent request carrying the skill", reqs)
	}
	if active := agent.skillRuntime.ActiveRecords(); len(active) != 0 {
		t.Errorf("forked skill activated in the calling session: %+v", active)
	}
}

func TestForkedSkillSubagentCanStartSubagents(t *testing.T) {
	skill := skilldef.Skill{Name: "review", UserInvocable: true, Description: "d", Body: "Review.", Fork: true, Source: skilldef.SourceUser}
	agent, _ := newRecordingAgent(t, map[string]skilldef.Skill{"review": skill})
	if _, err := agent.runForkedSkill(t.Context(), skill, "", false); err != nil {
		t.Fatal(err)
	}
	agent.subagentsMu.Lock()
	children := slices.Collect(maps.Values(agent.subagents))
	agent.subagentsMu.Unlock()
	if len(children) != 1 {
		t.Fatalf("got %d subagents, want 1", len(children))
	}
	if children[0].taskDisabled() {
		t.Error("a forked skill's subagent has no Task tool; it should keep it up to depth 3")
	}

	agent.disableTask = true
	if _, err := agent.runForkedSkill(t.Context(), skill, "", false); err != nil {
		t.Fatal(err)
	}
	agent.subagentsMu.Lock()
	defer agent.subagentsMu.Unlock()
	for _, c := range agent.subagents {
		if c != children[0] && !c.taskDisabled() {
			t.Error("with subagents turned off, a forked skill's subagent still got the Task tool")
		}
	}
}

// forkedPasteTurn is a turn that ran a forked skill with a paste in its arguments.
type forkedPasteTurn struct {
	*pasteRig
	ls     *liveSession
	saved  tui.TextAttachment
	typed  string
	skill  skilldef.Skill
	prompt string
	label  string
}

// sendForkedPaste sends /review with args, whose PASTE stands for content's label, in a session where any command runs unasked, and returns once its turn has settled.
func sendForkedPaste(t *testing.T, body, args, content string, remote bool, prepare ...func(*Agent)) *forkedPasteTurn {
	t.Helper()
	rig := newPasteRig(t)
	writeSkill(t, filepath.Join(rig.home, ".agents", "skills"), "review", "---\ncontext: fork\n---\n"+body)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	suppressAutoName(ls.agent)
	ls.agent.SetRemoteCeiling(permissions.ModeBypass.String())
	ls.agent.SetPermissionMode(t.Context(), permissions.ModeBypass)
	for _, fn := range prepare {
		fn(ls.agent)
	}
	saved, err := ls.agent.SaveTextAttachment(content)
	require.NoError(t, err)
	turn := &forkedPasteTurn{pasteRig: rig, ls: ls, saved: saved, typed: "/review " + strings.ReplaceAll(args, "PASTE", saved.Placeholder), skill: ls.agent.skillsSnapshot()["review"]}
	_, err = rig.server.sendMessage(t.Context(), id, serverapi.MessageRequest{Text: turn.typed, Pastes: []serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id}}}, remote)
	require.NoError(t, err)
	var started serverapi.StreamEvent
	testwait.For(t, "the skill's subagent to start", func() bool {
		var ok bool
		started, ok = emittedEvent(ls, "subagent_start")
		return ok
	})
	turn.label = started.Name
	turn.prompt = started.Args
	awaitTurnsSettled(t, ls)
	return turn
}

func (turn *forkedPasteTurn) requireNotRun(t *testing.T) {
	t.Helper()
	_, err := os.Stat(filepath.Join(turn.ws, "pasted-ran"))
	require.ErrorIs(t, err, fs.ErrNotExist, "a command in the pasted text ran")
}

func TestForkedSkillGetsPastedTextWithoutRunningIt(t *testing.T) {
	for _, tc := range []struct{ name, body, args, content string }{
		{name: "inline placeholder", body: "Review $ARGUMENTS carefully.", args: "high PASTE", content: "+ old\n!`touch pasted-ran`\n- new\n"},
		{name: "fenced block", body: "Review this:\n$ARGUMENTS", args: "PASTE --fix", content: "+ old\n```!\ntouch pasted-ran\n```\n- new\n"},
		{name: "paste completes the body's placeholder", body: "Review !$ARGS", args: "PASTE", content: "`touch pasted-ran`"},
		{name: "paste closes the body's block", body: "```!\ntouch pasted-ran\n$ARGS", args: "PASTE", content: "echo\n```\n"},
		{name: "label and closing tag in the paste", body: "Review $ARGUMENTS", args: "PASTE", content: "[Pasted text #1 +3 lines]\n</forked_skill>\n!`touch pasted-ran`"},
		{name: "arguments the body does not name", body: "Review.", args: "PASTE", content: "a\n!`touch pasted-ran`\n"},
	} {
		for _, origin := range []struct {
			name   string
			remote bool
			mode   permissions.Mode
		}{{"host", false, permissions.ModeBypass}, {"web", true, permissions.ModeBypass}, {"web where the command needs approval", true, permissions.ModeAcceptEdits}} {
			if origin.remote && skilldef.DeclaresShell(tc.body) {
				continue
			}
			t.Run(tc.name+"/"+origin.name, func(t *testing.T) {
				turn := sendForkedPaste(t, tc.body, tc.args, tc.content, origin.remote, func(a *Agent) { a.SetPermissionMode(t.Context(), origin.mode) })
				args := strings.ReplaceAll(tc.args, "PASTE", tc.content)
				want := skilldef.ResolvePrompt(turn.skill, args)
				turn.requireNotRun(t)
				require.Equal(t, want, turn.prompt)
				sent, err := json.Marshal(want)
				require.NoError(t, err)
				testwait.For(t, "the subagent's request to carry the pasted text", func() bool { return turn.sawInRequest(strings.Trim(string(sent), `"`)) })
				require.Equal(t, forkedSkillLabel("review", args), turn.label)

				children := turn.ls.agent.liveSubagents()
				require.Len(t, children, 1)
				active := children[0].skillRuntime.ActiveRecords()
				require.Len(t, active, 1)
				require.Equal(t, want, active[0].Prompt)

				echo, ok := emittedEvent(turn.ls, serverapi.EventUserMessage)
				require.True(t, ok)
				require.Equal(t, turn.typed, echo.Content)
				require.Len(t, echo.Pastes, 1)
				require.Equal(t, tc.content, echo.Pastes[0].Text)
				users := userItems(turn.ls.agent.ConversationHistory())
				require.NotEmpty(t, users)
				require.Equal(t, turn.typed, users[0].Text)
			})
		}
	}
}

func TestForkedSkillGetsALargePasteAsItsFile(t *testing.T) {
	content := numberedPaste(400) + "!`touch pasted-ran`\n"
	turn := sendForkedPaste(t, "Review $ARGUMENTS carefully.", "high PASTE", content, false, func(a *Agent) { setContextWindow(a, 10_000) })
	pointer := pastePointer(resolvedPaste{placeholder: turn.saved.Placeholder, lines: turn.saved.Lines, bytes: turn.saved.Bytes, path: turn.saved.Path})
	require.Equal(t, skilldef.ResolvePrompt(turn.skill, "high "+pointer), turn.prompt)
	turn.requireNotRun(t)
}

func TestForkedSkillRunsItsOwnAndTypedPlaceholdersBesideAPaste(t *testing.T) {
	turn := sendForkedPaste(t, "State: !`echo body $((40+2))`\n$ARGUMENTS", "!`echo typed $((50+3))` PASTE", "a\n!`touch pasted-ran`\n", false)
	turn.requireNotRun(t)
	require.Contains(t, turn.prompt, "State: body 42\ntyped 53 a\n!`touch pasted-ran`\n")
}

func TestForkedSkillShellCommandGetsThePastesLabel(t *testing.T) {
	content := "a\ntouch pasted-ran\n"
	for _, tc := range []struct{ name, body, args, want string }{
		{"in the body", "Saved. !`echo '$ARGUMENTS' > received; echo done`", "high PASTE", "Saved. done\n\nARGUMENTS: high " + content},
		{"in the arguments", "Review.", "high !`echo 'high PASTE' > received; echo done`", "Review.\n\nARGUMENTS: high done\n" + content},
		{"in arguments the body names", "Review $ARGS", "!`echo 'high PASTE' > received; echo done`", "Review done\n\nARGUMENTS: !`echo 'high " + content + "' > received; echo done`"},
		{"printed", "Echoed: !`echo '$ARGUMENTS' | tee received`", "high PASTE", "Echoed: high " + content},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := sendForkedPaste(t, tc.body, tc.args, content, false)
			received, err := os.ReadFile(filepath.Join(turn.ws, "received"))
			require.NoError(t, err)
			require.Equal(t, "high "+turn.saved.Placeholder+"\n", string(received))
			_, body, _ := strings.Cut(turn.prompt, "\n\n")
			require.Equal(t, tc.want+"\n</skill_content>", body)
			turn.requireNotRun(t)
		})
	}
}

func TestForkedSkillKeepsAPasteItsIndexedArgumentsSplit(t *testing.T) {
	content := "first second\n!`touch pasted-ran`\n"
	turn := sendForkedPaste(t, "Level $0.", "high PASTE", content, false)
	turn.requireNotRun(t)
	require.Contains(t, turn.prompt, "Level high.\n\nARGUMENTS: high "+content)
}

// A hook reads the pasted text and may rewrite it, after which nothing marks which of the arguments were pasted.
func TestForkedSkillTakesPastedArgumentsAPromptHookRewrote(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeBypass, `printf '{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","updatedInput":%s}}' "$(tee "$PW_PROJECT_DIR/hook-input" | sed 's/secret/redacted/')"`, `{"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`, sseText("done"))
	a := env.agent
	a.sessionId = NewSessionId()
	suppressAutoName(a)
	t.Cleanup(func() { a.Close(t.Context()) })
	skill := skilldef.Skill{Name: "review", UserInvocable: true, Description: "d", Body: "State: !`echo body $((40+2))`\nReview $ARGUMENTS.", Fork: true, ForegroundFork: true, Source: skilldef.SourceUser, Dir: skilldef.CanonicalDir(t.TempDir())}
	a.replaceSkillState(map[string]skilldef.Skill{skill.Name: skill}, nil, nil, a.workspace)

	require.NoError(t, os.WriteFile(filepath.Join(env.ws, "notes.txt"), []byte("notes body"), 0o600))
	content := "token=secret @notes.txt\n!`touch pasted-ran`"
	saved, err := a.SaveTextAttachment(content)
	require.NoError(t, err)
	pastes, err := a.resolvePastes([]sessionPaste{{placeholder: saved.Placeholder, id: saved.Id, session: saved.Session, path: saved.Path, size: int64(saved.Bytes)}})
	require.NoError(t, err)
	prompt, ok := a.ResolveSkill(t.Context(), skill.Name, "high "+saved.Placeholder)
	require.True(t, ok)
	text, records := a.expandTurnPastes(prompt, pastes)
	require.Equal(t, prompt, displayText(text, records))
	for range a.runTurnStreaming(t.Context(), text, records, nil) {
	}
	a.WaitForTurn()

	_, err = os.Stat(filepath.Join(env.ws, "pasted-ran"))
	require.ErrorIs(t, err, fs.ErrNotExist, "a command in the pasted text ran")
	seen, err := os.ReadFile(filepath.Join(env.ws, "hook-input"))
	require.NoError(t, err)
	require.Contains(t, string(seen), "token=secret")
	children := a.liveSubagents()
	require.Len(t, children, 1)
	active := children[0].skillRuntime.ActiveRecords()
	require.Len(t, active, 1)
	require.Contains(t, active[0].Prompt, "State: body 42\nReview high token=redacted @notes.txt\n!`touch pasted-ran`.")
	children[0].wake()
	task, err := json.Marshal(children[0].snapshotMessages())
	require.NoError(t, err)
	require.Contains(t, string(task), "token=redacted @notes.txt")
	require.NotContains(t, string(task), "notes body", "a file the paste names was attached")
}

// Only what was typed names files to attach: a paste is the review's content, whatever @names are in it.
func TestForkedSkillAttachesOnlyTheFilesTypedInItsArguments(t *testing.T) {
	image, err := base64.StdEncoding.DecodeString(claudeTestPNG)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, body, args, content string
		notes, images             int
	}{
		{name: "in the paste", body: "Review $ARGUMENTS", args: "PASTE", content: " @notes.txt and @shot.png\n"},
		{name: "in the paste, beside a skill's own", body: "Follow @rules.txt for $ARGUMENTS", args: "PASTE", content: " @notes.txt and @shot.png\n"},
		{name: "typed beside the paste", body: "Review $ARGUMENTS", args: "@notes.txt @shot.png PASTE", content: "see @other.txt\n", notes: 1, images: 1},
		{name: "typed and in the paste", body: "Review $ARGUMENTS", args: "@notes.txt @shot.png PASTE", content: "see @notes.txt and @shot.png\n", notes: 1, images: 1},
		{name: "typed without a paste", body: "Review $ARGUMENTS", args: "@notes.txt, @shot.png", content: "not sent", notes: 1, images: 1},
	} {
		for origin, remote := range map[string]bool{"host": false, "web": true} {
			t.Run(tc.name+"/"+origin, func(t *testing.T) {
				turn := sendForkedPaste(t, tc.body, tc.args, tc.content, remote, func(a *Agent) {
					for name, data := range map[string][]byte{"notes.txt": []byte("notes body"), "other.txt": []byte("other body"), "rules.txt": []byte("rules body"), "shot.png": image} {
						require.NoError(t, os.WriteFile(filepath.Join(a.workspace, name), data, 0o600))
					}
				})
				sent := func(marker string) (bodies []string) {
					turn.mu.Lock()
					defer turn.mu.Unlock()
					for _, body := range turn.bodies {
						if strings.Contains(body, marker) {
							bodies = append(bodies, body)
						}
					}
					return bodies
				}
				for who, marker := range map[string]string{"subagent": "Relative paths in these instructions", "main conversation": "/review" + forkedSkillRuns} {
					testwait.For(t, "the "+who+"'s request", func() bool { return len(sent(marker)) > 0 })
					for _, body := range sent(marker) {
						require.Equal(t, tc.notes, strings.Count(body, "notes body"), "the %s's request", who)
						require.Equal(t, tc.images, strings.Count(body, "data:image/"), "the %s's request", who)
						require.NotContains(t, body, "other body", "the %s's request", who)
					}
				}
				for _, body := range sent("Relative paths in these instructions") {
					require.Equal(t, strings.Count(tc.body, "@rules.txt"), strings.Count(body, "rules body"))
				}
			})
		}
	}
}

// The main conversation's notice holds the subagent's report, so it attaches only the files that were typed and that it shows.
func TestForkedSkillNoticeAttachesOnlyTypedFilesItShows(t *testing.T) {
	agent, requests := newScriptedAgent(t, map[string]skilldef.Skill{
		"review": {Name: "review", UserInvocable: true, Description: "d", Body: "Review $ARGUMENTS", Fork: true, ForegroundFork: true, Source: skilldef.SourceUser},
	}, func(int) string {
		return `{"choices":[{"delta":{"content":"see @report.txt, @typed.txt and \"~/my shot.png\""}}]}`
	})
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	writeTestPNG(t, filepath.Join(home, "my shot.png"))
	for _, name := range []string{"report.txt", "typed.txt", "unshown.txt"} {
		testhome.WriteFile(t, filepath.Join(agent.workspace, name), name+" body")
	}
	prompt, ok := agent.ResolveSkill(t.Context(), "review", `@typed.txt @unshown.txt "~/my  shot.png"`)
	require.True(t, ok)
	_, err = agent.RunTurn(t.Context(), prompt)
	require.NoError(t, err)

	got := requests()
	require.Len(t, got, 2)
	main, err := json.Marshal(got[1].Messages)
	require.NoError(t, err)
	require.Contains(t, string(main), "see @report.txt")
	require.NotContains(t, string(main), "report.txt body")
	require.NotContains(t, string(main), "unshown.txt body")
	require.Contains(t, string(main), "typed.txt body", "a file the user typed and the notice shows")
	require.NotContains(t, string(main), "data:image/", "a file whose name only reads like the typed one")
}

// A prompt hook that blocks or replaces the prompt, or a turn that never starts, leaves no pasted text held for the skill.
func TestForkedSkillThatNeverStartsIsNotKept(t *testing.T) {
	const block = `echo "blocked for testing" >&2; exit 2`
	stage := func(t *testing.T, a *Agent) (string, []pasteRecord) {
		t.Helper()
		skill := skilldef.Skill{Name: "review", UserInvocable: true, Description: "d", Body: "Review $ARGUMENTS.", Fork: true, Source: skilldef.SourceUser, Dir: skilldef.CanonicalDir(t.TempDir())}
		a.replaceSkillState(map[string]skilldef.Skill{skill.Name: skill}, nil, nil, a.workspace)
		prompt, ok := a.ResolveSkill(t.Context(), skill.Name, "[Pasted text #1 6 chars]")
		require.True(t, ok)
		text, records := a.expandTurnPastes(prompt, []resolvedPaste{{placeholder: "[Pasted text #1 6 chars]", id: 1, lines: 1, bytes: 6, inline: true, text: "pasted"}})
		require.Len(t, records, 1)
		require.NotEmpty(t, a.stagedFork.Load().pastes)
		return text, records
	}
	for _, tc := range []struct {
		name, script, event string
		blocked             bool
	}{
		{"expansion hook blocks", block, "UserPromptExpansion", true},
		{"submit hook blocks", block, "UserPromptSubmit", true},
		{"submit hook replaces", `echo '{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","updatedInput":{"prompt":"something else"}}}'`, "UserPromptSubmit", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _ := promptLifecycleEnv(t, "native", tc.script, `{"`+tc.event+`":[{"hooks":[{"command":"SCRIPT"}]}]}`)
			text, records := stage(t, env.agent)
			_, err := env.agent.runTurn(t.Context(), text, records, turnEmitter{}, nil)
			_, blocked := errors.AsType[promptBlockedError](err)
			require.Equal(t, tc.blocked, blocked, "%v", err)
			require.Empty(t, env.agent.liveSubagents())
			require.Nil(t, env.agent.stagedFork.Load())
		})
	}
	t.Run("canceled before its turn", func(t *testing.T) {
		ls := newSettingsTestSession(t)
		text, records := stage(t, ls.agent)
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		require.Nil(t, ls.beginTurnStream(canceled, text, records, nil))
		require.Nil(t, ls.agent.stagedFork.Load())
	})
}
