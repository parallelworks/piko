package serverapi

import "regexp"

// The forges whose pull requests a session links; GitLab's merge requests count as pull requests.
const (
	ForgeGitHub = "github"
	ForgeGitLab = "gitlab"
)

var (
	githubPullRequestURL = regexp.MustCompile(`^https://github\.com/([\w.-]+/[\w.-]+)/pull/(\d+)$`)
	// A GitLab project sits under any depth of groups, on gitlab.com or a server of the organization's own.
	gitlabMergeRequestURL = regexp.MustCompile(`^https?://([a-zA-Z0-9][\w.-]*)(?::(\d+))?/([\w.-]+(?:/[\w.-]+)+)/-/merge_requests/(\d+)$`)
)

// PullRequestRef is what a pull request's URL names.
type PullRequestRef struct {
	Forge string
	// Host is the forge's server without Port, which is "" for a URL that names none.
	Host string
	Port string
	// Repo is owner/repo, or a GitLab project's path with its groups.
	Repo   string
	Number string
}

// ParsePullRequestURL admits only a plain pull request URL: the value comes from a file or a peer daemon and reaches the terminal and a command's arguments.
func ParsePullRequestURL(url string) (PullRequestRef, bool) {
	if m := githubPullRequestURL.FindStringSubmatch(url); m != nil {
		return PullRequestRef{Forge: ForgeGitHub, Host: "github.com", Repo: m[1], Number: m[2]}, true
	}
	if m := gitlabMergeRequestURL.FindStringSubmatch(url); m != nil {
		return PullRequestRef{Forge: ForgeGitLab, Host: m[1], Port: m[2], Repo: m[3], Number: m[4]}, true
	}
	return PullRequestRef{}, false
}

// Label is the reference as its forge writes it: owner/repo#number, or group/project!number.
func (r PullRequestRef) Label() string {
	if r.Forge == ForgeGitLab {
		return r.Repo + "!" + r.Number
	}
	return r.Repo + "#" + r.Number
}

// Noun is what the forge calls it.
func (r PullRequestRef) Noun() string {
	if r.Forge == ForgeGitLab {
		return "merge request"
	}
	return "pull request"
}
