package piko

import (
	"encoding/json"
	"slices"

	"github.com/parallelworks/piko/internal/prdetect"
)

func openedPullRequests(tool string, rawArgs json.RawMessage, output string, ownBranch func() string) []string {
	if tool != "Bash" {
		return nil
	}
	var args bashArgs
	if json.Unmarshal(rawArgs, &args) != nil {
		return nil
	}
	return prdetect.Opened(args.Command, output, ownBranch)
}

// recordPullRequest links the session to pull requests it opened; a subagent's links the session it was spawned in.
func (a *Agent) recordPullRequest(urls ...string) {
	id := a.sessionId
	if a.parentRoot != nil {
		id = a.rootSessionId
	}
	if id == "" || len(urls) == 0 {
		return
	}
	changed, err := updateSessionView(id, func(v *SessionView) {
		for _, url := range urls {
			if !slices.Contains(v.PullRequests, url) {
				v.PullRequests = append(v.PullRequests, url)
			}
		}
	})
	if notify := a.subagentRoot().onPullRequest; err == nil && changed && notify != nil {
		notify(id)
	}
}
