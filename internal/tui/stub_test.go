package tui

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/host/hosttest"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// execCmds runs a command and every command nested in its batches, so a test
// can observe the agent calls a model update scheduled without a program.
func execCmds(c tea.Cmd) {
	if c == nil {
		return
	}
	if batch, ok := c().(tea.BatchMsg); ok {
		for _, cc := range batch {
			execCmds(cc)
		}
	}
}

// msgFrom runs cmd and the commands batched in it, in order, until one produces a T, so a batched timer never runs.
func msgFrom[T tea.Msg](t *testing.T, cmd tea.Cmd) T {
	t.Helper()
	var find func(tea.Cmd) (T, bool)
	find = func(c tea.Cmd) (found T, ok bool) {
		if c == nil {
			return found, false
		}
		switch msg := c().(type) {
		case T:
			return msg, true
		case tea.BatchMsg:
			for _, cc := range msg {
				if found, ok = find(cc); ok {
					return found, true
				}
			}
		}
		return found, false
	}
	found, ok := find(cmd)
	if !ok {
		t.Fatalf("the command produced no %T", found)
	}
	return found
}

// Dialogs gate answer keys behind a real-time grace window; tests press keys
// the instant a dialog appears, so the suite zeroes it and the grace tests
// opt back in.
func TestMain(m *testing.M) {
	host.Set(hosttest.DevelopmentBuild)
	confirmKeyGrace = 0
	SetToolHeaders(testToolHeaders)
	os.Exit(m.Run())
}

// testToolHeaders stands in for the registry, which this package cannot import.
// TestToolHeadersMatchTUITestStub in package code pins these to the real ones.
var testToolHeaders = map[string]ToolHeader{
	"EditFile":    {Label: "Update", Arg: "path"},
	"WriteFile":   {Label: "Write", Arg: "path"},
	"ReadFile":    {Label: "Read", Arg: "path"},
	"ReadVideo":   {Label: "Read video", Arg: "path"},
	"GlobSearch":  {Label: "Glob", Arg: "pattern"},
	"GrepSearch":  {Label: "Grep", Arg: "pattern"},
	"Bash":        {Label: "Bash", Arg: "command"},
	"WebFetch":    {Label: "WebFetch", Arg: "url"},
	"Skill":       {Label: "Skill", Arg: "name"},
	"SendMessage": {Label: "SendMessage", Arg: "message"},
}

// stubAgent is a no-op AgentRunner for exercising the TUI's view/update layer.
type stubAgent struct {
	mode             string
	remoteControl    bool
	remoteURL        string
	remoteTunnel     *serverapi.RemoteTunnel
	remoteManaged    bool
	resumeErr        error      // returned by ResumeSession, e.g. a refused claim
	resumeWorkspace  string     // where ResumeSession reports the session runs
	canResumeErr     error      // returned by CanResumeSession, the cheap pre-check
	handedOff        []string   // texts QueueMessage sent to the session's own queue
	sessionLabel     string     // drives the window title
	sessionID        string     // returned by SessionId
	planResult       PlanResult // returned by PlanCommand
	planErr          error      // returned by PlanCommand
	planArgs         []string   // captures PlanCommand args
	remote           bool       // Remote(): the session is hosted elsewhere
	sessions         []SessionInfo
	convHistory      []HistoryItem // returned by ConversationHistory when set
	resumedSession   string        // captures the last ResumeSession call
	resumedMoved     bool
	centerActions    []string
	heldSession      bool  // the launch held its session back, for StartSession to create
	startErr         error // returned by StartSession
	restoreErr       error // returned by RestoreSession
	agentsKeymap     map[string][]string
	files            []string
	history          []string // returned by LoadInputHistory
	appended         []string // captures AppendInputHistory calls
	turnImages       [][]ImageAttachment
	savedImages      []ImageAttachment // captures SaveImageAttachment calls
	saveImageErrs    []error           // returned by the first SaveImageAttachment calls, ahead of saveImageErr
	saveImageErr     error
	saveImageTries   int
	savedTexts       []string                  // captures SaveTextAttachment calls
	saveTextErr      error                     // returned by SaveTextAttachment
	shellRan         []string                  // captures RunShellCommand calls
	shellOutput      string                    // returned by RunShellCommand (default "stub-output")
	shellProgress    []serverapi.ShellProgress // what RunShellCommand reports, in order, before it returns
	shellsMoved      int                       // BackgroundCommands calls
	shellsDetached   int                       // DetachShellCommand calls
	shellDetaches    bool                      // DetachShellCommand reports the `!` moved
	recordedCommands []string                  // captures RecordCommandOutput calls
	inTok            int64
	outTok           int64
	emptyModel       bool     // Model() returns "" (unselected)
	model            string   // Model() when set, in place of me:test/model
	modelName        string   // ModelName for Model(), when set
	setModel         string   // captures the last SetModel call
	effort           string   // current effort; also captures SetEffort calls
	supportedEfforts []string // returned by SupportedEfforts
	appliedEffort    string   // EffectiveEffort returns this when set
	effortInactive   bool     // EffectiveEffort reports the configured level as dropped
	toolCallingMode  string
	noTools          bool
	worktreeDir      string
	reauthCount      int                    // captures SignIn and ReauthenticateWithCredential calls
	signInLines      []string               // SignIn writes these, as the platform login prints its other lines
	signInBrowser    *host.BrowserPrompt    // SignIn shows this browser link, when set
	signInDevice     *host.DeviceCodePrompt // SignIn shows this device code, when set
	signInResult     string                 // returned by SignIn
	signInErr        error                  // returned by SignIn
	signInWait       bool                   // SignIn waits for its context, as a sign-in left unanswered does
	signInEnded      chan struct{}          // closed when SignIn returns, when set
	reauthCred       string                 // captures ReauthenticateWithCredential input
	client           *parallelworks.Client  // returned by CurrentClient

	autoScrollDisabled bool // AutoScrollEnabled defaults on, so track the off state
	reduceMotion       bool
	mouseClicks        bool

	hookStatus   HooksStatus  // returned by HookStatus
	skillsStatus SkillsStatus // returned by SkillsStatus
	skillsErr    error

	// slashPrompts marks names HasSlashPrompt claims.
	slashPrompts       map[string]string
	resolvedSkills     []string
	slashValidationErr error
	paletteCommands    []SlashCommandInfo // returned by PaletteCommands
	branches           int
	forks              []string               // captures ForkSession prompts
	forkPastes         [][]serverapi.PasteRef // captures ForkSession pastes
	forkResult         ForkResult             // returned by ForkSession
	forkErr            error                  // returned by ForkSession
	slashWait          <-chan struct{}
	slashStarted       chan<- struct{}
	slashResult        string
	slashResults       map[string]string // per command, over slashResult
	slashCalls         []string          // captures HandleSlashCommand as "name args"
	compactRefuses     bool              // CompactConversation returns its message with compacted=false
	rewindCheckpoints  []RewindCheckpoint
	workspaceDiff      serverapi.WorkspaceDiff
	workspaceDiffErr   error
	reviewDenials      []ReviewDenial
	approvedDenial     string
	permissionRules    serverapi.PermissionRules
	ruleReads          int
	dirChecks          map[string]serverapi.DirectoryCheck // returned by CheckDirectory, by path
	dirCheckErr        error
	dirCheckCalls      []string // captures CheckDirectory paths
	deniedReads        []string // paths a deny rule covers
	denyChecks         []string // captures DeniesRead paths
	denyCheckErr       error
	rewindResult       RewindResult
	rewindID           string
	rewindMode         RewindMode

	shells         []serverapi.Shell // returned by Shells
	subagentUsage  map[string]serverapi.SubagentUsage
	shellTail      serverapi.ShellOutput
	mcpServers     []MCPServerInfo
	reconnected    []string        // captures ReconnectMCPServer calls
	enabled        map[string]bool // captures SetMCPServerEnabled calls
	mcpPromptCmds  []SlashCommandInfo
	promptText     string   // returned by ResolveMCPPrompt
	promptResolved []string // captures ResolveMCPPrompt invocations as "name|args"

	subagentsByID   map[string]AgentRunner // returned by Subagent
	subagentInfos   []SubagentInfo         // returned by Subagents
	pendingWork     bool                   // returned by PendingSubagentWork
	idleNotified    int                    // NotifyIdle calls
	recapCtx        context.Context        // the last RequestRecap's
	recapOff        bool                   // RecapEnabled returns its opposite, so the zero value is on
	autoUpdateOff   bool                   // AutoUpdateEnabled returns its opposite, so the zero value is on
	username        string                 // returned by Username
	turnPrompts     []string               // captures RunTurnStreaming prompts
	turnPastes      [][]serverapi.PasteRef // captures RunTurnStreaming pastes
	turnCtxs        []context.Context      // captures RunTurnStreaming contexts
	turnChans       []chan any             // handed out by RunTurnStreaming in order, then closed channels
	subModel        string
	stopped         []string // captures StopSubagent calls
	stopAllCount    int      // captures StopAllSubagents calls
	dismissed       []string // captures DismissSubagent calls
	clearedCount    int      // captures ClearSubagents calls
	directed        []string
	directDelivered bool
	steered         []string
	steeredImages   [][]ImageAttachment
	steerDelivered  bool
	steerErr        error
	notesTaken      []string // steered notes the model already has, so withdrawing them fails
	withdrawn       []string
	sentNow         int

	goalCondition string   // the condition GoalCommand last set
	goalState     string   // "", "active", "paused", "achieved", "cleared"
	goalChecking  bool     // an evaluation is in flight session-side
	goalCommands  []string // captures GoalCommand args
	goalErr       error    // fails every GoalCommand
}

func (s *stubAgent) GoalCommand(args string) (string, error) {
	s.goalCommands = append(s.goalCommands, args)
	if s.goalErr != nil {
		return "", s.goalErr
	}
	switch arg := strings.TrimSpace(args); arg {
	case "":
		return "Goal " + s.goalState + ": " + s.goalCondition, nil
	case "clear":
		s.goalState = "cleared"
		return "Goal cleared: " + s.goalCondition, nil
	case "resume":
		s.goalState = "active"
		return "Goal resumed: " + s.goalCondition, nil
	default:
		s.goalCondition, s.goalState = arg, "active"
		return "Goal set: " + arg, nil
	}
}

func (s *stubAgent) GoalCondition() (string, error) {
	if s.goalState != "active" && s.goalState != "paused" {
		return "", nil
	}
	return s.goalCondition, nil
}

func (s *stubAgent) GoalStatus() GoalStatus {
	return GoalStatus{
		Active:    s.goalState == "active",
		Paused:    s.goalState == "paused",
		Checking:  s.goalChecking,
		ElapsedMs: (90 * time.Second).Milliseconds(),
	}
}

func (s *stubAgent) RunShellCommand(_ context.Context, command string, progress func(serverapi.ShellProgress)) (ShellResult, error) {
	s.shellRan = append(s.shellRan, command)
	for _, p := range s.shellProgress {
		progress(p)
	}
	if s.shellOutput != "" {
		return ShellResult{Output: s.shellOutput}, nil
	}
	return ShellResult{Output: "stub-output"}, nil
}

func (s *stubAgent) BackgroundCommands(context.Context) error {
	s.shellsMoved++
	return nil
}

func (s *stubAgent) DetachShellCommand(context.Context) (bool, error) {
	s.shellsDetached++
	return s.shellDetaches, nil
}

func (s *stubAgent) RunTurnStreaming(ctx context.Context, prompt string, pastes []serverapi.PasteRef, images ...ImageAttachment) <-chan any {
	s.turnPrompts = append(s.turnPrompts, prompt)
	s.turnImages = append(s.turnImages, images)
	s.turnPastes = append(s.turnPastes, pastes)
	s.turnCtxs = append(s.turnCtxs, ctx)
	if len(s.turnChans) > 0 {
		ch := s.turnChans[0]
		s.turnChans = s.turnChans[1:]
		return ch
	}
	ch := make(chan any)
	close(ch)
	return ch
}

func (s *stubAgent) SaveImageAttachment(seq int, data []byte, mime string) (string, error) {
	s.saveImageTries++
	err := s.saveImageErr
	if len(s.saveImageErrs) > 0 {
		err, s.saveImageErrs = s.saveImageErrs[0], s.saveImageErrs[1:]
	}
	if err != nil {
		return "", err
	}
	path := fmt.Sprintf("/tmp/stub/image-%d.png", seq)
	s.savedImages = append(s.savedImages, ImageAttachment{Path: path, Mime: mime, Data: data})
	return path, nil
}

func (s *stubAgent) DeniesRead(path string) (bool, error) {
	s.denyChecks = append(s.denyChecks, path)
	return slices.Contains(s.deniedReads, path), s.denyCheckErr
}

func (s *stubAgent) SaveTextAttachment(text string) (TextAttachment, error) {
	if s.saveTextErr != nil {
		return TextAttachment{}, s.saveTextErr
	}
	s.savedTexts = append(s.savedTexts, text)
	id := len(s.savedTexts)
	return TextAttachment{
		Id: id, Placeholder: serverapi.PastePlaceholder(id, text), Path: fmt.Sprintf("/tmp/stub/paste-%d.txt", id),
		Session: "stub", Lines: serverapi.PasteLines(text), Bytes: len(text),
	}, nil
}
func (s *stubAgent) Model() string {
	// A held session's model is the daemon's to report once it exists.
	if s.emptyModel || s.heldSession {
		return ""
	}
	if s.model != "" {
		return s.model
	}
	return "me:test/model"
}
func (s *stubAgent) ModelName(model string) string {
	if model == s.Model() && s.modelName != "" {
		return s.modelName
	}
	return model
}
func (s *stubAgent) SetModel(m string) { s.setModel = m }
func (s *stubAgent) SetModelCatalog(models []parallelworks.ModelEntry) {
	for _, model := range models {
		if model.ID == s.Model() {
			s.toolCallingMode = model.ToolCallingMode
		}
	}
}
func (s *stubAgent) ToolCallingMode() string        { return s.toolCallingMode }
func (s *stubAgent) ToolsEffectivelyDisabled() bool { return s.noTools }
func (s *stubAgent) Effort() string                 { return s.effort }
func (s *stubAgent) SetEffort(e string)             { s.effort = e }
func (s *stubAgent) SupportedEfforts() []string     { return s.supportedEfforts }
func (s *stubAgent) WorktreeDir() string            { return s.worktreeDir }
func (s *stubAgent) EffectiveEffort() (string, bool) {
	if s.effort == "" {
		return "", true
	}
	if s.effortInactive {
		return s.effort, false
	}
	if s.appliedEffort != "" {
		return s.appliedEffort, true
	}
	return s.effort, true
}
func (s *stubAgent) Allocation() string              { return "" }
func (s *stubAgent) EffectiveAllocation() string     { return "" }
func (s *stubAgent) SetAllocation(string)            {}
func (s *stubAgent) UsageStatusLine() string         { return "0 tokens" }
func (s *stubAgent) UsageTokens() (int64, int64)     { return s.inTok, s.outTok }
func (s *stubAgent) SaveModelPreference(string)      {}
func (s *stubAgent) SaveEffortPreference(e string)   { s.effort = e }
func (s *stubAgent) SaveAllocationPreference(string) {}
func (s *stubAgent) PermissionModeString() string    { return s.mode }
func (s *stubAgent) RemoteControl() bool             { return s.remoteControl }
func (s *stubAgent) SetRemoteControl(v bool)         { s.remoteControl = v }
func (s *stubAgent) RemoteControlStatus() RemoteControlStatus {
	return RemoteControlStatus{Enabled: s.remoteControl, URL: s.remoteURL, Ceiling: "accept-edits", Managed: s.remoteManaged, Tunnel: s.remoteTunnel}
}
func (s *stubAgent) SetRemoteControlNewSessions(bool) {}
func (s *stubAgent) EnableExistingRemoteControl() (serverapi.EnableExistingResult, error) {
	return serverapi.EnableExistingResult{}, nil
}
func (s *stubAgent) SetRemoteStart(bool)        {}
func (s *stubAgent) SetRemoteShell(bool)        {}
func (s *stubAgent) CycleRemoteCeiling() string { return "accept-edits" }
func (s *stubAgent) SetRemoteCeiling(string)    {}
func (s *stubAgent) CyclePermissionMode(context.Context) string {
	m, _ := permissions.ParseMode(s.mode)
	s.mode = m.Cycle(false).String()
	return s.mode
}

func (s *stubAgent) SetPermissionModeByName(_ context.Context, mode string) {
	if _, ok := permissions.ParseMode(mode); ok {
		s.mode = mode
	}
}
func (s *stubAgent) Remote() bool { return s.remote }

func (s *stubAgent) PlanCommand(args string) (PlanResult, error) {
	s.planArgs = append(s.planArgs, args)
	return s.planResult, s.planErr
}
func (s *stubAgent) NotifyIdle()                           { s.idleNotified++ }
func (s *stubAgent) RequestRecap(ctx context.Context)      { s.recapCtx = ctx }
func (s *stubAgent) AutoScrollEnabled() bool               { return !s.autoScrollDisabled }
func (s *stubAgent) SetAutoScroll(v bool)                  { s.autoScrollDisabled = !v }
func (s *stubAgent) MouseClicksEnabled() bool              { return s.mouseClicks }
func (s *stubAgent) SetMouseClicks(v bool)                 { s.mouseClicks = v }
func (s *stubAgent) RecapEnabled() bool                    { return !s.recapOff }
func (s *stubAgent) SetRecap(v bool)                       { s.recapOff = !v }
func (s *stubAgent) AutoUpdateEnabled() bool               { return !s.autoUpdateOff }
func (s *stubAgent) SetAutoUpdate(v bool)                  { s.autoUpdateOff = !v }
func (s *stubAgent) ReduceMotionEnabled() bool             { return s.reduceMotion }
func (s *stubAgent) SetReduceMotion(v bool)                { s.reduceMotion = v }
func (s *stubAgent) RewindCheckpoints() []RewindCheckpoint { return s.rewindCheckpoints }
func (s *stubAgent) ReviewDenials() []ReviewDenial         { return s.reviewDenials }
func (s *stubAgent) WorkspaceDiff(context.Context) (serverapi.WorkspaceDiff, error) {
	return s.workspaceDiff, s.workspaceDiffErr
}
func (s *stubAgent) PermissionRules() (serverapi.PermissionRules, error) {
	s.ruleReads++
	return s.permissionRules, nil
}
func (s *stubAgent) CheckDirectory(_ context.Context, path string) (serverapi.DirectoryCheck, error) {
	s.dirCheckCalls = append(s.dirCheckCalls, path)
	return s.dirChecks[path], s.dirCheckErr
}
func (s *stubAgent) ApproveReviewDenial(_ context.Context, id string) error {
	s.approvedDenial = id
	return nil
}
func (s *stubAgent) Rewind(_ context.Context, id string, mode RewindMode) (RewindResult, error) {
	s.rewindID = id
	s.rewindMode = mode
	return s.rewindResult, nil
}
func (s *stubAgent) CompactConversation(ctx context.Context, args string) (string, bool, error) {
	result, err := s.HandleSlashCommand(ctx, "compact", args)
	return result, err == nil && !s.compactRefuses, err
}

func (s *stubAgent) HandleSlashCommand(ctx context.Context, name, args string) (string, error) {
	s.slashCalls = append(s.slashCalls, name+" "+args)
	if s.slashStarted != nil {
		s.slashStarted <- struct{}{}
	}
	if s.slashWait != nil {
		select {
		case <-s.slashWait:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if result, ok := s.slashResults[name]; ok {
		return result, nil
	}
	if s.slashResult != "" {
		return s.slashResult, nil
	}
	return "ok", nil
}
func (s *stubAgent) HasSlashPrompt(name string) bool {
	_, ok := s.slashPrompts[name]
	return ok
}
func (s *stubAgent) ValidateSlashPrompt(string, string) error { return s.slashValidationErr }
func (s *stubAgent) PaletteCommands() []SlashCommandInfo      { return s.paletteCommands }
func (s *stubAgent) ResolveSkill(_ context.Context, name, args string) (string, bool) {
	if _, ok := s.slashPrompts[name]; !ok {
		return "", false
	}
	s.resolvedSkills = append(s.resolvedSkills, name+"|"+args)
	return "resolved " + name + " " + args, true
}
func (s *stubAgent) RecordCommandOutput(name, args, output string) {
	s.recordedCommands = append(s.recordedCommands, name+" "+args+" => "+output)
}
func (s *stubAgent) ResolveCustomCommand(context.Context, string, string) (string, bool) {
	return "", false
}
func (s *stubAgent) SignIn(ctx context.Context, prompt host.SignInPrompt) (string, error) {
	if s.signInEnded != nil {
		defer close(s.signInEnded)
	}
	s.reauthCount++
	for _, line := range s.signInLines {
		fmt.Fprintf(prompt, "%s\n\n", line)
	}
	if s.signInBrowser != nil {
		prompt.BrowserURL(*s.signInBrowser)
	}
	if s.signInDevice != nil {
		prompt.DeviceCode(*s.signInDevice)
	}
	if s.signInWait {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return s.signInResult, s.signInErr
}
func (s *stubAgent) ReauthenticateWithCredential(_ context.Context, credential string) (string, error) {
	s.reauthCount++
	s.reauthCred = credential
	return "stub reauth", nil
}
func (s *stubAgent) CurrentClient() *parallelworks.Client { return s.client }
func (s *stubAgent) ResumableSessions() []SessionInfo     { return s.sessions }
func (s *stubAgent) ResumeSession(_ context.Context, id string, moveHere bool) (ResumedSession, error) {
	s.resumedMoved = moveHere
	s.resumedSession = id
	if s.resumeErr == nil {
		s.heldSession = false
	}
	return ResumedSession{Workspace: s.resumeWorkspace, StartFeed: func() {}}, s.resumeErr
}
func (s *stubAgent) CanResumeSession(string) error { return s.canResumeErr }
func (s *stubAgent) HoldsSession() bool            { return s.heldSession }
func (s *stubAgent) StartSession() (bool, error) {
	if !s.heldSession || s.startErr != nil {
		return false, s.startErr
	}
	s.heldSession = false
	s.centerActions = append(s.centerActions, "start")
	return true, nil
}
func (s *stubAgent) QueueMessage(text string, _ []serverapi.PasteRef) error {
	s.handedOff = append(s.handedOff, text)
	return nil
}
func (s *stubAgent) BranchSession() (ForkResult, error) {
	s.branches++
	return s.forkResult, s.forkErr
}
func (s *stubAgent) ForkSession(prompt string, pastes []serverapi.PasteRef) (ForkResult, error) {
	s.forks = append(s.forks, prompt)
	s.forkPastes = append(s.forkPastes, pastes)
	return s.forkResult, s.forkErr
}
func (s *stubAgent) SessionLabel() string                         { return s.sessionLabel }
func (s *stubAgent) RenameSavedSession(string, string) error      { return nil }
func (s *stubAgent) SessionHistory(string) ([]HistoryItem, error) { return nil, nil }
func (s *stubAgent) AgentSessions() ([]SessionInfo, error)        { return s.sessions, nil }
func (s *stubAgent) StopSession(string) error                     { return nil }
func (s *stubAgent) ArchiveSession(id string) error {
	s.centerActions = append(s.centerActions, "archive "+id)
	return nil
}
func (s *stubAgent) RestoreSession() error {
	s.centerActions = append(s.centerActions, "restore")
	return s.restoreErr
}
func (s *stubAgent) UnarchiveSession(string) error     { return nil }
func (s *stubAgent) PinSession(string, bool) error     { return nil }
func (s *stubAgent) AgentsKeymap() map[string][]string { return s.agentsKeymap }
func (s *stubAgent) WatchSessions() (<-chan SessionsChange, func(), error) {
	return make(chan SessionsChange), func() {}, nil
}
func (s *stubAgent) AgentsGrouping() string   { return "" }
func (s *stubAgent) SetAgentsGrouping(string) {}
func (s *stubAgent) DeleteSavedSession(id, worktreeRoot string) error {
	s.centerActions = append(s.centerActions, strings.TrimSpace("delete "+id+" "+worktreeRoot))
	return nil
}
func (s *stubAgent) SessionWorktree(string) (serverapi.SessionWorktree, error) {
	return serverapi.SessionWorktree{}, nil
}
func (s *stubAgent) ForkSavedSession(string) (string, error) { return "", nil }
func (s *stubAgent) NewSession(workspace string) (SessionInfo, error) {
	s.centerActions = append(s.centerActions, "new "+workspace)
	return SessionInfo{Id: "blank", Workspace: workspace}, nil
}
func (s *stubAgent) NewBlankSession(workspace string) (SessionInfo, error) {
	s.centerActions = append(s.centerActions, "blank "+workspace)
	return SessionInfo{Id: "blank", Workspace: workspace}, nil
}
func (s *stubAgent) NewWorktreeSession(string, string) (SessionInfo, error) {
	return SessionInfo{}, nil
}
func (s *stubAgent) ConversationHistory() []HistoryItem {
	if s.convHistory != nil {
		return s.convHistory
	}
	return []HistoryItem{{Kind: "user", Text: "prior question"}}
}
func (s *stubAgent) LoadInputHistory() []InputEntry {
	var out []InputEntry
	for _, t := range s.history {
		out = append(out, InputEntry{Text: t})
	}
	return out
}
func (s *stubAgent) AppendInputHistory(e InputEntry) { s.appended = append(s.appended, e.Text) }
func (s *stubAgent) SessionId() string               { return s.sessionID }
func (s *stubAgent) SearchFiles(query string) []string {
	var out []string
	for _, f := range s.files {
		if query == "" || strings.Contains(f, query) {
			out = append(out, f)
		}
	}
	return out
}

func (s *stubAgent) HookStatus() HooksStatus                           { return s.hookStatus }
func (s *stubAgent) Shells(context.Context) ([]serverapi.Shell, error) { return s.shells, nil }
func (s *stubAgent) ShellOutput(context.Context, string) (serverapi.ShellOutput, error) {
	return s.shellTail, nil
}
func (s *stubAgent) StopShell(context.Context, string) error { return nil }
func (s *stubAgent) SkillsStatus(context.Context) (SkillsStatus, error) {
	return s.skillsStatus, s.skillsErr
}
func (s *stubAgent) MCPServers() []MCPServerInfo { return s.mcpServers }
func (s *stubAgent) ReconnectMCPServer(_ context.Context, name string) {
	s.reconnected = append(s.reconnected, name)
}
func (s *stubAgent) SetMCPServerEnabled(_ context.Context, name string, enabled bool) {
	if s.enabled == nil {
		s.enabled = map[string]bool{}
	}
	s.enabled[name] = enabled
}
func (s *stubAgent) MCPPromptCommands() []SlashCommandInfo { return s.mcpPromptCmds }
func (s *stubAgent) ResolveMCPPrompt(_ context.Context, name, args string) (string, error) {
	s.promptResolved = append(s.promptResolved, name+"|"+args)
	return s.promptText, nil
}
func (s *stubAgent) SubagentUsage() map[string]serverapi.SubagentUsage {
	return s.subagentUsage
}
func (s *stubAgent) Subagent(id string) AgentRunner { return s.subagentsByID[id] }
func (s *stubAgent) Subagents() []SubagentInfo      { return s.subagentInfos }
func (s *stubAgent) PendingSubagentWork() bool      { return s.pendingWork }
func (s *stubAgent) RunningShells() int             { return len(s.shells) }
func (s *stubAgent) RunningMonitors() int           { return 0 }
func (s *stubAgent) Username() string               { return s.username }
func (s *stubAgent) FetchUsername(context.Context)  {}

// The settings menu's own tests use stubSettings; these only feed the root's view of it.
func (s *stubAgent) AttributionEnabled() bool             { return false }
func (s *stubAgent) SetAttribution(context.Context, bool) {}
func (s *stubAgent) SubagentsDisabled() bool              { return false }
func (s *stubAgent) SetSubagentsDisabled(bool)            {}
func (s *stubAgent) SubagentConcurrency() int             { return 10 }
func (s *stubAgent) SetSubagentConcurrency(int)           {}
func (s *stubAgent) SubagentDailyLimit() int              { return 200 }
func (s *stubAgent) SetSubagentDailyLimit(int)            {}
func (s *stubAgent) SubagentDepthLimit() int              { return 1 }
func (s *stubAgent) SetSubagentDepthLimit(int)            {}
func (s *stubAgent) SubagentModel() string                { return s.subModel }
func (s *stubAgent) SetSubagentModel(m string)            { s.subModel = m }
func (s *stubAgent) SessionRetentionDays() int            { return 0 }
func (s *stubAgent) SetSessionRetentionDays(int)          {}
func (s *stubAgent) AutoCompactWindow() int64             { return 0 }
func (s *stubAgent) SetAutoCompactWindow(int64)           {}
func (s *stubAgent) StopSubagent(id string)               { s.stopped = append(s.stopped, id) }
func (s *stubAgent) StopAllSubagents()                    { s.stopAllCount++ }
func (s *stubAgent) DismissSubagent(id string) error {
	s.dismissed = append(s.dismissed, id)
	return nil
}
func (s *stubAgent) ClearSubagents(context.Context) { s.clearedCount++ }
func (s *stubAgent) DirectSubagent(_ context.Context, id, text string, _ []serverapi.PasteRef, _ []ImageAttachment) (string, bool, error) {
	s.directed = append(s.directed, id+"|"+text)
	return text, s.directDelivered, nil
}

// Steer names each message by its text, so tests take back and match it by what was typed.
func (s *stubAgent) Steer(_ context.Context, text string, _ []serverapi.PasteRef, images []ImageAttachment) (string, bool, error) {
	s.steered = append(s.steered, text)
	s.steeredImages = append(s.steeredImages, images)
	return text, s.steerDelivered, s.steerErr
}

func (s *stubAgent) WithdrawSteers(_ context.Context, noteIDs []string) ([]string, error) {
	var withdrawn []string
	for _, id := range noteIDs {
		if !slices.Contains(s.notesTaken, id) {
			withdrawn = append(withdrawn, id)
		}
	}
	s.withdrawn = append(s.withdrawn, withdrawn...)
	return withdrawn, nil
}

func (s *stubAgent) SendNow(context.Context) error {
	s.sentNow++
	return nil
}

// stubModels records what the model, allocation and effort pickers ask of ModelService.
type stubModels struct {
	model           string
	savedModel      string
	subagentModel   string
	noTools         bool
	allocation      string
	savedAllocation string
	effort          string
	supported       []string
	savedEffort     string
}

func (s *stubModels) Model() string                              { return s.model }
func (s *stubModels) SetModel(model string)                      { s.model = model }
func (s *stubModels) SaveModelPreference(model string)           { s.savedModel = model }
func (s *stubModels) SubagentModel() string                      { return s.subagentModel }
func (s *stubModels) SetSubagentModel(model string)              { s.subagentModel = model }
func (s *stubModels) ToolsEffectivelyDisabled() bool             { return s.noTools }
func (s *stubModels) Allocation() string                         { return s.allocation }
func (s *stubModels) EffectiveAllocation() string                { return s.allocation }
func (s *stubModels) SetAllocation(allocation string)            { s.allocation = allocation }
func (s *stubModels) SaveAllocationPreference(allocation string) { s.savedAllocation = allocation }
func (s *stubModels) Effort() string                             { return s.effort }
func (s *stubModels) SetEffort(effort string)                    { s.effort = effort }
func (s *stubModels) SupportedEfforts() []string                 { return s.supported }
func (s *stubModels) SaveEffortPreference(effort string)         { s.effort, s.savedEffort = effort, effort }

// stubSettings records what the settings menu asks of SettingsService.
type stubSettings struct {
	stubModels
	mode           string
	attribution    bool
	autoScrollOff  bool
	reduceMotion   bool
	mouseClicks    bool
	recapOff       bool
	autoUpdateOff  bool
	subDisabled    bool
	subConcurrency int
	subDailyLimit  int
	subDepth       int
	retentionDays  int
	autoCompactWin int64
	remote         RemoteControlStatus
	enableExisting func() (serverapi.EnableExistingResult, error)
	ceilingCycles  int
}

func (s *stubSettings) HandleSlashCommand(context.Context, string, string) (string, error) {
	return "", nil
}
func (s *stubSettings) PermissionModeString() string { return s.mode }
func (s *stubSettings) CyclePermissionMode(context.Context) string {
	m, _ := permissions.ParseMode(s.mode)
	s.mode = m.Cycle(false).String()
	return s.mode
}
func (s *stubSettings) AttributionEnabled() bool                 { return s.attribution }
func (s *stubSettings) SetAttribution(_ context.Context, v bool) { s.attribution = v }
func (s *stubSettings) AutoScrollEnabled() bool                  { return !s.autoScrollOff }
func (s *stubSettings) SetAutoScroll(v bool)                     { s.autoScrollOff = !v }
func (s *stubSettings) ReduceMotionEnabled() bool                { return s.reduceMotion }
func (s *stubSettings) SetReduceMotion(v bool)                   { s.reduceMotion = v }
func (s *stubSettings) MouseClicksEnabled() bool                 { return s.mouseClicks }
func (s *stubSettings) SetMouseClicks(v bool)                    { s.mouseClicks = v }
func (s *stubSettings) RecapEnabled() bool                       { return !s.recapOff }
func (s *stubSettings) SetRecap(v bool)                          { s.recapOff = !v }
func (s *stubSettings) AutoUpdateEnabled() bool                  { return !s.autoUpdateOff }
func (s *stubSettings) SetAutoUpdate(v bool)                     { s.autoUpdateOff = !v }
func (s *stubSettings) SubagentsDisabled() bool                  { return s.subDisabled }
func (s *stubSettings) SetSubagentsDisabled(v bool)              { s.subDisabled = v }
func (s *stubSettings) SubagentConcurrency() int                 { return s.subConcurrency }
func (s *stubSettings) SetSubagentConcurrency(n int)             { s.subConcurrency = n }
func (s *stubSettings) SubagentDailyLimit() int                  { return s.subDailyLimit }
func (s *stubSettings) SetSubagentDailyLimit(n int)              { s.subDailyLimit = n }
func (s *stubSettings) SubagentDepthLimit() int                  { return s.subDepth }
func (s *stubSettings) SetSubagentDepthLimit(n int)              { s.subDepth = n }
func (s *stubSettings) SessionRetentionDays() int                { return s.retentionDays }
func (s *stubSettings) SetSessionRetentionDays(n int)            { s.retentionDays = n }
func (s *stubSettings) AutoCompactWindow() int64                 { return s.autoCompactWin }
func (s *stubSettings) SetAutoCompactWindow(n int64)             { s.autoCompactWin = n }
func (s *stubSettings) RemoteControlStatus() RemoteControlStatus { return s.remote }
func (s *stubSettings) SetRemoteControlNewSessions(v bool)       { s.remote.NewSessions = v }
func (s *stubSettings) EnableExistingRemoteControl() (serverapi.EnableExistingResult, error) {
	return s.enableExisting()
}
func (s *stubSettings) SetRemoteStart(v bool) { s.remote.RemoteStart = v }
func (s *stubSettings) SetRemoteShell(v bool) { s.remote.RemoteShell = v }
func (s *stubSettings) CycleRemoteCeiling() string {
	s.ceilingCycles++
	return s.remote.Ceiling
}
func (s *stubSettings) SetRemoteCeiling(mode string) { s.remote.Ceiling = mode }
