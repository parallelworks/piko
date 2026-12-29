package piko

import (
	"context"
	"encoding/json"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
)

// uncheckedAskPathsReason confirms a command whose paths piko can't all read while an ask rule on paths could cover one.
const uncheckedAskPathsReason = "names paths piko can't check against the ask rules"

func newPathAsks(engine *permissions.Engine, workspace string) pathRules {
	if engine == nil {
		return nil
	}
	return anchorPathRules(engine.Asklist().PathRules(), workspace)
}

// askPath asks before a file tool touches a path an ask rule covers, as requested or as resolved; neither bypass, a hook's allow nor the reviewer answers it. It returns escaped still to settle, or nil after a person's yes: that prompt names the resolved path, so a link can't hide where it leads, while a hook is never shown it.
func (w *workspaceAccess) askPath(ctx context.Context, tool string, rawArgs json.RawMessage, workspace string, kind accessKind, requested, resolved string, escaped error) (deny string, outside, err error) {
	if w == nil || hooks.AskAnswered(ctx) {
		return "", escaped, nil
	}
	requested = fspath.Abs(workspace, requested)
	d, _, ok := newPathAsks(w.engine, workspace).match(kind, requested, resolved)
	if !ok {
		return "", escaped, nil
	}
	reason := permissions.AskReason(d.rule)
	if deny, settled := w.hookDecision(ctx, tool, rawArgs, reason, tool+" "+requested); settled {
		return deny, escaped, nil
	}
	if w.confirm == nil {
		return "Error: " + tool + " requires confirmation but cannot prompt in this mode — " + reason + ".", escaped, nil
	}
	if err := w.prompt(ctx, tool, resolved, reason); err != nil {
		return "", escaped, err
	}
	return "", nil, nil
}

// shellAsk is why the ask rules confirm a command: one names it or a path it names, or could where a part is only known when it runs; "" when none does.
func shellAsk(engine *permissions.Engine, command string, overrides map[string]string, workspace, workdir string) string {
	ask := engine.Asklist()
	if reason, ok := ask.Asks("Bash", permissions.BashInput(command)); ok {
		return reason
	}
	return joinReasons([]string{ask.Unchecked(command, overrides), shellPathAsk(engine, command, overrides, workspace, workdir)})
}

// shellPathAsk is why the ask rules on paths confirm a command: one covers a path it names, or paths only known as it runs could be covered; "" when neither.
func shellPathAsk(engine *permissions.Engine, command string, overrides map[string]string, workspace, workdir string) string {
	as := newPathAsks(engine, workspace)
	if len(as) == 0 {
		return ""
	}
	hit, open := as.shellMatch(command, overrides, shellscan.Read(command, workdir, overrides), workdir, shellAccess(command))
	switch {
	case hit.ok:
		return permissions.AskReason(hit.rule.rule)
	case open:
		return uncheckedAskPathsReason
	}
	return ""
}
