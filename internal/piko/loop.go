package piko

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/regularfile"
)

const maxLoopPromptBytes = 25_000

const builtInLoopPrompt = `Continue any unfinished work from the conversation. Then tend to the current branch's pull request by addressing review comments, failed CI runs, and merge conflicts. If nothing is pending, run a focused cleanup pass such as a bug hunt or simplification. Do not start unrelated initiatives. Only take irreversible actions when they continue work already authorized in the conversation.`

const loopDirective = `# Loop

Interpret the arguments below as an optional interval and optional prompt.

- An interval is a leading token such as %[1]s30s%[1]s, %[1]s5m%[1]s, %[1]s2h%[1]s, or %[1]s1d%[1]s, or a trailing %[1]severy N seconds/minutes/hours/days%[1]s clause.
- With an interval, use %[1]sCronCreate%[1]s to create a recurring fixed task. Convert it to the closest clean five-field cron schedule. Round seconds up to one minute and tell the user about any rounding. The scheduled prompt is the supplied prompt, never these instructions.
- Without an interval, create a self-paced loop by calling %[1]sScheduleWakeup%[1]s with %[1]sdelay_minutes: 1%[1]s and the supplied prompt. During each later iteration, call %[1]sScheduleWakeup%[1]s again with a delay from 1 to 60 minutes and briefly state the delay and reason, or call it with %[1]sstop: true%[1]s when complete.
- When no prompt was supplied, use the maintenance prompt after DEFAULT PROMPT below. An interval followed by no other text also uses it.
- Confirm the mode, cadence or initial delay, and task ID when applicable.

ARGUMENTS:
%[2]s

DEFAULT PROMPT:
%[3]s`

// handleLoop renders the directive that drives /loop. It is a built-in rather
// than a skill so the name stays reserved: an untrusted repo must not be able
// to define a skill that intercepts the session's scheduler.
func handleLoop(_ context.Context, agent *Agent, args string) (string, error) {
	if env.CronDisabled() {
		return "", errors.New("scheduled tasks are disabled")
	}
	return fmt.Sprintf(loopDirective, "`", strings.TrimSpace(args), loopDefaultPrompt(cmp.Or(agent, &Agent{}))), nil
}

// loopDefaultPrompt is the workspace's loop.md, the user's or the built-in one. The workspace's follows the rules for an @file: a link may not lead outside.
func loopDefaultPrompt(agent *Agent) string {
	paths := []string{filepath.Join(agent.workspace, ".claude", "loop.md")}
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths, filepath.Join(home, ".claude", "loop.md"))
	}
	denials := newPathDenials(agent.engine, agent.workspace)
	for i, path := range paths {
		resolved := fspath.CanonicalizeAncestor(path)
		reason := denials.refRefused(agent.workspace, path, resolved)
		if reason == "" && i == 0 && !fspath.Within(fspath.Canonicalize(agent.workspace), resolved) && !agent.approvedReadDirs.contains(resolved) {
			reason = leadsOutsideReason
		}
		if reason != "" {
			if _, err := os.Stat(path); err == nil {
				agent.announce(unattachedNotice(path, reason))
			}
			continue
		}
		if data, ok := regularfile.ReadCapped(resolved, maxLoopPromptBytes); ok && strings.TrimSpace(string(data)) != "" {
			return string(data)
		}
	}
	return builtInLoopPrompt
}
