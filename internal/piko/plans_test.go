package piko

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// headerCopy reads the session header under the lock its writers take. A copy,
// because the header they mutate is the live one.
func headerCopy(a *Agent) *Session {
	var header Session
	_ = a.mutateSessionHeader(func(h *Session) error {
		header = *h
		return nil
	})
	return &header
}

func TestPlanSlug(t *testing.T) {
	for _, tc := range []struct {
		request string
		want    string
	}{
		{"", ""},
		{"Add gzip to the CLI upgrade path", "add-gzip-to-the-cli"},
		{"  Fix   the   flaky  test  ", "fix-the-flaky-test"},
		{"ABC-123: plan mode!", "abc-123-plan-mode"},
		// Newlines separate words like any other space, rather than running the
		// words on either side together.
		{"Add tests\nand docs", "add-tests-and-docs"},
		{"Refactor the storage layer so bucket operations avoid the SDK", "refactor-the-storage-layer-so"},
		// One long word has no boundary to stop on, so it is cut.
		{strings.Repeat("x", 60), strings.Repeat("x", planSlugMaxLen)},
	} {
		if got := planSlug(tc.request); got != tc.want {
			t.Errorf("planSlug(%q) = %q, want %q", tc.request, got, tc.want)
		}
	}
}

func TestPlanFileNameFallsBackToThePetName(t *testing.T) {
	if got, want := planFileName("", "keen-pearl"), "keen-pearl.md"; got != want {
		t.Errorf("planFileName without a request = %q, want %q", got, want)
	}
	if got, want := planFileName("fix it", "keen-pearl"), "fix-it-keen-pearl.md"; got != want {
		t.Errorf("planFileName = %q, want %q", got, want)
	}
}

// A plan file has to satisfy the plan-mode edit gate, or the model would be
// told to write to a path its own permissions refuse.
func TestPlanFilePathIsEditableInPlanMode(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})

	path := a.PlanFilePath()
	if path == "" {
		t.Fatal("no plan file path assigned")
	}
	args := []byte(`{"path":` + quote(path) + `}`)
	if d := a.engine.Decide("WriteFile", args); !d.Allow {
		t.Fatalf("plan mode refused a write to its own plan file %q: %s", path, d.Reason)
	}
	if got := a.PlanFilePath(); got != path {
		t.Errorf("plan path changed between calls: %q then %q", path, got)
	}
}

// Without the pre-approval the plan file, which lives outside the workspace,
// would raise an out-of-workspace confirmation on every write.
func TestPlanDirIsPreApprovedForWrites(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})

	dir, err := statedirs.Plans()
	if err != nil {
		t.Fatalf("statedirs.Plans: %v", err)
	}
	if !a.approvedWriteDirs.contains(fspath.CanonicalizeAncestor(filepath.Join(dir, "plan.md"))) {
		t.Error("plan directory is not pre-approved for writes")
	}
	if !a.approvedReadDirs.contains(fspath.CanonicalizeAncestor(filepath.Join(dir, "plan.md"))) {
		t.Error("plan directory is not pre-approved for reads")
	}

	// A child cannot leave plan mode, so it has no business writing the plan the
	// user is reviewing; pre-approving it would let one do that with no prompt.
	child := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan, SubagentDepth: 1})
	if child.approvedWriteDirs.contains(fspath.CanonicalizeAncestor(filepath.Join(dir, "plan.md"))) {
		t.Error("a subagent may write the session's plan file without a prompt")
	}
	if !child.approvedReadDirs.contains(fspath.CanonicalizeAncestor(filepath.Join(dir, "plan.md"))) {
		t.Error("a subagent cannot read the plan it is researching for")
	}

	// Assigning a path must not be what creates the directory: every agent asks
	// for it, subagents included, and only a saved plan needs it to exist.
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the plan directory exists before any plan was saved (%v)", err)
	}
}

func TestWritePlanFile(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})

	path, err := a.WritePlanFile("# Plan\n\nDo the thing.")
	if err != nil {
		t.Fatalf("WritePlanFile: %v", err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !strings.Contains(string(body), "Do the thing.") {
		t.Errorf("plan file does not hold the plan: %q", body)
	}
	if filepath.Base(filepath.Dir(path)) != "plans" {
		t.Errorf("plan file is not under a plans directory: %q", path)
	}
}

// Switching is the command's headline job, from every mode that is not already
// plan, and on its own it answers nothing: the mode is the answer, and every
// client's status line carries it.
func TestPlanCommandEntersPlanModeFromEveryOtherMode(t *testing.T) {
	setTestHome(t)
	for _, mode := range []permissions.Mode{permissions.ModeReadOnly, permissions.ModeAcceptEdits, permissions.ModeBypass} {
		t.Run(mode.String(), func(t *testing.T) {
			a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: mode})

			resp := a.planCommand(t.Context(), "")
			if got := a.engine.Mode(); got != permissions.ModePlan {
				t.Errorf("mode after /plan from %s = %s, want plan", mode, got)
			}
			if resp.Action != serverapi.PlanActionQuiet || resp.Output != "" {
				t.Errorf("/plan from %s answered %+v, want nothing", mode, resp)
			}
			if resp.PermissionMode != permissions.ModePlan.String() {
				t.Errorf("reported mode = %q, want plan", resp.PermissionMode)
			}
		})
	}
}

// The mode clause holds only where /plan found the session already planning, and
// is dropped where it just moved it. `open` always reports, having named a file.
func TestPlanCommandWordsAnEmptyAnswerByWhetherItSwitched(t *testing.T) {
	setTestHome(t)
	for _, tc := range []struct {
		mode permissions.Mode
		want string
	}{
		{permissions.ModePlan, "Already in plan mode. No plan written yet."},
		{permissions.ModeAcceptEdits, "No plan written yet."},
	} {
		t.Run(tc.mode.String(), func(t *testing.T) {
			a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: tc.mode})

			resp := a.planCommand(t.Context(), serverapi.PlanOpenArg)
			if resp.Action != serverapi.PlanActionAnswer || resp.Output != tc.want {
				t.Errorf("/plan open from %s = %+v, want %q", tc.mode, resp, tc.want)
			}
			if resp.Plan.Path != "" {
				t.Errorf("named a plan file that was never written: %q", resp.Plan.Path)
			}
		})
	}
}

// /plan asks whether there is a plan to show, so answering must not create one.
func TestSavedPlanAssignsNothing(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})

	body, path := a.SavedPlan()
	if body != "" || path != "" {
		t.Errorf("SavedPlan before planning = (%q, %q), want empty", body, path)
	}
	if a.planPath != "" {
		t.Errorf("SavedPlan assigned a plan path: %q", a.planPath)
	}
	dir, err := statedirs.Plans()
	if err != nil {
		t.Fatalf("statedirs.Plans: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("SavedPlan created the plan directory: %v", err)
	}
}

func TestSavedPlanReturnsTheWrittenPlan(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})

	written, err := a.WritePlanFile("# Plan\n\nGuard the parse.")
	if err != nil {
		t.Fatalf("WritePlanFile: %v", err)
	}
	body, path := a.SavedPlan()
	if path != written {
		t.Errorf("SavedPlan path = %q, want %q", path, written)
	}
	if body != "# Plan\n\nGuard the parse." {
		t.Errorf("SavedPlan body = %q", body)
	}

	// An emptied file is not a plan: /plan would otherwise print a blank box.
	if err := os.WriteFile(written, []byte("  \n"), 0o600); err != nil {
		t.Fatalf("empty the plan file: %v", err)
	}
	if body, path := a.SavedPlan(); body != "" || path != "" {
		t.Errorf("SavedPlan on an emptied file = (%q, %q), want empty", body, path)
	}
}

// A resumed session's plan arrives through its header, which is the only source
// once the process that assigned the path is gone.
func TestSavedPlanFollowsAnAdoptedHeader(t *testing.T) {
	setTestHome(t)
	first := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})
	written, err := first.WritePlanFile("# Plan\n\nResumed.")
	if err != nil {
		t.Fatalf("WritePlanFile: %v", err)
	}

	resumed := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})
	resumed.SeedSessionHeader(&Session{Id: "s1", PlanPath: written})

	body, path := resumed.SavedPlan()
	if path != written || body != "# Plan\n\nResumed." {
		t.Errorf("SavedPlan after adopting a header = (%q, %q), want the seeded plan", body, path)
	}
}

// The /plan record rides the conversation, which is what carries it into the
// session file; messagesToHistory turns it back into the display record so a
// resumed transcript rebuilds the block.
func TestPlanViewRecordRoundTrip(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})
	path, err := a.WritePlanFile("# Plan")
	if err != nil {
		t.Fatalf("WritePlanFile: %v", err)
	}
	a.RecordCommandOutput("plan", "open", path)

	items := messagesToHistory(a.Messages(), nil)
	var found bool
	for _, it := range items {
		if it.Kind == "user" && strings.Contains(it.Text, "command-input") {
			t.Error("the /plan record leaked through as a user message")
		}
		if it.Kind == "plan_view" {
			found = true
			if it.ToolName != "/plan open" || it.Text != path {
				t.Errorf("plan_view = {%q, %q}, want {/plan open, %q}", it.ToolName, it.Text, path)
			}
		}
	}
	if !found {
		t.Error("the recorded /plan produced no plan_view item")
	}
}

func TestPlanViewRecordRejectsNonPlanRecords(t *testing.T) {
	for _, text := range []string{
		"<command-input>/status</command-input>\n<command-stdout>/tmp/plans/p.md</command-stdout>",
		// Not a plan document, so there is nothing for a resumed transcript to show.
		"<command-input>/plan</command-input>\n<command-stdout>No plan written yet.</command-stdout>",
		"<command-input>/plan</command-input>",
		"just a message",
	} {
		if _, ok := planViewRecord(text); ok {
			t.Errorf("planViewRecord(%q) accepted a record it should not", text)
		}
	}
}

// The file below is readable and plan-shaped, so confinement is the only thing
// keeping it out of the transcript.
func TestPlanBodyRefusesAPathOutsideThePlanDirectory(t *testing.T) {
	setTestHome(t)

	outside := filepath.Join(t.TempDir(), "plans", "elsewhere.md")
	if err := os.MkdirAll(filepath.Dir(outside), 0o700); err != nil {
		t.Fatalf("create the directory: %v", err)
	}
	if err := os.WriteFile(outside, []byte("# Not this session's"), 0o600); err != nil {
		t.Fatalf("write the file: %v", err)
	}
	if !permissions.IsPlanFile(outside) {
		t.Fatalf("%q is not plan-shaped, so this would pass for the wrong reason", outside)
	}

	if body := planBody(outside); body != "" {
		t.Errorf("planBody outside the plan directory = %q, want empty", body)
	}
}

// --permission-mode plan builds the system prompt before any request exists, so
// the first path is a bare pet name.
func TestPlanFileIsRenamedOnceThereIsARequest(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})

	provisional := a.PlanFilePath()
	if a.planPetName == "" || filepath.Base(provisional) != a.planPetName+".md" {
		t.Fatalf("startup plan path = %q, want the bare pet name", provisional)
	}
	if _, err := a.WritePlanFile("# Draft"); err != nil {
		t.Fatalf("WritePlanFile: %v", err)
	}

	a.namePlanFile(t.Context(), "Add a Subtract function to demo.go")

	named := a.PlanFilePath()
	if !strings.Contains(filepath.Base(named), "add-a-subtract-function") {
		t.Errorf("plan path = %q, want it named after the request", named)
	}
	body, err := os.ReadFile(named)
	if err != nil {
		t.Fatalf("the plan written under the provisional name did not move: %v", err)
	}
	if !strings.Contains(string(body), "Draft") {
		t.Errorf("renamed plan holds %q", body)
	}
	if _, err := os.Stat(provisional); err == nil {
		t.Error("the provisional plan file was left behind")
	}

	// A second request must not rename it again mid-session.
	a.namePlanFile(t.Context(), "actually, do something else")
	if got := a.PlanFilePath(); got != named {
		t.Errorf("plan path moved on a later request: %q", got)
	}
	if !strings.HasSuffix(named, "-"+a.planPetName+".md") {
		t.Errorf("plan path = %q, want it to keep the pet name %q it was assigned", named, a.planPetName)
	}
}

// The request that opens planning names the file. Reading the conversation
// instead used to name it after whichever message survived a /compact, which is
// how a plan ended up called "ok-now-try-it-again-on-the-test-cluster".
func TestPlanFileIsNamedByTheRequestNotTheConversation(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})
	a.messages = append(a.messages, parallelworks.ChatMessage{Role: "user", Content: "an earlier unrelated message"})

	if base := filepath.Base(a.PlanFilePath()); base != a.planPetName+".md" {
		t.Fatalf("plan path = %q, want it not derived from the conversation", base)
	}

	a.namePlanFile(t.Context(), "Guard the config loader")
	named := filepath.Base(a.PlanFilePath())
	if !strings.HasPrefix(named, "guard-the-config-loader-") {
		t.Errorf("plan path = %q, want it named after the request that opened planning", named)
	}
	if strings.Contains(named, "earlier") {
		t.Errorf("plan path = %q, named after the conversation", named)
	}
}

// Resuming has to adopt the resumed conversation's plan file.
// The launch is already in plan mode by then — the mode is remembered across
// runs — so it has assigned a path of its own, and keeping it planned the
// resumed session into a second file named after the resume request. Two
// identical plans then sat in the directory and the approved one was whichever
// the last run happened to mint.
func TestResumeAdoptsTheSessionsPlanFile(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	planned := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModePlan, SessionId: NewSessionId()})
	planned.PlanFilePath()
	planned.namePlanFile(t.Context(), "Add a Subtract function to demo.go")
	original, err := planned.WritePlanFile("# Plan\n\nSubtract.")
	if err != nil {
		t.Fatalf("WritePlanFile: %v", err)
	}

	resumed := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModePlan, SessionId: NewSessionId()})
	resumed.PlanFilePath() // the startup prompt, built before a session is picked
	resumed.ResumeLoadedSession(t.Context(), headerCopy(planned), nil, nil)

	if got := resumed.PlanFilePath(); got != original {
		t.Errorf("the resumed session plans into %q, want the file it was planning into: %q", got, original)
	}
	resumed.namePlanFile(t.Context(), "show me the plan preview again")
	if got := resumed.PlanFilePath(); got != original {
		t.Errorf("the resume request renamed the plan to %q", got)
	}
	if _, err := resumed.WritePlanFile("# Plan\n\nSubtract, revised."); err != nil {
		t.Fatalf("WritePlanFile: %v", err)
	}

	dir, err := statedirs.Plans()
	if err != nil {
		t.Fatalf("statedirs.Plans: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Errorf("the plan directory holds %v, want only the file the session planned into", names)
	}
}

// A resumed session whose plan sits under an earlier state dir still saves it there.
func TestResumedPlanUnderAnEarlierStateDirStillSaves(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	planned := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModePlan, SessionId: NewSessionId()})
	original, err := planned.WritePlanFile("# Plan\n\nFirst.")
	if err != nil {
		t.Fatalf("WritePlanFile: %v", err)
	}

	t.Setenv("XDG_STATE_HOME", t.TempDir())
	resumed := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModePlan, SessionId: NewSessionId()})
	resumed.ResumeLoadedSession(t.Context(), headerCopy(planned), nil, nil)
	if _, err := resumed.WritePlanFile("# Plan\n\nRevised."); err != nil {
		t.Fatalf("WritePlanFile for a plan under an earlier state dir: %v", err)
	}
	if body, _ := os.ReadFile(original); !strings.Contains(string(body), "Revised.") {
		t.Errorf("the plan file holds %q, want the revision", body)
	}

	if err := os.RemoveAll(filepath.Dir(original)); err != nil {
		t.Fatal(err)
	}
	if _, err := resumed.WritePlanFile("# Plan\n\nAgain."); err != nil {
		t.Fatalf("WritePlanFile once the earlier plan dir is gone: %v", err)
	}
	if body, _ := os.ReadFile(original); !strings.Contains(string(body), "Again.") {
		t.Errorf("the plan file holds %q, want the second revision", body)
	}
}

// Resuming a conversation that never planned must not inherit the launch's own
// provisional file, or the resumed session plans into a file named after a
// request from a different conversation.
func TestResumeWithoutAPlanDropsTheProvisionalFile(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	other := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModePlan, SessionId: NewSessionId()})
	other.namePlanFile(t.Context(), "the launch request")
	provisional := other.PlanFilePath()

	unplanned := &Session{Id: NewSessionId(), Workspace: ws}
	if err := SaveSession(unplanned); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	other.ResumeLoadedSession(t.Context(), unplanned, nil, nil)

	if got := other.PlanFilePath(); got == provisional {
		t.Errorf("the resumed session kept the launch's plan file %q", got)
	}
}

// /clear releases the plan file — not through the transcript, the header, or the
// preserved system prompt — and the conversation that follows names its own from
// its opening request. Releasing it without marking it unnamed left the next plan
// under a bare pet name, and the kept system prompt still pointing at the cleared
// conversation's file.
func TestClearReleasesThePlanFile(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan, SessionId: NewSessionId()})
	first := a.PlanFilePath()
	if _, err := handleClear(t.Context(), a, ""); err != nil {
		t.Fatalf("handleClear: %v", err)
	}
	if second := a.PlanFilePath(); second == first {
		t.Errorf("the cleared conversation kept the old plan file: %q", second)
	}
	if got := headerCopy(a).PlanPath; got == first {
		t.Errorf("the fresh header carries the old session's plan file: %q", got)
	}
	if system, _ := a.Messages()[0].Content.(string); strings.Contains(system, first) {
		t.Error("the cleared conversation's system prompt still names the previous plan file")
	}

	a.namePlanFile(t.Context(), "Add a Subtract function to demo.go")
	named := filepath.Base(a.PlanFilePath())
	if !strings.HasPrefix(named, "add-a-subtract-function") {
		t.Errorf("plan file after /clear = %q, want it named after the request that opened planning", named)
	}
}

// A rename after a save has to move the header with the file, or a resume adopts
// a path that no longer exists and plans into a fresh empty one.
func TestRenamingAPlanFileMovesTheSessionHeader(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan, SessionId: NewSessionId()})
	if _, err := a.WritePlanFile("# Draft"); err != nil {
		t.Fatalf("WritePlanFile: %v", err)
	}

	a.namePlanFile(t.Context(), "Add a Subtract function to demo.go")

	if got, want := headerCopy(a).PlanPath, a.PlanFilePath(); got != want {
		t.Errorf("the header names %q, want the renamed plan %q", got, want)
	}
	if _, err := os.Stat(headerCopy(a).PlanPath); err != nil {
		t.Errorf("the header names a file that is not there: %v", err)
	}
}

// Entering plan mode assigns a path, which must not persist anything on its own:
// the system prompt is built before the session has messages and before the
// resume picker settles which session the conversation belongs to, so a header
// written there left an empty session file behind and recorded the plan against
// an id that was about to be replaced.
func TestAssigningAPlanPathSavesNoSession(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan, SessionId: NewSessionId()})

	a.PlanFilePath()
	a.namePlanFile(t.Context(), "plan the gzip work")
	if exists, _ := sessionFileExists(a.sessionId); exists {
		t.Error("assigning a plan file created a session file for a conversation with no messages")
	}

	if _, err := a.WritePlanFile("# Plan"); err != nil {
		t.Fatalf("WritePlanFile: %v", err)
	}
	if got := headerCopy(a).PlanPath; got != a.PlanFilePath() {
		t.Errorf("saving the plan recorded %q, want %q", got, a.PlanFilePath())
	}
}

// /clear keeps the system message, so rebuilding it is only worth its git
// context and instruction-file walk in the mode that put a plan path in it —
// /clear runs on the update loop, where that I/O is a freeze the user sees.
func TestClearRebuildsThePromptOnlyWhilePlanning(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId()})
	a.SetMessages([]parallelworks.ChatMessage{{Role: "system", Content: "sentinel prompt"}}, nil)

	if _, err := handleClear(t.Context(), a, ""); err != nil {
		t.Fatalf("handleClear: %v", err)
	}
	if got, _ := a.Messages()[0].Content.(string); got != "sentinel prompt" {
		t.Errorf("a clear outside plan mode rebuilt the system prompt: %q", got)
	}
}

// The prompt only names a plan file while the session root is planning.
func TestPlanPathForPromptOnlyWhilePlanning(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	if got := a.planPathForPrompt(); got != "" {
		t.Errorf("accept-edits named a plan file: %q", got)
	}
	a.SetPermissionMode(t.Context(), permissions.ModePlan)
	if a.planPathForPrompt() == "" {
		t.Error("plan mode named no plan file")
	}

	child := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan, SubagentDepth: 1})
	if got := child.planPathForPrompt(); got != "" {
		t.Errorf("subagent named a plan file: %q", got)
	}
}

func quote(s string) string {
	return `"` + strings.ReplaceAll(s, `\`, `\\`) + `"`
}
