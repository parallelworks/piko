package code

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/ai/chats"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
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

type attachInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       struct {
		// Workspace adopts a session whose transcript records none; a recorded
		// header wins unless MoveWorkspace is set.
		Workspace string `json:"workspace,omitempty"`
		// MoveWorkspace resumes the session in Workspace instead of the one it
		// was started in, which only the hosting machine may ask for.
		MoveWorkspace bool `json:"moveWorkspace,omitempty"`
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
type paletteOutput struct {
	Body serverapi.Palette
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
type historyOutput struct {
	Body []serverapi.HistoryItem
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
			s.lists.notify(input.Id)
		}
		ls, err := s.adopt(input.Id, serverapi.CreateSessionRequest{Workspace: input.Body.Workspace, MoveWorkspace: move}, remote)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		if ws, err := resolveWorkspace(input.Body.Workspace); move && (err != nil || ws != ls.agent.workspace) {
			return nil, invalid(problems.WorkspaceInvalid, "this session is running in %q; it can only move to another workspace once it is no longer running", ls.agent.workspace)
		}
		if err := ls.refuseRemoteDrive(remote); err != nil {
			return nil, mapSessionErr(err)
		}
		// A session resumed inside the idle window is still hosted, so its rules predate any settings edit made since.
		if !remote {
			ls.agent.ReloadAllowRules()
		}
		detail, err := s.sessionDetail(ls.currentId())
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
			return &stateOutput{Body: ls.stateSnapshot()}, nil
		}
		// A session nobody hosts still answers with what its header records, so
		// an inspecting client needs no adoption just to render a status line.
		detail, err := s.sessionDetail(input.Id)
		if err != nil {
			return nil, err
		}
		return &stateOutput{Body: serverapi.SessionState{
			Model:          detail.Model,
			Effort:         detail.Effort,
			Allocation:     detail.Allocation,
			PermissionMode: detail.PermissionMode,
			RemoteControl:  detail.RemoteControl,
			RemotePolicy:   s.remotePolicySnapshot(),
		}}, nil
	})

	huma.Patch(api, "/v1/sessions/{id}/settings", func(ctx context.Context, input *settingsInput) (*stateOutput, error) {
		remote := input.RemoteUser != ""
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		if err := ls.refuseRemoteDrive(remote); err != nil {
			return nil, mapSessionErr(err)
		}
		if err := ls.applySettings(ctx, input.Body, remote); err != nil {
			return nil, mapSessionErr(err)
		}
		ls.maybeEmitState()
		return &stateOutput{Body: ls.stateSnapshot()}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/palette", func(ctx context.Context, input *sessionIdPath) (*paletteOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		agent := ls.agent
		headers := map[string]serverapi.ToolHeader{}
		for name, h := range agent.tools.ToolHeaders() {
			headers[name] = serverapi.ToolHeader{Label: h.Label, Arg: h.Arg}
		}
		return &paletteOutput{Body: serverapi.Palette{
			Commands:    commandsToWire(agent.PaletteCommands()),
			MCPPrompts:  commandsToWire(agent.MCPPromptCommands()),
			Prompts:     agent.SlashPromptNames(),
			ToolHeaders: headers,
		}}, nil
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
		return &hooksOutput{Body: hooksStatusToWire(ls.agent.HookStatus())}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/mcp", func(ctx context.Context, input *sessionIdPath) (*mcpOutput, error) {
		ls, err := s.liveOnly(input.Id)
		if err != nil {
			return nil, err
		}
		return &mcpOutput{Body: mcpServersToWire(ls.agent.MCPServers())}, nil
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
		infos := ls.agent.Subagents()
		out := make([]serverapi.Subagent, 0, len(infos))
		for _, info := range infos {
			row := serverapi.Subagent{
				Id:          info.ID,
				Description: info.Description,
				Background:  info.Background,
				Color:       info.Color,
				AgentType:   info.AgentType,
			}
			if child := ls.agent.subagentById(info.ID); child != nil {
				row.Model = child.Model()
			}
			out = append(out, row)
		}
		return &subagentsOutput{Body: out}, nil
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
		return &historyOutput{Body: historyToWire(child.ConversationHistory())}, nil
	})
}

// applySettings maps each present patch field onto exactly one agent setter.
func (ls *liveSession) applySettings(ctx context.Context, p serverapi.SessionSettingsPatch, remote bool) error {
	agent := ls.agent
	if remote && p.RemoteControl != nil {
		return errRemoteControlLocal
	}
	if p.PermissionMode != nil {
		mode, ok := permissions.ParseMode(*p.PermissionMode)
		if !ok {
			return invalid(problems.PermissionModeInvalid, "invalid permission mode %q", *p.PermissionMode)
		}
		if remote && aboveRemoteCeiling(mode) {
			return aboveCeiling(mode)
		}
		agent.SetPermissionModeByName(ctx, *p.PermissionMode)
	}
	if p.RemoteControl != nil {
		agent.SetRemoteControl(*p.RemoteControl)
	}
	if p.Model != nil {
		if !strings.Contains(*p.Model, "/") {
			return invalid(problems.ModelInvalid, "invalid model format %q; expected 'owner:provider/model-name'", *p.Model)
		}
		allocation := ls.nextAllocation()
		if p.Allocation != nil {
			allocation = *p.Allocation
		}
		if allocation == "" && chats.IsOrgModel(*p.Model) {
			return invalid(problems.AllocationRequired, "an allocation is required for org provider models")
		}
	}
	if p.Effort != nil {
		level, ok := tui.ParseEffort(*p.Effort)
		if !ok {
			return invalid(problems.EffortInvalid, "invalid effort %q", *p.Effort)
		}
		p.Effort = &level
	}
	if !ls.holdForTurn(p) {
		ls.applyTurnSettings(p)
	}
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
	return nil
}

// applyTurnSettings sets what every request of a turn reads.
func (ls *liveSession) applyTurnSettings(p serverapi.SessionSettingsPatch) {
	agent := ls.agent
	if p.Model != nil {
		agent.SetModel(*p.Model)
		if p.PersistModel {
			agent.SaveModelPreference(*p.Model)
		}
	}
	if p.Effort != nil {
		agent.SetEffort(*p.Effort)
		if p.PersistEffort {
			agent.SaveEffortPreference(*p.Effort)
		}
	}
	if p.Allocation != nil {
		agent.SetAllocation(*p.Allocation)
		if p.PersistAllocation {
			agent.SaveAllocationPreference(*p.Allocation)
		}
	}
}

// holdForTurn keeps p's model, effort and allocation for the next turn boundary while a turn runs.
func (ls *liveSession) holdForTurn(p serverapi.SessionSettingsPatch) bool {
	if p.Model == nil && p.Effort == nil && p.Allocation == nil {
		return false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if !ls.turnActive {
		return false
	}
	held := serverapi.SessionSettingsPatch{}
	if ls.held != nil {
		held = *ls.held
	}
	if p.Model != nil {
		held.Model, held.PersistModel = p.Model, p.PersistModel
	}
	if p.Effort != nil {
		held.Effort, held.PersistEffort = p.Effort, p.PersistEffort
	}
	if p.Allocation != nil {
		held.Allocation, held.PersistAllocation = p.Allocation, p.PersistAllocation
	}
	ls.held = &held
	return true
}

// nextAllocation is the allocation the next turn runs on, counting one held for it.
func (ls *liveSession) nextAllocation() string {
	ls.mu.Lock()
	held := ls.held
	ls.mu.Unlock()
	if held != nil && held.Allocation != nil {
		return *held.Allocation
	}
	return ls.agent.Allocation()
}

// marshalToolParameters renders an MCP tool's JSON-Schema parameters as a
// string; the wire carries schemas opaquely.
func marshalToolParameters(params map[string]any) string {
	if len(params) == 0 {
		return ""
	}
	data, err := json.Marshal(params)
	if err != nil {
		return ""
	}
	return string(data)
}

func commandsToWire(infos []tui.SlashCommandInfo) []serverapi.SlashCommand {
	out := make([]serverapi.SlashCommand, len(infos))
	for i, c := range infos {
		out[i] = serverapi.SlashCommand{Name: c.Name, Usage: c.Usage, Description: c.Description, MCP: c.MCP}
	}
	return out
}

func hooksStatusToWire(hs tui.HooksStatus) serverapi.HooksStatus {
	out := serverapi.HooksStatus{
		Available:    hs.Available,
		Disabled:     hs.Disabled,
		HasUntrusted: hs.HasUntrusted,
		Activity:     hs.Activity,
	}
	for _, ev := range hs.Events {
		wireEv := serverapi.HookEvent{
			Name:         ev.Name,
			Description:  ev.Description,
			MatcherField: ev.MatcherField,
			Dormant:      ev.Dormant,
			DormantNote:  ev.DormantNote,
		}
		for _, m := range ev.Matchers {
			wireM := serverapi.HookMatcher{Matcher: m.Matcher}
			for _, h := range m.Hooks {
				wireM.Hooks = append(wireM.Hooks, serverapi.HookInfo{
					Display: h.Display, Type: h.Type, Timeout: h.Timeout, Source: h.Source,
				})
			}
			wireEv.Matchers = append(wireEv.Matchers, wireM)
		}
		out.Events = append(out.Events, wireEv)
	}
	return out
}

func mcpServersToWire(servers []tui.MCPServerInfo) []serverapi.MCPServer {
	out := make([]serverapi.MCPServer, 0, len(servers))
	for _, srv := range servers {
		row := serverapi.MCPServer{
			Name:       srv.Name,
			Connected:  srv.Connected,
			Connecting: srv.Connecting,
			Disabled:   srv.Disabled,
			Err:        srv.Err,
			Transport:  srv.Transport,
			Command:    srv.Command,
			Args:       srv.Args,
			URL:        srv.URL,
			ConfigPath: srv.ConfigPath,
		}
		for _, t := range srv.Tools {
			row.Tools = append(row.Tools, serverapi.MCPTool{
				Name: t.Name, FullName: t.FullName, Description: t.Description,
				Parameters: marshalToolParameters(t.Parameters),
			})
		}
		for _, p := range srv.Prompts {
			row.Prompts = append(row.Prompts, serverapi.MCPPrompt{
				Name: p.Name, FullName: p.FullName, Description: p.Description, Args: p.Args,
			})
		}
		out = append(out, row)
	}
	return out
}
