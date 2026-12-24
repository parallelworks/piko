package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestParseSkillExecutionFrontmatter(t *testing.T) {
	cases := []struct {
		name    string
		fields  string
		want    Skill
		invalid string
	}{
		{name: "inline by default", fields: "", want: Skill{}},
		{
			name:   "fork with every field",
			fields: "context: fork\nagent: Explore\nbackground: false\nmodel: org:p/fast\neffort: XHigh\n",
			want:   Skill{Fork: true, Agent: "Explore", ForegroundFork: true, Model: "org:p/fast", Effort: "xhigh"},
		},
		{name: "background true stays in the background", fields: "context: fork\nbackground: true\n", want: Skill{Fork: true}},
		{name: "inherit is kept for the fork to resolve", fields: "model: inherit\neffort: low\n", want: Skill{Model: "inherit", Effort: "low"}},
		{name: "other context values are refused", fields: "context: inline\n", invalid: `"context" must be "fork"`},
		{name: "empty context is refused", fields: "context: \"\"\n", invalid: `"context" must be "fork"`},
		{name: "unknown effort is refused", fields: "effort: turbo\n", invalid: `"effort" must be one of`},
		{name: "an older name runs as the level it became", fields: "effort: minimal\n", want: Skill{Effort: "low"}},
		{name: "background must be a boolean", fields: "context: fork\nbackground: \"no\"\n", invalid: `"background" must be a boolean`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := parseSkillFile("x", "---\nname: x\ndescription: d\n"+tc.fields+"---\nbody", "")
			if tc.invalid != "" {
				if !strings.Contains(got.InvalidReason, tc.invalid) {
					t.Fatalf("InvalidReason = %q, want it to contain %q", got.InvalidReason, tc.invalid)
				}
				return
			}
			if got.InvalidReason != "" {
				t.Fatalf("unexpected InvalidReason %q", got.InvalidReason)
			}
			if got.Fork != tc.want.Fork || got.Agent != tc.want.Agent || got.ForegroundFork != tc.want.ForegroundFork ||
				got.Model != tc.want.Model || got.Effort != tc.want.Effort {
				t.Errorf("got fork=%v agent=%q foreground=%v model=%q effort=%q, want %+v",
					got.Fork, got.Agent, got.ForegroundFork, got.Model, got.Effort, tc.want)
			}
		})
	}
}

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

func newRecordingAgent(t *testing.T, skills map[string]Skill) (*Agent, func() []recordedChatRequest) {
	t.Helper()
	return newScriptedAgent(t, skills, func(int) string { return recordedDoneChunk })
}

// newScriptedAgent answers the nth request, counted from 1, with reply(n) as its one stream chunk.
func newScriptedAgent(t *testing.T, skills map[string]Skill, reply func(int) string) (*Agent, func() []recordedChatRequest) {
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
	reviewDir := canonicalSkillDir(t.TempDir())
	agent, requests := newRecordingAgent(t, map[string]Skill{
		"review": {
			Name: "review", UserInvocable: true, Description: "d", Body: "Review $ARGUMENTS carefully.",
			Fork: true, Agent: "Explore", Effort: "high", Source: SkillSourceUser, Dir: reviewDir,
		},
		"repo-review": {
			Name: "repo-review", UserInvocable: true, Description: "d", Body: "Repo review.",
			Fork: true, Effort: "max", Source: SkillSourceProject, Dir: t.TempDir(),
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
	agent.agents = newAgentCatalog(agent.workspace, "", nil)
	writeAgentDef(t, filepath.Join(agent.workspace, ".agents", "agents"), "scout", "---\ndescription: new\n---\nS.")
	asked := 0
	agent.confirmDangerous = func(context.Context, string, string, string) ConfirmResult {
		asked++
		return ConfirmResult{DenyMessage: "not now"}
	}
	agent.rebuildTools()
	skill := Skill{Name: "survey", Body: "Survey.", Fork: true, Agent: "scout", Source: SkillSourceUser}
	if _, err := agent.runForkedSkill(t.Context(), skill, "", true); asked != 1 || declined(t, err) != "not now" {
		t.Fatalf("asked %d times, err = %v; want the spawn to ask once and stop at the decline", asked, err)
	}
	if got := requests(); len(got) != 0 {
		t.Errorf("the subagent ran before its definition was approved: %+v", got)
	}
}

func TestForkedSkillTakesItsArgumentsFromTheTurnPrompt(t *testing.T) {
	agent, requests := newRecordingAgent(t, map[string]Skill{
		"review": {Name: "review", UserInvocable: true, Description: "d", Body: "Review $ARGUMENTS.", Fork: true, Source: SkillSourceUser},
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
	s := Skill{Name: "code-review", Body: "Review $ARGUMENTS", Fork: true, Source: SkillSourceUser}
	req, err := forkSkillRequest(t.Context(), agent.engine, agent.workspace, false, true, agent.agents.typeNames(), s, "xhigh\n  pr107\t--fix", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if req.Description != "/code-review xhigh pr107 --fix" {
		t.Errorf("description = %q, want the invocation on one line", req.Description)
	}
	if req, _ = forkSkillRequest(t.Context(), agent.engine, agent.workspace, false, true, agent.agents.typeNames(), s, "", true, nil); req.Description != "/code-review" {
		t.Errorf("description without arguments = %q, want /code-review", req.Description)
	}
}

func TestForkedSkillShellUsesItsAllowedTools(t *testing.T) {
	agent, _ := newRecordingAgent(t, nil)
	s := Skill{Name: "status", Body: "State: !`echo forked-state`", Fork: true, Source: SkillSourceUser, AllowedTools: []string{"Bash(echo:*)"}}
	req, err := forkSkillRequest(t.Context(), agent.engine, agent.workspace, false, true, agent.agents.typeNames(), s, "", true, nil)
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
	agent, _ := newRecordingAgent(t, map[string]Skill{
		"review": {Name: "review", UserInvocable: true, Description: "d", Body: "b", Fork: true, Source: SkillSourceUser},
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
	agent.applySkillEffort(Skill{Name: "deep", Effort: "max"}, true)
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
	agent, requests := newRecordingAgent(t, map[string]Skill{
		"deep": {Name: "deep", UserInvocable: true, Description: "d", Body: "Think it through.", Effort: "xhigh", Source: SkillSourceUser},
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
	agent, requests := newScriptedAgent(t, map[string]Skill{
		"deep": {Name: "deep", UserInvocable: true, Description: "d", Body: "Think it through.", Effort: "xhigh", Source: SkillSourceUser},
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
	agent, requests := newRecordingAgent(t, map[string]Skill{
		"review": {Name: "review", UserInvocable: true, Description: "d", Body: "Review the change.", Fork: true, Source: SkillSourceUser},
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
	skill := Skill{Name: "review", UserInvocable: true, Description: "d", Body: "b", Fork: true, Source: SkillSourceUser}
	agent, requests := newRecordingAgent(t, map[string]Skill{"review": skill})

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
	skills := map[string]Skill{
		"review": {Name: "review", UserInvocable: true, Description: "d", Body: "Review $ARGUMENTS.", Fork: true, Source: SkillSourceUser},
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
	skill := Skill{Name: "review", UserInvocable: true, Description: "d", Body: "Review.", Fork: true, Source: SkillSourceUser}
	agent, _ := newRecordingAgent(t, map[string]Skill{"review": skill})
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
