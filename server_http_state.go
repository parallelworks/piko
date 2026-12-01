package code

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/ai/chats"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/foundation/problem"
)

// liveOnly resolves a control-surface route's session: these serve the hosted
// agent a client is attached to, and attaching (or messaging) is what adopts.
func (s *appServer) liveOnly(id string) (*liveSession, error) {
	if err := checkSessionId(id); err != nil {
		return nil, mapSessionErr(err)
	}
	ls := s.get(id)
	if ls == nil {
		return nil, problem.Status(http.StatusNotFound, "session is not live; attach it first")
	}
	return ls, nil
}

// workspacePalette lists what a session started in ws could take as its first prompt, which refuses interactive built-ins.
func workspacePalette(ctx context.Context, ws, model string) serverapi.Palette {
	defs := definitionWorkspace(ws)
	commands := LoadCustomCommands(ctx, defs)
	skills, _ := LoadSkillsWithDiagnostics(defs)
	applySavedDisabledSkills(skills)
	prompts := slashPromptNames(skills, commands, model)
	return serverapi.Palette{
		Commands: slices.DeleteFunc(paletteCommands(skills, commands, model), func(c serverapi.SlashCommand) bool {
			return !slices.Contains(prompts, c.Name)
		}),
		Prompts: prompts,
	}
}

type attachInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	// NoHistory leaves the conversation out of the answer, for a caller that
	// attaches only to drive the session: a long one runs to megabytes.
	NoHistory bool `query:"noHistory"`
	Body      struct {
		// Workspace adopts a session whose transcript records none; a recorded
		// header wins unless MoveWorkspace is set.
		Workspace string `json:"workspace,omitempty"`
		// MoveWorkspace resumes the session in Workspace instead of the one it
		// was started in, which only the hosting machine may ask for.
		MoveWorkspace bool              `json:"moveWorkspace,omitempty"`
		TerminalEnv   map[string]string `json:"terminalEnv,omitzero"`
	}
}
type stateOutput struct {
	Body serverapi.SessionState
}
type settingsInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.SessionSettingsPatch
}
type pullRequestsOutput struct {
	Body serverapi.SessionPullRequests
}

type paletteOutput struct {
	Body serverapi.Palette
}
type workspacePaletteInput struct {
	Workspace  string `query:"workspace"`
	Model      string `query:"model"`
	RemoteUser string `header:"X-PW-User"`
}
type paletteInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
}
type directoriesInput struct {
	Path       string `query:"path"`
	Filter     string `query:"filter" maxLength:"255"`
	RemoteUser string `header:"X-PW-User"`
}
type directoriesOutput struct {
	Body serverapi.Directories
}
type planOutput struct {
	Body serverapi.PlanInfo
}
type hooksOutput struct {
	Body serverapi.HooksStatus
}
type mcpOutput struct {
	Body []serverapi.MCPServer
}
type skillsOutput struct {
	Body serverapi.SkillsStatus
}
type filesInput struct {
	Id    string `path:"id"`
	Query string `query:"q"`
}
type filesOutput struct {
	Body []string
}
type subagentsOutput struct {
	Body []serverapi.Subagent
}
type subagentHistoryInput struct {
	Id    string `path:"id"`
	SubId string `path:"subId"`
}
type subagentDetailOutput struct {
	Body serverapi.SubagentDetail
}
type historyOutput struct {
	Body []serverapi.HistoryItem
}
type backgroundShellsOutput struct {
	Body []serverapi.Shell
}
type backgroundShellInput struct {
	Id      string `path:"id"`
	ShellId string `path:"shellId"`
}
type backgroundOutputOutput struct {
	Body serverapi.ShellOutput
}

func (s *appServer) registerStateRoutes(api huma.API) {
	// Attach makes a saved session live without sending it anything, so a
	// client can list the palette, state, and history of the conversation it is
	// about to drive. Watching deliberately does not adopt; this is the
	// explicit verb that does.
	huma.Post(api, "/v1/sessions/{id}/attach", func(ctx context.Context, input *attachInput) (*sessionDetailOutput, error) {
		remote := input.RemoteUser != ""
		if err := checkSessionId(input.Id); err != nil {
			return nil, mapSessionErr(err)
		}
		move := input.Body.MoveWorkspace
		if move && remote {
			return nil, problems.HostOnly.New("a session can only move to another workspace from the machine hosting it")
		}
		if move && input.Body.Workspace == "" {
			return nil, invalid(problems.WorkspaceInvalid, "moveWorkspace needs the workspace to move the session to")
		}
		// Opening an archived session is how it is restored, so before the
		// adoption an archived one is refused.
		restored, err := unarchiveSessionView(input.Id)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		if restored {
			s.announceRestored(input.Id, remote)
			s.lists.notify(input.Id)
		}
		ls, err := s.adopt(input.Id, serverapi.CreateSessionRequest{Workspace: input.Body.Workspace, MoveWorkspace: move, TerminalEnv: input.Body.TerminalEnv}, remote)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		if move {
			if ws, err := resolveWorkspace(input.Body.Workspace); err != nil || ws != ls.agent.workspace {
				return nil, invalid(problems.WorkspaceInvalid, "this session is running in %q; it can only move to another workspace once it is no longer running", ls.agent.workspace)
			}
		}
		if err := ls.refuseRemoteDrive(remote); err != nil {
			return nil, mapSessionErr(err)
		}
		// A session resumed inside the idle window is still hosted, so its rules predate any settings edit made since.
		if !remote {
			ls.agent.ReloadPermissionRules()
		}
		detail, err := s.sessionDetailWith(ls.currentId(), !input.NoHistory)
		if err != nil {
			return nil, err
		}
		return &sessionDetailOutput{Body: *detail}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/state", func(ctx context.Context, input *sessionIdPath) (*stateOutput, error) {
		if err := checkSessionId(input.Id); err != nil {
			return nil, mapSessionErr(err)
		}
		s.refreshRemotePolicy()
		if ls := s.get(input.Id); ls != nil {
			return &stateOutput{Body: ls.maybeEmitState()}, nil
		}
		// A session nobody hosts still answers with what its header records, so
		// an inspecting client needs no adoption just to render a status line.
		detail, err := s.sessionDetail(input.Id)
		if err != nil {
			return nil, err
		}
		return &stateOutput{Body: serverapi.SessionState{
			ClaudeAccount:  detail.ClaudeAccount,
			Model:          detail.Model,
			Effort:         detail.Effort,
			Allocation:     detail.Allocation,
			PermissionMode: detail.PermissionMode,
			RemoteControl:  detail.RemoteControl,
			RemotePolicy:   s.remotePolicySnapshot(),
		}}, nil
	})

	huma.Patch(api, "/v1/sessions/{id}/settings", func(ctx context.Context, input *settingsInput) (*stateOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		state, err := ls.patchSettings(ctx, input.Body, input.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		return &stateOutput{Body: state}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/palette", func(ctx context.Context, input *paletteInput) (*paletteOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		agent := ls.agent
		policy := claudePolicy(agent.currentClient())
		// Ingress drops /claude-code from a remote palette by the organization's
		// policy itself, which spares this read a round trip to the platform.
		if input.RemoteUser != "" {
			policy = managedClaudePolicy
		}
		return &paletteOutput{Body: serverapi.Palette{
			Commands:    claudeCodeCommands(ctx, policy, agent.PaletteCommands()),
			MCPPrompts:  agent.MCPPromptCommands(),
			Prompts:     agent.SlashPromptNames(),
			ToolHeaders: agent.tools.ToolHeaders(),
		}}, nil
	})

	huma.Get(api, "/v1/palette", func(ctx context.Context, input *workspacePaletteInput) (*paletteOutput, error) {
		if input.RemoteUser != "" && !loadRemotePolicy().remoteStart {
			return nil, mapSessionErr(errRemoteStartOff)
		}
		if !filepath.IsAbs(input.Workspace) {
			return nil, invalid(problems.WorkspaceInvalid, "workspace must be an absolute path")
		}
		ws, err := resolveWorkspace(input.Workspace)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &paletteOutput{Body: workspacePalette(ctx, ws, input.Model)}, nil
	})

	huma.Get(api, "/v1/directories", func(ctx context.Context, input *directoriesInput) (*directoriesOutput, error) {
		if input.RemoteUser != "" && !loadRemotePolicy().remoteStart {
			return nil, mapSessionErr(errRemoteStartOff)
		}
		listing, err := listDirectories(input.Path, input.Filter)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &directoriesOutput{Body: *listing}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/pull-requests", func(ctx context.Context, input *sessionIdPath) (*pullRequestsOutput, error) {
		if err := checkSessionId(input.Id); err != nil {
			return nil, mapSessionErr(err)
		}
		view := readSessionView(input.Id)
		s.pullRequestStatus.remember(view.PullRequestStates)
		statuses := s.pullRequestStatus.statuses(ctx, view.PullRequests)
		// Every session linking these lists what this page now shows, rather than waiting for the list's own recheck.
		if changed := sharePullRequestStates(statuses); len(changed) > 0 {
			s.lists.notify(changed...)
		}
		return &pullRequestsOutput{Body: serverapi.SessionPullRequests{PullRequests: statuses}}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/plan", func(ctx context.Context, input *sessionIdPath) (*planOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		body, path := ls.agent.SavedPlan()
		return &planOutput{Body: serverapi.PlanInfo{Body: body, Path: path}}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/hooks", func(ctx context.Context, input *sessionIdPath) (*hooksOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return &hooksOutput{Body: ls.agent.HookStatus()}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/skills", func(ctx context.Context, input *sessionIdPath) (*skillsOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return &skillsOutput{Body: ls.agent.SkillsStatus()}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/mcp", func(ctx context.Context, input *sessionIdPath) (*mcpOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return &mcpOutput{Body: ls.agent.MCPServers()}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/files", func(ctx context.Context, input *filesInput) (*filesOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		matches := ls.agent.SearchFiles(input.Query)
		if matches == nil {
			matches = []string{}
		}
		return &filesOutput{Body: matches}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/subagents", func(ctx context.Context, input *sessionIdPath) (*subagentsOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return &subagentsOutput{Body: ls.subagents()}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/subagents/{subId}", func(ctx context.Context, input *subagentHistoryInput) (*subagentDetailOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		detail, ok := ls.subagentDetail(input.SubId)
		if !ok {
			return nil, problem.Status(http.StatusNotFound, "no such subagent")
		}
		return &subagentDetailOutput{Body: detail}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/subagents/{subId}/history", func(ctx context.Context, input *subagentHistoryInput) (*historyOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		child := ls.agent.subagentById(input.SubId)
		if child == nil {
			return nil, problem.Status(http.StatusNotFound, "no such subagent")
		}
		return &historyOutput{Body: wireHistory(child.ConversationHistory())}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/shells", func(ctx context.Context, input *sessionIdPath) (*backgroundShellsOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return &backgroundShellsOutput{Body: ls.agent.Shells()}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/shells/{shellId}/output", func(ctx context.Context, input *backgroundShellInput) (*backgroundOutputOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		out, ok := ls.agent.ShellOutput(input.ShellId)
		if !ok {
			return nil, problem.Status(http.StatusNotFound, "no such background command")
		}
		return &backgroundOutputOutput{Body: out}, nil
	})
}

// patchSettings applies p as the settings route does, answering with the state it leaves.
func (ls *liveSession) patchSettings(ctx context.Context, p serverapi.SessionSettingsPatch, remote bool) (serverapi.SessionState, error) {
	if err := ls.refuseRemoteDrive(remote); err != nil {
		return serverapi.SessionState{}, mapSessionErr(err)
	}
	if err := ls.applySettings(ctx, p, remote); err != nil {
		return serverapi.SessionState{}, mapSessionErr(err)
	}
	state := ls.maybeEmitState()
	if p.Model != nil || p.ClaudeAccount != nil {
		ls.loadModelMetadata()
	}
	if p.ClaudeAccount != nil && !p.Announce {
		ls.resendSignedOut(remote)
	}
	return state, nil
}

// applySettings maps each present patch field onto exactly one agent setter.
func (ls *liveSession) applySettings(ctx context.Context, p serverapi.SessionSettingsPatch, remote bool) error {
	agent := ls.agent
	if p.Announce {
		agent.announce(agent.launchPicks(p)...)
		return nil
	}
	if p.SubagentModel != nil {
		if err := validateEndpointModel(*p.SubagentModel); err != nil {
			return err
		}
	}
	if p.ClaudeAccount != nil {
		p.PersistClaudeAccount = !remote
		if remote {
			if err := ls.refuseForeignOwner(); err != nil {
				return err
			}
		}
		release, err := claudeAccountUse.claim(*p.ClaudeAccount)
		if err != nil {
			return err
		}
		defer release()
		if err := agent.prepareClaudeAccount(ctx, *p.ClaudeAccount); err != nil {
			return err
		}
	}
	model := agent.nextModel()
	if p.Model != nil {
		model = *p.Model
	}
	if serverapi.IsClaudeModel(model) || p.SubagentModel != nil && serverapi.IsClaudeModel(*p.SubagentModel) {
		if err := requireClaudeCode(ctx, agent.currentClient()); err != nil {
			return err
		}
	}
	if serverapi.IsClaudeModel(model) {
		if p.Allocation != nil && *p.Allocation != "" {
			return claudeUnsupported("allocations")
		}
	}
	if remote && p.RemoteControl != nil {
		return errRemoteControlLocal
	}
	if p.Attribution != nil && orgLayer.sets("includeCoAuthoredBy") {
		return problems.OrgManaged.New("Your organization sets the Co-authored-by trailer.")
	}
	if p.PermissionMode != nil {
		mode, ok := permissions.ParseMode(*p.PermissionMode)
		if !ok {
			return invalid(problems.PermissionModeInvalid, "invalid permission mode %q", *p.PermissionMode)
		}
		if remote && aboveRemoteCeiling(mode) {
			return aboveCeiling(mode)
		}
	}
	if p.Model != nil {
		if err := validateEndpointModel(*p.Model); err != nil {
			return err
		}
		if !strings.Contains(*p.Model, "/") {
			return invalid(problems.ModelInvalid, "invalid model format %q; expected 'owner:provider/model-name'", *p.Model)
		}
		allocation := agent.nextAllocation()
		if p.Allocation != nil {
			allocation = *p.Allocation
		}
		if allocation == "" && remote && chats.IsOrgModel(*p.Model) {
			return invalid(problems.AllocationRequired, "an allocation is required for org provider models")
		}
	}
	if p.Effort != nil {
		level, ok := serverapi.ParseEffort(*p.Effort)
		if !ok {
			return invalid(problems.EffortInvalid, "invalid effort %q", *p.Effort)
		}
		p.Effort = &level
	}
	if p.PermissionMode != nil {
		agent.SetPermissionModeByName(ctx, *p.PermissionMode)
	}
	if p.RemoteControl != nil {
		agent.SetRemoteControl(*p.RemoteControl)
	}
	picked := agent.pickedSettings(p)
	held := agent.changeTurnSettings(p)
	if p.SubagentModel != nil {
		agent.SetSubagentModel(*p.SubagentModel)
	}
	if p.SubagentsDisabled != nil {
		agent.SetSubagentsDisabled(*p.SubagentsDisabled)
	}
	if p.SubagentConcurrency != nil {
		agent.SetSubagentConcurrency(*p.SubagentConcurrency)
	}
	if p.SubagentDepth != nil {
		agent.SetSubagentDepthLimit(*p.SubagentDepth)
	}
	if p.SessionRetentionDays != nil {
		agent.SetSessionRetentionDays(*p.SessionRetentionDays)
	}
	if p.AutoCompactWindow != nil {
		agent.SetAutoCompactWindow(*p.AutoCompactWindow)
	}
	if p.Attribution != nil {
		agent.SetAttribution(ctx, *p.Attribution)
	}
	agent.announce(agent.settingNotices(p, picked, held)...)
	return nil
}

// holdForTurn keeps p's model, effort and allocation for the next turn boundary while a turn runs.
func (ls *liveSession) holdForTurn(p serverapi.SessionSettingsPatch) bool {
	if p.Model == nil && p.Effort == nil && p.Allocation == nil && p.ClaudeAccount == nil {
		return false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if !ls.turnActive {
		return false
	}
	ls.held = mergeHeld(ls.held, p)
	return true
}

func (ls *liveSession) heldSettings() serverapi.SessionSettingsPatch {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.held == nil {
		return serverapi.SessionSettingsPatch{}
	}
	return *ls.held
}
