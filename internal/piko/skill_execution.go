package piko

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
)

// forkSkillAgentType maps a skill's agent field to a subagent type, accepting Claude Code's built-in names.
func forkSkillAgentType(agent string, types []string) (string, error) {
	if agent == "fork" {
		return "", errors.New(`agent "fork" is not a subagent type a skill can run as; a forked skill always starts without this conversation`)
	}
	if agent == "" || slices.Contains(types, agent) {
		return agent, nil
	}
	if strings.EqualFold(agent, "general-purpose") {
		return "", nil
	}
	for _, name := range types {
		if strings.EqualFold(name, agent) {
			return name, nil
		}
	}
	return "", fmt.Errorf("unknown agent %q; %s", agent, availableSubagentTypes(types))
}

// skillGrantGate gates a forked skill's shell injections as its own allowed-tools would, without granting them to engine's turn.
func skillGrantGate(engine *permissions.Engine, allowed []string) *permissions.Engine {
	gate := permissions.NewEngine(engine.Mode(), nil)
	gate.Follow(engine, permissions.ModeBypass)
	gate.SetRemoteTurn(engine.RemoteTurn())
	gate.AddSkillAllowedTools(allowed)
	return gate
}

// forkSkillRequest renders a context: fork skill as the whole task of a fresh subagent. The pastes args names go in after its shell placeholders run.
func forkSkillRequest(ctx context.Context, engine *permissions.Engine, workspace string, disableShell, trusted bool, types []string, s skilldef.Skill, args string, pastes []resolvedPaste, fromUser bool, baseline *gitguard.Baseline) (SubagentRequest, error) {
	agentType, err := forkSkillAgentType(s.Agent, types)
	if err != nil {
		return SubagentRequest{}, err
	}
	grants := trusted && !disableShell
	gate := engine
	if grants && len(s.AllowedTools) > 0 {
		gate = skillGrantGate(engine, s.AllowedTools)
	}
	resolved := skilldef.ResolvePrompt(s, args)
	remote, ceiling := skillOrigin(ctx, engine)
	labeled := keepPastes(resolved, renderShellInjections(ctx, workspace, resolved, newShellInjectionGateForOrigin(gate, workspace, disableShell, trusted, remote, ceiling, baseline)), args)
	if !trusted {
		labeled = untrustedSkillNotice(s) + labeled
	}
	prompt, _ := expandPastes(labeled, pastes)
	expandedArgs, _ := expandPastes(args, pastes)
	req := SubagentRequest{
		ID:          mintSubagentId(),
		Description: forkedSkillLabel(s.Name, expandedArgs),
		Prompt:      prompt,
		refText:     labeled,
		Type:        agentType,
		Background:  !s.ForegroundFork,
		FromUser:    fromUser,
		skillActivation: &SessionSkillActivation{
			Name: s.Name, Prompt: prompt, Dir: s.ResourceRoot(), ContentHash: s.ContentHash, Source: s.Source,
		},
	}
	if trusted {
		req.Model, req.Effort = s.Model, s.Effort
	}
	if grants {
		req.SkillAllowedTools = s.AllowedTools
	}
	return req, nil
}

// forkedSkillLabel names a forked skill's subagent by its invocation on one line, so the notices about it say what was asked.
func forkedSkillLabel(name, args string) string {
	return textutil.Clip(slashInvocationText(name, strings.Join(strings.Fields(args), " ")), 200)
}

// runForkedSkill starts a context: fork skill's subagent, returning its detachment notice or, when it ran inline, its report.
func (a *Agent) runForkedSkill(ctx context.Context, s skilldef.Skill, args string, fromUser bool) (string, error) {
	return a.runForkedSkillWithPastes(ctx, s, args, nil, fromUser)
}

func (a *Agent) runForkedSkillWithPastes(ctx context.Context, s skilldef.Skill, args string, pastes []resolvedPaste, fromUser bool) (string, error) {
	if a.forkedSkill == s.Name {
		return "", fmt.Errorf("skill %q is already executing in this forked context, and you are its subagent. Follow the skill body's instructions yourself rather than calling the skill again", s.Name)
	}
	if limit := max(forkedSkillMaxDepth, a.SubagentDepthLimit()); a.depth+1 > limit {
		return "", fmt.Errorf("subagent nesting limit reached (depth %d of %d), so skill %q cannot start another subagent; do its work directly", a.depth+1, limit, s.Name)
	}
	trusted := a.skillRuntime.IsTrusted(s)
	req, err := forkSkillRequest(ctx, a.engine, a.cwd(), a.disableSkillShell, trusted, a.agents.typeNames(), s, args, pastes, fromUser, a.repositoryBaseline())
	if err != nil {
		return "", err
	}
	if req.Model == "inherit" {
		req.Model = a.Model()
	}
	if req.Background && a.forkedSkillRunning(s.Name) {
		req.Background = false
	}
	out, backgrounded, err := a.runSubagent(ctx, req)
	if err != nil || backgrounded {
		return out, err
	}
	return out + subagentFollowUpNote(req.ID), nil
}

// forkedSkillMaxDepth is the subagent spawn depth cap for forked skills.
const forkedSkillMaxDepth = 3

// forkedSkillRunning reports whether a subagent is mid-task on the named forked skill, so another invocation waits instead of running beside it.
func (a *Agent) forkedSkillRunning(name string) bool {
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	children := slices.Collect(maps.Values(root.subagents))
	root.subagentsMu.Unlock()
	return slices.ContainsFunc(children, func(c *Agent) bool { return c.forkedSkill == name && c.turnActive() })
}

// forkNoticeRefText is the text notice's @file references are read from. notice shows the pastes in args expanded, so with one there only the typed words it shows count.
func forkNoticeRefText(notice, args string, pastes []resolvedPaste) string {
	if len(pastes) == 0 {
		return notice
	}
	return strings.Join(slices.DeleteFunc(strings.Fields(args), func(word string) bool { return !strings.Contains(notice, word) }), " ")
}

const forkedSkillRuns = " runs as a subagent"

// isForkedSkillTurnPrompt reports whether text is a forkedSkillTurnPrompt, which nobody typed.
func isForkedSkillTurnPrompt(text string) bool {
	name, _, ok := strings.Cut(text, forkedSkillRuns)
	return ok && strings.HasPrefix(name, "[/") && !strings.Contains(name, " ")
}

// forkedSkillTurnPrompt is what the main model reads for a forked skill invoked by prompt: the subagent does the work.
func forkedSkillTurnPrompt(name, out string, err error) string {
	if err != nil {
		return fmt.Sprintf("[/%s"+forkedSkillRuns+", which could not start: %v. Tell the user, and do not do the skill's work yourself.]", name, err)
	}
	return fmt.Sprintf("[/%s"+forkedSkillRuns+" with the skill's instructions and without this conversation. Do not do its work yourself; tell the user it is running, or relay its report below.]\n\n%s", name, out)
}

const (
	forkedSkillOpen  = "<forked_skill id="
	forkedSkillClose = "</forked_skill>"
)

// stagedForkedSkill is a forked skill invoked by prompt, held until its turn's prompt hooks have passed.
type stagedForkedSkill struct {
	marker string
	skill  skilldef.Skill
	args   string
	// pastes are the ones the turn's prompt holds expanded and args still names.
	pastes   []resolvedPaste
	fromUser bool
}

func (s *stagedForkedSkill) envelope() string {
	return forkedSkillOpen + strconv.Quote(s.marker) + ">" + s.args + forkedSkillClose
}

// unexpanded returns the arguments and the pastes still to go into them, given the arguments as the turn's prompt holds them.
func (s *stagedForkedSkill) unexpanded(args string) (string, []resolvedPaste) {
	expanded, pasted := expandPastes(s.args, s.pastes)
	switch {
	case len(pasted) == 0 || args == "":
		return args, nil
	case args == expanded:
		return s.args, s.pastes
	}
	// A prompt hook rewrote them, so any part could be pasted text: they go in whole, as one paste.
	label := serverapi.PastePlaceholder(1, args)
	return label, []resolvedPaste{{placeholder: label, inline: true, text: args}}
}

// stageForkedSkill returns the envelope the turn's prompt carries in the skill's place, around its arguments so prompt hooks see the pastes in them expanded.
func (a *Agent) stageForkedSkill(s skilldef.Skill, args string, fromUser bool) string {
	staged := &stagedForkedSkill{marker: newSkillActivationMarker(), skill: s, args: args, fromUser: fromUser}
	a.stagedFork.Store(staged)
	return staged.envelope()
}

// keepForkPastes hands pastes to the staged forked skill whose envelope prompt is.
func (a *Agent) keepForkPastes(prompt string, pastes []resolvedPaste) {
	if staged := a.stagedFork.Load(); staged != nil && staged.envelope() == prompt {
		kept := *staged
		kept.pastes = pastes
		a.stagedFork.Store(&kept)
	}
}

// runStagedFork starts staged when prompt is still its envelope, returning the turn's prompt in its place and the text its @file references are read from.
func (a *Agent) runStagedFork(ctx context.Context, staged *stagedForkedSkill, prompt string) (notice, refText string, ok bool) {
	if staged == nil {
		return "", "", false
	}
	args, ok := strings.CutPrefix(prompt, forkedSkillOpen+strconv.Quote(staged.marker)+">")
	if !ok {
		return "", "", false
	}
	if args, ok = strings.CutSuffix(args, forkedSkillClose); !ok {
		return "", "", false
	}
	args, pastes := staged.unexpanded(args)
	ctx, end := a.timeAsTools(ctx)
	defer end()
	out, err := a.runForkedSkillWithPastes(ctx, staged.skill, args, pastes, staged.fromUser)
	notice = forkedSkillTurnPrompt(staged.skill.Name, out, err)
	return notice, forkNoticeRefText(notice, args, pastes), true
}

// applySkillEffort holds a trusted inline skill's effort for the rest of the turn; a forked skill's goes to its subagent.
func (a *Agent) applySkillEffort(s skilldef.Skill, trusted bool) {
	if s.Fork || s.Effort == "" || !trusted {
		return
	}
	a.modelMu.Lock()
	a.skillEffort = s.Effort
	a.modelMu.Unlock()
}

func (a *Agent) clearSkillEffort() {
	a.modelMu.Lock()
	a.skillEffort = ""
	a.modelMu.Unlock()
}

// turnEffort is the effort this turn runs at: a skill's over the session's, as the model takes it.
func (a *Agent) turnEffort() string {
	a.modelMu.Lock()
	effort := cmp.Or(a.skillEffort, a.effort)
	a.modelMu.Unlock()
	return serverapi.ModelEffort(effort, a.SupportedEfforts())
}
