package prstatus

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	openPR = "https://github.com/example/repo/pull/23444"
	openMR = "https://gitlab.example.com:8929/hpc/solvers/mesh/-/merge_requests/7"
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
			assert.Equal(t, tt.want, Lookup(t.Context(), openPR))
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
			assert.Equal(t, tt.want, Lookup(t.Context(), openMR))
			assert.Equal(t, tt.calls, glabCalls(t, calls))
			assert.NoFileExists(t, gh)
		})
	}
}

func TestGlabMergeRequestStateOnTheDefaultPortNamesTheHost(t *testing.T) {
	calls := stubGlab(t, "exit 1", glabOpened)
	assert.Equal(t, serverapi.PullRequestOpen, Lookup(t.Context(), hostMR))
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
			assert.Equal(t, serverapi.PullRequestOpen, Lookup(t.Context(), tt.url))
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

	assert.Equal(t, serverapi.PullRequestOpen, Lookup(t.Context(), hostMR))
	assert.Equal(t, []string{"api= protocol= autologin= job="}, glabCalls(t, seen))

	require.NoError(t, os.Remove(seen))
	assert.Equal(t, serverapi.PullRequestOpen, Lookup(t.Context(), "https://corp.example/hpc/solvers/mesh/-/merge_requests/7"))
	assert.Equal(t, []string{"api=api.corp.example protocol=http autologin=true job=job"}, glabCalls(t, seen))
}

// The stub looks where glab does: .git/glab-cli/config.yml of the repository git finds, or of its own directory when git finds none.
func TestGlabMergeRequestStateRunsAwayFromAnyCheckout(t *testing.T) {
	checkout := t.TempDir()
	if out, err := exec.CommandContext(t.Context(), "git", "init", "-q", checkout).CombinedOutput(); err != nil {
		t.Skipf("git unavailable: %v %s", err, out)
	}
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

			assert.Equal(t, serverapi.PullRequestOpen, Lookup(t.Context(), openMR))
			got := glabCalls(t, seen)
			require.Len(t, got, 3, "the default host, then the merge request both ways")
			dir, ok := strings.CutPrefix(got[0], "config in ")
			require.True(t, ok, got[0])
			dir, empty := strings.CutSuffix(dir, ":")
			require.True(t, empty, got[0])
			assert.Equal(t, []string{"config in " + dir + ":", "api in " + dir + ":", "api in " + dir + ":"}, got, "one empty directory for the lookup")
			assert.NoDirExists(t, dir)
			state, err := appdirs.StatePath("code-glab")
			require.NoError(t, err)
			state, err = filepath.EvalSymlinks(state)
			require.NoError(t, err)
			parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
			require.NoError(t, err)
			assert.Equal(t, state, parent, "%s isn't in pw's state, out of a sandboxed command's reach", dir)
		})
	}
}

func TestGlabMergeRequestStateWithoutADirectoryRunsNothing(t *testing.T) {
	calls := stubGlab(t, "exit 1", glabOpened)
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	t.Setenv("XDG_STATE_HOME", filepath.Join(file, "state"))
	assert.Empty(t, Lookup(t.Context(), openMR))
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
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	gh := stubCLI(t, "gh", `echo '{"state":"OPEN"}'`)
	glab := stubCLI(t, "glab", `echo '{"state":"opened"}'`)
	for _, url := range []string{
		"",
		"--repo=attacker/repo",
		"https://github.com/example/repo",
		"https://example.com/example/repo/pull/1",
		openPR + "/files",
		"x " + openPR,
		"--hostname=attacker.example",
		"https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests",
		"https://-o/hpc/mesh/-/merge_requests/7",
		openMR + "/diffs",
		"x " + openMR,
	} {
		assert.Empty(t, Lookup(t.Context(), url), url)
	}
	assert.NoFileExists(t, gh)
	assert.NoFileExists(t, glab)
}

func TestPullRequestStateWithoutItsCLIIsUnknown(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	assert.Empty(t, Lookup(t.Context(), openPR))
	assert.Empty(t, Lookup(t.Context(), openMR))
}
