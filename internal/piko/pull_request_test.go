package piko

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestOpenedPullRequests(t *testing.T) {
	const url = "https://github.com/example/repo/pull/23375"
	args := json.RawMessage(`{"command":"gh pr create --fill"}`)
	if got := openedPullRequests("Bash", args, url, nil); !slices.Equal(got, []string{url}) {
		t.Errorf("Bash linked %q, want [%q]", got, url)
	}
	if got := openedPullRequests("Other", args, url, nil); got != nil {
		t.Errorf("non-Bash call linked %q", got)
	}
	if got := openedPullRequests("Bash", json.RawMessage(`{"command":"gh pr create --fill","timeout":"invalid"}`), url, nil); got != nil {
		t.Errorf("invalid Bash arguments linked %q", got)
	}
}

// gh is a shell function in these commands, printing what gh prints, so the test needs no network or gh install.
func TestBashLinksOnlyThePullRequestACreateOpened(t *testing.T) {
	s, srv := newTestServer(t)
	const id = "20240101-000000-abab"
	if err := SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "open a PR"}, ""); err != nil {
		t.Fatal(err)
	}
	ls, err := s.ensureLive(id, "", false)
	if err != nil {
		t.Fatal(err)
	}
	ls.agent.engine.SetMode(permissions.ModeBypass)
	bash := func(command string) []string {
		t.Helper()
		args, err := json.Marshal(bashArgs{Command: command})
		if err != nil {
			t.Fatal(err)
		}
		out := ls.agent.executeToolCall(t.Context(), parallelworks.ToolCall{ID: new("bash"), Function: parallelworks.FunctionCall{Name: "Bash", Arguments: string(args)}})
		row, _ := listedSession(t, srv.URL, id)
		t.Logf("%s\n%s", command, out.text)
		return row.PullRequests
	}

	exists := `gh() { echo 'a pull request for branch "x" into branch "canary" already exists:' >&2; echo https://github.com/example/repo/pull/9 >&2; return 1; }; `
	if got := bash(exists + "gh pr create --fill"); len(got) != 0 {
		t.Fatalf("a create that found the branch's existing PR linked %q", got)
	}
	const created = "https://github.com/example/repo/pull/23375"
	creates := `gh() { echo 'Creating pull request for x into canary in example/repo' >&2; echo ` + created + `; }; `
	if got := bash(creates + "gh -R example/repo pr new --fill"); !slices.Equal(got, []string{created}) {
		t.Fatalf("a successful create linked %q, want [%q]", got, created)
	}
	const second = "https://github.com/example/repo/pull/23376"
	if got := bash("gh() { echo " + second + "; }; gh pr create --fill"); !slices.Equal(got, []string{created, second}) {
		t.Fatalf("a second create linked %q, want [%q %q]", got, created, second)
	}
	path, err := sessionViewPath(id)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := bash(creates + "gh pr create --fill"); !slices.Equal(got, []string{created, second}) {
		t.Fatalf("a duplicate create changed links to %q", got)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Errorf("a duplicate create rewrote the view: %v", err)
	}
	const merge = "https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests/7"
	if got := bash("glab() { echo 'Creating merge request for x into main in hpc/solvers/mesh' >&2; echo " + merge + "; }; glab mr create --fill --yes"); !slices.Equal(got, []string{created, second, merge}) {
		t.Fatalf("a merge request glab created linked %q, want [%q %q %q]", got, created, second, merge)
	}
	const pushedMR = "https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests/8"
	gitlab := `git() { echo 'remote: View merge request for x:        ' >&2; echo 'remote:   ` + pushedMR + `        ' >&2; }; `
	if got := bash(gitlab + "git push origin x"); !slices.Equal(got, []string{created, second, merge}) {
		t.Fatalf("a push to a branch with a merge request linked %q", got)
	}
	if got := bash(gitlab + "git push -o merge_request.create origin x"); !slices.Equal(got, []string{created, second, merge, pushedMR}) {
		t.Fatalf("a push that created a merge request linked %q, want it to add %q", got, pushedMR)
	}
	both := []string{"https://github.com/example/repo/pull/23377", "https://github.com/example/repo/pull/23378"}
	twice := `n=6; gh() { n=$((n+1)); echo https://github.com/example/repo/pull/2337$n; }; `
	previous := append([]string{created, second, merge, pushedMR}, both...)
	if got := bash(twice + "gh pr create --head a; gh pr create --head b"); !slices.Equal(got, previous) {
		t.Fatalf("one command's two creates linked %q, want it to add %q", got, both)
	}
	batch := `set -e
	gh() { echo "https://github.com/example/repo/pull/$4"; }
	goal=$(gh pr create --head 24355); echo "goal $goal"
	review=$(gh pr create --head 24356); echo "review $review"
	comp=$(gh pr create --head 24357); echo "compaction $comp"
	printf '%s\n' "${goal##*/}" "${review##*/}" "${comp##*/}"`
	want := append(previous, "https://github.com/example/repo/pull/24355", "https://github.com/example/repo/pull/24356", "https://github.com/example/repo/pull/24357")
	if got := bash(batch); !slices.Equal(got, want) {
		t.Fatalf("labeled creates linked %q, want %q", got, want)
	}
	const beforeFailure = "https://github.com/example/repo/pull/24358"
	want = append(want, beforeFailure)
	if got := bash("gh() { echo " + beforeFailure + "; }; gh pr create --fill; grep -c checks /dev/null"); !slices.Equal(got, want) {
		t.Fatalf("a create before a failing step linked %q, want it to add %q", got, beforeFailure)
	}
}

// A create gh reports failed, as on a timeout, can still open the pull request, which the retry then names as the
// branch's existing one.
func TestBashLinksTheExistingPullRequestOfTheSessionsOwnWorktreeBranch(t *testing.T) {
	setTestHome(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	a := NewAgent(AgentConfig{Workspace: repo, SessionId: "20240101-000000-abef", Mode: permissions.ModeBypass})
	if out := callTool(t, a, "EnterWorktree", map[string]any{"name": "feature"}); !strings.Contains(out, "Created worktree") {
		t.Fatalf("EnterWorktree = %q", out)
	}
	const url = "https://github.com/example/repo/pull/23375"
	retry := func(branch string) []string {
		t.Helper()
		command := `gh() { echo 'a pull request for branch "` + branch + `" into branch "canary" already exists:' >&2; echo ` + url + ` >&2; return 1; }; gh pr create --fill`
		args, err := json.Marshal(bashArgs{Command: command})
		if err != nil {
			t.Fatal(err)
		}
		out := a.executeToolCall(t.Context(), parallelworks.ToolCall{ID: new("bash"), Function: parallelworks.FunctionCall{Name: "Bash", Arguments: string(args)}})
		t.Logf("%s\n%s", command, out.text)
		return readSessionView(a.sessionId).PullRequests
	}

	if got := retry("worktree-other"); len(got) != 0 {
		t.Fatalf("another branch's existing PR linked %q", got)
	}
	if got := retry("worktree-feature"); !slices.Equal(got, []string{url}) {
		t.Fatalf("the session's own branch's existing PR linked %q, want [%s]", got, url)
	}
}

func TestConcurrentSubagentsRecordDifferentPullRequests(t *testing.T) {
	setTestHome(t)
	const id = "20240101-000000-abcd"
	urls := []string{
		"https://github.com/example/repo/pull/23375",
		"https://github.com/example/repo/pull/23376",
	}
	notified := make(chan string, 2*len(urls))
	root := &Agent{sessionId: id, onPullRequest: func(id string) { notified <- id }}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, url := range urls {
		child := &Agent{sessionId: SubagentSessionId(id, strconv.Itoa(i)), parentRoot: root, rootSessionId: id}
		wg.Go(func() {
			<-start
			child.recordPullRequest(url)
			child.recordPullRequest(url)
		})
	}
	close(start)
	wg.Wait()
	close(notified)
	if got := readSessionView(id).PullRequests; len(got) != len(urls) {
		t.Fatalf("concurrent recording kept %q, want %q", got, urls)
	} else {
		for _, url := range urls {
			if !slices.Contains(got, url) {
				t.Errorf("concurrent recording lost %s", url)
			}
		}
	}
	if len(notified) != len(urls) {
		t.Errorf("notified %d times, want %d", len(notified), len(urls))
	}
	for got := range notified {
		if got != id {
			t.Errorf("notified for %s, want %s", got, id)
		}
	}
}

func TestSubagentPullRequestLinksTheSessionItWasSpawnedIn(t *testing.T) {
	_, srv := newTestServer(t)
	const id = "20240101-000000-ffff"
	urls := []string{"https://github.com/example/repo/pull/23375", "https://github.com/example/repo/pull/23376"}
	seedSession(t, id, "origin")
	(&Agent{sessionId: id}).recordPullRequest(urls[0])
	var notified []string
	// /clear has moved the root on to a fresh conversation since the child was spawned.
	root := &Agent{sessionId: "20240101-000000-1212", onPullRequest: func(id string) { notified = append(notified, id) }}
	child := &Agent{sessionId: SubagentSessionId(id, "1"), parentRoot: root, rootSessionId: id}
	child.recordPullRequest(urls[1])
	child.recordPullRequest(urls[0])

	if row, _ := listedSession(t, srv.URL, id); !slices.Equal(row.PullRequests, urls) {
		t.Fatalf("spawning session's pull requests = %q, want %q", row.PullRequests, urls)
	}
	if got := readSessionView(root.sessionId).PullRequests; len(got) != 0 {
		t.Errorf("the conversation /clear started linked %q", got)
	}
	if len(notified) != 1 || notified[0] != id {
		t.Errorf("list notified for %q, want [%s]", notified, id)
	}
}
