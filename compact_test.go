package code

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/assert"
)

func TestContextWindowFor(t *testing.T) {
	if got := ContextWindowFor(250_000); got != 250_000 {
		t.Errorf("ContextWindowFor(250000) = %d, want 250000 (platform value)", got)
	}
	if got := ContextWindowFor(0); got != defaultContextWindow {
		t.Errorf("ContextWindowFor(0) = %d, want %d (default for unknown window)", got, defaultContextWindow)
	}
}

func TestCompactThreshold(t *testing.T) {
	cases := []struct {
		name             string
		compactAt        int64
		apiContextWindow int64
		want             int64
	}{
		{"explicit compactAt below the window wins", 42_000, 1_000_000, 42_000},
		{"explicit historical 100K value is honored", 100_000, 1_000_000, 100_000},
		{"over-window compactAt clamps to the sized threshold", 500_000, 200_000, 160_000},
		{"over-window compactAt is trusted when the window is unknown", 500_000, 0, 500_000},
		{"platform window reserves 20%", 0, 200_000, 160_000},
		{"reserve cap boundary at 500K", 0, 500_000, 400_000},
		{"reserve capped at 100K on large windows", 0, 1_000_000, 900_000},
		{"unknown window uses default threshold", 0, 0, DefaultCompactThreshold},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactThreshold(tc.compactAt, tc.apiContextWindow); got != tc.want {
				t.Errorf("CompactThreshold(%d, %d) = %d, want %d",
					tc.compactAt, tc.apiContextWindow, got, tc.want)
			}
		})
	}
}

// The unknown-model default threshold must preserve the historical ~100K behavior.
func TestDefaultCompactThresholdPreservesLegacyBehavior(t *testing.T) {
	if DefaultCompactThreshold != 102_400 {
		t.Errorf("DefaultCompactThreshold = %d, want 102400 (~legacy 100K)", DefaultCompactThreshold)
	}
}

func compactTestMessages(padding string, old int) []parallelworks.ChatMessage {
	messages := []parallelworks.ChatMessage{{Role: "system", Content: "sys"}}
	for i := range old + DefaultPreserveMessages {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		messages = append(messages, parallelworks.ChatMessage{Role: role, Content: padding})
	}
	return messages
}

func sseHandler(respond func(body string) (status int, payload string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		status, payload := respond(string(body))
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprint(w, payload)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, payload)
	}
}

func TestCompactMessagesRejectsEmptySummary(t *testing.T) {
	srv := httptest.NewServer(sseHandler(func(string) (int, string) {
		return http.StatusOK, "data: [DONE]\n\n"
	}))
	defer srv.Close()

	messages := compactTestMessages(strings.Repeat("x", 400), 6)
	_, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, "", false, nil, "")
	if err == nil || !strings.Contains(err.Error(), "empty summary") {
		t.Fatalf("want empty-summary error, got %v", err)
	}
}

func TestCompactMessagesRejectsInflatedSummary(t *testing.T) {
	huge, _ := json.Marshal(strings.Repeat("y", 40_000))
	srv := httptest.NewServer(sseHandler(func(string) (int, string) {
		return http.StatusOK, fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\ndata: [DONE]\n\n", huge)
	}))
	defer srv.Close()

	// ~10 old messages x ~1000 tokens clears the small-history exemption.
	messages := compactTestMessages(strings.Repeat("z", 4_000), 10)
	_, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, "", false, nil, "")
	if err == nil || !strings.Contains(err.Error(), "did not reduce") {
		t.Fatalf("want inflation-guard error, got %v", err)
	}
}

// A summarization request that itself overflows the window retries over a
// smaller, most-recent slice instead of failing the compaction.
func TestCompactMessagesShrinksOversizedSummaryRequest(t *testing.T) {
	var requests int
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		requests++
		if len(body) > 8_000 {
			return http.StatusBadRequest, `{"message":"context_length_exceeded: the request is too large"}`
		}
		return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"a fine summary\"}}]}\n\ndata: [DONE]\n\n"
	}))
	defer srv.Close()

	messages := compactTestMessages(strings.Repeat("w", 1_500), 10)
	compacted, summary, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, "", false, nil, "")
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	if requests < 2 {
		t.Fatalf("expected at least one shrink retry, got %d requests", requests)
	}
	if !strings.Contains(summary, "earliest messages did not fit") {
		t.Errorf("summary should note the dropped messages:\n%s", summary)
	}
	if len(compacted) >= len(messages) {
		t.Errorf("history did not shrink: %d -> %d", len(messages), len(compacted))
	}
}

func TestBuildSummaryPromptFocus(t *testing.T) {
	messages := []parallelworks.ChatMessage{{Role: "user", Content: "hello"}}
	if got := buildSummaryPrompt(messages, ""); strings.Contains(got, "especially preserve") {
		t.Error("focus text present without a focus")
	}
	got := buildSummaryPrompt(messages, "the API design decisions")
	if !strings.Contains(got, "the API design decisions") {
		t.Errorf("focus missing from prompt:\n%s", got)
	}
}

func TestBuildSummaryPromptIncludesToolCalls(t *testing.T) {
	messages := []parallelworks.ChatMessage{{
		Role: "assistant",
		ToolCalls: []parallelworks.ToolCall{{
			Function: parallelworks.FunctionCall{
				Name:      "EditFile",
				Arguments: `{"path":"important.go"}`,
			},
		}},
	}}
	got := buildSummaryPrompt(messages, "")
	if !strings.Contains(got, `Tool call EditFile: {"path":"important.go"}`) {
		t.Errorf("summary prompt omitted tool call context:\n%s", got)
	}
}

func TestEstimateMessagesTokensIncludesReplayedToolCalls(t *testing.T) {
	arguments := strings.Repeat("x", 8_000)
	chatMessages := []parallelworks.ChatMessage{{
		Role: "assistant",
		ToolCalls: []parallelworks.ToolCall{{
			Function: parallelworks.FunctionCall{Name: "WriteFile", Arguments: arguments},
		}},
	}}
	if got := estimateMessagesTokens(chatMessages); got < 2_000 {
		t.Errorf("chat tool-call estimate = %d, want at least the argument size", got)
	}

	responsesMessages := []parallelworks.ChatMessage{{
		Role: "assistant",
		ResponsesOutput: []any{map[string]any{
			"type":      "function_call",
			"name":      "WriteFile",
			"arguments": arguments,
		}},
	}}
	if got := estimateMessagesTokens(responsesMessages); got < 2_000 {
		t.Errorf("Responses replay estimate = %d, want at least the argument size", got)
	}
}

// A subagent inherits the parent's catalog so its compaction threshold sizes
// to its own model's window rather than the unknown-model default.
func TestShareModelMetadataSeedsContextWindow(t *testing.T) {
	parent := &Agent{model: "big-model", usage: &UsageTracker{}}
	parent.SetModelCatalog([]parallelworks.ModelEntry{
		{ID: "big-model", ContextWindow: new(int64(1_000_000))},
		{ID: "small-model", ContextWindow: new(int64(32_000))},
	})

	child := &Agent{model: "small-model", usage: &UsageTracker{}}
	parent.shareModelMetadata(child)

	if got := child.platformContextWindow(); got != 32_000 {
		t.Errorf("child window = %d, want 32000 (its own model, not the parent's)", got)
	}
	if !child.modelMetadataLoaded {
		t.Error("child metadata should be marked loaded")
	}
}

func TestActiveSkillsCompactionContextPreservesSkillInstructions(t *testing.T) {
	prompt := `<skill_content name="deploy" source="user">
Follow the deployment runbook exactly.
</skill_content>`
	record := SessionSkillActivation{Name: "deploy", Prompt: prompt, Marker: "activation-1"}
	context, omitted := activeSkillsCompactionContext([]SessionSkillActivation{record})
	if !strings.Contains(context, `<active_skills preserved="true">`) || !strings.Contains(context, prompt) {
		t.Errorf("active skill was not preserved verbatim: %q", context)
	}
	if len(omitted) != 0 {
		t.Errorf("nothing should be omitted: %v", omitted)
	}
}

func TestSkillSafeSummaryMessagesOmitInstructionBodies(t *testing.T) {
	record := SessionSkillActivation{
		Name: "deploy", Prompt: "secret deployment instructions", Marker: "activation-1",
		Invocation: "/deploy prod",
	}
	direct := parallelworks.ChatMessage{Role: "user", Content: skillActivationEnvelope(record)}
	markSkillActivationMessage(&direct, record.Marker)
	markSkillInvocationMessage(&direct, record.Invocation)
	messages := []parallelworks.ChatMessage{
		direct,
		{Role: "tool", Content: skillActivationEnvelope(record)},
		{Role: "user", Content: compactSummaryMarker + "\n" + skillActivationEnvelope(record)},
	}

	safe := skillSafeSummaryMessages(messages, []SessionSkillActivation{record})
	for i, message := range safe {
		if strings.Contains(contentText(message.Content), record.Prompt) {
			t.Fatalf("summary message %d retained the skill body: %#v", i, message)
		}
	}
	if got := contentText(safe[0].Content); got != record.Invocation {
		t.Errorf("direct activation summary text = %q, want %q", got, record.Invocation)
	}
	if got := contentText(safe[1].Content); !strings.Contains(got, "Skill /deploy activated") {
		t.Errorf("tool activation summary text = %q", got)
	}
}

func TestSkillSafeSummaryMessagesUseCompactedActivationProvenance(t *testing.T) {
	old := SessionSkillActivation{Name: "deploy", Prompt: "old secret instructions", Marker: "activation-old"}
	current := SessionSkillActivation{Name: "deploy", Prompt: "current instructions", Marker: "activation-current"}
	message := parallelworks.ChatMessage{
		Role:    "user",
		Content: compactSummaryMarker + "\n" + skillActivationEnvelope(old),
	}
	markSkillActivationRecords(&message, []SessionSkillActivation{old})

	safe := skillSafeSummaryMessages([]parallelworks.ChatMessage{message}, []SessionSkillActivation{current})
	if got := contentText(safe[0].Content); strings.Contains(got, old.Prompt) {
		t.Fatalf("summary input retained an older compacted activation body: %q", got)
	}
}

func TestSkillRuntimeRestoresActiveSkillsFromRecords(t *testing.T) {
	prompt := `<skill_content name="deploy" source="user">
Follow the deployment runbook exactly.
</skill_content>`
	skill := Skill{Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash", Source: SkillSourceUser}
	record := SessionSkillActivation{
		Name: "deploy", Prompt: prompt, Marker: "activation-1", Dir: skill.Dir,
		ContentHash: skill.ContentHash, Source: skill.Source,
	}
	inContext := []parallelworks.ChatMessage{{Role: "tool", Content: skillActivationEnvelope(record)}}
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive([]SessionSkillActivation{record}, map[string]Skill{"deploy": skill}, inContext)
	if got := runtime.ActivePrompts(); len(got) != 1 || got[0] != prompt {
		t.Errorf("restored prompts = %#v", got)
	}
	if !runtime.IsActive("deploy") {
		t.Error("deploy should be active after restore")
	}
	if !runtime.AllowsResourceRead(filepath.Join(canonicalSkillDir(skill.Dir), "reference.md")) {
		t.Error("matching skill identity should restore resource access")
	}
}

func TestSkillRuntimeRestoreDoesNotGrantReplacementSkillResources(t *testing.T) {
	prompt := `<skill_content name="deploy" source="project">instructions</skill_content>`
	replacementDir := t.TempDir()
	replacement := Skill{
		Name: "deploy", Dir: replacementDir, ContentHash: "replacement-hash", Source: SkillSourceUser,
	}
	runtime := NewSkillRuntime("/repo", "session", nil)
	record := SessionSkillActivation{
		Name: "deploy", Prompt: prompt, Marker: "activation-1", Dir: "/old/project/skills/deploy",
		ContentHash: "original-hash", Source: SkillSourceProject,
	}
	runtime.RestoreActive(
		[]SessionSkillActivation{record},
		map[string]Skill{"deploy": replacement},
		[]parallelworks.ChatMessage{{Role: "tool", Content: skillActivationEnvelope(record)}},
	)
	if runtime.IsActive("deploy") {
		t.Fatal("a replaced skill must not remain active")
	}
	if runtime.AllowsResourceRead(filepath.Join(canonicalSkillDir(replacementDir), "reference.md")) {
		t.Error("a same-named replacement skill must not inherit active resource access")
	}
}

func TestSkillRuntimeRestoreDropsLegacyRecordsWithoutMarker(t *testing.T) {
	prompt := `<skill_content name="deploy" source="user">instructions</skill_content>`
	skillDir := t.TempDir()
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive(
		[]SessionSkillActivation{{Name: "deploy", Prompt: prompt}},
		map[string]Skill{"deploy": {Name: "deploy", Dir: skillDir, ContentHash: "hash", Source: SkillSourceUser}},
		[]parallelworks.ChatMessage{{Role: "tool", Content: prompt}},
	)
	if runtime.IsActive("deploy") {
		t.Error("a legacy record without an activation marker must fail closed")
	}
}

func TestSkillRuntimeRestoreRequiresMatchingEnvelope(t *testing.T) {
	record := SessionSkillActivation{Name: "deploy", Prompt: "common prompt fragment", Marker: "activation-1"}
	wrongMarker := parallelworks.ChatMessage{Role: "user", Content: skillActivationEnvelope(record)}
	markSkillActivationMessage(&wrongMarker, "other")
	for _, message := range []parallelworks.ChatMessage{
		{Role: "tool", Content: "unrelated output containing " + skillActivationEnvelope(record)},
		{Role: "user", Content: skillActivationEnvelope(record)},
		wrongMarker,
		{Role: "tool", Content: skillActivationEnvelope(SessionSkillActivation{Name: record.Name, Prompt: record.Prompt, Marker: "other"})},
	} {
		runtime := NewSkillRuntime("/repo", "session", nil)
		runtime.RestoreActive([]SessionSkillActivation{record}, nil, []parallelworks.ChatMessage{message})
		if runtime.IsActive("deploy") {
			t.Errorf("untrusted envelope location restored an activation: %#v", message)
		}
	}
}

func TestSkillRuntimeRestoresSlashActivationMessage(t *testing.T) {
	skill := Skill{Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash", Source: SkillSourceUser}
	record := SessionSkillActivation{
		Name: skill.Name, Prompt: "deploy instructions", Marker: "activation-1",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	message := parallelworks.ChatMessage{Role: "user", Content: skillActivationEnvelope(record)}
	markSkillActivationMessage(&message, record.Marker)
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive([]SessionSkillActivation{record}, map[string]Skill{skill.Name: skill}, []parallelworks.ChatMessage{message})
	if !runtime.IsActive("deploy") {
		t.Error("an authenticated slash activation message should restore the activation")
	}
}

func TestSkillRuntimeRestoresFromCompactionSummary(t *testing.T) {
	skill := Skill{Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash", Source: SkillSourceUser}
	record := SessionSkillActivation{
		Name: skill.Name, Prompt: "deploy instructions", Marker: "activation-1",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	context, _ := activeSkillsCompactionContext([]SessionSkillActivation{record})
	message := parallelworks.ChatMessage{
		Role: "user", Content: compactSummaryMarker + "\n\nsummary" + context + "\n\n[End of summary. The conversation continues below with the most recent messages.]",
	}
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive([]SessionSkillActivation{record}, map[string]Skill{skill.Name: skill}, []parallelworks.ChatMessage{message})
	if !runtime.IsActive("deploy") {
		t.Error("a marker preserved by compaction should restore the activation")
	}
}

// An activation persisted before its turn was accepted has no prompt in the
// conversation; restoring it as "active" would block the Skill tool from ever
// re-injecting the instructions.
func TestSkillRuntimeRestoreDropsActivationsMissingFromContext(t *testing.T) {
	prompt := `<skill_content name="deploy" source="user">instructions</skill_content>`
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive([]SessionSkillActivation{{Name: "deploy", Prompt: prompt, Marker: "activation-1"}}, map[string]Skill{
		"deploy": {Name: "deploy", Dir: "/skills/deploy"},
	}, []parallelworks.ChatMessage{{Role: "user", Content: "unrelated"}})
	if runtime.IsActive("deploy") {
		t.Error("an activation whose prompt never landed in the context must not restore as active")
	}
}

// A stale record must not veto a same-named activation whose prompt IS in the
// context: presence is judged per record, not per name.
func TestSkillRuntimeRestoreKeepsLiveActivationDespiteStaleSameNameRecord(t *testing.T) {
	stale := `<skill_content name="deploy" source="user">args A</skill_content>`
	live := `<skill_content name="deploy" source="user">args B</skill_content>`
	runtime := NewSkillRuntime("/repo", "session", nil)
	skill := Skill{Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash", Source: SkillSourceUser}
	staleRecord := SessionSkillActivation{
		Name: skill.Name, Prompt: stale, Marker: "activation-stale",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	liveRecord := SessionSkillActivation{
		Name: skill.Name, Prompt: live, Marker: "activation-live",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	runtime.RestoreActive(
		[]SessionSkillActivation{staleRecord, liveRecord},
		map[string]Skill{skill.Name: skill},
		[]parallelworks.ChatMessage{{Role: "tool", Content: skillActivationEnvelope(liveRecord)}},
	)
	if got := runtime.ActivePrompts(); len(got) != 1 || got[0] != live {
		t.Errorf("restored prompts = %#v, want just the live activation", got)
	}
}

func TestSanitizeInactiveSkillMessagesRemovesDirectToolAndCompactedPrompts(t *testing.T) {
	skill := Skill{Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash", Source: SkillSourceUser, Disabled: true}
	record := SessionSkillActivation{
		Name: skill.Name, Prompt: "secret instructions", Marker: "activation-1", Invocation: "/deploy prod",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	direct := parallelworks.ChatMessage{Role: "user", Content: skillActivationEnvelope(record)}
	markSkillActivationMessage(&direct, record.Marker)
	markSkillActivationName(&direct, record.Name)
	markSkillInvocationMessage(&direct, record.Invocation)
	staleTool := parallelworks.ChatMessage{Role: "tool", Content: "older instructions"}
	markSkillActivationMessage(&staleTool, "activation-stale")
	markSkillActivationName(&staleTool, record.Name)
	context, _ := activeSkillsCompactionContext([]SessionSkillActivation{record})
	messages := []parallelworks.ChatMessage{
		direct,
		staleTool,
		{Role: "tool", Content: skillActivationEnvelope(record)},
		{Role: "user", Content: compactSummaryMarker + context},
	}

	cleaned := sanitizeInactiveSkillMessages(messages, []SessionSkillActivation{record}, map[string]Skill{skill.Name: skill})
	for i, message := range cleaned {
		if strings.Contains(contentText(message.Content), record.Prompt) {
			t.Errorf("message %d retained inactive instructions: %#v", i, message)
		}
	}
	if got := skillInvocationMessageText(cleaned[0]); got != record.Invocation {
		t.Errorf("visible invocation = %q, want %q", got, record.Invocation)
	}
	if marker := skillActivationMessageMarker(cleaned[0]); marker != "" {
		t.Errorf("inactive activation marker was retained: %q", marker)
	}
	if strings.Contains(contentText(cleaned[1].Content), "older instructions") {
		t.Error("same-name historical tool activation was not scrubbed")
	}
	if !strings.Contains(contentText(cleaned[3].Content), compactSummaryMarker) {
		t.Error("compaction summary was discarded while removing active skill context")
	}
}

func TestSanitizeInactiveSkillMessagesRemovesOlderCompactedActivation(t *testing.T) {
	skill := Skill{
		Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash",
		Source: SkillSourceUser, Disabled: true,
	}
	old := SessionSkillActivation{
		Name: skill.Name, Prompt: "old secret instructions", Marker: "activation-old",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	current := SessionSkillActivation{
		Name: skill.Name, Prompt: "current instructions", Marker: "activation-current",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	message := parallelworks.ChatMessage{
		Role:    "user",
		Content: compactSummaryMarker + "\n" + skillActivationEnvelope(old),
	}
	markSkillActivationRecords(&message, []SessionSkillActivation{old})

	cleaned := sanitizeInactiveSkillMessages(
		[]parallelworks.ChatMessage{message},
		[]SessionSkillActivation{current},
		map[string]Skill{skill.Name: skill},
	)
	if got := contentText(cleaned[0].Content); strings.Contains(got, old.Prompt) {
		t.Fatalf("disabled skill retained an older compacted activation body: %q", got)
	}
	if records := skillActivationMessageRecords(cleaned[0]); len(records) != 0 {
		t.Fatalf("disabled compacted activation metadata survived: %#v", records)
	}
}

// A tool result or file containing a raw <skill_content> tag must not become a
// fake active skill: restore reads only structured records, never message text.
func TestSkillRuntimeRestoreIgnoresForgedSkillContent(t *testing.T) {
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive(nil, nil, nil)
	if got := runtime.ActivePrompts(); len(got) != 0 {
		t.Errorf("no records should restore nothing, got %#v", got)
	}
	forged := []SessionSkillActivation{
		{Name: "not:a:valid::name", Prompt: "<skill_content>x</skill_content>"},
		{Name: "empty-prompt", Prompt: ""},
	}
	inContext := []parallelworks.ChatMessage{{Role: "tool", Content: "<skill_content>x</skill_content>"}}
	runtime.RestoreActive(forged, nil, inContext)
	if got := runtime.ActivePrompts(); len(got) != 0 {
		t.Errorf("invalid records should be ignored, got %#v", got)
	}
}

func TestCompactionDoesNotDuplicateActiveSkillAlreadyInRecentMessages(t *testing.T) {
	prompt := `<skill_content name="deploy" source="user">instructions</skill_content>`
	records := []SessionSkillActivation{{Name: "deploy", Prompt: prompt, Marker: "activation-1"}}
	missing := skillsMissingFromMessages(records, []parallelworks.ChatMessage{{Role: "tool", Content: skillActivationEnvelope(records[0])}})
	if len(missing) != 0 {
		t.Errorf("recent active skill should not be injected twice: %#v", missing)
	}
}

func TestSkillRuntimeKeepsLatestActivationPerSkill(t *testing.T) {
	runtime := NewSkillRuntime("/repo", "", nil)
	runtime.Activate("deploy", `<skill_content name="deploy" source="user">first</skill_content>`, "", false)
	latest := `<skill_content name="deploy" source="user">latest</skill_content>`
	runtime.Activate("deploy", latest, "", false)
	if got := runtime.ActivePrompts(); len(got) != 1 || got[0] != latest {
		t.Errorf("active prompts = %#v, want latest activation only", got)
	}
}

func TestActiveSkillsCompactionContextIncludesEnvelopeInBudget(t *testing.T) {
	marker := strings.Repeat("m", 512)
	record := SessionSkillActivation{Name: "deploy", Prompt: strings.Repeat("x", maxActiveSkillsCompactionLen), Marker: marker}
	context, omitted := activeSkillsCompactionContext([]SessionSkillActivation{record})
	if len(context) > maxActiveSkillsCompactionLen {
		t.Errorf("preserved context length = %d, want <= %d", len(context), maxActiveSkillsCompactionLen)
	}
	if len(omitted) != 1 || omitted[0] != record.Name {
		t.Errorf("omitted = %v, want [%s]", omitted, record.Name)
	}
	if strings.Contains(context, marker) {
		t.Error("an over-budget activation envelope should be omitted")
	}
}

func TestActiveSkillsCompactionContextKeepsMostRecentUnderBudget(t *testing.T) {
	huge := `<skill_content name="old" source="user">` + strings.Repeat("x", maxActiveSkillsCompactionLen) + `</skill_content>`
	recent := `<skill_content name="recent" source="user">small</skill_content>`
	context, omitted := activeSkillsCompactionContext([]SessionSkillActivation{
		{Name: "old", Prompt: huge, Marker: "activation-old"},
		{Name: "recent", Prompt: recent, Marker: "activation-recent"},
	})
	if strings.Contains(context, huge) {
		t.Error("over-budget prompt should be dropped")
	}
	if !strings.Contains(context, recent) {
		t.Error("a later small prompt must survive an earlier over-budget one")
	}
	if !strings.Contains(context, "1 active skill prompts omitted") {
		t.Errorf("omission note missing: %q", context[:200])
	}
	// The omitted skill is reported by name so the caller can deactivate it.
	if len(omitted) != 1 || omitted[0] != "old" {
		t.Errorf("omitted = %v, want [old]", omitted)
	}
}

func TestCompactRecentStartKeepsToolCallWithAllResults(t *testing.T) {
	messages := []parallelworks.ChatMessage{
		{Role: "system"},
		{Role: "user"},
		{Role: "assistant"},
		{Role: "user"},
		{Role: "assistant"},
		{Role: "tool"},
		{Role: "tool"},
		{Role: "tool"},
		{Role: "tool"},
		{Role: "tool"},
	}

	assert.Equal(t, 4, compactRecentStart(messages, 1))
}
