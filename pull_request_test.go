package code

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func TestOpenedPullRequest(t *testing.T) {
	const url = "https://github.com/parallelworks/core/pull/23375"
	tests := []struct {
		name, tool, command, output, want string
	}{
		{"gh pr create", "Bash", "gh pr create --title x --body y", url + "\nSTDERR:\nCreating pull request for x into canary in parallelworks/core", url},
		{"gh pr new", "Bash", "gh pr new --fill", url, url},
		{"repo flag before pr", "Bash", "gh -R parallelworks/core pr create --fill", url, url},
		{"compound command takes the last URL", "Bash", "gh pr view 1 --json url -q .url && gh pr create", "https://github.com/parallelworks/core/pull/1\n" + url, url},
		{"failed create", "Bash", "gh pr view 1 --json url -q .url; gh pr create", "https://github.com/parallelworks/core/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"URL only on stderr", "Bash", "gh pr create --fill || true", "STDERR:\na pull request for branch \"x\" into branch \"canary\" already exists:\n" + url, ""},
		{"other gh command", "Bash", "gh pr view 23375", url, ""},
		{"no url printed", "Bash", "gh pr create", "STDERR:\nno commits between canary and x\nExit code: 1", ""},
		{"grep pattern naming it", "Bash", "grep -l 'gh pr create' *.jsonl | wc -l; cat *.view", "92\n" + `{"pull_requests":["` + url + `"]}`, ""},
		{"script text naming it", "Bash", "python3 - <<'EOF'\nif 'gh pr create' in command:\n    print(url)\nEOF", url, ""},
		{"URL inside other output", "Bash", "gh pr create --fill && cat notes.json", url + "\n" + `{"url": "https://github.com/parallelworks/core/pull/1"}`, url},
		{"script handed a shell", "Bash", "bash -c 'gh pr create --fill'", url, url},
		{"wrapper", "Bash", "timeout 120 gh pr create --fill && rm -rf /tmp/pr", url + "\n", url},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, err := json.Marshal(bashArgs{Command: tt.command})
			if err != nil {
				t.Fatal(err)
			}
			if got := openedPullRequest(tt.tool, args, tt.output); got != tt.want {
				t.Errorf("openedPullRequest = %q, want %q", got, tt.want)
			}
		})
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

	exists := `gh() { echo 'a pull request for branch "x" into branch "canary" already exists:' >&2; echo https://github.com/parallelworks/core/pull/9 >&2; return 1; }; `
	if got := bash(exists + "gh pr create --fill"); len(got) != 0 {
		t.Fatalf("a create that found the branch's existing PR linked %q", got)
	}
	const created = "https://github.com/parallelworks/core/pull/23375"
	creates := `gh() { echo 'Creating pull request for x into canary in parallelworks/core' >&2; echo ` + created + `; }; `
	if got := bash(creates + "gh -R parallelworks/core pr new --fill"); !slices.Equal(got, []string{created}) {
		t.Fatalf("a successful create linked %q, want [%q]", got, created)
	}
	const second = "https://github.com/parallelworks/core/pull/23376"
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
}

func TestConcurrentSubagentsRecordDifferentPullRequests(t *testing.T) {
	setTestHome(t)
	const id = "20240101-000000-abcd"
	urls := []string{
		"https://github.com/parallelworks/core/pull/23375",
		"https://github.com/parallelworks/core/pull/23376",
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
	urls := []string{"https://github.com/parallelworks/core/pull/23375", "https://github.com/parallelworks/core/pull/23376"}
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
