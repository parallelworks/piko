package code

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"golang.org/x/sync/singleflight"
)

const (
	// pullRequestStatusTTL keeps a page left open from running gh or glab on every poll.
	pullRequestStatusTTL     = time.Minute
	pullRequestLookupTimeout = 10 * time.Second
)

type pullRequestStatusEntry struct {
	state   string
	checked time.Time
}

// fresh reports whether the state still stands without asking again; a merged or closed one stands as long as a listing trusts it.
func (e pullRequestStatusEntry) fresh() bool {
	if e.state == serverapi.PullRequestMerged || e.state == serverapi.PullRequestClosed {
		after, ok := pullRequestRecheck(e.state)
		return !ok || time.Since(e.checked) < after
	}
	return time.Since(e.checked) < pullRequestStatusTTL
}

type pullRequestStatusCache struct {
	lookup func(ctx context.Context, url string) string
	group  singleflight.Group
	mu     sync.Mutex
	known  map[string]pullRequestStatusEntry
}

func newPullRequestStatusCache(lookup func(ctx context.Context, url string) string) *pullRequestStatusCache {
	return &pullRequestStatusCache{lookup: lookup, known: map[string]pullRequestStatusEntry{}}
}

func (c *pullRequestStatusCache) state(ctx context.Context, url string) string {
	c.mu.Lock()
	entry, ok := c.known[url]
	c.mu.Unlock()
	if ok && entry.fresh() {
		return entry.state
	}
	state, _, _ := c.group.Do(url, func() (any, error) {
		state := c.lookup(ctx, url)
		if state == "" {
			state = entry.state
		}
		c.mu.Lock()
		c.known[url] = pullRequestStatusEntry{state: state, checked: time.Now()}
		c.mu.Unlock()
		return state, nil
	})
	return state.(string)
}

// remember takes the merged states a session already stored, so a restarted daemon does not ask about them again.
func (c *pullRequestStatusCache) remember(states map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for url, state := range states {
		if _, ok := c.known[url]; !ok && state == serverapi.PullRequestMerged {
			c.known[url] = pullRequestStatusEntry{state: state, checked: time.Now()}
		}
	}
}

func (c *pullRequestStatusCache) statuses(ctx context.Context, urls []string) []serverapi.PullRequestStatus {
	out := make([]serverapi.PullRequestStatus, len(urls))
	var wg sync.WaitGroup
	for i, url := range urls {
		out[i].URL = url
		wg.Go(func() { out[i].State = c.state(ctx, url) })
	}
	wg.Wait()
	return out
}

// cliPullRequestState asks gh or glab, whose login on this machine opened the pull request, so no token passes through here.
func cliPullRequestState(ctx context.Context, prURL string) string {
	// The URL comes from a file on disk and becomes an argument.
	ref, ok := serverapi.ParsePullRequestURL(prURL)
	if !ok {
		return ""
	}
	// Requests share this lookup, so it must outlive the one that started it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pullRequestLookupTimeout)
	defer cancel()
	if ref.Forge == serverapi.ForgeGitLab {
		return glabMergeRequestState(ctx, ref)
	}
	return ghPullRequestState(ctx, prURL)
}

func ghPullRequestState(ctx context.Context, prURL string) string {
	out, err := exec.CommandContext(ctx, "gh", "pr", "view", prURL, "--json", "state,isDraft").Output()
	if err != nil {
		return ""
	}
	var pr struct {
		State   string `json:"state"`
		IsDraft bool   `json:"isDraft"`
	}
	if json.Unmarshal(out, &pr) != nil {
		return ""
	}
	switch pr.State {
	case "OPEN":
		// A closed or merged draft keeps its state.
		if pr.IsDraft {
			return serverapi.PullRequestDraft
		}
		return serverapi.PullRequestOpen
	case "MERGED":
		return serverapi.PullRequestMerged
	case "CLOSED":
		return serverapi.PullRequestClosed
	}
	return ""
}

// glabDefaultHostEnv are the variables that speak for glab's default host alone: its logins, where its API is, and the CI auto-login that reads both from a job's variables.
var glabDefaultHostEnv = []string{
	"GITLAB_TOKEN", "GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN", "GLAB_IS_OAUTH2", "JOB_TOKEN", "CI_JOB_TOKEN",
	"GITLAB_API_HOST", "GLAB_API_PROTOCOL", "API_PROTOCOL", "GITLAB_SUBFOLDER",
	"GLAB_ENABLE_CI_AUTOLOGIN",
}

func speaksForGlabDefaultHost(assignment string) bool {
	name, value, _ := strings.Cut(assignment, "=")
	return value != "" && slices.Contains(glabDefaultHostEnv, name)
}

// glabHostKey is a host as GITLAB_HOST, glab's configuration or a URL spells it, reduced to what names one server: no case, no path, and no port where it is the scheme's own. glab assumes https.
func glabHostKey(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if !strings.Contains(host, "://") {
		host = "https://" + host
	}
	u, err := url.Parse(host)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		port = ""
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// glabLookup is the glab calls of one merge request lookup, which share a directory and a deadline.
type glabLookup struct {
	ctx context.Context
	dir string
	// defaultHost is glab's default host once asked; "" trusts no host, as when glab could not say.
	defaultHost string
	asked       bool
}

// command is a glab call about target, a GitLab host with the port its URL names, or "" for glab's own default host.
func (l *glabLookup) command(target string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(l.ctx, "glab", args...)
	// glab reads .git/glab-cli/config.yml of the repository it starts in, and an api_host there sends a named host's login elsewhere.
	cmd.Dir = l.dir
	env := os.Environ()
	// glab hands the environment's login to hosts other than its default: any a call names in 1.124, and still any it has a login stored for in 1.130.
	if target != "" && slices.ContainsFunc(env, speaksForGlabDefaultHost) && !l.isDefaultHost(target) {
		env = slices.DeleteFunc(env, speaksForGlabDefaultHost)
	}
	// Where git finds no repository glab reads .git under its directory, so that is an empty one as well.
	cmd.Env = append(env, "GIT_DIR="+os.DevNull)
	return cmd
}

func (l *glabLookup) isDefaultHost(target string) bool {
	if !l.asked {
		l.asked = true
		// glab picks among three variables, a CI job's and two files; asking it keeps that order its own.
		if out, err := l.command("", "config", "get", "host").Output(); err == nil {
			host := strings.TrimSpace(string(out))
			if host == "" {
				host = "gitlab.com"
			}
			l.defaultHost = glabHostKey(host)
		}
	}
	return l.defaultHost != "" && l.defaultHost == glabHostKey(target)
}

// glabMergeRequestState reads GitLab's API through glab, since only a recent glab takes a merge request's URL.
func glabMergeRequestState(ctx context.Context, ref serverapi.PullRequestRef) string {
	// Not in the temp folder, where a sandboxed command could plant the .git/glab-cli/config.yml glab reads here.
	dir, err := appdirs.MkdirStateTemp("code-glab", "")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(dir)
	glab := glabLookup{ctx: ctx, dir: dir}
	path := "projects/" + url.PathEscape(ref.Repo) + "/merge_requests/" + ref.Number
	var out []byte
	if ref.Port != "" {
		// --hostname takes no port, so a server on a port of its own is asked as the default host.
		host := ref.Host + ":" + ref.Port
		cmd := glab.command(host, "api", path)
		cmd.Env = append(cmd.Env, "GITLAB_HOST="+host)
		out, err = cmd.Output()
	}
	if ref.Port == "" || err != nil {
		// A login stored under the host alone reaches its port through that login's api_host.
		out, err = glab.command(ref.Host, "api", "--hostname="+ref.Host, path).Output()
	}
	if err != nil {
		return ""
	}
	var mr struct {
		State string `json:"state"`
		Draft bool   `json:"draft"`
	}
	if json.Unmarshal(out, &mr) != nil {
		return ""
	}
	switch mr.State {
	case "opened":
		if mr.Draft {
			return serverapi.PullRequestDraft
		}
		return serverapi.PullRequestOpen
	case "merged":
		return serverapi.PullRequestMerged
	case "closed":
		return serverapi.PullRequestClosed
	}
	// "locked" is a merge under way: the last state stands until the next look.
	return ""
}
