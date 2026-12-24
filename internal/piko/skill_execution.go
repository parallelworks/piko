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

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skillmeta"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
)

// applyExecutionFrontmatter reads the context, agent, background, model and effort fields; a non-empty result is why the skill is invalid.
func applyExecutionFrontmatter(s *Skill, meta skillmeta.Frontmatter) string {
	switch value := strings.TrimSpace(meta.Context); value {
	case "":
		if meta.HasContext {
			return `frontmatter field "context" must be "fork" when provided`
		}
	case "fork":
		s.Fork = true
	default:
		return fmt.Sprintf("frontmatter field \"context\" must be \"fork\", not %q", textutil.SanitizeMetadata(value))
	}
	s.Agent = textutil.SanitizeMetadata(strings.TrimSpace(meta.Agent))
	s.ForegroundFork = meta.Background != nil && !*meta.Background
	s.Model = textutil.SanitizeMetadata(strings.TrimSpace(meta.Model))
	if raw := strings.TrimSpace(meta.Effort); raw != "" {
		effort, ok := serverapi.ParseEffort(raw)
		if !ok {
			return fmt.Sprintf("frontmatter field \"effort\" must be one of %s, not %q", strings.Join(serverapi.EffortLevels(), ", "), textutil.SanitizeMetadata(raw))
		}
		s.Effort = effort
	}
	return ""
}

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

// forkSkillRequest renders a context: fork skill as the whole task of a fresh subagent.
func forkSkillRequest(ctx context.Context, engine *permissions.Engine, workspace string, disableShell, trusted bool, types []string, s Skill, args string, fromUser bool, baseline *repositoryBaseline) (SubagentRequest, error) {
	agentType, err := forkSkillAgentType(s.Agent, types)
	if err != nil {
		return SubagentRequest{}, err
	}
	grants := trusted && !disableShell
	gate := engine
	if grants && len(s.AllowedTools) > 0 {
		gate = skillGrantGate(engine, s.AllowedTools)
	}
	prompt := resolveSkillPrompt(s, args)
	remote, ceiling := skillOrigin(ctx, engine)
	prompt = renderShellInjections(ctx, workspace, prompt, newShellInjectionGateForOrigin(gate, workspace, disableShell, trusted, remote, ceiling, baseline))
	if !trusted {
		prompt = untrustedSkillNotice(s) + prompt
	}
	req := SubagentRequest{
		ID:          mintSubagentId(),
		Description: forkedSkillLabel(s.Name, args),
		Prompt:      prompt,
		Type:        agentType,
		Background:  !s.ForegroundFork,
		FromUser:    fromUser,
		skillActivation: &SessionSkillActivation{
			Name: s.Name, Prompt: prompt, Dir: s.resourceDir(), ContentHash: s.ContentHash, Source: s.Source,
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
func (a *Agent) runForkedSkill(ctx context.Context, s Skill, args string, fromUser bool) (string, error) {
	if a.forkedSkill == s.Name {
		return "", fmt.Errorf("skill %q is already executing in this forked context, and you are its subagent. Follow the skill body's instructions yourself rather than calling the skill again", s.Name)
	}
	if limit := max(forkedSkillMaxDepth, a.SubagentDepthLimit()); a.depth+1 > limit {
		return "", fmt.Errorf("subagent nesting limit reached (depth %d of %d), so skill %q cannot start another subagent; do its work directly", a.depth+1, limit, s.Name)
	}
	trusted := a.skillRuntime.IsTrusted(s)
	req, err := forkSkillRequest(ctx, a.engine, a.cwd(), a.disableSkillShell, trusted, a.agents.typeNames(), s, args, fromUser, a.repositoryBaseline())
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

// forkedSkillTurnPrompt is what the main model reads for a forked skill invoked by prompt: the subagent does the work.
func forkedSkillTurnPrompt(name, out string, err error) string {
	if err != nil {
		return fmt.Sprintf("[/%s runs as a subagent, which could not start: %v. Tell the user, and do not do the skill's work yourself.]", name, err)
	}
	return fmt.Sprintf("[/%s runs as a subagent with the skill's instructions and without this conversation. Do not do its work yourself; tell the user it is running, or relay its report below.]\n\n%s", name, out)
}

const (
	forkedSkillOpen  = "<forked_skill id="
	forkedSkillClose = "</forked_skill>"
)

// stagedForkedSkill is a forked skill invoked by prompt, held until its turn's prompt hooks have passed.
type stagedForkedSkill struct {
	marker   string
	skill    Skill
	fromUser bool
}

// stageForkedSkill returns the envelope the turn's prompt carries in the skill's place, around its arguments so pastes in them expand.
func (a *Agent) stageForkedSkill(s Skill, args string, fromUser bool) string {
	staged := &stagedForkedSkill{marker: newSkillActivationMarker(), skill: s, fromUser: fromUser}
	a.stagedFork.Store(staged)
	return forkedSkillOpen + strconv.Quote(staged.marker) + ">" + args + forkedSkillClose
}

// runStagedFork starts the staged forked skill when prompt is still its envelope, returning the turn's prompt in its place.
func (a *Agent) runStagedFork(ctx context.Context, prompt string) (string, bool) {
	if !strings.HasPrefix(prompt, forkedSkillOpen) {
		return "", false
	}
	staged := a.stagedFork.Swap(nil)
	if staged == nil {
		return "", false
	}
	args, ok := strings.CutPrefix(prompt, forkedSkillOpen+strconv.Quote(staged.marker)+">")
	if !ok {
		return "", false
	}
	if args, ok = strings.CutSuffix(args, forkedSkillClose); !ok {
		return "", false
	}
	ctx, end := a.timeAsTools(ctx)
	defer end()
	out, err := a.runForkedSkill(ctx, staged.skill, args, staged.fromUser)
	return forkedSkillTurnPrompt(staged.skill.Name, out, err), true
}

// applySkillEffort holds a trusted inline skill's effort for the rest of the turn; a forked skill's goes to its subagent.
func (a *Agent) applySkillEffort(s Skill, trusted bool) {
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
