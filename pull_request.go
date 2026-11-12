package code

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

var pullRequestURL = regexp.MustCompile(`https://github\.com/([\w.-]+)/([\w.-]+)/pull/(\d+)`)

// openedPullRequest is the URL a successful Bash `gh pr create` printed, "" for any other call.
func openedPullRequest(tool string, rawArgs json.RawMessage, output string) string {
	if tool != "Bash" {
		return ""
	}
	var args bashArgs
	if json.Unmarshal(rawArgs, &args) != nil || !runsPullRequestCreate(args.Command) {
		return ""
	}
	// A create that fails because the branch has a PR prints that PR, which may be another session's.
	if _, _, failed := serverapi.BashExitCode(output); failed {
		return ""
	}
	// gh prints a created PR on stdout; the URL on stderr is the PR a failed create found.
	stdout, _, _ := strings.Cut("\n"+output, "\nSTDERR:\n")
	// gh prints the new PR on a line of its own and last, after anything a compound command's earlier steps printed.
	var url string
	for line := range strings.Lines(stdout) {
		if line = strings.TrimSpace(line); plainPullRequestURL.MatchString(line) {
			url = line
		}
	}
	return url
}

// runsPullRequestCreate reports a command that runs `gh pr create`, not one that only mentions it, as a grep pattern or a script's text does.
func runsPullRequestCreate(command string) bool {
	return slices.ContainsFunc(permissions.Commands(command), func(words []string) bool {
		return filepath.Base(words[0]) == "gh" && ghPRCreate(words[1:])
	})
}

// ghPRCreate reports gh arguments naming `pr create` or its `new` alias, with flags such as -R owner/repo before either word.
func ghPRCreate(args []string) bool {
	var verbs []string
	for i := 0; i < len(args) && len(verbs) < 2; i++ {
		switch a := args[i]; {
		case a == "-R" || a == "--repo":
			i++
		case !strings.HasPrefix(a, "-"):
			verbs = append(verbs, a)
		}
	}
	return len(verbs) == 2 && verbs[0] == "pr" && (verbs[1] == "create" || verbs[1] == "new")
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
