package piko

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func listedSession(t *testing.T, url, id string) (serverapi.Session, bool) {
	t.Helper()
	for _, s := range getJSON[[]serverapi.Session](t, url+"/v1/sessions") {
		if s.Id == id {
			return s, true
		}
	}
	return serverapi.Session{}, false
}

func TestServerArchivePinAndRestore(t *testing.T) {
	_, srv := newTestServer(t)
	const id = "20240101-000000-dddd"
	seedSession(t, id, "origin")
	urls := []string{"https://github.com/example/repo/pull/23375", "https://github.com/example/repo/pull/23376"}
	agent := &Agent{sessionId: id}
	for _, url := range urls {
		agent.recordPullRequest(url)
	}

	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/archive", nil); status >= 300 {
		t.Fatalf("archive: %d %s", status, body)
	}
	if row, ok := listedSession(t, srv.URL, id); !ok || row.ArchivedAt == nil || !slices.Equal(row.PullRequests, urls) {
		t.Fatalf("archived row = %+v (listed %v)", row, ok)
	}
	if status, body := do(t, http.MethodDelete, srv.URL+"/v1/sessions/"+id+"/archive", nil); status >= 300 {
		t.Fatalf("unarchive: %d %s", status, body)
	}
	if row, _ := listedSession(t, srv.URL, id); row.ArchivedAt != nil || !slices.Equal(row.PullRequests, urls) {
		t.Fatalf("restored row = %+v", row)
	}

	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/pin", nil); status >= 300 {
		t.Fatalf("pin: %d %s", status, body)
	}
	if row, _ := listedSession(t, srv.URL, id); row.PinnedAt == nil || !slices.Equal(row.PullRequests, urls) {
		t.Fatalf("pinned row = %+v", row)
	}
	if detail := getJSON[serverapi.SessionDetail](t, srv.URL+"/v1/sessions/"+id); detail.PinnedAt == nil || !slices.Equal(detail.PullRequests, urls) {
		t.Fatalf("pinned detail = %+v", detail.Session)
	}

	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/archive", nil); status >= 300 {
		t.Fatalf("archive: %d %s", status, body)
	}
	urls = append(urls, "https://github.com/example/repo/pull/23377")
	agent.recordPullRequest(urls[2])
	if row, _ := listedSession(t, srv.URL, id); row.ArchivedAt == nil || row.PinnedAt == nil || !slices.Equal(row.PullRequests, urls) {
		t.Fatalf("linking another pull request should keep archive and pin: %+v", row)
	}
	if err := SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/attach", map[string]string{}); status >= 300 {
		t.Fatalf("attach: %d %s", status, body)
	}
	row, _ := listedSession(t, srv.URL, id)
	if row.ArchivedAt != nil || row.PinnedAt == nil || !slices.Equal(row.PullRequests, urls) {
		t.Fatalf("opening an archived session should restore it and keep its pin and links: %+v", row)
	}

	if status, body := do(t, http.MethodDelete, srv.URL+"/v1/sessions/"+id+"/pin", nil); status >= 300 {
		t.Fatalf("unpin: %d %s", status, body)
	}
	if row, _ := listedSession(t, srv.URL, id); row.PinnedAt != nil || !slices.Equal(row.PullRequests, urls) {
		t.Fatalf("unpinned row = %+v", row)
	}
	if view := readSessionView(id); view.ArchivedAt != nil || view.PinnedAt != nil || !slices.Equal(view.PullRequests, urls) {
		t.Fatalf("unpin should preserve links on disk: %+v", view)
	}
}

func TestServerGroupsASession(t *testing.T) {
	_, srv := newTestServer(t)
	const id = "20240101-000000-eeee"
	seedSession(t, id, "origin")
	put := func(group string) (int, []byte) {
		return do(t, http.MethodPut, srv.URL+"/v1/sessions/"+id+"/group", strings.NewReader(`{"group":"`+group+`"}`))
	}

	if status, body := put("g-1"); status >= 300 {
		t.Fatalf("group: %d %s", status, body)
	}
	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/pin", nil); status >= 300 {
		t.Fatalf("pin: %d %s", status, body)
	}
	if row, _ := listedSession(t, srv.URL, id); row.Group != "g-1" || row.PinnedAt == nil {
		t.Fatalf("a pinned session keeps its group: %+v", row)
	}
	if detail := getJSON[serverapi.SessionDetail](t, srv.URL+"/v1/sessions/"+id); detail.Group != "g-1" {
		t.Fatalf("grouped detail = %+v", detail.Session)
	}
	if status, body := put("g-2"); status >= 300 {
		t.Fatalf("regroup: %d %s", status, body)
	}
	if row, _ := listedSession(t, srv.URL, id); row.Group != "g-2" {
		t.Fatalf("a session is in one group at most: %+v", row)
	}
	if status, _ := put("not an id"); status != http.StatusUnprocessableEntity {
		t.Fatalf("a group that is not an id: %d", status)
	}

	if status, body := do(t, http.MethodDelete, srv.URL+"/v1/sessions/"+id+"/group", nil); status >= 300 {
		t.Fatalf("ungroup: %d %s", status, body)
	}
	if row, _ := listedSession(t, srv.URL, id); row.Group != "" || row.PinnedAt == nil {
		t.Fatalf("ungrouping keeps the pin: %+v", row)
	}
	if status, _ := put("g-1"); status >= 300 {
		t.Fatal("group again")
	}
	if status, _ := do(t, http.MethodDelete, srv.URL+"/v1/sessions/"+id+"/pin", nil); status >= 300 {
		t.Fatal("unpin")
	}
	if status, _ := do(t, http.MethodDelete, srv.URL+"/v1/sessions/20240101-000000-ffff/group", nil); status != http.StatusNotFound {
		t.Fatalf("a session that is not listed: %d", status)
	}
	if view := readSessionView(id); view.Group != "g-1" || view.PinnedAt != nil {
		t.Fatalf("the group is what is left on disk: %+v", view)
	}
}

// The watcher writes a state into the map it read, so the change check must not compare the map with itself.
func TestUpdateSessionViewDetectsInPlaceStateChanges(t *testing.T) {
	setTestHome(t)
	const id = "20240101-000000-abcd"
	const url = "https://github.com/example/repo/pull/23375"
	(&Agent{sessionId: id}).recordPullRequest(url)
	setState := func(state string) bool {
		t.Helper()
		changed, err := updateSessionView(id, func(v *SessionView) {
			if v.PullRequestStates == nil {
				v.PullRequestStates = map[string]string{}
			}
			v.PullRequestStates[url] = state
		})
		if err != nil {
			t.Fatal(err)
		}
		return changed
	}
	if !setState(serverapi.PullRequestOpen) {
		t.Fatal("first state was not saved")
	}
	if !setState(serverapi.PullRequestMerged) {
		t.Fatal("an in-place state change was not saved")
	}
	if got := readSessionView(id).PullRequestStates[url]; got != serverapi.PullRequestMerged {
		t.Fatalf("reloaded state = %q, want merged", got)
	}
	if setState(serverapi.PullRequestMerged) {
		t.Fatal("writing the same state reported a change")
	}
}

func TestUnreadableSessionViewDoesNotBlockOpening(t *testing.T) {
	_, srv := newTestServer(t)
	const id = "20240101-000000-abab"
	seedSession(t, id, "origin")
	path, err := sessionViewPath(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/attach", map[string]string{}); status >= 300 {
		t.Fatalf("attach over an unreadable view: %d %s", status, body)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("attach should replace the unreadable view")
	}
}

func TestServerArchiveUnknownSession(t *testing.T) {
	_, srv := newTestServer(t)
	for _, route := range []string{"archive", "pin"} {
		if status, _ := postJSON(t, srv.URL+"/v1/sessions/20240101-000000-eeee/"+route, nil); status != http.StatusNotFound {
			t.Fatalf("%s of an unknown session = %d, want 404", route, status)
		}
	}
	dir, err := SessionDir()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "20240101-000000-eeee"+sessionViewSuffix)); !os.IsNotExist(err) {
		t.Fatal("a refused archive left a view file behind")
	}
}

func TestDeleteRemovesSessionView(t *testing.T) {
	_, srv := newTestServer(t)
	const id = "20240101-000000-ffff"
	seedSession(t, id, "origin")
	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/archive", nil); status >= 300 {
		t.Fatalf("archive: %d %s", status, body)
	}
	if status, body := do(t, http.MethodDelete, srv.URL+"/v1/sessions/"+id, nil); status >= 300 {
		t.Fatalf("delete: %d %s", status, body)
	}
	path, err := sessionViewPath(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("delete left the session's view file")
	}
}

func TestWorkspaceBranch(t *testing.T) {
	repo := t.TempDir()
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git(repo, "init", "-q", "-b", "main")
	git(repo, "commit", "-q", "--allow-empty", "-m", "init")
	sub := filepath.Join(repo, "pkg", "x")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := workspaceBranch(sub); got != "main" {
		t.Fatalf("branch from a subdirectory = %q, want main", got)
	}

	wt := filepath.Join(t.TempDir(), "wt")
	git(repo, "worktree", "add", "-q", "-b", "feature/x", wt)
	if got := workspaceBranch(wt); got != "feature/x" {
		t.Fatalf("linked worktree branch = %q, want feature/x", got)
	}
	git(wt, "checkout", "-q", "--detach")
	if got := workspaceBranch(wt); len(got) != 7 {
		t.Fatalf("detached HEAD = %q, want a short commit", got)
	}
	if got := workspaceBranch(t.TempDir()); got != "" {
		t.Fatalf("outside a repository = %q, want empty", got)
	}
	if runtime.GOOS != "windows" {
		ws := t.TempDir()
		git(ws, "init", "-q", "-b", "main", "--separate-git-dir", filepath.Join(ws, "store "), ws)
		if got := workspaceBranch(ws); got != "main" {
			t.Fatalf("branch from a git directory whose name ends in a space = %q, want main", got)
		}
	}
}

// postWorktreeSession starts a session in repo that works in its worktree name.
func postWorktreeSession(t *testing.T, url, repo, name string) (serverapi.SessionDetail, serverapi.SessionWorktree) {
	t.Helper()
	status, body := postJSON(t, url+"/v1/sessions", serverapi.CreateSessionRequest{Workspace: repo, Model: "o:p/m", Worktree: true, WorktreeName: name})
	if status != http.StatusOK {
		t.Fatalf("create in worktree %q: %d %s", name, status, body)
	}
	var detail serverapi.SessionDetail
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	return detail, worktreeOf(t, url, detail.Id)
}

func worktreeOf(t *testing.T, url, id string) serverapi.SessionWorktree {
	t.Helper()
	return getJSON[serverapi.SessionWorktree](t, url+"/v1/sessions/"+id+"/worktree")
}

func TestCreateSessionInWorktree(t *testing.T) {
	_, srv := newTestServer(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	worktrees := filepath.Join(repo, ".agents", "worktrees")

	detail, random := postWorktreeSession(t, srv.URL, repo, "")
	if detail.Workspace != repo {
		t.Fatalf("session workspace = %s, want the repository %s", detail.Workspace, repo)
	}
	if filepath.Dir(random.Root) != worktrees || random.Name == "" || random.Branch != "worktree-"+random.Name {
		t.Fatalf("worktree = %+v, want one EnterWorktree makes under .agents/worktrees", random)
	}
	if got := workspaceBranch(random.Root); got != random.Branch {
		t.Fatalf("worktree branch = %q, want %q", got, random.Branch)
	}
	if untouchedSession(detail.Id) {
		t.Fatal("the idle sweep would delete the session that holds the new worktree")
	}
	if _, named := postWorktreeSession(t, srv.URL, repo, "fix-login"); named.Root != filepath.Join(worktrees, "fix-login") || named.Branch != "worktree-fix-login" {
		t.Fatalf("named worktree = %+v, want .agents/worktrees/fix-login on worktree-fix-login", named)
	}

	for _, tc := range []struct {
		name string
		req  serverapi.CreateSessionRequest
	}{
		{"outside a repository", serverapi.CreateSessionRequest{Workspace: t.TempDir()}},
		{"unknown agent", serverapi.CreateSessionRequest{Workspace: repo, Agent: "nope"}},
		{"name leaving .agents/worktrees", serverapi.CreateSessionRequest{Workspace: repo, WorktreeName: "../escape"}},
		{"refused prompt in a new worktree", serverapi.CreateSessionRequest{Workspace: repo, WorktreeName: "refused", Prompt: "/no-such-command"}},
		{"refused prompt in an existing worktree", serverapi.CreateSessionRequest{Workspace: repo, WorktreeName: "fix-login", Prompt: "/no-such-command"}},
	} {
		tc.req.Model, tc.req.Worktree = "o:p/m", true
		if status, body := postJSON(t, srv.URL+"/v1/sessions", tc.req); status != http.StatusUnprocessableEntity {
			t.Fatalf("%s = %d %s, want 422", tc.name, status, body)
		}
	}
	// A refusal removes only a worktree it made: fix-login, reopened, stays.
	if got := testhome.Git(t, repo, "branch", "--list", "--format=%(refname:short)", "worktree-*"); got != "worktree-fix-login\n"+random.Branch {
		t.Fatalf("worktree branches = %q, want only %s and worktree-fix-login", got, random.Branch)
	}
	if n := strings.Count(testhome.Git(t, repo, "worktree", "list", "--porcelain"), "worktree "); n != 3 {
		t.Fatalf("worktrees = %d, want the checkout, %s and fix-login", n, random.Name)
	}
}

func TestWorktreeSessionShowsTheWorktreeBranch(t *testing.T) {
	_, srv := newTestServer(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	branch := workspaceBranch(repo)

	detail, wt := postWorktreeSession(t, srv.URL, repo, "fix-login")
	if detail.Worktree != wt.Root || detail.Branch != "worktree-fix-login" {
		t.Fatalf("live detail worktree %q on %q, want %s on worktree-fix-login", detail.Worktree, detail.Branch, wt.Root)
	}
	if sum, _, err := summarizeSession(detail.Id); err != nil || sum.Worktree != wt.Root {
		t.Fatalf("saved summary worktree = %q (%v), want %s", sum.Worktree, err, wt.Root)
	}
	rows := []serverapi.Session{{Workspace: repo, Worktree: wt.Root}, {Workspace: repo}}
	fillBranches(rows)
	if rows[0].Branch != "worktree-fix-login" || rows[1].Branch != branch {
		t.Fatalf("listed branches = %q, %q; want worktree-fix-login, then the checkout's %q", rows[0].Branch, rows[1].Branch, branch)
	}
}

func TestWorktreeStateSaysWhenAnotherSessionWorksThere(t *testing.T) {
	_, srv := newTestServer(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)

	first, wt := postWorktreeSession(t, srv.URL, repo, "fix-login")
	if wt.Shared {
		t.Fatal("a worktree only one session works in reads as shared")
	}
	if _, wt := postWorktreeSession(t, srv.URL, repo, "fix-login"); !wt.Shared {
		t.Fatal("the second session in fix-login does not read it as shared")
	}
	if wt := worktreeOf(t, srv.URL, first.Id); !wt.Shared {
		t.Fatal("the first session in fix-login does not see the second")
	}
	if _, wt := postWorktreeSession(t, srv.URL, repo, "other"); wt.Shared {
		t.Fatal("a worktree of its own reads as shared")
	}
}

func TestListingCarriesTokensAndLastError(t *testing.T) {
	s, srv := newTestServer(t)
	const id = "20240101-000000-gggg"
	seedSession(t, id, "origin")
	path, err := sessionFilePath(id)
	if err != nil {
		t.Fatal(err)
	}
	usage := func(req string) SessionMessage {
		return SessionMessage{Type: "usage", Timestamp: time.Now(), Usage: &SessionUsage{RequestID: req, SessionID: id, Usage: parallelworks.Usage{PromptTokens: 1200, CompletionTokens: 34}}}
	}
	if err := appendJSONL(path, usage("r1"), usage("r2"), usage("r2")); err != nil {
		t.Fatal(err)
	}
	if row, _ := listedSession(t, srv.URL, id); row.InputTokens != 2400 || row.OutputTokens != 68 {
		t.Fatalf("tokens = %d in, %d out; want 2400, 68", row.InputTokens, row.OutputTokens)
	}

	live := NewSessionId()
	ls, err := s.createSession(live, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	ls.handleTurnMessage(AgentStreamEvent{Type: "error", Content: "provider returned 500"}, "")
	if detail := getJSON[serverapi.SessionDetail](t, srv.URL+"/v1/sessions/"+live); detail.LastError != "provider returned 500" {
		t.Fatalf("lastError = %q", detail.LastError)
	}
	ls.handleTurnMessage(AgentStreamEvent{Type: "error", Content: "interrupted", Interrupted: true}, "")
	// Read before unlocking: the turn this starts fails against the fake
	// provider and records its own error.
	ls.mu.Lock()
	ls.startTurnLocked(turnPrompt{turnId: "t"})
	got := ls.lastError
	ls.mu.Unlock()
	if got != "" {
		t.Fatalf("a new turn should clear the failure, got %q", got)
	}
}

// Archiving shuts a session down: nothing runs in it, and its
// schedules wait in the transcript until opening it restores it.
func TestArchiveShutsTheSessionDownUntilItIsOpened(t *testing.T) {
	s, srv := newTestServer(t)
	const id = "20240101-000000-cece"
	seedSession(t, id, "origin")
	if err := SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/attach", map[string]string{}); status >= 300 {
		t.Fatalf("attach: %d %s", status, body)
	}
	job, err := s.get(id).schedules.create("5 * * * *", "check the build", true)
	if err != nil {
		t.Fatal(err)
	}

	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/archive", nil); status >= 300 {
		t.Fatalf("archive: %d %s", status, body)
	}
	if s.get(id) != nil {
		t.Fatal("an archived session is still hosted, so its schedules still fire")
	}
	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/messages", map[string]string{"text": "hi"}); status != http.StatusConflict || !strings.Contains(string(body), "session_archived") {
		t.Fatalf("message to an archived session: %d %s, want a session_archived refusal", status, body)
	}

	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/attach", map[string]string{}); status >= 300 {
		t.Fatalf("attach: %d %s", status, body)
	}
	if row, _ := listedSession(t, srv.URL, id); row.ArchivedAt != nil {
		t.Fatalf("opening should restore the session: %+v", row)
	}
	jobs, _ := s.get(id).schedules.list()
	if len(jobs) != 1 || jobs[0].ID != job.ID {
		t.Fatalf("restored schedules = %+v, want %s back", jobs, job.ID)
	}
}

func dialSessionFeed(t *testing.T, base, id string) *websocket.Conn {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(base, "http")+"/v1/sessions/"+id+"/events", nil)
	if resp != nil {
		resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn
}

// A terminal still open on a session archived elsewhere must learn it: the
// archive closes its feed, hosted or parked, the redial opens with the archive,
// and a restore reaches the feed parked there.
func TestArchiveTellsTheFeedsOpenOnIt(t *testing.T) {
	for _, hosted := range []bool{true, false} {
		t.Run(map[bool]string{true: "hosted", false: "parked"}[hosted], func(t *testing.T) {
			_, srv := newTestServer(t)
			const id = "20240101-000000-cecf"
			seedSession(t, id, "origin")
			if err := SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			if hosted {
				if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/attach", map[string]string{}); status >= 300 {
					t.Fatalf("attach: %d %s", status, body)
				}
			}
			feed := dialSessionFeed(t, srv.URL, id)
			if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/archive", nil); status >= 300 {
				t.Fatalf("archive: %d %s", status, body)
			}
			for {
				var ev serverapi.StreamEvent
				if err := feed.ReadJSON(&ev); err != nil {
					if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
						t.Fatal("the archive left the feed open")
					}
					break
				}
				if ev.Type == serverapi.EventArchived {
					t.Fatalf("the open feed was told before its session shut down: %+v", ev)
				}
			}

			feed = dialSessionFeed(t, srv.URL, id)
			var ev serverapi.StreamEvent
			if err := feed.ReadJSON(&ev); err != nil {
				t.Fatal(err)
			}
			if ev.Type != serverapi.EventArchived || ev.Seq != 0 || ev.Archive == nil || ev.Archive.At.IsZero() || ev.Archive.Remote {
				t.Fatalf("the redial opened with %+v, want a local archive", ev)
			}
			if status, body := do(t, http.MethodDelete, srv.URL+"/v1/sessions/"+id+"/archive", nil); status >= 300 {
				t.Fatalf("restore: %d %s", status, body)
			}
			if err := feed.ReadJSON(&ev); err != nil {
				t.Fatal(err)
			}
			if ev.Type != serverapi.EventRestored || ev.Seq != 0 || ev.Archive == nil || ev.Archive.Remote {
				t.Fatalf("after the restore the feed read %+v, want a local restore", ev)
			}
		})
	}
}

func TestArchivedFeedNamesAnArchiveFromTheWeb(t *testing.T) {
	_, srv := newTestServer(t)
	const id = "20240101-000000-ced0"
	seedSession(t, id, "origin")
	if err := archiveSessionView(id, archiveRemote); err != nil {
		t.Fatal(err)
	}
	var ev serverapi.StreamEvent
	if err := dialSessionFeed(t, srv.URL, id).ReadJSON(&ev); err != nil {
		t.Fatal(err)
	}
	if ev.Type != serverapi.EventArchived || ev.Archive == nil || !ev.Archive.Remote {
		t.Fatalf("feed opened with %+v, want an archive from the platform", ev)
	}
}
