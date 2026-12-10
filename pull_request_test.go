package code

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func TestOpenedPullRequests(t *testing.T) {
	const url = "https://github.com/parallelworks/core/pull/23375"
	const next = "https://github.com/parallelworks/core/pull/23376"
	const mr = "https://gitlab.com/parallelworks/core/-/merge_requests/12"
	const selfManaged = "https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests/7"
	// GitLab's lines as git relays them, padded, with its own after.
	pushed := func(mr string) string {
		return "remote: \nremote: View merge request for x:        \nremote:   " + mr + "        \nremote: \nTo gitlab.com:parallelworks/core.git\n * [new branch]      x -> x"
	}
	const offered = "STDERR:\nremote: \nremote: To create a merge request for x, visit:        \nremote:   https://gitlab.com/parallelworks/core/-/merge_requests/new?merge_request%5Bsource_branch%5D=x        \nremote: \nTo gitlab.com:parallelworks/core.git\n * [new branch]      x -> x"
	const own = "worktree-mine"
	exists := func(branch, pr string) string {
		return `a pull request for branch "` + branch + `" into branch "canary" already exists:` + "\n" + pr
	}
	// want is the linked URLs, one per line.
	tests := []struct {
		name, tool, command, output, want string
	}{
		{"gh pr create", "Bash", "gh pr create --title x --body y", url + "\nSTDERR:\nCreating pull request for x into canary in parallelworks/core", url},
		{"gh pr new", "Bash", "gh pr new --fill", url, url},
		{"repo flag before pr", "Bash", "gh -R parallelworks/core pr create --fill", url, url},
		{"compound command takes the last URL", "Bash", "gh pr view 1 --json url -q .url && gh pr create", "https://github.com/parallelworks/core/pull/1\n" + url, url},
		{"two creates", "Bash", "gh pr create --head a 2>&1 | tail -1\ngh pr create --head b 2>&1 | tail -1", url + "\n" + next + "\n", url + "\n" + next},
		{"captured create followed by a direct create", "Bash", `pr=$(gh pr create); echo "first ${pr}"; gh pr create`, url + "\nfirst " + next + "\n" + url, next + "\n" + url},
		{"captured create printed with a different variable", "Bash", `pr=$(gh pr create); echo "first $other"`, "first " + url, ""},
		{"captured create fails but echo succeeds", "Bash", `gh pr view --json url -q .url; pr=$(gh pr create); echo "first $pr"`, next + "\nfirst \nSTDERR:\na pull request already exists:\n" + url, ""},
		{"ambiguous output label", "Bash", `pr=$(gh pr create); echo "first $pr"; cat notes`, "first " + url + "\nfirst " + next, ""},
		{"two creates reuse a label", "Bash", `a=$(gh pr create); echo "new $a"; b=$(gh pr create); echo "new $b"`, "new " + url + "\nnew " + next, ""},
		{"quoted command substitution", "Bash", `pr="$(gh pr create --fill)"; echo "review $pr"`, "review " + url, url},
		{"label from a reassigned variable", "Bash", `pr=$(gh pr create); pr=other; echo "first $pr"`, "first " + next, ""},
		{"transformed create variable", "Bash", `pr=$(gh pr create); echo "first ${pr:-other}"`, "first " + next, ""},
		{"URL from a different forge under the label", "Bash", `pr=$(gh pr create); echo "first $pr"`, "first " + mr, ""},
		{"unrelated labeled URL after a direct create", "Bash", `gh pr create; cat notes`, url + "\nfirst " + next, url},
		{"failed labeled create folded into stdout", "Bash", `pr=$(gh pr create 2>&1); echo "first $pr"`, "first a pull request already exists:\n" + url, ""},
		{"empty echo before a labeled log line", "Bash", `pr=$(gh pr create); echo "first $pr"; cat log`, "first \nfirst " + next, ""},
		{"label of several words", "Bash", `pr=$(gh pr create --fill); echo "Opened PR: $pr"`, "Opened PR: " + url, url},
		{"echo chained to its create", "Bash", `cd repo && pr=$(gh pr create --fill) && echo "review $pr"`, "review " + url, url},
		{"echo chained to a create before another statement", "Bash", `pr=$(gh pr create) && echo "first $pr"; cat notes`, "first " + next, ""},
		{"two creates after another step's URL", "Bash", "gh pr view 1 --json url -q .url && gh pr create --head a && gh pr create --head b", "https://github.com/parallelworks/core/pull/1\n" + url + "\n" + next, url + "\n" + next},
		{"creates on both forges", "Bash", "glab mr create --fill --yes; gh pr view 1 --json url -q .url; gh pr create --fill", mr + "\nhttps://github.com/parallelworks/core/pull/1\n" + url, mr + "\n" + url},
		{"failed create", "Bash", "gh pr view 1 --json url -q .url; gh pr create", "https://github.com/parallelworks/core/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"URL only on stderr", "Bash", "gh pr create --fill || true", "STDERR:\na pull request for branch \"x\" into branch \"canary\" already exists:\n" + url, ""},
		{"failed create folded into stdout", "Bash", "gh pr create --fill 2>&1 || true", "a pull request for branch \"x\" into branch \"canary\" already exists:\n" + url, ""},
		{"failed create folded beside a new one", "Bash", "gh pr view 1 --json url -q .url; gh pr create --head a 2>&1; gh pr create --head b 2>&1", "https://github.com/parallelworks/core/pull/1\na pull request for branch \"a\" into branch \"canary\" already exists:\n" + url + "\n" + next, next},
		{"other gh command", "Bash", "gh pr view 23375", url, ""},
		{"no url printed", "Bash", "gh pr create", "STDERR:\nno commits between canary and x\nExit code: 1", ""},
		{"grep pattern naming it", "Bash", "grep -l 'gh pr create' *.jsonl | wc -l; cat *.view", "92\n" + `{"pull_requests":["` + url + `"]}`, ""},
		{"script text naming it", "Bash", "python3 - <<'EOF'\nif 'gh pr create' in command:\n    print(url)\nEOF", url, ""},
		{"URL inside other output", "Bash", "gh pr create --fill && cat notes.json", url + "\n" + `{"url": "https://github.com/parallelworks/core/pull/1"}`, url},
		{"script handed a shell", "Bash", "bash -c 'gh pr create --fill'", url, url},
		{"wrapper", "Bash", "timeout 120 gh pr create --fill && rm -rf /tmp/pr", url + "\n", url},
		{"glab mr create", "Bash", "glab mr create --fill --yes", mr + "\nSTDERR:\n\nCreating merge request for x into main in parallelworks/core", mr},
		{"glab mr new", "Bash", "glab mr new --fill", mr, mr},
		{"glab on a terminal", "Bash", "glab mr create --fill --yes", "!12 Add x (x)\n " + mr + "\n", mr},
		{"repo flag before create", "Bash", "glab mr -R parallelworks/core create --fill", mr, mr},
		{"self-managed GitLab", "Bash", "glab mr create --fill --yes", selfManaged, selfManaged},
		{"failed glab create", "Bash", "glab mr create --fill --yes", "STDERR:\nAnother open merge request already exists for this source branch: !12\nExit code: 1", ""},
		{"other glab command", "Bash", "glab mr view 12 --web", mr, ""},
		{"glab create that previews in a browser", "Bash", "glab mr create --fill --web", "https://gitlab.com/parallelworks/core/-/merge_requests/new?merge_request%5Btitle%5D=x", ""},
		{"gh create beside a merge request", "Bash", "gh pr create --fill; cat notes", url + "\n" + mr, url},
		{"glab create beside a pull request", "Bash", "glab mr create --fill --yes; cat notes", mr + "\n" + url, mr},
		{"push that creates", "Bash", "git push -o merge_request.create -o merge_request.target=main origin x", "STDERR:\n" + pushed(mr), mr},
		{"push option joined to its flag", "Bash", "git push -omr.create origin x", "STDERR:\n" + pushed(mr), mr},
		{"push option spelled out", "Bash", "git push --push-option=merge_request.create origin x", "STDERR:\n" + pushed(mr), mr},
		{"push option after the branch", "Bash", "git push -u origin x --push-option merge_request.create", "STDERR:\n" + pushed(mr), mr},
		{"push option as configuration", "Bash", "git -C repo -c push.pushOption=merge_request.create push origin x", "STDERR:\n" + pushed(mr), mr},
		{"push to a self-managed GitLab", "Bash", "git push -o merge_request.create", "STDERR:\n" + pushed(selfManaged), selfManaged},
		{"push with stderr folded into stdout", "Bash", "git push -o merge_request.create 2>&1", pushed(mr), mr},
		{"push after other output", "Bash", "git commit -qm x && git push -o merge_request.create", "[x 1a2b3c4] x\nSTDERR:\n" + pushed(mr), mr},
		{"push without the option", "Bash", "git push origin x", "STDERR:\n" + pushed(mr), ""},
		{"push with another option", "Bash", "git push -o merge_request.target=main -o ci.skip origin x", "STDERR:\n" + pushed(mr), ""},
		{"push that created nothing", "Bash", "git push -o merge_request.create origin x", offered, ""},
		{"failed push", "Bash", "git push -o merge_request.create origin x", "STDERR:\n" + pushed(mr) + "\nerror: failed to push some refs\nExit code: 1", ""},
		{"commit message naming the option", "Bash", "git commit -m 'push -o merge_request.create'", "STDERR:\n" + pushed(mr), ""},
		{"option that is a refspec", "Bash", "git push origin -- -omr.create", "STDERR:\n" + pushed(mr), ""},
		{"merge request named off a remote line", "Bash", "git push -o merge_request.create", "STDERR:\nremote: View merge request for x:\n" + mr, ""},
		{"own branch's PR after a create that failed", "Bash", "gh pr create --fill", "STDERR:\n" + exists(own, url) + "\nExit code: 1", url},
		{"own branch's PR folded into stdout", "Bash", "gh pr create --fill 2>&1 || true", exists(own, url), url},
		{"own branch's PR on stderr of a command that succeeded", "Bash", "gh pr create --fill || true", "STDERR:\n" + exists(own, url), url},
		{"own branch in a fork", "Bash", "gh pr create --fill", "STDERR:\n" + exists("me:"+own, url) + "\nExit code: 1", url},
		{"own branch's PR after a new one", "Bash", "gh pr create --head a 2>&1; gh pr create 2>&1", next + "\n" + exists(own, url), next + "\n" + url},
		{"branch named like the own one", "Bash", "gh pr create --fill", "STDERR:\n" + exists(own+"-2", url) + "\nExit code: 1", ""},
		{"own branch's PR printed by a command that creates none", "Bash", "gh pr view --json url", exists(own, url), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, err := json.Marshal(bashArgs{Command: tt.command})
			if err != nil {
				t.Fatal(err)
			}
			if got := openedPullRequests(tt.tool, args, tt.output, func() string { return own }); strings.Join(got, "\n") != tt.want {
				t.Errorf("openedPullRequests = %q, want %q", got, tt.want)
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
	both := []string{"https://github.com/parallelworks/core/pull/23377", "https://github.com/parallelworks/core/pull/23378"}
	twice := `n=6; gh() { n=$((n+1)); echo https://github.com/parallelworks/core/pull/2337$n; }; `
	previous := append([]string{created, second, merge, pushedMR}, both...)
	if got := bash(twice + "gh pr create --head a; gh pr create --head b"); !slices.Equal(got, previous) {
		t.Fatalf("one command's two creates linked %q, want it to add %q", got, both)
	}
	batch := `set -e
	gh() { echo "https://github.com/parallelworks/core/pull/$4"; }
	goal=$(gh pr create --head 24355); echo "goal $goal"
	review=$(gh pr create --head 24356); echo "review $review"
	comp=$(gh pr create --head 24357); echo "compaction $comp"
	printf '%s\n' "${goal##*/}" "${review##*/}" "${comp##*/}"`
	want := append(previous, "https://github.com/parallelworks/core/pull/24355", "https://github.com/parallelworks/core/pull/24356", "https://github.com/parallelworks/core/pull/24357")
	if got := bash(batch); !slices.Equal(got, want) {
		t.Fatalf("labeled creates linked %q, want %q", got, want)
	}
}

// A create gh reports failed, as on a timeout, can still open the pull request, which the retry then names as the
// branch's existing one.
func TestBashLinksTheExistingPullRequestOfTheSessionsOwnWorktreeBranch(t *testing.T) {
	setTestHome(t)
	repo := canonicalizePath(t.TempDir())
	gitInit(t, repo)
	a := NewAgent(AgentConfig{Workspace: repo, SessionId: "20240101-000000-abef", Mode: permissions.ModeBypass})
	if out := callTool(t, a, "EnterWorktree", map[string]any{"name": "feature"}); !strings.Contains(out, "Created worktree") {
		t.Fatalf("EnterWorktree = %q", out)
	}
	const url = "https://github.com/parallelworks/core/pull/23375"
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
