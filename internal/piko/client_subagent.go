package piko

import (
	"context"
	"errors"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// childRunner drives one live subagent through the subagent routes. The TUI's
// switcher only ever streams, prompts, and asks a child for cheap metadata;
// everything session-wide delegates to the root runner.
type childRunner struct {
	root  *ClientRunner
	subId string
}

var _ tui.AgentRunner = (*childRunner)(nil)

func (c *childRunner) RunTurnStreaming(ctx context.Context, prompt string, pastes []serverapi.PasteRef, images ...tui.ImageAttachment) <-chan any {
	r := c.root
	ch := make(chan any, 256)
	r.mu.Lock()
	pump := r.pump
	r.mu.Unlock()
	pump.beginSubmit()
	session := r.currentSession()
	resp, err := r.conn.subagentMessage(ctx, session, c.subId, serverapi.MessageRequest{Text: prompt, Pastes: r.wirePastes(pastes), Images: imageRefs(images)})
	if err != nil {
		pump.abortSubmit()
		ch <- wireEvent{serverapi.StreamEvent{Type: "error", Content: err.Error(), Id: c.subId}}
		close(ch)
		return ch
	}
	pump.bindTurn(resp.TurnId, c.subId, ch)
	go r.relayInterrupt(ctx, session, c.subId, "", false)
	return ch
}

func (c *childRunner) RewindCheckpoints() []serverapi.RewindCheckpoint { return nil }
func (c *childRunner) Rewind(context.Context, string, serverapi.RewindMode) (serverapi.RewindResponse, error) {
	return serverapi.RewindResponse{}, errors.New("rewind is only available from the main session")
}

func (c *childRunner) ReviewDenials() []serverapi.ReviewDenial { return nil }
func (c *childRunner) ApproveReviewDenial(context.Context, string) error {
	return errors.New("/approve is only available from the main session")
}

// WorkspaceDiff is the root's, as only the main session keeps checkpoints.
func (c *childRunner) WorkspaceDiff(ctx context.Context) (serverapi.WorkspaceDiff, error) {
	return c.root.WorkspaceDiff(ctx)
}

// PermissionRules are the root's, which a child's /permissions edits.
func (c *childRunner) PermissionRules() (serverapi.PermissionRules, error) {
	return c.root.PermissionRules()
}

func (c *childRunner) DeniesRead(path string) (bool, error) { return c.root.deniesRead(path, c.subId) }

// CheckDirectory is the root's, whose session /add-dir opens a directory to.
func (c *childRunner) CheckDirectory(ctx context.Context, path string) (serverapi.DirectoryCheck, error) {
	return c.root.CheckDirectory(ctx, path)
}

func (c *childRunner) ConversationHistory() []serverapi.HistoryItem {
	items, err := c.root.conn.subagentHistory(c.root.ctx, c.root.currentSession(), c.subId)
	if err != nil {
		return nil
	}
	return items
}

func (c *childRunner) HandleSlashCommand(ctx context.Context, name, args string) (string, error) {
	out, err := c.SlashCommandAnswer(ctx, name, args)
	return out.Text(), err
}

func (c *childRunner) SlashCommandAnswer(ctx context.Context, name, args string) (serverapi.CommandResponse, error) {
	return c.root.conn.subagentCommand(ctx, c.root.currentSession(), c.subId, name, args)
}

func (c *childRunner) Model() string {
	for _, sub := range c.root.cachedSubagents() {
		if sub.ID == c.subId {
			return sub.Model
		}
	}
	return c.root.Model()
}

func (c *childRunner) UsageTokens() (int64, int64) {
	own := c.root.SubagentUsage()[c.subId]
	return own.InputTokens, own.OutputTokens
}

// The child shares the session's control surface; mutating it from a child
// window is not a TUI affordance, so setters fall through to the root.

func (c *childRunner) SaveImageAttachment(seq int, data []byte, mime string) (string, error) {
	return c.root.SaveImageAttachment(seq, data, mime)
}
func (c *childRunner) SaveTextAttachment(text string) (tui.TextAttachment, error) {
	return c.root.SaveTextAttachment(text)
}
func (c *childRunner) ModelName(model string) string { return c.root.ModelName(model) }
func (c *childRunner) SetModel(model string)         { c.root.SetModel(model) }
func (c *childRunner) SetModelCatalog(models []parallelworks.ModelEntry) {
	c.root.SetModelCatalog(models)
}
func (c *childRunner) ToolCallingMode() string            { return c.root.ToolCallingMode() }
func (c *childRunner) ToolsEffectivelyDisabled() bool     { return c.root.ToolsEffectivelyDisabled() }
func (c *childRunner) Effort() string                     { return c.root.Effort() }
func (c *childRunner) SetEffort(effort string)            { c.root.SetEffort(effort) }
func (c *childRunner) SupportedEfforts() []string         { return c.root.SupportedEfforts() }
func (c *childRunner) EffectiveEffort() (string, bool)    { return c.root.EffectiveEffort() }
func (c *childRunner) WorktreeDir() string                { return c.root.WorktreeDir() }
func (c *childRunner) Allocation() string                 { return c.root.Allocation() }
func (c *childRunner) EffectiveAllocation() string        { return c.root.EffectiveAllocation() }
func (c *childRunner) SetAllocation(allocation string)    { c.root.SetAllocation(allocation) }
func (c *childRunner) UsageStatusLine() string            { return c.root.UsageStatusLine() }
func (c *childRunner) SaveModelPreference(model string)   { c.root.SaveModelPreference(model) }
func (c *childRunner) SaveEffortPreference(effort string) { c.root.SaveEffortPreference(effort) }
func (c *childRunner) SaveAllocationPreference(allocation string) {
	c.root.SaveAllocationPreference(allocation)
}
func (c *childRunner) PermissionModeString() string  { return c.root.PermissionModeString() }
func (c *childRunner) RemoteControl() bool           { return c.root.RemoteControl() }
func (c *childRunner) SetRemoteControl(enabled bool) { c.root.SetRemoteControl(enabled) }
func (c *childRunner) RemoteControlStatus() tui.RemoteControlStatus {
	return c.root.RemoteControlStatus()
}
func (c *childRunner) EnableExistingRemoteControl() (serverapi.EnableExistingResult, error) {
	return c.root.EnableExistingRemoteControl()
}
func (c *childRunner) SetRemoteControlNewSessions(enabled bool) {
	c.root.SetRemoteControlNewSessions(enabled)
}
func (c *childRunner) SetRemoteStart(enabled bool)  { c.root.SetRemoteStart(enabled) }
func (c *childRunner) SetRemoteShell(enabled bool)  { c.root.SetRemoteShell(enabled) }
func (c *childRunner) CycleRemoteCeiling() string   { return c.root.CycleRemoteCeiling() }
func (c *childRunner) SetRemoteCeiling(mode string) { c.root.SetRemoteCeiling(mode) }
func (c *childRunner) CyclePermissionMode(ctx context.Context) string {
	return c.root.CyclePermissionMode(ctx)
}
func (c *childRunner) SetPermissionModeByName(ctx context.Context, mode string) {
	c.root.SetPermissionModeByName(ctx, mode)
}
func (c *childRunner) PlanCommand(args string) (tui.PlanResult, error) {
	return c.root.PlanCommand(args)
}

func (c *childRunner) Remote() bool             { return c.root.Remote() }
func (c *childRunner) NotifyIdle()              { c.root.NotifyIdle() }
func (c *childRunner) AttributionEnabled() bool { return c.root.AttributionEnabled() }
func (c *childRunner) SetAttribution(ctx context.Context, enabled bool) {
	c.root.SetAttribution(ctx, enabled)
}

func (c *childRunner) RequestRecap(ctx context.Context) { c.root.RequestRecap(ctx) }
func (c *childRunner) RecapEnabled() bool               { return c.root.RecapEnabled() }
func (c *childRunner) SetRecap(enabled bool)            { c.root.SetRecap(enabled) }
func (c *childRunner) AutoUpdateEnabled() bool          { return c.root.AutoUpdateEnabled() }
func (c *childRunner) SetAutoUpdate(enabled bool)       { c.root.SetAutoUpdate(enabled) }

func (c *childRunner) AutoScrollEnabled() bool      { return c.root.AutoScrollEnabled() }
func (c *childRunner) SetAutoScroll(enabled bool)   { c.root.SetAutoScroll(enabled) }
func (c *childRunner) ReduceMotionEnabled() bool    { return c.root.ReduceMotionEnabled() }
func (c *childRunner) SetReduceMotion(enabled bool) { c.root.SetReduceMotion(enabled) }
func (c *childRunner) MouseClicksEnabled() bool     { return c.root.MouseClicksEnabled() }
func (c *childRunner) SetMouseClicks(enabled bool)  { c.root.SetMouseClicks(enabled) }
func (c *childRunner) RunShellCommand(ctx context.Context, command string, progress func(serverapi.ShellProgress)) (tui.ShellResult, error) {
	return c.root.RunShellCommand(ctx, command, progress)
}
func (c *childRunner) BackgroundCommands(ctx context.Context) error {
	return c.root.BackgroundCommands(ctx)
}

func (c *childRunner) DetachShellCommand(ctx context.Context) (bool, error) {
	return c.root.DetachShellCommand(ctx)
}
func (c *childRunner) CompactConversation(ctx context.Context, args string) (string, bool, error) {
	return c.root.CompactConversation(ctx, args)
}
func (c *childRunner) HasSlashPrompt(name string) bool { return c.root.HasSlashPrompt(name) }
func (c *childRunner) ValidateSlashPrompt(name, args string) error {
	return c.root.ValidateSlashPrompt(name, args)
}
func (c *childRunner) GoalCommand(args string) (string, error)   { return c.root.GoalCommand(args) }
func (c *childRunner) GoalStatus() serverapi.GoalStatus          { return c.root.GoalStatus() }
func (c *childRunner) GoalCondition() (string, error)            { return c.root.GoalCondition() }
func (c *childRunner) PaletteCommands() []serverapi.SlashCommand { return c.root.PaletteCommands() }
func (c *childRunner) ResolveSkill(ctx context.Context, name, args string) (string, bool) {
	return c.root.ResolveSkill(ctx, name, args)
}
func (c *childRunner) RecordCommandOutput(name, args, output string) {
	c.root.RecordCommandOutput(name, args, output)
}
func (c *childRunner) ResolveCustomCommand(ctx context.Context, name, args string) (string, bool) {
	return c.root.ResolveCustomCommand(ctx, name, args)
}
func (c *childRunner) SignIn(ctx context.Context, prompt host.SignInPrompt) (string, error) {
	return c.root.SignIn(ctx, prompt)
}
func (c *childRunner) ReauthenticateWithCredential(ctx context.Context, credential string) (string, error) {
	return c.root.ReauthenticateWithCredential(ctx, credential)
}
func (c *childRunner) CurrentClient() *parallelworks.Client { return c.root.CurrentClient() }
func (c *childRunner) ResumableSessions() []tui.SessionInfo { return c.root.ResumableSessions() }
func (c *childRunner) HoldsSession() bool                   { return c.root.HoldsSession() }
func (c *childRunner) StartSession() (bool, error)          { return c.root.StartSession() }
func (c *childRunner) ResumeSession(ctx context.Context, id string, moveHere bool) (tui.ResumedSession, error) {
	return c.root.ResumeSession(ctx, id, moveHere)
}
func (c *childRunner) CanResumeSession(id string) error { return c.root.CanResumeSession(id) }
func (c *childRunner) QueueMessage(text string, pastes []serverapi.PasteRef) error {
	return c.root.QueueMessage(text, pastes)
}
func (c *childRunner) SessionLabel() string { return c.root.SessionLabel() }
func (c *childRunner) ForkSession(prompt string, pastes []serverapi.PasteRef) (tui.ForkResult, error) {
	return c.root.ForkSession(prompt, pastes)
}
func (c *childRunner) BranchSession() (tui.ForkResult, error) { return c.root.BranchSession() }
func (c *childRunner) RenameSavedSession(id, name string) error {
	return c.root.RenameSavedSession(id, name)
}
func (c *childRunner) SessionHistory(id string) ([]serverapi.HistoryItem, error) {
	return c.root.SessionHistory(id)
}
func (c *childRunner) AgentSessions() ([]tui.SessionInfo, error) { return c.root.AgentSessions() }
func (c *childRunner) StopSession(id string) error               { return c.root.StopSession(id) }
func (c *childRunner) ArchiveSession(id string) error            { return c.root.ArchiveSession(id) }
func (c *childRunner) UnarchiveSession(id string) error          { return c.root.UnarchiveSession(id) }
func (c *childRunner) RestoreSession() error                     { return c.root.RestoreSession() }
func (c *childRunner) PinSession(id string, pinned bool) error {
	return c.root.PinSession(id, pinned)
}
func (c *childRunner) DeleteSavedSession(id, worktreeRoot string) error {
	return c.root.DeleteSavedSession(id, worktreeRoot)
}
func (c *childRunner) SessionWorktree(id string) (serverapi.SessionWorktree, error) {
	return c.root.SessionWorktree(id)
}
func (c *childRunner) ForkSavedSession(id string) (string, error) {
	return c.root.ForkSavedSession(id)
}
func (c *childRunner) NewSession(workspace string) (tui.SessionInfo, error) {
	return c.root.NewSession(workspace)
}
func (c *childRunner) NewBlankSession(workspace string) (tui.SessionInfo, error) {
	return c.root.NewBlankSession(workspace)
}
func (c *childRunner) NewWorktreeSession(workspace, name string) (tui.SessionInfo, error) {
	return c.root.NewWorktreeSession(workspace, name)
}
func (c *childRunner) WatchSessions() (<-chan tui.SessionsChange, func(), error) {
	return c.root.WatchSessions()
}
func (c *childRunner) AgentsKeymap() map[string][]string   { return c.root.AgentsKeymap() }
func (c *childRunner) AgentsGrouping() string              { return c.root.AgentsGrouping() }
func (c *childRunner) SetAgentsGrouping(grouping string)   { c.root.SetAgentsGrouping(grouping) }
func (c *childRunner) SearchFiles(query string) []string   { return c.root.SearchFiles(query) }
func (c *childRunner) LoadInputHistory() []tui.InputEntry  { return c.root.LoadInputHistory() }
func (c *childRunner) AppendInputHistory(e tui.InputEntry) { c.root.AppendInputHistory(e) }
func (c *childRunner) SessionId() string                   { return c.root.SessionId() }
func (c *childRunner) HookStatus() serverapi.HooksStatus   { return c.root.HookStatus() }

// A child's commands move into the main session's background shells, so its window manages those.
func (c *childRunner) Shells(ctx context.Context) ([]serverapi.Shell, error) {
	return c.root.Shells(ctx)
}
func (c *childRunner) ShellOutput(ctx context.Context, id string) (serverapi.ShellOutput, error) {
	return c.root.ShellOutput(ctx, id)
}
func (c *childRunner) StopShell(ctx context.Context, id string) error {
	return c.root.StopShell(ctx, id)
}
func (c *childRunner) MCPServers() []serverapi.MCPServer { return c.root.MCPServers() }
func (c *childRunner) ReconnectMCPServer(ctx context.Context, name string) {
	c.root.ReconnectMCPServer(ctx, name)
}
func (c *childRunner) SetMCPServerEnabled(ctx context.Context, name string, enabled bool) {
	c.root.SetMCPServerEnabled(ctx, name, enabled)
}
func (c *childRunner) SkillsStatus(ctx context.Context) (serverapi.SkillsStatus, error) {
	return c.root.SkillsStatus(ctx)
}
func (c *childRunner) MCPPromptCommands() []serverapi.SlashCommand { return c.root.MCPPromptCommands() }
func (c *childRunner) ResolveMCPPrompt(ctx context.Context, name, args string) (string, error) {
	return c.root.ResolveMCPPrompt(ctx, name, args)
}
func (c *childRunner) Subagent(id string) tui.AgentRunner { return c.root.Subagent(id) }
func (c *childRunner) Subagents() []serverapi.Subagent    { return c.root.Subagents() }
func (c *childRunner) PendingSubagentWork() bool          { return c.root.PendingSubagentWork() }
func (c *childRunner) RunningShells() int                 { return c.root.RunningShells() }
func (c *childRunner) RunningMonitors() int               { return c.root.RunningMonitors() }
func (c *childRunner) Username() string                   { return c.root.Username() }
func (c *childRunner) FetchUsername(ctx context.Context)  { c.root.FetchUsername(ctx) }
func (c *childRunner) SubagentUsage() map[string]serverapi.SubagentUsage {
	return c.root.SubagentUsage()
}
func (c *childRunner) SubagentsDisabled() bool            { return c.root.SubagentsDisabled() }
func (c *childRunner) SetSubagentsDisabled(disabled bool) { c.root.SetSubagentsDisabled(disabled) }
func (c *childRunner) SubagentConcurrency() int           { return c.root.SubagentConcurrency() }
func (c *childRunner) SetSubagentConcurrency(n int)       { c.root.SetSubagentConcurrency(n) }
func (c *childRunner) SubagentDailyLimit() int            { return c.root.SubagentDailyLimit() }
func (c *childRunner) SetSubagentDailyLimit(n int)        { c.root.SetSubagentDailyLimit(n) }
func (c *childRunner) SubagentDepthLimit() int            { return c.root.SubagentDepthLimit() }
func (c *childRunner) SetSubagentDepthLimit(n int)        { c.root.SetSubagentDepthLimit(n) }
func (c *childRunner) SubagentModel() string              { return c.root.SubagentModel() }
func (c *childRunner) SetSubagentModel(model string)      { c.root.SetSubagentModel(model) }
func (c *childRunner) SessionRetentionDays() int          { return c.root.SessionRetentionDays() }
func (c *childRunner) SetSessionRetentionDays(n int)      { c.root.SetSessionRetentionDays(n) }
func (c *childRunner) AutoCompactWindow() int64           { return c.root.AutoCompactWindow() }
func (c *childRunner) SetAutoCompactWindow(n int64)       { c.root.SetAutoCompactWindow(n) }
func (c *childRunner) DirectSubagent(ctx context.Context, id, text string, pastes []serverapi.PasteRef, images []tui.ImageAttachment) (string, bool, error) {
	return c.root.DirectSubagent(ctx, id, text, pastes, images)
}

func (c *childRunner) Steer(ctx context.Context, text string, pastes []serverapi.PasteRef, images []tui.ImageAttachment) (string, bool, error) {
	return c.root.DirectSubagent(ctx, c.subId, text, pastes, images)
}

func (c *childRunner) WithdrawSteers(ctx context.Context, noteIDs []string) ([]string, error) {
	return c.root.WithdrawSubagentDirections(ctx, c.subId, noteIDs)
}

func (c *childRunner) SendNow(ctx context.Context) error {
	return c.root.SubagentSendNow(ctx, c.subId)
}

func (c *childRunner) StopSubagent(id string)             { c.root.StopSubagent(id) }
func (c *childRunner) StopAllSubagents()                  { c.root.StopAllSubagents() }
func (c *childRunner) DismissSubagent(id string) error    { return c.root.DismissSubagent(id) }
func (c *childRunner) ClearSubagents(ctx context.Context) { c.root.ClearSubagents(ctx) }
