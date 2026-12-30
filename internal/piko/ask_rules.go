package piko

import (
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
