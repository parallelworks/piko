package piko

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/inputhistory"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// ClientRunner drives a daemon-hosted session as the TUI's AgentRunner: the
// daemon owns the agent, the transcript, and the turn lifecycle; this runner
// renders and steers over HTTP+WS. Control-surface getters answer from a state
// cache the event feed keeps fresh, so per-frame reads cost no request.
type ClientRunner struct {
	ctx  context.Context
	conn *daemonConn
	// remote marks a `pw piko attach` connection: the workspace, shell, and plan
	// files live on the daemon's host, not this machine.
	remote    bool
	workspace string
	// startDaemon starts the daemon this window dials when it is gone; nil where this machine can't, as under attach.
	startDaemon func(context.Context) error
	// daemonStopped reports the daemon gone for good, not just closing its socket ahead of its teardown; nil where startDaemon is.
	daemonStopped func(context.Context) bool
	// bypassCycle puts bypass-permissions in the shift+tab cycle.
	bypassCycle bool
	// bypassLaunch is piko started with --dangerously-skip-permissions, which keeps bypass in every session's cycle.
	bypassLaunch bool
	// modes caches the permission modes the daemon accepts, read on first use.
	modesMu sync.Mutex
	modes   []string

	sdkMu sync.Mutex
	sdk   *parallelworks.Client

	mu            sync.Mutex
	sessionId     string
	resumeBackend string
	// sessionWorkspace is where the session runs, which a resume can move away from workspace.
	sessionWorkspace string
	state            serverapi.SessionState
	// goalAt is when state's goal elapsed was measured here, so the marker can
	// tick a goal's clock between the state events that refresh it.
	goalAt    time.Time
	palette   *serverapi.Palette
	history   []serverapi.HistoryItem
	subagents []serverapi.Subagent
	pump      *eventPump
	username  string
	// pendingCreate defers the session until a model exists (the TUI's launch
	// picker chooses one) or the window leaves the agents list or resume picker
	// it opened on: control-surface reads answer from it, and choosing a model,
	// StartSession or sending the first prompt creates and attaches the session.
	pendingCreate *serverapi.CreateSessionRequest
	// startOnEntry marks a pending create that has its model and waits only for the window to leave the picker it opened on.
	startOnEntry bool
	// started is the session this launch created, which an exit that never used it deletes.
	started string
	// picked is what was picked before the session existed, which the session announces once it does.
	picked serverapi.SessionSettingsPatch
	// createMu serializes the deferred create so two triggers cannot mint two
	// sessions.
	createMu sync.Mutex

	// ui carries out-of-band TUI messages (approvals, subagent events, foreign
	// turns); command.go drains it onto prog.Send. Buffered like the in-process
	// forwarder; a full pipe drops rather than blocks.
	ui chan any

	// clientId names this window on the wire so its own draft echoes are
	// suppressed; draft* debounce composer mirroring to one POST per pause.
	clientId   string
	draftMu    sync.Mutex
	draft      tui.InputEntry
	draftSent  string
	draftTimer *time.Timer
}

// draftDebounce coalesces composer keystrokes into draft POSTs; short enough
// to read as live, long enough that a burst of typing is one request.
const draftDebounce = 150 * time.Millisecond

// SetDraft mirrors this window's composer to the session's other watchers,
// debounced; empty text clears the mirror (submit does this naturally when
// the composer resets).
func (r *ClientRunner) SetDraft(draft tui.InputEntry) {
	r.draftMu.Lock()
	defer r.draftMu.Unlock()
	r.draft = draft
	if r.draftTimer != nil {
		return
	}
	r.draftTimer = time.AfterFunc(draftDebounce, r.flushDraft)
}

func (r *ClientRunner) flushDraft() {
	r.draftMu.Lock()
	draft := r.draft
	r.draftTimer = nil
	unchanged := draft.Text == r.draftSent
	if !unchanged {
		r.draftSent = draft.Text
	}
	r.draftMu.Unlock()
	if unchanged || r.ctx.Err() != nil {
		return
	}
	req := serverapi.DraftRequest{Text: draft.Text, Client: r.clientId}
	if r.pasteSessions() {
		req.Pastes = draft.Pastes
	}
	_ = r.conn.putDraft(r.ctx, r.currentSession(), req)
}

var _ tui.AgentRunner = (*ClientRunner)(nil)

// NewClientRunner connects a runner to one session, attaching it (making it
// live) and starting the event pump from the detail read's cursor.
func NewClientRunner(ctx context.Context, dial DaemonDialer, sdk *parallelworks.Client, sessionId, workspace string, remote bool) (*ClientRunner, *serverapi.SessionDetail, error) {
	r := &ClientRunner{
		ctx:       ctx,
		conn:      newDaemonConn(dial).reportTerminal(remote),
		remote:    remote,
		workspace: workspace,
		sdk:       sdk,
		sessionId: sessionId,
		ui:        make(chan any, 8192),
		clientId:  "win-" + textutil.RandomHex(6),
	}
	detail, start, err := r.attach(sessionId, false)
	if err != nil {
		return nil, nil, err
	}
	start()
	return r, detail, nil
}

// NewDeferredClientRunner is NewClientRunner for a launch that has no model
// yet, or that opens on the agents list or the resume picker: no session exists
// until the TUI's picker chooses a model, the window leaves that list or picker
// for a new conversation, or the first prompt is sent, so quitting an untouched
// TUI creates nothing at all.
func NewDeferredClientRunner(ctx context.Context, dial DaemonDialer, sdk *parallelworks.Client, create serverapi.CreateSessionRequest, workspace string, remote bool) *ClientRunner {
	r := &ClientRunner{
		ctx:              ctx,
		conn:             newDaemonConn(dial).reportTerminal(remote),
		remote:           remote,
		workspace:        workspace,
		sessionWorkspace: workspace,
		sdk:              sdk,
		ui:               make(chan any, 8192),
		pendingCreate:    &create,
		clientId:         "win-" + textutil.RandomHex(6),
	}
	policy, err := r.conn.remotePolicy(ctx)
	if err != nil {
		policy = &serverapi.RemotePolicy{MaxPermissionMode: permissions.DefaultRemoteCeiling.String()}
		r.sendUI(tui.AmbientNoticeMsg{Text: err.Error(), Warn: true})
	}
	remoteControl := policy.NewSessions
	if create.RemoteControl != nil {
		remoteControl = *create.RemoteControl
	}
	// The status line renders from this before the session exists.
	r.state = serverapi.SessionState{
		RemoteControl:  remoteControl,
		RemotePolicy:   *policy,
		Model:          create.Model,
		Effort:         create.Effort,
		Allocation:     create.Allocation,
		PermissionMode: cmp.Or(create.PermissionMode, config.Load(workspace).PermissionMode, permissions.ModeAcceptEdits.String()),
	}
	return r
}

// ensureSession creates and attaches the deferred session; a no-op once one
// exists.
func (r *ClientRunner) ensureSession() error {
	r.createMu.Lock()
	defer r.createMu.Unlock()
	r.mu.Lock()
	pending := r.pendingCreate
	r.mu.Unlock()
	if pending == nil {
		return nil
	}
	detail, err := r.conn.createSession(r.ctx, *pending)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.pendingCreate = nil
	r.started = detail.Id
	picked := r.picked
	r.mu.Unlock()
	_, start, err := r.attach(detail.Id, false)
	if err != nil {
		// Still in no session, so the next trigger has to be able to create one.
		r.mu.Lock()
		if r.sessionId == "" {
			r.pendingCreate = pending
		}
		r.mu.Unlock()
		return err
	}
	start()
	// The palette held only the built-ins until the session loaded skills and custom commands.
	r.sendUI(tui.CommandsChangedMsg{})
	// Said once this window's pump runs, so it draws them live.
	if picked != (serverapi.SessionSettingsPatch{}) {
		picked.Announce = true
		r.patch(picked)
	}
	return nil
}

// HoldsSession reports that a launch into the agents list or the resume picker still holds its session back.
func (r *ClientRunner) HoldsSession() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pendingCreate != nil && r.startOnEntry
}

// StartSession creates the session a launch held back, reporting whether it
// did: the window is in no session until it leaves the picker it opened on.
func (r *ClientRunner) StartSession() (bool, error) {
	if !r.HoldsSession() {
		return false, nil
	}
	if err := r.withDaemon(r.ctx, r.ensureSession); err != nil {
		return false, err
	}
	return true, nil
}

func (r *ClientRunner) startedSession() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started
}

// deferredPatch applies a settings change to the pending create request,
// reporting whether one was pending.
func (r *ClientRunner) deferredPatch(p serverapi.SessionSettingsPatch) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pendingCreate == nil {
		return false
	}
	if p.Model != nil {
		if *p.Model != r.pendingCreate.Model {
			r.picked.Model = p.Model
		}
		r.pendingCreate.Model = *p.Model
		r.pendingCreate.Backend = backends.ForModel(*p.Model).Name()
		r.state.Model = *p.Model
	}
	if p.Effort != nil {
		r.pendingCreate.Effort = *p.Effort
		r.state.Effort = *p.Effort
	}
	if p.Allocation != nil {
		if *p.Allocation != r.pendingCreate.Allocation {
			r.picked.Allocation = p.Allocation
		}
		r.pendingCreate.Allocation = *p.Allocation
		r.state.Allocation = *p.Allocation
	}
	if p.PermissionMode != nil {
		r.pendingCreate.PermissionMode = *p.PermissionMode
		r.state.PermissionMode = *p.PermissionMode
	}
	if p.RemoteControl != nil {
		r.pendingCreate.RemoteControl = p.RemoteControl
		r.state.RemoteControl = *p.RemoteControl
	}
	return true
}

// attach makes the session live and installs its pump, which the returned start opens; move runs it in this window's workspace.
func (r *ClientRunner) attach(id string, move bool) (*serverapi.SessionDetail, func(), error) {
	detail, err := r.conn.attach(r.ctx, id, r.workspace, move)
	if err != nil {
		return nil, nil, err
	}
	state, err := r.conn.sessionState(r.ctx, detail.Id)
	if err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	old := r.pump
	// A session that was in bypass keeps it within reach, however it was reopened; the next one doesn't inherit it.
	// The launch's own session, created at its first prompt, is not the next one; one opened while it still waits is.
	if (r.sessionId != "" && r.sessionId != detail.Id) || r.pendingCreate != nil {
		r.bypassCycle = r.bypassLaunch
	}
	r.bypassCycle = r.bypassCycle || state.PermissionMode == permissions.ModeBypass.String()
	r.sessionId = detail.Id
	r.sessionWorkspace = detail.Workspace
	// A session resumed before a model was chosen replaces the one still waiting to be created.
	r.pendingCreate = nil
	r.picked = serverapi.SessionSettingsPatch{}
	r.state = *state
	r.history = detail.History
	r.palette = nil
	r.subagents = nil
	r.mu.Unlock()
	if old != nil {
		old.stop()
	}
	// Installs the tool headers the pump below will render tool calls against.
	r.cachedPalette()
	pump := newEventPump(r, detail.Id, detail.LastSeq)
	r.mu.Lock()
	r.pump = pump
	r.mu.Unlock()
	return detail, func() { pump.start(detail) }, nil
}

// UIEvents is the out-of-band message feed for the bubbletea forwarder.
func (r *ClientRunner) UIEvents() <-chan any { return r.ui }

func (r *ClientRunner) sendUI(msg any) {
	select {
	case r.ui <- msg:
	default:
	}
}

func (r *ClientRunner) currentSession() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessionId
}

func (r *ClientRunner) currentWorkspace() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessionWorkspace
}

// SessionId is the session this runner currently drives; /clear moves it.
func (r *ClientRunner) SessionId() string { return r.currentSession() }

// Remote reports whether the daemon runs on another machine (attach), so what
// lives on its filesystem is not reachable from here.
func (r *ClientRunner) Remote() bool { return r.remote }

func (r *ClientRunner) setState(state serverapi.SessionState) {
	r.mu.Lock()
	r.state = state
	r.goalAt = time.Now()
	r.mu.Unlock()
}

func (r *ClientRunner) snapshotState() serverapi.SessionState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// adoptCleared re-targets a clear of from to its fresh id and drops every cache the clear made stale, unless the window has since left from.
func (r *ClientRunner) adoptCleared(from, newId string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessionId != from {
		return false
	}
	r.sessionId = newId
	r.history, r.palette, r.subagents = nil, nil, nil
	return true
}

func (r *ClientRunner) invalidateHistory() {
	r.mu.Lock()
	r.history = nil
	r.mu.Unlock()
}

func (r *ClientRunner) invalidatePalette() {
	r.mu.Lock()
	r.palette = nil
	r.mu.Unlock()
}

// installToolHeaders adopts the daemon's tool naming. An empty table means the
// daemon sent none, which must not wipe a good one.
func installToolHeaders(hs map[string]serverapi.ToolHeader) {
	if len(hs) == 0 {
		return
	}
	tui.SetToolHeaders(hs)
}

// deferred reports the session is still to be created, so nothing it loads exists yet.
func (r *ClientRunner) deferred() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pendingCreate != nil
}

// cachedPalette fetches the palette once and serves it until an mcp_status or
// skills change invalidates it.
func (r *ClientRunner) cachedPalette() *serverapi.Palette {
	r.mu.Lock()
	p := r.palette
	r.mu.Unlock()
	if r.deferred() {
		// Skills, custom commands and MCP prompts load with the session; the built-ins need none.
		return &serverapi.Palette{Commands: slashCommandInfos(nil, nil)}
	}
	if p != nil {
		return p
	}
	fetched, err := r.conn.palette(r.ctx, r.currentSession())
	if err != nil {
		return &serverapi.Palette{}
	}
	installToolHeaders(fetched.ToolHeaders)
	r.mu.Lock()
	r.palette = fetched
	r.mu.Unlock()
	return fetched
}

// --- Turn driving ---

func (r *ClientRunner) RunTurnStreaming(ctx context.Context, prompt string, pastes []serverapi.PasteRef, images ...tui.ImageAttachment) <-chan any {
	ch := make(chan any, 256)
	if err := r.withDaemon(ctx, r.ensureSession); err != nil {
		ch <- wireEvent{serverapi.StreamEvent{Type: "error", Content: err.Error()}}
		close(ch)
		return ch
	}
	r.mu.Lock()
	pump := r.pump
	r.mu.Unlock()
	pump.beginSubmit()
	session := r.currentSession()
	message := serverapi.MessageRequest{Text: prompt, Images: imageRefs(images), Pastes: r.wirePastes(pastes)}
	var resp *serverapi.MessageResponse
	err := r.withDaemon(ctx, func() (err error) {
		resp, err = r.conn.sendMessage(ctx, session, message)
		return err
	})
	if err != nil {
		pump.abortSubmit()
		ch <- wireEvent{serverapi.StreamEvent{Type: "error", Content: err.Error()}}
		close(ch)
		return ch
	}
	pump.bindTurn(resp.TurnId, "", ch)
	// The TUI cancels the turn context to interrupt; no local turn goroutine
	// watches it, so relay the cancellation to the daemon.
	go r.relayInterrupt(ctx, session, "", resp.TurnId, resp.Queued)
	return ch
}

// withDaemon runs call, and again after starting the daemon if call found it gone, so a window outlives the daemon it opened on.
func (r *ClientRunner) withDaemon(ctx context.Context, call func() error) error {
	err := call()
	if r.startDaemon == nil || !daemonGone(err) {
		return err
	}
	if err := r.startDaemon(ctx); err != nil {
		return fmt.Errorf("the piko daemon stopped and could not be started again: %w", err)
	}
	r.sendUI(tui.AmbientNoticeMsg{Text: "The piko daemon had stopped, so it was started again."})
	r.mu.Lock()
	pump := r.pump
	r.mu.Unlock()
	if pump != nil {
		pump.redial()
	}
	return call()
}

// relayInterrupt turns a cancelled turn context into the daemon interrupt (or
// subagent stop) the TUI expects it to mean. The TUI also cancels the context
// once a turn ends, so the relay names the turn: by then the daemon can be on
// the next queued one. A window that switched away leaves the turn running.
func (r *ClientRunner) relayInterrupt(ctx context.Context, session, subId, turnId string, queued bool) {
	select {
	case <-ctx.Done():
		if r.ctx.Err() != nil || r.currentSession() != session {
			return
		}
		if subId != "" {
			_ = r.conn.subagentStop(r.ctx, session, subId)
			return
		}
		// The daemon's interrupt stops only the running turn, so a message still waiting
		// behind another would run later, where this window no longer shows it.
		if queued && r.conn.withdrawQueued(r.ctx, session, turnId) == nil {
			r.mu.Lock()
			pump := r.pump
			r.mu.Unlock()
			// An exit stops the turn just before Close clears the pump.
			if pump != nil {
				pump.dropTurn(turnId)
			}
			return
		}
		_ = r.conn.interrupt(r.ctx, session, turnId, errors.Is(context.Cause(ctx), tui.ErrPromptUnread))
	case <-r.ctx.Done():
	}
}

func (r *ClientRunner) SaveImageAttachment(seq int, data []byte, mime string) (string, error) {
	return r.conn.uploadImage(r.ctx, r.currentSession(), seq, data, mime)
}

func (r *ClientRunner) SaveTextAttachment(text string) (tui.TextAttachment, error) {
	if err := r.ensureSession(); err != nil {
		return tui.TextAttachment{}, err
	}
	out, err := r.conn.uploadText(r.ctx, r.currentSession(), text)
	if err != nil {
		return tui.TextAttachment{}, err
	}
	return *out, nil
}

func (r *ClientRunner) pasteSessions() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.PasteSessions
}

// wirePastes is pastes as the daemon takes them: an older one rejects the
// session and reads every ref as its own session's paste.
func (r *ClientRunner) wirePastes(pastes []serverapi.PasteRef) []serverapi.PasteRef {
	if r.pasteSessions() {
		return pastes
	}
	current := r.currentSession()
	var refs []serverapi.PasteRef
	for _, ref := range pastes {
		if ref.Session == "" || ref.Session == current {
			ref.Session = ""
			refs = append(refs, ref)
		}
	}
	return refs
}

// --- Model / effort / allocation / usage ---

func (r *ClientRunner) Model() string { return r.snapshotState().Model }

func (r *ClientRunner) ModelName(model string) string {
	return cmp.Or(r.snapshotState().ModelNames[model], model)
}

func (r *ClientRunner) SetModel(model string) {
	r.mu.Lock()
	r.resumeBackend = ""
	r.mu.Unlock()
	if r.deferredPatch(serverapi.SessionSettingsPatch{Model: &model}) {
		// The model was the one thing the deferred session waited on; create it
		// now so the palette, hooks, and MCP servers come alive before the
		// first prompt, as an eager launch's would be.
		if err := r.ensureSession(); err != nil {
			r.sendUI(tui.AmbientNoticeMsg{Text: err.Error(), Warn: true})
		}
		return
	}
	r.patch(serverapi.SessionSettingsPatch{Model: &model})
}

func (r *ClientRunner) SetModelCatalog([]parallelworks.ModelEntry) {
	// The daemon resolves model metadata itself.
}

func (r *ClientRunner) ToolCallingMode() string { return r.snapshotState().ToolCallingMode }
func (r *ClientRunner) ToolsEffectivelyDisabled() bool {
	return r.snapshotState().ToolsDisabled
}

func (r *ClientRunner) Effort() string { return r.snapshotState().Effort }

func (r *ClientRunner) SetEffort(effort string) {
	r.patch(serverapi.SessionSettingsPatch{Effort: &effort})
}

func (r *ClientRunner) SupportedEfforts() []string { return r.snapshotState().SupportedEfforts }

func (r *ClientRunner) EffectiveEffort() (string, bool) {
	s := r.snapshotState()
	return s.EffectiveEffort, s.EffortActive
}

func (r *ClientRunner) WorktreeDir() string { return r.snapshotState().Worktree }

func (r *ClientRunner) Allocation() string { return r.snapshotState().Allocation }

func (r *ClientRunner) EffectiveAllocation() string {
	return r.snapshotState().EffectiveAllocation
}

func (r *ClientRunner) SetAllocation(allocation string) {
	r.patch(serverapi.SessionSettingsPatch{Allocation: &allocation})
}

func (r *ClientRunner) UsageStatusLine() string { return r.snapshotState().UsageStatusLine }

func (r *ClientRunner) UsageTokens() (int64, int64) {
	s := r.snapshotState()
	return s.InputTokens, s.OutputTokens
}

func (r *ClientRunner) SaveModelPreference(model string) {
	r.patch(serverapi.SessionSettingsPatch{Model: &model, PersistModel: true})
}

func (r *ClientRunner) SaveEffortPreference(effort string) {
	r.patch(serverapi.SessionSettingsPatch{Effort: &effort, PersistEffort: true})
}

func (r *ClientRunner) SaveAllocationPreference(allocation string) {
	r.patch(serverapi.SessionSettingsPatch{Allocation: &allocation, PersistAllocation: true})
}

// patch applies one settings change and refreshes the state cache from the
// response, so getters read the daemon's word rather than an optimistic guess.
func (r *ClientRunner) patch(p serverapi.SessionSettingsPatch) {
	if r.deferredPatch(p) {
		return
	}
	state, err := r.conn.patchSettings(r.ctx, r.currentSession(), p)
	if err != nil {
		r.sendUI(tui.AmbientNoticeMsg{Text: err.Error(), Warn: true})
		return
	}
	r.setState(*state)
}

// --- Permissions / plan / idle ---

func (r *ClientRunner) PermissionModeString() string { return r.snapshotState().PermissionMode }

func (r *ClientRunner) RemoteControl() bool { return r.snapshotState().RemoteControl }

func (r *ClientRunner) SetRemoteControl(enabled bool) {
	r.patch(serverapi.SessionSettingsPatch{RemoteControl: &enabled})
}

func (r *ClientRunner) RemoteControlStatus() tui.RemoteControlStatus {
	state := r.snapshotState()
	return tui.RemoteControlStatus{
		Enabled:     state.RemoteControl,
		URL:         state.RemoteURL,
		NewSessions: state.RemotePolicy.NewSessions,
		RemoteStart: state.RemotePolicy.Start,
		RemoteShell: state.RemotePolicy.Shell,
		Ceiling:     state.RemotePolicy.MaxPermissionMode,
		Managed:     state.RemotePolicy.Managed,
		Tunnel:      state.RemoteTunnel,
	}
}

func (r *ClientRunner) patchRemotePolicy(p serverapi.RemotePolicyPatch) {
	policy, err := r.conn.patchRemotePolicy(r.ctx, p)
	if err != nil {
		r.sendUI(tui.AmbientNoticeMsg{Text: err.Error(), Warn: true})
		return
	}
	r.mu.Lock()
	r.state.RemotePolicy = *policy
	if r.pendingCreate != nil && r.pendingCreate.RemoteControl == nil {
		r.state.RemoteControl = policy.NewSessions
	}
	r.mu.Unlock()
}

func (r *ClientRunner) EnableExistingRemoteControl() (serverapi.EnableExistingResult, error) {
	return r.conn.enableExistingRemoteControl(r.ctx)
}

func (r *ClientRunner) SetRemoteControlNewSessions(enabled bool) {
	r.patchRemotePolicy(serverapi.RemotePolicyPatch{NewSessions: &enabled})
}
func (r *ClientRunner) SetRemoteStart(enabled bool) {
	r.patchRemotePolicy(serverapi.RemotePolicyPatch{Start: &enabled})
}
func (r *ClientRunner) SetRemoteShell(enabled bool) {
	r.patchRemotePolicy(serverapi.RemotePolicyPatch{Shell: &enabled})
}

// acceptsMode reports whether the daemon takes mode; one older than this client may not know them all.
func (r *ClientRunner) acceptsMode(mode permissions.Mode) bool {
	r.modesMu.Lock()
	defer r.modesMu.Unlock()
	if r.modes == nil {
		status, err := r.conn.status(r.ctx)
		if err != nil {
			return mode != permissions.ModeAuto
		}
		r.modes = status.PermissionModes
		if len(r.modes) == 0 {
			r.modes = serverapi.LegacyPermissionModes
		}
	}
	return slices.Contains(r.modes, mode.String())
}

// nextMode cycles past modes the daemon doesn't accept.
func (r *ClientRunner) nextMode(mode permissions.Mode, bypass bool) permissions.Mode {
	next := mode
	for range permissions.Modes {
		if next = next.Cycle(bypass); r.acceptsMode(next) {
			return next
		}
	}
	return mode
}

// approvalMode lands a plan approval in accept-edits on a daemon without auto mode.
func (r *ClientRunner) approvalMode(mode string) string {
	if m, ok := permissions.ParseMode(mode); ok && !r.acceptsMode(m) {
		return permissions.ModeAcceptEdits.String()
	}
	return mode
}

func (r *ClientRunner) CycleRemoteCeiling() string {
	mode, ok := permissions.ParseMode(r.RemoteControlStatus().Ceiling)
	if !ok {
		mode = permissions.DefaultRemoteCeiling
	}
	r.SetRemoteCeiling(r.nextMode(mode, true).String())
	return r.RemoteControlStatus().Ceiling
}

func (r *ClientRunner) SetRemoteCeiling(mode string) {
	r.patchRemotePolicy(serverapi.RemotePolicyPatch{MaxPermissionMode: &mode})
}

func (r *ClientRunner) CyclePermissionMode(ctx context.Context) string {
	mode, ok := permissions.ParseMode(r.snapshotState().PermissionMode)
	if !ok {
		mode = permissions.ModeAcceptEdits
	}
	r.mu.Lock()
	bypass := r.bypassCycle
	r.mu.Unlock()
	next := r.nextMode(mode, bypass).String()
	r.patch(serverapi.SessionSettingsPatch{PermissionMode: &next})
	return r.snapshotState().PermissionMode
}

func (r *ClientRunner) SetPermissionModeByName(ctx context.Context, mode string) {
	r.patch(serverapi.SessionSettingsPatch{PermissionMode: &mode})
}

// PlanCommand runs /plan daemon-side: the session sets its own mode, files its
// own record, and answers with the plan it has. The resulting mode is cached
// here so a status line drawn straight after does not still show the one the
// command moved off.
func (r *ClientRunner) PlanCommand(args string) (tui.PlanResult, error) {
	id := r.currentSession()
	if id == "" {
		// No model chosen yet, so no session to ask. The mode rides the pending
		// create, and the turn path's ensureSession creates it already in plan mode.
		mode := permissions.ModePlan.String()
		r.deferredPatch(serverapi.SessionSettingsPatch{PermissionMode: &mode})
		if args != "" && args != serverapi.PlanOpenArg {
			return tui.PlanResult{Action: tui.PlanTurn}, nil
		}
		return tui.PlanResult{Action: tui.PlanQuiet}, nil
	}
	resp, err := r.conn.planCommand(r.ctx, id, args, r.clientId)
	if err != nil {
		return tui.PlanResult{}, err
	}
	if resp.PermissionMode != "" {
		r.mu.Lock()
		r.state.PermissionMode = resp.PermissionMode
		r.mu.Unlock()
	}
	return tui.PlanResult{
		Action: resp.Action,
		Output: resp.Output,
		Body:   resp.Plan.Body,
		Path:   resp.Plan.Path,
	}, nil
}

func (r *ClientRunner) NotifyIdle() {
	_ = r.conn.notifyIdle(r.ctx, r.currentSession())
}

func (r *ClientRunner) RequestRecap(ctx context.Context) {
	_ = r.conn.recap(ctx, r.currentSession())
}

// --- UI-local preferences (the human's terminal, not the session) ---

// Attribution shapes the commits the agent authors, so unlike the rendering
// preferences below it lives with the hosted agent.
func (r *ClientRunner) AttributionEnabled() bool { return r.snapshotState().Attribution }

func (r *ClientRunner) SetAttribution(ctx context.Context, enabled bool) {
	r.patch(serverapi.SessionSettingsPatch{Attribution: &enabled})
}

func (r *ClientRunner) AutoScrollEnabled() bool {
	return config.Load(r.currentWorkspace()).AutoScrollEnabled()
}

func (r *ClientRunner) SetAutoScroll(enabled bool) {
	r.warnUnsaved(settings.SaveCodeAutoScroll(enabled))
}

func (r *ClientRunner) ReduceMotionEnabled() bool {
	return config.Load(r.currentWorkspace()).ReduceMotionEnabled()
}

func (r *ClientRunner) SetReduceMotion(enabled bool) {
	r.warnUnsaved(settings.SaveCodeReduceMotion(enabled))
}

func (r *ClientRunner) MouseClicksEnabled() bool {
	return config.Load(r.currentWorkspace()).MouseClicksEnabled()
}

func (r *ClientRunner) SetMouseClicks(enabled bool) {
	r.warnUnsaved(settings.SaveCodeMouseClicks(enabled))
}

func (r *ClientRunner) RecapEnabled() bool {
	return config.Load(r.currentWorkspace()).RecapEnabled()
}

func (r *ClientRunner) SetRecap(enabled bool) { r.warnUnsaved(settings.SaveCodeRecap(enabled)) }

func (r *ClientRunner) AutoUpdateEnabled() bool { return config.LoadUser().AutoUpdateEnabled() }

func (r *ClientRunner) SetAutoUpdate(enabled bool) {
	if config.Organization.Sets("autoUpdate") {
		r.sendUI(tui.AmbientNoticeMsg{Text: "Your organization sets whether pw updates automatically.", Warn: true})
		return
	}
	r.warnUnsaved(settings.SaveCodeAutoUpdate(enabled))
}

// warnUnsaved shows a failed save in the TUI; a log line would write over the full-screen display.
func (r *ClientRunner) warnUnsaved(err error) {
	if err != nil {
		r.sendUI(tui.AmbientNoticeMsg{Text: "settings not saved: " + err.Error(), Warn: true})
	}
}

// --- Shell + slash ---

func (r *ClientRunner) RunShellCommand(ctx context.Context, command string, progress func(serverapi.ShellProgress)) (tui.ShellResult, error) {
	if err := r.ensureSession(); err != nil {
		return tui.ShellResult{}, err
	}
	r.mu.Lock()
	pump := r.pump
	r.mu.Unlock()
	// The reply can stream before the response lands, so this window names it and routes it first.
	replyId := newTurnId()
	ch := make(chan any, 256)
	pump.expectTurn(replyId, ch)
	stopWatching := pump.watchShell(replyId, progress)
	resp, err := r.conn.shell(ctx, r.currentSession(), serverapi.ShellRequest{Command: command, Client: r.clientId, ReplyTurnId: replyId})
	stopWatching()
	if err == nil {
		// The run joined the conversation, and the event that says so can land after this response.
		r.invalidateHistory()
	}
	if err != nil || resp.ReplyTurnId != replyId {
		pump.forgetTurn(replyId)
		return tui.ShellResult{Output: resp.Output}, err
	}
	reply := r.watchedTurnStarted(replyId, ch)
	return tui.ShellResult{Output: resp.Output, Reply: &reply}, nil
}

func (r *ClientRunner) BackgroundCommands(ctx context.Context) error {
	return r.conn.backgroundCommands(ctx, r.currentSession(), r.clientId)
}

func (r *ClientRunner) DetachShellCommand(ctx context.Context) (bool, error) {
	return r.conn.detachShell(ctx, r.currentSession(), r.clientId)
}

func (r *ClientRunner) HandleSlashCommand(ctx context.Context, name, args string) (string, error) {
	out, err := r.SlashCommandAnswer(ctx, name, args)
	return out.Text(), err
}

func (r *ClientRunner) SlashCommandAnswer(ctx context.Context, name, args string) (serverapi.CommandResponse, error) {
	switch name {
	case "clear":
		id := r.currentSession()
		newId, err := r.conn.clear(ctx, id, r.clientId)
		if err != nil {
			return serverapi.CommandResponse{}, err
		}
		r.adoptCleared(id, newId)
		return serverapi.CommandResponse{Output: clearedNotice}, nil
	case "compact":
		output, _, err := r.CompactConversation(ctx, args)
		return serverapi.CommandResponse{Output: output}, err
	}
	out, err := r.conn.command(ctx, r.currentSession(), name, args)
	if err == nil && name == "status" && !r.remote {
		if status, statusErr := r.conn.status(ctx); statusErr == nil {
			out.Output = withStatusUpdate(out.Output, runningPw(), status)
		}
	}
	return out, err
}

func (r *ClientRunner) CompactConversation(ctx context.Context, args string) (string, bool, error) {
	resp, err := r.conn.compact(ctx, r.currentSession(), args, r.clientId)
	if err != nil {
		return "", false, err
	}
	if resp.Compacted {
		r.invalidateHistory()
	}
	return resp.Output, resp.Compacted, nil
}

func (r *ClientRunner) HasSlashPrompt(name string) bool {
	return slices.Contains(r.cachedPalette().Prompts, name)
}

func (r *ClientRunner) ValidateSlashPrompt(name, args string) error {
	resp, err := r.conn.promptCheck(r.ctx, r.currentSession(), name, args)
	if err != nil {
		return err
	}
	if !resp.Ok {
		return fmt.Errorf("%s", resp.Error)
	}
	return nil
}

func (r *ClientRunner) PaletteCommands() []serverapi.SlashCommand {
	return backendPalette(r.ctx, r.CurrentClient(), false, r.cachedPalette().Commands)
}

// ResolveSkill returns the typed invocation unchanged: expansion — shell
// injections and allowed-tools grants included — happens daemon-side at
// submit, on the host that owns the workspace and the permission engine.
func (r *ClientRunner) ResolveSkill(ctx context.Context, name, args string) (string, bool) {
	if !r.HasSlashPrompt(name) {
		return "", false
	}
	return slashInvocationText(name, args), true
}

func (r *ClientRunner) ResolveCustomCommand(ctx context.Context, name, args string) (string, bool) {
	return r.ResolveSkill(ctx, name, args)
}

func (r *ClientRunner) RecordCommandOutput(name, args, output string) {
	_ = r.conn.recordCommandOutput(r.ctx, r.currentSession(), name, args, output, r.clientId)
}

// --- Goal ---

// GoalCommand runs /goal daemon-side; the daemon starts any turn the command
// owes. The resulting status is cached here so a caller reading GoalStatus
// straight after does not act on a snapshot older than its own command.
func (r *ClientRunner) GoalCommand(args string) (string, error) {
	resp, err := r.conn.goalCommand(r.ctx, r.currentSession(), args, r.clientId)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.state.Goal = resp.Status
	r.goalAt = time.Now()
	r.mu.Unlock()
	return resp.Output, nil
}

// GoalCondition asks the daemon, which holds the goal, through the /goal route's read-only edit form.
func (r *ClientRunner) GoalCondition() (string, error) {
	resp, err := r.conn.goalCommand(r.ctx, r.currentSession(), "edit", r.clientId)
	if err != nil {
		return "", err
	}
	return resp.Condition, nil
}

func (r *ClientRunner) GoalStatus() serverapi.GoalStatus {
	r.mu.Lock()
	goal, at := r.state.Goal, r.goalAt
	r.mu.Unlock()
	if goal.Active && !at.IsZero() {
		goal.ElapsedMs += time.Since(at).Milliseconds()
	}
	return goal
}

func slashInvocationText(name, args string) string {
	return strings.TrimSpace("/" + name + " " + args)
}

// --- Auth ---

var errSignInOnResource = errors.New("the resource hosting this session keeps its own sign-in, and the session has not started there yet; run 'pw auth' on the resource")

// SignIn signs in to the current context's platform the way the program running piko does.
func (r *ClientRunner) SignIn(ctx context.Context, prompt host.SignInPrompt) (string, error) {
	if err := r.refuseSignIn(); err != nil {
		return "", err
	}
	if r.remote {
		return "", fmt.Errorf("%w: the resource hosting this session keeps its own sign-in", host.ErrPasteSignIn)
	}
	subject, err := host.Current().SignIn(ctx, prompt)
	// Once the sign-in is saved, a cancel must not leave the daemon and this client on the old one.
	return r.finishReauthentication(context.WithoutCancel(ctx), subject, err)
}

func (r *ClientRunner) ReauthenticateWithCredential(ctx context.Context, credential string) (string, error) {
	if err := r.refuseSignIn(); err != nil {
		return "", err
	}
	credential = strings.TrimSpace(credential)
	if credential == "" {
		return "Re-authentication cancelled.", nil
	}
	subject, err := host.Current().Save(ctx, credential, io.Discard)
	if err == nil && r.remote {
		// The credential was persisted to this machine's store; the daemon's
		// host has its own, so hand the credential across the attach bridge.
		if _, remoteErr := r.conn.reauthenticate(ctx, r.currentSession(), credential); remoteErr != nil {
			return "", remoteErr
		}
		return r.finishLocalClientSwap(ctx, subject)
	}
	return r.finishReauthentication(ctx, subject, err)
}

// refuseSignIn explains a sign-in this session would never use, before anything is saved.
func (r *ClientRunner) refuseSignIn() error {
	switch src := host.Current().PinnedBy(); src {
	case "":
	case "--context":
		return fmt.Errorf("--context sets the credential this session uses, so a new sign-in won't apply to it; restart %s without --context", host.Current().PikoCommand())
	default:
		return fmt.Errorf("%s sets the credential this session uses, so a new sign-in won't apply to it; unset it and restart %s", src, host.Current().PikoCommand())
	}
	// The daemon takes a credential only into a live session.
	if r.remote && r.currentSession() == "" {
		return errSignInOnResource
	}
	return nil
}

func (r *ClientRunner) finishReauthentication(ctx context.Context, subject string, err error) (string, error) {
	if errors.Is(err, host.ErrSignInCancelled) {
		return "Re-authentication cancelled.", nil
	}
	if err != nil {
		return "", err
	}
	// The daemon shares this machine's credential store; tell it to re-resolve
	// so the hosted agent's pinned client rotates too. A deferred launch has no
	// session yet, and the daemon reads the store when it creates one.
	if id := r.currentSession(); id != "" {
		if _, err := r.conn.reauthenticate(ctx, id, ""); err != nil {
			return "", err
		}
	}
	return r.finishLocalClientSwap(ctx, subject)
}

func (r *ClientRunner) finishLocalClientSwap(ctx context.Context, subject string) (string, error) {
	client, err := host.Current().Client(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to rebuild client after re-authentication: %w", err)
	}
	r.sdkMu.Lock()
	r.sdk = client
	r.sdkMu.Unlock()
	if subject != "" {
		r.mu.Lock()
		r.username = subject
		r.mu.Unlock()
	}
	return reauthenticatedMessage(subject), nil
}

func (r *ClientRunner) CurrentClient() *parallelworks.Client {
	r.sdkMu.Lock()
	defer r.sdkMu.Unlock()
	return r.sdk
}

// --- Sessions ---

func (r *ClientRunner) ResumableSessions() []tui.SessionInfo {
	sessions, err := r.conn.listSessions(r.ctx)
	if err != nil {
		return nil
	}
	// The session this window is already driving is not one to resume into, and
	// it is listed with no preview until its first message lands — so offering it
	// puts an "(empty session)" row above every real one the moment /resume opens.
	current := r.currentSession()
	out := make([]tui.SessionInfo, 0, len(sessions))
	for _, s := range sessions {
		if s.Id == current {
			continue
		}
		out = append(out, sessionInfoFromWire(s, current))
	}
	return out
}

func (r *ClientRunner) AgentSessions() ([]tui.SessionInfo, error) {
	sessions, err := r.conn.listSessions(r.ctx)
	if err != nil {
		return nil, err
	}
	current := r.currentSession()
	out := make([]tui.SessionInfo, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, sessionInfoFromWire(s, current))
	}
	return out, nil
}

func sessionInfoFromWire(s serverapi.Session, current string) tui.SessionInfo {
	status := s.Status
	if s.Status == serverapi.SessionStatusIdle {
		status = ""
	}
	return tui.SessionInfo{
		Id:                s.Id,
		Name:              s.Name,
		AutoName:          s.AutoName,
		Preview:           s.Preview,
		Workspace:         s.Workspace,
		Worktree:          s.Worktree,
		Model:             s.Model,
		Messages:          s.Messages,
		CreatedAt:         s.CreatedAt,
		UpdatedAt:         s.UpdatedAt,
		Status:            status,
		WantsAnswer:       s.Status == serverapi.SessionStatusAwaitingApproval && serverapi.WaitsOnAnswer(s.Approvals),
		LiveHost:          s.LiveHost,
		Hosted:            s.Status == serverapi.SessionStatusIdle && s.LiveHost != "",
		Branch:            s.Branch,
		PullRequests:      s.PullRequests,
		PullRequestStates: s.PullRequestStates,
		Archived:          s.ArchivedAt != nil,
		Pinned:            s.PinnedAt != nil,
		Error:             s.LastError,
		Tokens:            [2]int64{s.InputTokens, s.OutputTokens},
		Effort:            s.Effort,
		Current:           s.Id == current,
	}
}

// StopSession ignores a session that is not loaded: it has no turn to stop, and stopping a loaded one leaves its
// background commands running too.
func (r *ClientRunner) StopSession(id string) error {
	if err := r.conn.stop(r.ctx, id); err != nil && !daemonErrStatus(err, http.StatusNotFound) {
		return err
	}
	return nil
}

// WatchSessions signals each change the daemon reports to the session list,
// coalescing signals the reader has not taken yet. The channel closes when the
// feed drops; stop closes it too.
func (r *ClientRunner) WatchSessions() (<-chan tui.SessionsChange, func(), error) {
	conn, err := r.conn.dialListEvents(r.ctx)
	if err != nil {
		return nil, nil, err
	}
	changes := make(chan tui.SessionsChange, 16)
	done := make(chan struct{})
	go func() {
		defer close(changes)
		for {
			var ev serverapi.SessionsChangedEvent
			if err := conn.ReadJSON(&ev); err != nil {
				return
			}
			// A remote origin's events name nothing, so it lists again.
			change := tui.SessionsChange{Ids: ev.Ids, Full: len(ev.Ids) == 0}
			current := r.currentSession()
			for _, s := range ev.Sessions {
				change.Rows = append(change.Rows, sessionInfoFromWire(s, current))
			}
			// Every change is delivered: a patch skipped would leave its row stale.
			select {
			case changes <- change:
			case <-done:
				return
			}
		}
	}()
	var once sync.Once
	return changes, func() {
		once.Do(func() {
			close(done)
			_ = conn.Close()
		})
	}, nil
}

func (r *ClientRunner) ArchiveSession(id string) error { return r.conn.archiveSession(r.ctx, id) }

func (r *ClientRunner) UnarchiveSession(id string) error { return r.conn.unarchiveSession(r.ctx, id) }

// RestoreSession reopens the session in place: attaching unarchives and hosts it, and adopts the feed already open on it.
func (r *ClientRunner) RestoreSession() error {
	id := r.currentSession()
	if _, err := r.conn.attach(r.ctx, id, r.workspace, false); err != nil {
		return err
	}
	r.mu.Lock()
	pump := r.pump
	r.mu.Unlock()
	if pump != nil {
		pump.setArchived(false)
	}
	if state, err := r.conn.sessionState(r.ctx, id); err == nil {
		r.setState(*state)
	}
	return nil
}

func (r *ClientRunner) PinSession(id string, pinned bool) error {
	return r.conn.pinSession(r.ctx, id, pinned)
}

func (r *ClientRunner) DeleteSavedSession(id, worktreeRoot string) error {
	return r.conn.deleteSession(r.ctx, id, worktreeRoot)
}

func (r *ClientRunner) SessionWorktree(id string) (serverapi.SessionWorktree, error) {
	return r.conn.sessionWorktree(r.ctx, id)
}

func (r *ClientRunner) ForkSavedSession(id string) (string, error) {
	out, err := r.conn.forkSession(r.ctx, id, serverapi.ForkRequest{})
	return out.Id, err
}

func (r *ClientRunner) AgentsGrouping() string { return config.LoadUser().AgentsGrouping }

func (r *ClientRunner) SetAgentsGrouping(grouping string) {
	r.warnUnsaved(settings.SaveCodeAgentsGrouping(grouping))
}

func (r *ClientRunner) AgentsKeymap() map[string][]string {
	return config.LoadUser().AgentsKeymap
}

func (r *ClientRunner) NewSession(workspace string) (tui.SessionInfo, error) {
	return r.newSession(serverapi.CreateSessionRequest{Workspace: workspace})
}

func (r *ClientRunner) NewBlankSession(workspace string) (tui.SessionInfo, error) {
	return r.newSession(serverapi.CreateSessionRequest{Workspace: workspace, HoldStartHooks: true})
}

func (r *ClientRunner) NewWorktreeSession(workspace, name string) (tui.SessionInfo, error) {
	return r.newSession(serverapi.CreateSessionRequest{Workspace: workspace, Worktree: true, WorktreeName: name})
}

func (r *ClientRunner) newSession(create serverapi.CreateSessionRequest) (tui.SessionInfo, error) {
	detail, err := r.conn.createSession(r.ctx, create)
	if err != nil {
		return tui.SessionInfo{}, err
	}
	return sessionInfoFromWire(detail.Session, r.currentSession()), nil
}

func (r *ClientRunner) ResumeSession(ctx context.Context, id string, moveHere bool) (tui.ResumedSession, error) {
	var resumed tui.ResumedSession
	err := r.withDaemon(ctx, func() (err error) {
		resumed, err = r.resumeSession(ctx, id, moveHere)
		return err
	})
	return resumed, err
}

func (r *ClientRunner) resumeSession(ctx context.Context, id string, moveHere bool) (tui.ResumedSession, error) {
	if backend := r.requestedResumeBackend(); backend != "" {
		detail, err := r.conn.sessionDetail(ctx, id)
		if err != nil {
			return tui.ResumedSession{}, err
		}
		if err := checkSessionBackend(backend, detail.Model); err != nil {
			return tui.ResumedSession{}, err
		}
	}
	detail, start, err := r.attach(id, moveHere)
	if err != nil {
		return tui.ResumedSession{}, err
	}
	r.mu.Lock()
	r.resumeBackend = ""
	r.mu.Unlock()
	return tui.ResumedSession{
		Workspace: detail.Workspace,
		Banner:    sessionBanner(detail.Workspace, r.CurrentClient().PlatformHost(), detail.WorkspaceUntrusted, r.remote),
		StartFeed: start,
	}, nil
}

// errHandOffDaemonStopped is a switch whose queued messages had no daemon to go to; the window ends the turn they wait on as soon as it exits.
var errHandOffDaemonStopped = errors.New("the piko daemon stopped; switch again once this turn ends")

func (r *ClientRunner) QueueMessage(text string, pastes []serverapi.PasteRef) error {
	_, err := r.conn.sendMessage(r.ctx, r.currentSession(), serverapi.MessageRequest{Text: text, Pastes: r.wirePastes(pastes)})
	if r.startDaemon != nil && daemonGone(err) {
		return errHandOffDaemonStopped
	}
	return err
}

func (r *ClientRunner) CanResumeSession(id string) error {
	detail, err := r.conn.sessionDetail(r.ctx, id)
	if err != nil {
		// The resume starts a stopped daemon, off the update loop this check runs on, and its attach refuses what this would.
		if r.startDaemon != nil && daemonGone(err) {
			return nil
		}
		return err
	}
	if detail.Status == serverapi.SessionStatusLiveElsewhere {
		return fmt.Errorf("session is live on %s", detail.LiveHost)
	}
	return checkSessionBackend(r.requestedResumeBackend(), detail.Model)
}

func (r *ClientRunner) requestedResumeBackend() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.resumeBackend
}

// SessionLabel reads the cached state, so a rename from another window shows here.
func (r *ClientRunner) SessionLabel() string {
	state := r.snapshotState()
	return serverapi.SessionLabel(state.Name, state.AutoName, "")
}

func (r *ClientRunner) RenameSavedSession(id, name string) error {
	return r.conn.rename(r.ctx, id, name)
}

func (r *ClientRunner) ForkSession(prompt string, pastes []serverapi.PasteRef) (tui.ForkResult, error) {
	return r.conn.forkSession(r.ctx, r.currentSession(), serverapi.ForkRequest{Prompt: prompt, Pastes: r.wirePastes(pastes)})
}

func (r *ClientRunner) BranchSession() (tui.ForkResult, error) {
	status, err := r.conn.status(r.ctx)
	if err != nil {
		return tui.ForkResult{}, err
	}
	if !status.BranchMessages {
		return tui.ForkResult{}, errors.New("update the daemon to use /branch")
	}
	return r.conn.forkSession(r.ctx, r.currentSession(), serverapi.ForkRequest{RequireIdle: true})
}

func (r *ClientRunner) RewindCheckpoints() []serverapi.RewindCheckpoint {
	checkpoints, err := r.conn.rewindCheckpoints(r.ctx, r.currentSession())
	if err != nil {
		return nil
	}
	return checkpoints
}

func (r *ClientRunner) WorkspaceDiff(ctx context.Context) (serverapi.WorkspaceDiff, error) {
	return r.conn.workspaceDiff(ctx, r.currentSession())
}

func (r *ClientRunner) ReviewDenials() []serverapi.ReviewDenial {
	denials, err := r.conn.reviewDenials(r.ctx, r.currentSession())
	if err != nil {
		return nil
	}
	return denials
}

func (r *ClientRunner) PermissionRules() (serverapi.PermissionRules, error) {
	return r.conn.permissionRules(r.ctx, r.currentSession(), "")
}

// deniesReadTimeout bounds DeniesRead, which the terminal calls as it handles a key.
const deniesReadTimeout = 2 * time.Second

// DeniesRead is false in a session on another machine, whose rules are about the files there.
func (r *ClientRunner) DeniesRead(path string) (bool, error) { return r.deniesRead(path, "") }

func (r *ClientRunner) deniesRead(path, subId string) (bool, error) {
	if r.Remote() {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(r.ctx, deniesReadTimeout)
	defer cancel()
	rules, err := r.conn.permissionRules(ctx, r.currentSession(), subId)
	if err != nil {
		return false, err
	}
	engine := permissions.NewEngine(permissions.ModeReadOnly, nil)
	var denied []permissions.Rule
	for _, rule := range rules.Rules {
		if rule.Kind == string(permissions.KindDeny) {
			denied = append(denied, permissions.Rule{Raw: rule.Rule, Kind: permissions.KindDeny})
		}
	}
	engine.SetRules(denied)
	workspace := cmp.Or(rules.WorkingDirectory, r.currentWorkspace())
	return pathguard.Denials(engine, workspace).RefRefused(workspace, path, fspath.CanonicalizeAncestor(path)) != "", nil
}

func (r *ClientRunner) CheckDirectory(ctx context.Context, path string) (serverapi.DirectoryCheck, error) {
	return r.conn.checkDirectory(ctx, r.currentSession(), path)
}

func (r *ClientRunner) ApproveReviewDenial(ctx context.Context, id string) error {
	return r.conn.approveReviewDenial(ctx, r.currentSession(), id)
}

func (r *ClientRunner) Rewind(ctx context.Context, checkpointID string, mode serverapi.RewindMode) (serverapi.RewindResponse, error) {
	result, err := r.conn.rewind(ctx, r.currentSession(), checkpointID, mode, r.clientId)
	if err != nil {
		return serverapi.RewindResponse{}, err
	}
	r.mu.Lock()
	r.history = nil
	r.mu.Unlock()
	return *result, nil
}

func (r *ClientRunner) ConversationHistory() []serverapi.HistoryItem {
	r.mu.Lock()
	cached := r.history
	r.mu.Unlock()
	if cached != nil {
		return cached
	}
	detail, err := r.conn.sessionDetail(r.ctx, r.currentSession())
	if err != nil {
		return nil
	}
	items := detail.History
	r.mu.Lock()
	r.history = items
	r.mu.Unlock()
	return items
}

func (r *ClientRunner) SessionHistory(id string) ([]serverapi.HistoryItem, error) {
	detail, err := r.conn.sessionDetail(r.ctx, id)
	if err != nil {
		return nil, err
	}
	return detail.History, nil
}

// SearchFiles asks the daemon: under attach the workspace lives on its host,
// and locally it costs one socket round-trip against a warm cache.
func (r *ClientRunner) SearchFiles(query string) []string {
	matches, err := r.conn.searchFiles(r.ctx, r.currentSession(), query)
	if err != nil {
		return nil
	}
	return matches
}

// LoadInputHistory returns the workspace's prompts oldest-first, capped to the last 500.
func LoadInputHistory(workspace string) []tui.InputEntry {
	return inputhistory.Load(workspace)
}

// AppendInputHistory appends one prompt as a JSON line so multi-line inputs survive.
func AppendInputHistory(workspace string, e tui.InputEntry) error {
	return inputhistory.Append(workspace, e, appendJSONL)
}

// Input recall history belongs to the human's machine: under attach you keep
// your own, exactly like your shell history.
func (r *ClientRunner) LoadInputHistory() []tui.InputEntry {
	return LoadInputHistory(r.currentWorkspace())
}

func (r *ClientRunner) AppendInputHistory(e tui.InputEntry) {
	_ = AppendInputHistory(r.currentWorkspace(), e)
}

// --- Hooks / MCP ---

func (r *ClientRunner) HookStatus() serverapi.HooksStatus {
	status, err := r.conn.hooksStatus(r.ctx, r.currentSession())
	if err != nil {
		return serverapi.HooksStatus{}
	}
	return *status
}

func (r *ClientRunner) Shells(ctx context.Context) ([]serverapi.Shell, error) {
	return r.conn.shells(ctx, r.currentSession())
}

func (r *ClientRunner) ShellOutput(ctx context.Context, id string) (serverapi.ShellOutput, error) {
	return r.conn.shellOutput(ctx, r.currentSession(), id)
}

func (r *ClientRunner) StopShell(ctx context.Context, id string) error {
	return r.conn.stopShell(ctx, r.currentSession(), id)
}

func (r *ClientRunner) SkillsStatus(ctx context.Context) (serverapi.SkillsStatus, error) {
	if r.deferred() {
		return serverapi.SkillsStatus{}, errors.New("they load once a model is chosen")
	}
	status, err := r.conn.skillsStatus(ctx, r.currentSession())
	if err != nil {
		return serverapi.SkillsStatus{}, err
	}
	return *status, nil
}

func (r *ClientRunner) MCPServers() []serverapi.MCPServer {
	servers, err := r.conn.mcpServers(r.ctx, r.currentSession())
	if err != nil {
		return nil
	}
	return servers
}

func (r *ClientRunner) ReconnectMCPServer(ctx context.Context, name string) {
	_ = r.conn.mcpReconnect(ctx, r.currentSession(), name)
}

func (r *ClientRunner) SetMCPServerEnabled(ctx context.Context, name string, enabled bool) {
	_ = r.conn.mcpSetEnabled(ctx, r.currentSession(), name, enabled)
}

func (r *ClientRunner) MCPPromptCommands() []serverapi.SlashCommand {
	return r.cachedPalette().MCPPrompts
}

func (r *ClientRunner) ResolveMCPPrompt(ctx context.Context, name, args string) (string, error) {
	return r.conn.mcpPrompt(ctx, r.currentSession(), name, args)
}

// --- Subagents ---

func (r *ClientRunner) Subagent(id string) tui.AgentRunner {
	if !hasSubagent(r.cachedSubagents(), id) && !hasSubagent(r.refreshSubagents(), id) {
		return nil
	}
	return &childRunner{root: r, subId: id}
}

func hasSubagent(subs []serverapi.Subagent, id string) bool {
	return slices.ContainsFunc(subs, func(sub serverapi.Subagent) bool { return sub.ID == id })
}

func (r *ClientRunner) Subagents() []serverapi.Subagent {
	return r.refreshSubagents()
}

func (r *ClientRunner) cachedSubagents() []serverapi.Subagent {
	r.mu.Lock()
	cached := r.subagents
	r.mu.Unlock()
	if cached != nil {
		return cached
	}
	return r.refreshSubagents()
}

func (r *ClientRunner) refreshSubagents() []serverapi.Subagent {
	subs, err := r.conn.subagents(r.ctx, r.currentSession())
	if err != nil {
		return nil
	}
	r.mu.Lock()
	r.subagents = subs
	r.mu.Unlock()
	return subs
}

func (r *ClientRunner) PendingSubagentWork() bool { return r.snapshotState().PendingSubagentWork }
func (r *ClientRunner) RunningShells() int        { return r.snapshotState().BackgroundShells }
func (r *ClientRunner) RunningMonitors() int      { return r.snapshotState().BackgroundMonitors }

func (r *ClientRunner) SubagentUsage() map[string]serverapi.SubagentUsage {
	return r.snapshotState().SubagentUsage
}

func (r *ClientRunner) Username() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.username
}

func (r *ClientRunner) FetchUsername(ctx context.Context) {
	if r.Username() != "" {
		return
	}
	whoami, err := r.CurrentClient().GetWhoami(ctx)
	if err != nil || whoami == nil {
		return
	}
	r.mu.Lock()
	r.username = strings.TrimPrefix(*whoami, userSubjectPrefix+":")
	r.mu.Unlock()
}

func (r *ClientRunner) SubagentsDisabled() bool { return r.snapshotState().SubagentsDisabled }

func (r *ClientRunner) SetSubagentsDisabled(disabled bool) {
	r.patch(serverapi.SessionSettingsPatch{SubagentsDisabled: &disabled})
}

func (r *ClientRunner) SubagentConcurrency() int { return r.snapshotState().SubagentConcurrency }

func (r *ClientRunner) SetSubagentConcurrency(n int) {
	r.patch(serverapi.SessionSettingsPatch{SubagentConcurrency: &n})
}

func (r *ClientRunner) SubagentDailyLimit() int { return r.snapshotState().SubagentDailyLimit }

func (r *ClientRunner) SetSubagentDailyLimit(n int) {
	r.patch(serverapi.SessionSettingsPatch{SubagentDailyLimit: &n})
}

func (r *ClientRunner) SubagentDepthLimit() int { return r.snapshotState().SubagentDepth }

func (r *ClientRunner) SetSubagentDepthLimit(n int) {
	r.patch(serverapi.SessionSettingsPatch{SubagentDepth: &n})
}

func (r *ClientRunner) SubagentModel() string { return r.snapshotState().SubagentModel }

func (r *ClientRunner) SetSubagentModel(model string) {
	r.patch(serverapi.SessionSettingsPatch{SubagentModel: &model})
}

func (r *ClientRunner) SessionRetentionDays() int { return r.snapshotState().SessionRetentionDays }

func (r *ClientRunner) SetSessionRetentionDays(n int) {
	r.patch(serverapi.SessionSettingsPatch{SessionRetentionDays: &n})
}

func (r *ClientRunner) AutoCompactWindow() int64 { return r.snapshotState().AutoCompactWindow }

func (r *ClientRunner) SetAutoCompactWindow(n int64) {
	r.patch(serverapi.SessionSettingsPatch{AutoCompactWindow: &n})
}

func (r *ClientRunner) Steer(ctx context.Context, text string, pastes []serverapi.PasteRef, images []tui.ImageAttachment) (string, bool, error) {
	return r.conn.sessionDirection(ctx, r.currentSession(), serverapi.DirectionRequest{Text: text, Pastes: r.wirePastes(pastes), Images: imageRefs(images)})
}

// imageRefs names images the daemon already holds, which it reads back from the session's own cache.
func imageRefs(images []tui.ImageAttachment) []serverapi.ImageRef {
	var refs []serverapi.ImageRef
	for _, img := range images {
		refs = append(refs, serverapi.ImageRef{Placeholder: img.Placeholder, Path: img.Path, Mime: img.Mime})
	}
	return refs
}

func (r *ClientRunner) WithdrawSteers(ctx context.Context, noteIDs []string) ([]string, error) {
	return r.conn.withdrawDirection(ctx, r.currentSession(), noteIDs)
}

func (r *ClientRunner) SendNow(ctx context.Context) error {
	return r.conn.sendNow(ctx, r.currentSession())
}

func (r *ClientRunner) DirectSubagent(ctx context.Context, id, text string, pastes []serverapi.PasteRef, images []tui.ImageAttachment) (string, bool, error) {
	return r.conn.subagentDirection(ctx, r.currentSession(), id, serverapi.DirectionRequest{Text: text, Pastes: r.wirePastes(pastes), Images: imageRefs(images)})
}

func (r *ClientRunner) WithdrawSubagentDirections(ctx context.Context, id string, noteIDs []string) ([]string, error) {
	return r.conn.subagentWithdrawDirection(ctx, r.currentSession(), id, noteIDs)
}

func (r *ClientRunner) SubagentSendNow(ctx context.Context, id string) error {
	return r.conn.subagentSendNow(ctx, r.currentSession(), id)
}

func (r *ClientRunner) StopSubagent(id string) {
	_ = r.conn.subagentStop(r.ctx, r.currentSession(), id)
}

func (r *ClientRunner) StopAllSubagents() {
	_ = r.conn.subagentStopAll(r.ctx, r.currentSession())
}

func (r *ClientRunner) DismissSubagent(id string) error {
	return r.conn.subagentDismiss(r.ctx, r.currentSession(), id)
}

func (r *ClientRunner) ClearSubagents(ctx context.Context) {
	_ = r.conn.subagentClear(ctx, r.currentSession())
	r.mu.Lock()
	r.subagents = nil
	r.mu.Unlock()
}

// Close detaches from the daemon; the session and any running turn stay alive.
func (r *ClientRunner) Close() {
	r.mu.Lock()
	pump := r.pump
	r.pump = nil
	r.mu.Unlock()
	if pump != nil {
		pump.stop()
	}
}
