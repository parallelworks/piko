package piko

import (
	"encoding/json"
	"slices"

	"github.com/parallelworks/piko/internal/prdetect"
	"github.com/parallelworks/piko/internal/prstatus"
	"github.com/parallelworks/piko/serverapi"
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
	id := a.SessionId()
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

// Tests swap this so listing a session never runs gh or glab.
var lookupPullRequestState = prstatus.Lookup

// sharePullRequestStates keeps every session linking the same pull request in step,
// whether a page asked for its status or a listing triggered a background refresh.
func (s *appServer) sharePullRequestStates(statuses []serverapi.PullRequestStatus) {
	known := slices.DeleteFunc(slices.Clone(statuses), func(s serverapi.PullRequestStatus) bool { return s.State == "" })
	if len(known) == 0 {
		return
	}
	dir, entries, err := readSessionDir()
	if err != nil {
		return
	}
	var changed []string
	for id, v := range viewsIn(dir, entries) {
		links := slices.ContainsFunc(known, func(s serverapi.PullRequestStatus) bool {
			return slices.Contains(v.PullRequests, s.URL)
		})
		if links && storePullRequestStates(id, known) {
			changed = append(changed, id)
		}
	}
	if len(changed) > 0 {
		slices.Sort(changed)
		s.lists.notify(changed...)
	}
}

// storePullRequestStates keeps each known state of a pull request the session still links, reporting whether any changed.
func storePullRequestStates(id string, statuses []serverapi.PullRequestStatus) bool {
	changed, err := updateSessionView(id, func(v *SessionView) {
		for _, status := range statuses {
			if status.State == "" || !slices.Contains(v.PullRequests, status.URL) {
				continue
			}
			if v.PullRequestStates == nil {
				v.PullRequestStates = map[string]string{}
			}
			v.PullRequestStates[status.URL] = status.State
		}
	})
	return err == nil && changed
}
