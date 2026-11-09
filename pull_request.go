package code

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

var (
	pullRequestURL = regexp.MustCompile(`https://github\.com/[\w.-]+/[\w.-]+/pull/\d+`)
	// ghPRCreate matches `gh pr create` and its `new` alias, with flags such as -R owner/repo before either word.
	ghPRCreate = regexp.MustCompile(`\bgh\s+(?:-\S+(?:\s+[^-\s]\S*)?\s+)*pr\s+(?:-\S+(?:\s+[^-\s]\S*)?\s+)*(?:create|new)\b`)
)

// openedPullRequest is the URL a successful Bash `gh pr create` printed, "" for any other call.
func openedPullRequest(tool string, rawArgs json.RawMessage, output string) string {
	if tool != "Bash" {
		return ""
	}
	var args bashArgs
	if json.Unmarshal(rawArgs, &args) != nil || !ghPRCreate.MatchString(args.Command) {
		return ""
	}
	// A create that fails because the branch has a PR prints that PR, which may be another session's.
	if _, _, failed := serverapi.BashExitCode(output); failed {
		return ""
	}
	// gh prints a created PR on stdout; the URL on stderr is the PR a failed create found.
	stdout, _, _ := strings.Cut("\n"+output, "\nSTDERR:\n")
	urls := pullRequestURL.FindAllString(stdout, -1)
	if len(urls) == 0 {
		return ""
	}
	// gh prints the new PR last, after anything a compound command's earlier steps printed.
	return urls[len(urls)-1]
}

// recordPullRequest links the session to a pull request it opened; a subagent's links the session it was spawned in.
func (a *Agent) recordPullRequest(url string) {
	id := a.sessionId
	if a.parentRoot != nil {
		id = a.rootSessionId
	}
	if id == "" {
		return
	}
	changed, err := updateSessionView(id, func(v *SessionView) {
		if !slices.Contains(v.PullRequests, url) {
			v.PullRequests = append(v.PullRequests, url)
		}
	})
	if notify := a.subagentRoot().onPullRequest; err == nil && changed && notify != nil {
		notify(id)
	}
}
