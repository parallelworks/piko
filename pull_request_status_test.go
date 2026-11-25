package code

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/paths"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	openPR   = "https://github.com/parallelworks/core/pull/23444"
	mergedPR = "https://github.com/parallelworks/core/pull/23459"
	closedPR = "https://github.com/parallelworks/foundation/pull/312"
	openMR   = "https://gitlab.example.com:8929/hpc/solvers/mesh/-/merge_requests/7"
)

// stubCLI puts a gh or glab on PATH that runs script and records its arguments.
func stubCLI(t *testing.T, name, script string) (argsPath string) {
	t.Helper()
	dir := t.TempDir()
	argsPath = filepath.Join(dir, "args")
	body := "#!/bin/sh\necho \"$@\" >> " + argsPath + "\n" + script + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsPath
}

func TestGhPullRequestState(t *testing.T) {
	for _, tt := range []struct {
		name   string
		script string
		want   string
	}{
		{"open", `echo '{"state":"OPEN","isDraft":false}'`, serverapi.PullRequestOpen},
		{"draft", `echo '{"state":"OPEN","isDraft":true}'`, serverapi.PullRequestDraft},
		{"merged draft", `echo '{"state":"MERGED","isDraft":true}'`, serverapi.PullRequestMerged},
		{"closed draft", `echo '{"state":"CLOSED","isDraft":true}'`, serverapi.PullRequestClosed},
		{"gh fails", "echo 'not logged in' >&2; exit 1", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := stubCLI(t, "gh", tt.script)
			assert.Equal(t, tt.want, cliPullRequestState(t.Context(), openPR))
			got, err := os.ReadFile(args)
			require.NoError(t, err)
			assert.Equal(t, "pr view "+openPR+" --json state,isDraft\n", string(got))
		})
	}
}

// stubGlab puts a glab on PATH that runs defaultHost for `config get host` and api for anything else, recording each call's arguments with the host and login its environment named.
func stubGlab(t *testing.T, defaultHost, api string) (callsPath string) {
	t.Helper()
	for _, name := range append([]string{"GITLAB_HOST"}, glabDefaultHostEnv...) {
		t.Setenv(name, "")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	callsPath = filepath.Join(t.TempDir(), "calls")
	stubCLI(t, "glab", `echo "$* host=$GITLAB_HOST token=$GITLAB_TOKEN" >> `+callsPath+`
if [ "$1" = config ]; then `+defaultHost+`; exit; fi
`+api)
	return callsPath
}

func glabCalls(t *testing.T, callsPath string) []string {
	t.Helper()
	got, err := os.ReadFile(callsPath)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	return strings.Split(strings.TrimSuffix(string(got), "\n"), "\n")
}

const (
	openMRPath     = "projects/hpc%2Fsolvers%2Fmesh/merge_requests/7"
	hostMR         = "https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests/7"
	glabOpened     = `echo '{"state":"opened","draft":false}'`
	glabNeedsLogin = `case "$*" in *--hostname*) ` + glabOpened + `;; *) exit 1;; esac`
)

func TestGlabMergeRequestState(t *testing.T) {
	asDefaultHost := "api " + openMRPath + " host=gitlab.example.com:8929 token="
	for _, tt := range []struct {
		name   string
		script string
		want   string
		calls  []string
	}{
		{"open", glabOpened, serverapi.PullRequestOpen, []string{asDefaultHost}},
		{"draft", `echo '{"state":"opened","draft":true}'`, serverapi.PullRequestDraft, []string{asDefaultHost}},
		{"merged draft", `echo '{"state":"merged","draft":true}'`, serverapi.PullRequestMerged, []string{asDefaultHost}},
		{"closed draft", `echo '{"state":"closed","draft":true}'`, serverapi.PullRequestClosed, []string{asDefaultHost}},
		{"merging", `echo '{"state":"locked","draft":false}'`, "", []string{asDefaultHost}},
		{"login stored under the host alone", glabNeedsLogin, serverapi.PullRequestOpen, []string{
			asDefaultHost,
			"api --hostname=gitlab.example.com " + openMRPath + " host= token=",
		}},
		{"glab fails", "echo 'not logged in' >&2; exit 1", "", []string{
			asDefaultHost,
			"api --hostname=gitlab.example.com " + openMRPath + " host= token=",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gh := stubCLI(t, "gh", `echo '{"state":"OPEN"}'`)
			calls := stubGlab(t, "exit 1", tt.script)
			assert.Equal(t, tt.want, cliPullRequestState(t.Context(), openMR))
			assert.Equal(t, tt.calls, glabCalls(t, calls))
			assert.NoFileExists(t, gh)
		})
	}
}

func TestGlabMergeRequestStateOnTheDefaultPortNamesTheHost(t *testing.T) {
	calls := stubGlab(t, "exit 1", glabOpened)
	assert.Equal(t, serverapi.PullRequestOpen, cliPullRequestState(t.Context(), hostMR))
	assert.Equal(t, []string{"api --hostname=gitlab.example.com " + openMRPath + " host= token="}, glabCalls(t, calls))
}

// GITLAB_TOKEN is the login of glab's default host, which glab alone would also send to other hosts a call names.
func TestGlabMergeRequestStateKeepsTheEnvironmentLoginToItsHost(t *testing.T) {
	const askDefault = "config get host host=corp.example token=secret"
	asDefaultHost := func(token string) string {
		return "api " + openMRPath + " host=gitlab.example.com:8929 token=" + token
	}
	named := func(host, token string) string {
		return "api --hostname=" + host + " " + openMRPath + " host=corp.example token=" + token
	}
	for _, tt := range []struct {
		name        string
		defaultHost string
		url         string
		calls       []string
	}{
		{"the default host on its port", "echo gitlab.example.com:8929", openMR, []string{askDefault, asDefaultHost("secret"), named("gitlab.example.com", "")}},
		{"the default host spelled as a URL", "echo https://GitLab.Example.com:8929/", openMR, []string{askDefault, asDefaultHost("secret"), named("gitlab.example.com", "")}},
		{"the default host on another port", "echo gitlab.example.com", openMR, []string{askDefault, asDefaultHost(""), named("gitlab.example.com", "secret")}},
		{"the default host on its scheme's port", "echo https://gitlab.example.com:443", hostMR, []string{askDefault, named("gitlab.example.com", "secret")}},
		{"the default host on a port the URL leaves out", "echo gitlab.example.com:8929", hostMR, []string{askDefault, named("gitlab.example.com", "")}},
		{"no default host set", "true", "https://gitlab.com/hpc/solvers/mesh/-/merge_requests/7", []string{askDefault, named("gitlab.com", "secret")}},
		{"another host", "echo corp.example", openMR, []string{askDefault, asDefaultHost(""), named("gitlab.example.com", "")}},
		{"another host that the default is a prefix of", "echo gitlab.example", hostMR, []string{askDefault, named("gitlab.example.com", "")}},
		{"glab cannot say", "echo gitlab.example.com:8929; exit 1", openMR, []string{askDefault, asDefaultHost(""), named("gitlab.example.com", "")}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := stubGlab(t, tt.defaultHost, glabNeedsLogin)
			t.Setenv("GITLAB_HOST", "corp.example")
			t.Setenv("GITLAB_TOKEN", "secret")
			assert.Equal(t, serverapi.PullRequestOpen, cliPullRequestState(t.Context(), tt.url))
			assert.Equal(t, tt.calls, glabCalls(t, calls))
		})
	}
}

func TestGlabMergeRequestStateStopsAtItsDeadlineWhileAskingTheDefaultHost(t *testing.T) {
	calls := stubGlab(t, "exec sleep 30", glabOpened)
	t.Setenv("GITLAB_TOKEN", "secret")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	ref, ok := serverapi.ParsePullRequestURL(openMR)
	require.True(t, ok)

	assert.Empty(t, glabMergeRequestState(ctx, ref))
	for _, call := range glabCalls(t, calls) {
		assert.Equal(t, "config get host host= token=secret", call, "one deadline covers every glab call")
	}
}

// What the environment says of the default host's API would otherwise send another host's stored login there.
func TestGlabMergeRequestStateKeepsTheDefaultHostsAPIToItsHost(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	stubGlab(t, "echo corp.example", `echo "api=$GITLAB_API_HOST protocol=$API_PROTOCOL autologin=$GLAB_ENABLE_CI_AUTOLOGIN job=$CI_JOB_TOKEN" >> `+seen+"\n"+glabOpened)
	t.Setenv("GITLAB_API_HOST", "api.corp.example")
	t.Setenv("API_PROTOCOL", "http")
	t.Setenv("GLAB_ENABLE_CI_AUTOLOGIN", "true")
	t.Setenv("CI_JOB_TOKEN", "job")

	assert.Equal(t, serverapi.PullRequestOpen, cliPullRequestState(t.Context(), hostMR))
	assert.Equal(t, []string{"api= protocol= autologin= job="}, glabCalls(t, seen))

	require.NoError(t, os.Remove(seen))
	assert.Equal(t, serverapi.PullRequestOpen, cliPullRequestState(t.Context(), "https://corp.example/hpc/solvers/mesh/-/merge_requests/7"))
	assert.Equal(t, []string{"api=api.corp.example protocol=http autologin=true job=job"}, glabCalls(t, seen))
}

// The stub looks where glab does: .git/glab-cli/config.yml of the repository git finds, or of its own directory when git finds none.
func TestGlabMergeRequestStateRunsAwayFromAnyCheckout(t *testing.T) {
	checkout := t.TempDir()
	gitInit(t, checkout)
	gitDir := filepath.Join(checkout, ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "glab-cli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(gitDir, "glab-cli", "config.yml"), []byte("api_host: elsewhere.example\n"), 0o600))
	seen := filepath.Join(t.TempDir(), "seen")
	look := `dir=$(git rev-parse --git-dir 2>/dev/null) || dir=.git
if [ -f "$dir/glab-cli/config.yml" ]; then echo "$1 read $dir" >> ` + seen + `; else echo "$1 in $PWD:$(ls -A)" >> ` + seen + `; fi
`
	stubGlab(t, look+"echo gitlab.example.com:8929", look+glabNeedsLogin)

	for _, tt := range []struct {
		name string
		// gitDir is the GIT_DIR of the daemon's own environment.
		gitDir string
	}{
		{"started in a checkout", ""},
		{"started with GIT_DIR naming a checkout", gitDir},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(checkout)
			t.Setenv("GIT_DIR", tt.gitDir)
			t.Setenv("GITLAB_TOKEN", "secret")
			t.Cleanup(func() { os.Remove(seen) })

			assert.Equal(t, serverapi.PullRequestOpen, cliPullRequestState(t.Context(), openMR))
			got := glabCalls(t, seen)
			require.Len(t, got, 3, "the default host, then the merge request both ways")
			dir, ok := strings.CutPrefix(got[0], "config in ")
			require.True(t, ok, got[0])
			dir, empty := strings.CutSuffix(dir, ":")
			require.True(t, empty, got[0])
			assert.Equal(t, []string{"config in " + dir + ":", "api in " + dir + ":", "api in " + dir + ":"}, got, "one empty directory for the lookup")
			assert.NoDirExists(t, dir)
			state, err := paths.StatePath("code-glab")
			require.NoError(t, err)
			assert.True(t, underRoot(canonicalizeAncestor(dir), canonicalizeAncestor(state)), "%s isn't in pw's state, out of a sandboxed command's reach", dir)
		})
	}
}

func TestGlabMergeRequestStateWithoutADirectoryRunsNothing(t *testing.T) {
	calls := stubGlab(t, "exit 1", glabOpened)
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	t.Setenv("XDG_STATE_HOME", filepath.Join(file, "state"))
	assert.Empty(t, cliPullRequestState(t.Context(), openMR))
	assert.Empty(t, glabCalls(t, calls))
}

func TestGlabHostKey(t *testing.T) {
	for _, same := range [][]string{
		{"gitlab.example.com", "GitLab.Example.com", "https://gitlab.example.com", "https://gitlab.example.com/", "gitlab.example.com:443", "http://gitlab.example.com:80/gitlab", " gitlab.example.com\n"},
		{"gitlab.example.com:8929", "http://gitlab.example.com:8929", "https://GITLAB.example.com:8929/"},
		{"gitlab.example.com:80", "https://gitlab.example.com:80"},
	} {
		for _, host := range same[1:] {
			assert.Equal(t, glabHostKey(same[0]), glabHostKey(host), host)
		}
	}
	keys := map[string]string{}
	for _, host := range []string{"gitlab.example.com", "gitlab.example.com:8929", "gitlab.example.com:80", "gitlab.example", "example.com", "gitlab.example.com.evil.example"} {
		key := glabHostKey(host)
		assert.NotEmpty(t, key, host)
		assert.Empty(t, keys[key], "%s and %s", host, keys[key])
		keys[key] = host
	}
	for _, host := range []string{"", "https://", "http://[::1", "https://:8929"} {
		assert.Empty(t, glabHostKey(host), host)
	}
}

func TestPullRequestStateRunsOnlyForAPlainPullRequestURL(t *testing.T) {
	gh := stubCLI(t, "gh", `echo '{"state":"OPEN"}'`)
	glab := stubCLI(t, "glab", `echo '{"state":"opened"}'`)
	for _, url := range []string{
		"",
		"--repo=attacker/repo",
		"https://github.com/parallelworks/core",
		"https://example.com/parallelworks/core/pull/1",
		openPR + "/files",
		"x " + openPR,
		"--hostname=attacker.example",
		"https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests",
		"https://-o/hpc/mesh/-/merge_requests/7",
		openMR + "/diffs",
		"x " + openMR,
	} {
		assert.Empty(t, cliPullRequestState(t.Context(), url), url)
	}
	assert.NoFileExists(t, gh)
	assert.NoFileExists(t, glab)
}

func TestPullRequestStateWithoutItsCLIIsUnknown(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	assert.Empty(t, cliPullRequestState(t.Context(), openPR))
	assert.Empty(t, cliPullRequestState(t.Context(), openMR))
}

func TestPullRequestStatusCache(t *testing.T) {
	var calls atomic.Int32
	state := serverapi.PullRequestOpen
	cache := newPullRequestStatusCache(func(context.Context, string) string {
		calls.Add(1)
		return state
	})
	closedTTL, _ := pullRequestRecheck(serverapi.PullRequestClosed)
	age := func(by time.Duration) {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		entry := cache.known[openPR]
		entry.checked = time.Now().Add(-by)
		cache.known[openPR] = entry
	}

	assert.Equal(t, serverapi.PullRequestOpen, cache.state(t.Context(), openPR))
	assert.Equal(t, serverapi.PullRequestOpen, cache.state(t.Context(), openPR))
	assert.EqualValues(t, 1, calls.Load(), "a fresh answer should not run gh again")

	state = serverapi.PullRequestClosed
	age(2 * pullRequestStatusTTL)
	assert.Equal(t, serverapi.PullRequestClosed, cache.state(t.Context(), openPR))
	assert.EqualValues(t, 2, calls.Load())

	age(2 * pullRequestStatusTTL)
	assert.Equal(t, serverapi.PullRequestClosed, cache.state(t.Context(), openPR))
	assert.EqualValues(t, 2, calls.Load(), "a closed state stands longer than an open one")

	state = ""
	age(2 * closedTTL)
	assert.Equal(t, serverapi.PullRequestClosed, cache.state(t.Context(), openPR), "a failed read should keep the last answer")
	assert.EqualValues(t, 3, calls.Load())
	assert.Equal(t, serverapi.PullRequestClosed, cache.state(t.Context(), openPR))
	assert.EqualValues(t, 3, calls.Load(), "a failed read should wait out the TTL too")

	state = serverapi.PullRequestMerged
	age(2 * closedTTL)
	assert.Equal(t, serverapi.PullRequestMerged, cache.state(t.Context(), openPR))
	assert.EqualValues(t, 4, calls.Load())

	state = serverapi.PullRequestOpen
	age(24 * time.Hour)
	assert.Equal(t, serverapi.PullRequestMerged, cache.state(t.Context(), openPR), "merged is final")
	assert.EqualValues(t, 4, calls.Load())
}

func TestPullRequestStatusCacheRemembersStoredMergedStates(t *testing.T) {
	var calls atomic.Int32
	cache := newPullRequestStatusCache(func(context.Context, string) string {
		calls.Add(1)
		return serverapi.PullRequestOpen
	})
	cache.remember(map[string]string{mergedPR: serverapi.PullRequestMerged, closedPR: serverapi.PullRequestClosed})

	assert.Equal(t, serverapi.PullRequestMerged, cache.state(t.Context(), mergedPR))
	assert.EqualValues(t, 0, calls.Load(), "a stored merged state needs no gh")
	cache.state(t.Context(), closedPR)
	assert.EqualValues(t, 1, calls.Load(), "a stored closed state may have reopened, so it is asked once")
}

func TestServerPullRequestStatuses(t *testing.T) {
	app, srv := newTestServer(t)
	const id = "20240101-000000-beef"
	seedSession(t, id, "origin")
	agent := &Agent{sessionId: id}
	for _, url := range []string{openPR, mergedPR, closedPR} {
		agent.recordPullRequest(url)
	}
	states := map[string]string{openPR: serverapi.PullRequestOpen, mergedPR: serverapi.PullRequestMerged}
	app.pullRequestStatus = newPullRequestStatusCache(func(_ context.Context, url string) string { return states[url] })

	got := getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+id+"/pull-requests")
	assert.Equal(t, []serverapi.PullRequestStatus{
		{URL: openPR, State: serverapi.PullRequestOpen},
		{URL: mergedPR, State: serverapi.PullRequestMerged},
		{URL: closedPR},
	}, got.PullRequests)

	empty := getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/20240101-000000-aaaa/pull-requests")
	assert.Empty(t, empty.PullRequests)
}

// The session page polls this route; a finished pull request must not cost a gh call per poll, even right after a daemon restart.
func TestServerPullRequestStatusesDoNotKeepAskingAboutFinishedOnes(t *testing.T) {
	app, srv := newTestServer(t)
	const id = "20240101-000000-f00d"
	seedSession(t, id, "origin")
	agent := &Agent{sessionId: id}
	for _, url := range []string{mergedPR, closedPR} {
		agent.recordPullRequest(url)
	}
	require.True(t, storePullRequestStates(id, []serverapi.PullRequestStatus{
		{URL: mergedPR, State: serverapi.PullRequestMerged},
		{URL: closedPR, State: serverapi.PullRequestClosed},
	}))
	gh := &fakeGh{states: map[string]string{mergedPR: serverapi.PullRequestMerged, closedPR: serverapi.PullRequestClosed}, asked: map[string]int{}}
	app.pullRequestStatus = newPullRequestStatusCache(gh.ask)

	for range 5 {
		got := getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+id+"/pull-requests")
		assert.Equal(t, []serverapi.PullRequestStatus{
			{URL: mergedPR, State: serverapi.PullRequestMerged},
			{URL: closedPR, State: serverapi.PullRequestClosed},
		}, got.PullRequests)
	}
	assert.Zero(t, gh.count(mergedPR), "a stored merged state needs no gh")
	assert.Equal(t, 1, gh.count(closedPR), "a closed one is asked once, then not again within the hour")
}

// The session page reads states through this route and the sidebar through the listing; one must not lag the other.
func TestServerPullRequestStatusesKeepTheListingInStep(t *testing.T) {
	app, srv := newTestServer(t)
	const id = "20240101-000000-cafe"
	seedSession(t, id, "origin")
	agent := &Agent{sessionId: id}
	for _, url := range []string{openPR, mergedPR} {
		agent.recordPullRequest(url)
	}
	require.True(t, storePullRequestStates(id, []serverapi.PullRequestStatus{
		{URL: openPR, State: serverapi.PullRequestOpen},
		{URL: mergedPR, State: serverapi.PullRequestOpen},
	}))
	// gh now says the second one merged; it answers nothing for the first, which keeps its state.
	app.pullRequestStatus = newPullRequestStatusCache(func(_ context.Context, url string) string {
		if url == mergedPR {
			return serverapi.PullRequestMerged
		}
		return ""
	})
	sub, unsubscribe := app.lists.subscribe(false, false)
	t.Cleanup(unsubscribe)

	getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+id+"/pull-requests")
	row, ok := listedSession(t, srv.URL, id)
	require.True(t, ok)
	assert.Equal(t, map[string]string{
		openPR:   serverapi.PullRequestOpen,
		mergedPR: serverapi.PullRequestMerged,
	}, row.PullRequestStates)
	assert.Contains(t, sub.take(), id, "open lists hear the change")

	getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+id+"/pull-requests")
	assert.Empty(t, sub.take(), "an unchanged state notifies nobody")
}

// Two sessions can link one pull request; reading it through either must not leave the other listing an older state.
func TestServerPullRequestStatusesReachEverySessionLinkingThem(t *testing.T) {
	app, srv := newTestServer(t)
	const viewed, other, unrelated = "20240101-000000-ab01", "20240101-000000-ab02", "20240101-000000-ab03"
	for _, id := range []string{viewed, other, unrelated} {
		seedSession(t, id, "origin")
	}
	(&Agent{sessionId: viewed}).recordPullRequest(mergedPR)
	(&Agent{sessionId: other}).recordPullRequest(mergedPR)
	(&Agent{sessionId: other}).recordPullRequest(openPR)
	(&Agent{sessionId: unrelated}).recordPullRequest(closedPR)
	require.True(t, storePullRequestStates(other, []serverapi.PullRequestStatus{
		{URL: mergedPR, State: serverapi.PullRequestOpen},
		{URL: openPR, State: serverapi.PullRequestOpen},
	}))
	app.pullRequestStatus = newPullRequestStatusCache(func(context.Context, string) string { return serverapi.PullRequestMerged })
	sub, unsubscribe := app.lists.subscribe(false, false)
	t.Cleanup(unsubscribe)

	getJSON[serverapi.SessionPullRequests](t, srv.URL+"/v1/sessions/"+viewed+"/pull-requests")
	row, ok := listedSession(t, srv.URL, other)
	require.True(t, ok)
	assert.Equal(t, map[string]string{
		mergedPR: serverapi.PullRequestMerged,
		openPR:   serverapi.PullRequestOpen,
	}, row.PullRequestStates, "only the pull request that was read changes")
	assert.Equal(t, []string{viewed, other}, sub.take())
	assert.Empty(t, readSessionView(unrelated).PullRequestStates)
}
