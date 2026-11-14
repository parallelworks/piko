package code

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// openedPullRequests are the URLs successful Bash `gh pr create`, `glab mr create` or pushes with GitLab's merge_request.create option printed, nil for any other call.
func openedPullRequests(tool string, rawArgs json.RawMessage, output string) []string {
	if tool != "Bash" {
		return nil
	}
	var args bashArgs
	if json.Unmarshal(rawArgs, &args) != nil {
		return nil
	}
	forges, pushes := pullRequestCreates(args.Command)
	if len(forges) == 0 && !pushes {
		return nil
	}
	// A create that fails because the branch has a PR prints that PR, which may be another session's.
	if _, _, failed := serverapi.BashExitCode(output); failed {
		return nil
	}
	// gh prints a created PR on stdout; the URL on stderr is the PR a failed create found.
	stdout, _, _ := strings.Cut("\n"+output, "\nSTDERR:\n")
	// gh and glab print each new PR on a line of its own and last, so a forge's n creates take its last n URLs. n counts the creates the command names, not those that run: one an || or if skips lets an earlier step's URL in, and one a loop repeats links only the last PR.
	left := make(map[string]int)
	for _, forge := range forges {
		left[forge]++
	}
	lines := slices.Collect(strings.Lines(stdout))
	var urls []string
	for i, line := range slices.Backward(lines) {
		line = strings.TrimSpace(line)
		if ref, ok := serverapi.ParsePullRequestURL(line); ok && left[ref.Forge] > 0 {
			left[ref.Forge]--
			// With stderr folded into stdout, a create that found the branch's existing PR prints it here: it uses up that create but isn't linked.
			if i == 0 || !strings.HasSuffix(strings.TrimSpace(lines[i-1]), "already exists:") {
				urls = append(urls, line)
			}
		}
	}
	slices.Reverse(urls)
	if len(urls) == 0 && pushes {
		if url := pushedMergeRequest(output); url != "" {
			urls = []string{url}
		}
	}
	return urls
}

// pushedMergeRequest is the merge request GitLab names for a pushed branch: the one the create option opened, or the one the branch had. git relays the server's lines after "remote:", on stderr.
func pushedMergeRequest(output string) string {
	var url string
	named := false
	for line := range strings.Lines(output) {
		text, remote := strings.CutPrefix(strings.TrimSpace(line), "remote:")
		text = strings.TrimSpace(text)
		if ref, ok := serverapi.ParsePullRequestURL(text); named && remote && ok && ref.Forge == serverapi.ForgeGitLab {
			url = text
		}
		named = remote && strings.HasPrefix(text, "View merge request for ")
	}
	return url
}

// pullRequestCreates is the forges a command runs `gh pr create` or `glab mr create` for, and whether it pushes with GitLab's merge_request.create option; a command that only mentions one, as a grep pattern or a script's text does, runs none.
func pullRequestCreates(command string) (forges []string, pushes bool) {
	for _, words := range permissions.Commands(command) {
		switch cli, args := filepath.Base(words[0]), words[1:]; {
		case cli == "gh" && namesCreate(args, "pr"):
			forges = append(forges, serverapi.ForgeGitHub)
		case cli == "glab" && namesCreate(args, "mr"):
			forges = append(forges, serverapi.ForgeGitLab)
		case cli == "git" && pushCreatesMergeRequest(args):
			pushes = true
		}
	}
	return forges, pushes
}

// pushCreatesMergeRequest reports git arguments that push with the option merge_request.create or its short form mr.create, given to push or as push.pushOption.
func pushCreatesMergeRequest(args []string) bool {
	creates := false
	option := func(value string) {
		name, _, _ := strings.Cut(value, "=")
		creates = creates || name == "merge_request.create" || name == "mr.create"
	}
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		if !permissions.GitGlobalFlagTakesValue(args[i]) || i+1 == len(args) {
			continue
		}
		i++
		if key, value, ok := strings.Cut(args[i], "="); ok && args[i-1] == "-c" && strings.EqualFold(key, "push.pushOption") {
			option(value)
		}
	}
	if i >= len(args) || args[i] != "push" {
		return false
	}
	for i++; i < len(args) && args[i] != "--"; i++ {
		switch a := args[i]; {
		case a == "-o" || a == "--push-option":
			if i++; i < len(args) {
				option(args[i])
			}
		case strings.HasPrefix(a, "--push-option="):
			option(strings.TrimPrefix(a, "--push-option="))
		case strings.HasPrefix(a, "-o"):
			option(a[2:])
		}
	}
	return creates
}

// namesCreate reports CLI arguments naming `<noun> create` or its `new` alias, with flags such as -R owner/repo before either word.
func namesCreate(args []string, noun string) bool {
	var verbs []string
	for i := 0; i < len(args) && len(verbs) < 2; i++ {
		switch a := args[i]; {
		case a == "-R" || a == "--repo":
			i++
		case !strings.HasPrefix(a, "-"):
			verbs = append(verbs, a)
		}
	}
	return len(verbs) == 2 && verbs[0] == noun && (verbs[1] == "create" || verbs[1] == "new")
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
