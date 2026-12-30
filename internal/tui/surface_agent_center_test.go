package tui

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/serverapi"
)

func centerSessions() []SessionInfo {
	now := time.Now()
	return []SessionInfo{
		{Id: "a", Name: "Optimize build", Workspace: "/src/core", Model: "m:x/b", Effort: "high", Tokens: [2]int64{12500, 800}, UpdatedAt: now.Add(-time.Hour), Status: "running", Branch: "canary", PullRequests: []string{"https://github.com/example/repository/pull/23375"}, PullRequestStates: map[string]string{"https://github.com/example/repository/pull/23375": "merged"}, Preview: "improve the build"},
		{Id: "b", Name: "Fix login", Workspace: "/src/web", Model: "m:x/a", UpdatedAt: now.Add(-2 * time.Hour), Status: "awaiting_approval"},
		{Id: "c", Name: "Add scrollbar", Workspace: "/src/core", Model: "m:x/b", UpdatedAt: now.Add(-3 * time.Hour), Hosted: true},
		{Id: "d", Name: "Old idea", Workspace: "/src/web", Model: "m:x/a", UpdatedAt: now.Add(-48 * time.Hour)},
		{Id: "e", Name: "Archived work", Workspace: "/src/core", Model: "m:x/b", UpdatedAt: now.Add(-72 * time.Hour), Archived: true, Pinned: true, Error: "rate limited"},
	}
}

func openCenter(svc *stubSessions) *agentCenterSurface {
	return openCenterHiding(svc, map[string]bool{})
}

func openCenterHiding(svc *stubSessions, hidden map[string]bool) *agentCenterSurface {
	c := newAgentCenterSurface(svc, "/src/core", Banner{}, hidden)
	_, cmd := c.update(c.fetchChanges()())
	settle(c, cmd)
	c.view(140, 30)
	return c
}

// press sends keys and settles the reads and actions they start off the update
// loop. A pick an action lands as is returned as the intent.
func press(c *agentCenterSurface, keys ...string) surfaceResult {
	var res surfaceResult
	for _, k := range keys {
		var cmd tea.Cmd
		res, cmd = c.update(keyMsg(k))
		if picked, ok := settle(c, cmd); ok {
			res.intent = picked
		}
	}
	return res
}

func settle(c *agentCenterSurface, cmd tea.Cmd) (sessionPickedMsg, bool) {
	var picked sessionPickedMsg
	var ok bool
	for _, msg := range drainBatch(cmd) {
		switch msg := msg.(type) {
		case sessionPickedMsg:
			picked, ok = msg, true
		case centerActionDoneMsg, centerListMsg, centerWatchMsg, centerDetailMsg, centerConfirmWorktreeMsg:
			_, next := c.update(msg)
			if p, found := settle(c, next); found {
				picked, ok = p, true
			}
		}
	}
	return picked, ok
}

func keyMsg(k string) tea.KeyPressMsg {
	switch k {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "shift+tab":
		return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "f3":
		return tea.KeyPressMsg{Code: tea.KeyF3}
	}
	r := []rune(k)[0]
	return tea.KeyPressMsg{Code: r, Text: k}
}

func sessionIDs(c *agentCenterSurface) []string {
	var ids []string
	for _, r := range c.rows {
		if r.kind == rowSession {
			ids = append(ids, r.sess.Id)
		}
	}
	return ids
}

func headers(c *agentCenterSurface) []string {
	var out []string
	for _, r := range c.rows {
		if r.kind == rowHeader {
			out = append(out, r.label)
		}
	}
	return out
}

func selectID(t *testing.T, c *agentCenterSurface, id string) {
	t.Helper()
	for range len(c.rows) {
		if sel, _ := c.selected(); sel.Id == id {
			return
		}
		press(c, "down")
	}
	t.Fatalf("no row %q", id)
}

func TestAgentCenterGroupsProjectsAlphabetically(t *testing.T) {
	c := openCenter(&stubSessions{sessions: centerSessions()})
	if got := sessionIDs(c); !slices.Equal(got, []string{"a", "c", "e", "b", "d"}) {
		t.Fatalf("rows = %v, want projects alphabetically, newest first, an archived pin kept in its project", got)
	}
	if got := headers(c); !slices.Equal(got, []string{"/src/core  3", "/src/web  2"}) {
		t.Fatalf("headers = %v", got)
	}
	if counts := c.counts(); counts != [filterCount]int{5, 1, 1, 1, 1, 1} {
		t.Fatalf("counts = %v", counts)
	}
}

func TestAgentCenterTabsFilterByStatus(t *testing.T) {
	c := openCenter(&stubSessions{sessions: centerSessions()})
	want := [][]string{{"b"}, {"a"}, {"c"}, {"d"}, {"e"}, {"a", "c", "e", "b", "d"}}
	for i, w := range want {
		press(c, "tab")
		if got := sessionIDs(c); !slices.Equal(got, w) {
			t.Fatalf("after %d tabs rows = %v, want %v", i+1, got, w)
		}
	}
	press(c, "tab")
	if got := headers(c); !slices.Equal(got, []string{"/src/web  1 of 2"}) {
		t.Fatalf("a filtered group should count against its total: %v", got)
	}
	press(c, "shift+tab", "shift+tab")
	if c.filter != filterArchived {
		t.Fatalf("shift+tab from All should wrap to Archived, got %d", c.filter)
	}
	view := ansi.Strip(c.view(140, 30))
	if !regexp.MustCompile(`Archived work\s+Archived\s`).MatchString(view) || strings.Contains(view, "Error") {
		t.Fatalf("the Archived tab should list the archived task as Archived, not by its last error:\n%s", view)
	}
}

func TestAgentCenterGroupCyclesAndPersists(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	press(c, "g")
	if got := headers(c); !slices.Equal(got, []string{"Needs you  1", "Working  1", "Ready  1", "Inactive  1", "Archived  1"}) {
		t.Fatalf("status headers = %v, want archived tasks grouped last", got)
	}
	press(c, "g")
	if got := headers(c); !slices.Equal(got, []string{"m:x/a  2", "m:x/b  3"}) || svc.grouping != "model" {
		t.Fatalf("model headers = %v, saved %q", got, svc.grouping)
	}
	if c := openCenter(svc); c.group != groupModel {
		t.Fatal("a reopened list should keep the saved grouping")
	}
	press(c, "g")
	if c.group != groupProject {
		t.Fatal("grouping should cycle back to project")
	}
}

func TestAgentCenterPinnedComeFirst(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	selectID(t, c, "d")
	press(c, "p")
	if got := sessionIDs(c); got[0] != "d" || headers(c)[0] != "Pinned  1" {
		t.Fatalf("rows = %v headers = %v, want d pinned on top", got, headers(c))
	}
	if sel, _ := c.selected(); sel.Id != "d" {
		t.Fatal("pinning should keep the selection")
	}
	press(c, "p")
	if !slices.Equal(svc.actions, []string{"pin d true", "pin d false"}) {
		t.Fatalf("actions = %v", svc.actions)
	}
}

func TestAgentCenterOpenPicksHighlighted(t *testing.T) {
	for _, k := range []string{"enter", "right"} {
		c := openCenter(&stubSessions{sessions: centerSessions()})
		res := press(c, "down", k)
		picked, ok := res.intent.(sessionPickedMsg)
		if !res.close || !ok || !picked.ok || picked.sel.Id != "c" {
			t.Fatalf("%s = %+v, want a pick of c", k, res)
		}
	}
}

func TestAgentCenterOpenCurrentGoesBack(t *testing.T) {
	sessions := centerSessions()
	sessions[2].Current = true
	c := openCenter(&stubSessions{sessions: sessions})
	if sel, _ := c.selected(); !sel.Current {
		t.Fatalf("the list should open on this window's session, not %q", sel.Id)
	}
	res := press(c, "right")
	if picked, ok := res.intent.(sessionPickedMsg); !res.close || !ok || picked.ok {
		t.Fatalf("→ on this window's session = %+v, want a plain close", res)
	}
}

func TestAgentCenterArchiveConfirms(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	press(c, "a")
	if c.mode != modeConfirm || c.confirm.cursor != 1 {
		t.Fatal("a should open the archive dialog on Archive")
	}
	view := ansi.Strip(c.view(140, 30))
	for _, want := range []string{"Archive “Optimize build”?", "They remain in the list there, and you can", "2. Archive task and child agents", "enter select · esc back"} {
		if !strings.Contains(view, want) {
			t.Fatalf("dialog missing %q:\n%s", want, view)
		}
	}
	for _, want := range []string{"Agent command center", "/src/web", "Task details"} {
		if !strings.Contains(view, want) {
			t.Fatalf("the dialog should sit over the list, which is missing %q:\n%s", want, view)
		}
	}
	press(c, "up", "enter")
	if len(svc.actions) != 0 {
		t.Fatalf("Cancel archived anyway: %v", svc.actions)
	}
	press(c, "a", "2")
	if !slices.Equal(svc.actions, []string{"archive a"}) {
		t.Fatalf("actions = %v", svc.actions)
	}
	if got := sessionIDs(c); !slices.Equal(got, []string{"a", "c", "e", "b", "d"}) || !regexp.MustCompile(`Optimize build\s+Archived\s`).MatchString(ansi.Strip(c.view(140, 30))) {
		t.Fatalf("rows = %v, want the archived task still listed under All as Archived", got)
	}
	press(c, "a", "enter")
	if !slices.Equal(svc.actions, []string{"archive a", "archive c"}) {
		t.Fatalf("a then enter should archive the next task: %v", svc.actions)
	}
}

func TestAgentCenterRestoresAnArchivedTaskWithoutAsking(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	selectID(t, c, "e")
	press(c, "a")
	if c.mode != modeList || !slices.Equal(svc.actions, []string{"restore e"}) {
		t.Fatalf("a on an archived task should restore it at once: mode %v, actions %v", c.mode, svc.actions)
	}
	if sel, _ := c.selected(); sel.Id != "e" || sel.Archived {
		t.Fatalf("the highlight should stay on the restored task, got %+v", sel)
	}
	if headers(c)[0] != "Pinned  1" {
		t.Fatalf("headers = %v, want the restored task back on top with its pin", headers(c))
	}
}

func TestAgentCenterDeleteNeedsEnter(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	press(c, "backspace")
	if view := ansi.Strip(c.view(140, 30)); !strings.Contains(view, "Permanently delete “Optimize build”?") {
		t.Fatalf("delete dialog:\n%s", view)
	}
	if c.confirm.cursor != 1 {
		t.Fatal("the delete dialog should open on delete")
	}
	press(c, "up", "2")
	if len(svc.actions) != 0 || c.confirm.cursor != 1 {
		t.Fatalf("2 should only highlight delete: %v", svc.actions)
	}
	press(c, "enter")
	if !slices.Equal(svc.actions, []string{"delete a"}) {
		t.Fatalf("actions = %v", svc.actions)
	}
	press(c, "backspace", "enter")
	if !slices.Equal(svc.actions, []string{"delete a", "delete c"}) {
		t.Fatalf("backspace then enter should delete the next task: %v", svc.actions)
	}
}

func TestAgentCenterDeleteOffersToRemoveTheWorktree(t *testing.T) {
	const root = "/src/core/.agents/worktrees/build"
	svc := &stubSessions{sessions: centerSessions(), worktrees: map[string]serverapi.SessionWorktree{
		"a": {Root: root, Branch: "worktree-build", Removable: true, FileCount: 2, CommitCount: 1},
	}}
	c := openCenter(svc)
	press(c, "backspace")
	view := ansi.Strip(c.view(140, 30))
	for _, want := range []string{"Worktree: " + root, "Branch: worktree-build", "Removing it deletes 2 uncommitted files and 1 commit.", "2. Permanently delete task and child agents, keep the worktree", "3. Permanently delete task, child agents and the worktree"} {
		if !strings.Contains(view, want) {
			t.Fatalf("delete dialog lacks %q:\n%s", want, view)
		}
	}
	if c.confirm.cursor != 1 {
		t.Fatal("the delete dialog should open on keeping the worktree")
	}
	press(c, "3")
	if len(svc.actions) != 0 || c.confirm.cursor != 2 {
		t.Fatalf("3 should only highlight removing the worktree: %v", svc.actions)
	}
	press(c, "down", "enter")
	if !slices.Equal(svc.actions, []string{"delete a with " + root}) {
		t.Fatalf("actions = %v", svc.actions)
	}

	svc.worktrees["c"] = serverapi.SessionWorktree{Root: root + "-c", Removable: true}
	press(c, "backspace", "enter")
	if !slices.Equal(svc.actions, []string{"delete a with " + root, "delete c"}) {
		t.Fatalf("enter keeps the worktree: %v", svc.actions)
	}
}

func TestAgentCenterDeleteKeepsAWorktreeItCannotRemove(t *testing.T) {
	const root = "/elsewhere/checkout"
	svc := &stubSessions{sessions: centerSessions(), worktrees: map[string]serverapi.SessionWorktree{"a": {Root: root}}}
	c := openCenter(svc)
	press(c, "backspace")
	view := ansi.Strip(c.view(140, 30))
	if !strings.Contains(view, "The worktree stays on the computer") || strings.Contains(view, "3. ") {
		t.Fatalf("delete dialog:\n%s", view)
	}
	press(c, "3", "down", "enter")
	if !slices.Equal(svc.actions, []string{"delete a"}) {
		t.Fatalf("actions = %v", svc.actions)
	}
}

// The window leaves its own session first, and the worktree goes with the delete that follows.
func TestDetachDeletesTheWorktreeItWasAskedTo(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)
	updated, cmd := m.Update(agentCenterDetachMsg{action: "delete", sel: SessionInfo{Id: "old", Workspace: "/w"}, worktreeRoot: "/w/.agents/worktrees/fix"})
	m = updated.(FSModel)
	var result resumeSessionResultMsg
	for _, msg := range drainBatch(cmd) {
		if r, ok := msg.(resumeSessionResultMsg); ok {
			result = r
		}
	}
	m.Update(result)
	if !slices.Equal(agent.centerActions, []string{"blank /w", "delete old /w/.agents/worktrees/fix"}) {
		t.Fatalf("actions = %v", agent.centerActions)
	}
}

func TestAgentCenterDeletesAnEmptySessionWithoutAsking(t *testing.T) {
	sessions := centerSessions()
	sessions[0].Name, sessions[0].Preview = "", ""
	svc := &stubSessions{sessions: sessions}
	c := openCenter(svc)
	press(c, "backspace")
	if c.mode != modeList || !slices.Equal(svc.actions, []string{"delete a"}) {
		t.Fatalf("deleting an empty session should not ask, mode %v actions %v", c.mode, svc.actions)
	}
}

func TestAgentCenterHighlightsTheNearestRowAfterADelete(t *testing.T) {
	for _, tc := range []struct{ deleted, want string }{
		{"b", "d"}, // the row below takes its place
		{"d", "b"}, // the last row falls back to the one above
		{"f", "c"}, // the last of a group stays in its group
	} {
		live := slices.DeleteFunc(centerSessions(), func(s SessionInfo) bool { return s.Archived })
		sessions := append(live, SessionInfo{Id: "f", Name: "Tidy docs", Workspace: "/src/core", UpdatedAt: time.Now().Add(-4 * time.Hour)})
		svc := &stubSessions{sessions: sessions}
		c := openCenter(svc)
		selectID(t, c, tc.deleted)
		press(c, "backspace", "2", "enter")
		if sel, _ := c.selected(); sel.Id != tc.want {
			t.Errorf("after deleting %s the highlight is on %q, want %q", tc.deleted, sel.Id, tc.want)
		}
	}
}

func TestAgentCenterHighlightsTheNearestRowAfterHiding(t *testing.T) {
	c := openCenter(&stubSessions{sessions: centerSessions()})
	selectID(t, c, "b")
	press(c, "h")
	if sel, _ := c.selected(); sel.Id != "d" {
		t.Fatalf("after hiding b the highlight is on %q, want d", sel.Id)
	}
}

func TestAgentCenterLeavesThisWindowsSessionBeforeArchiving(t *testing.T) {
	sessions := centerSessions()
	sessions[0].Current = true
	svc := &stubSessions{sessions: sessions}
	c := openCenter(svc)
	res := press(c, "a", "2")
	detach, ok := res.intent.(agentCenterDetachMsg)
	if !res.close || !ok || detach.action != "archive" || detach.sel.Id != "a" || len(svc.actions) != 0 {
		t.Fatalf("archiving this window's session = %+v, actions %v", res, svc.actions)
	}
}

func TestDetachSwitchesToABlankSessionThenArchives(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)
	updated, cmd := m.Update(agentCenterDetachMsg{action: "archive", sel: SessionInfo{Id: "old", Workspace: "/w"}})
	m = updated.(FSModel)
	if _, ok := m.host.owner().(*switchSpinner); !ok || !slices.Equal(agent.centerActions, []string{"blank /w"}) {
		t.Fatalf("detach should start switching to a blank session first: owner %T, actions %v", m.host.owner(), agent.centerActions)
	}
	var result resumeSessionResultMsg
	for _, msg := range drainBatch(cmd) {
		if r, ok := msg.(resumeSessionResultMsg); ok {
			result = r
		}
	}
	if result.sel.Id != "blank" {
		t.Fatalf("no switch to the blank session: %+v", result)
	}
	updated, _ = m.Update(result)
	m = updated.(FSModel)
	if !slices.Equal(agent.centerActions, []string{"blank /w", "archive old"}) {
		t.Fatalf("actions = %v", agent.centerActions)
	}
	if _, ok := m.host.owner().(*agentCenterSurface); !ok {
		t.Fatal("the agents list should come back over the blank session")
	}
}

func TestArchiveCommandLeavesTheChatOnABlankSession(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionID: "old", sessionLabel: "Fix login"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, SessionWorkspace: "/w"})
	m = sizedFS(t, m, 100, 30)
	m.composer.textarea.SetValue("/archive")
	updated, cmd := m.submitComposer()
	m = updated.(FSModel)
	if _, ok := m.host.owner().(*switchSpinner); !ok || !slices.Equal(agent.centerActions, []string{"blank /w"}) {
		t.Fatalf("/archive should switch to a blank session in its project first: owner %T, actions %v", m.host.owner(), agent.centerActions)
	}
	var result resumeSessionResultMsg
	for _, msg := range drainBatch(cmd) {
		if r, ok := msg.(resumeSessionResultMsg); ok {
			result = r
		}
	}
	updated, _ = m.Update(result)
	m = updated.(FSModel)
	if !slices.Equal(agent.centerActions, []string{"blank /w", "archive old"}) {
		t.Fatalf("actions = %v", agent.centerActions)
	}
	if m.host.owner() != nil {
		t.Fatalf("/archive should leave the chat open, got %T", m.host.owner())
	}
	if !hasNotice(m.cur().items, "Archived “Fix login”. Open it from /resume to restore it.") {
		t.Fatal("/archive should say what it archived and how to restore it")
	}
}

func TestArchiveCommandWithNothingToArchiveStays(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", sessionID: "old", convHistory: []HistoryItem{}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, SessionWorkspace: "/w"})
	m = sizedFS(t, m, 100, 30)
	m.composer.textarea.SetValue("/archive")
	updated, _ := m.submitComposer()
	m = updated.(FSModel)
	if len(agent.centerActions) != 0 || m.detach != nil || m.host.owner() != nil {
		t.Fatalf("an empty session should not be switched away from: actions %v, detach %+v, owner %T", agent.centerActions, m.detach, m.host.owner())
	}
	if !hasNotice(m.cur().items, "Nothing to archive yet.") {
		t.Fatal("/archive on an empty session should say there is nothing to archive")
	}
}

func TestDetachRefusedWithACommandQueuedLeavesNothingPending(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)
	m.sessions[0].cancelTurn = func() {}
	m.sessions[0].queued = []string{"/model"}
	updated, _ := m.Update(agentCenterDetachMsg{action: "delete", sel: SessionInfo{Id: "old", Workspace: "/w"}})
	m = updated.(FSModel)
	if m.detach != nil || len(agent.centerActions) != 0 {
		t.Fatalf("a refused detach must leave nothing behind: detach %+v, actions %v", m.detach, agent.centerActions)
	}
	m.detach = &agentCenterDetachMsg{action: "delete", sel: SessionInfo{Id: "old"}}
	if updated, _ := m.resumeSelected(SessionInfo{Id: "other"}, false); updated.(FSModel).detach != nil {
		t.Fatal("a refused resume must drop the detach, or a later resume deletes the session")
	}
}

func TestAgentCenterHideLastsUntilOpened(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	hidden := map[string]bool{}
	c := openCenterHiding(svc, hidden)
	press(c, "h")
	if slices.Contains(sessionIDs(c), "a") || len(svc.actions) != 0 {
		t.Fatalf("h should hide a in this window only: rows %v, actions %v", sessionIDs(c), svc.actions)
	}
	svc.sessions[0].UpdatedAt = time.Now()
	svc.sessions[0].Status = "awaiting_approval"
	c.update(centerListMsg{gen: c.gen, sessions: svc.sessions})
	if slices.Contains(sessionIDs(c), "a") {
		t.Fatal("activity should not bring a hidden session back")
	}
	if c := openCenterHiding(svc, hidden); slices.Contains(sessionIDs(c), "a") {
		t.Fatal("reopening the list should keep it hidden")
	}
}

func TestAgentCenterStopOnlyWhenRunning(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	press(c, "x")
	selectID(t, c, "d")
	press(c, "x")
	if !slices.Equal(svc.actions, []string{"stop a"}) {
		t.Fatalf("actions = %v", svc.actions)
	}
}

func TestAgentCenterForkOpensTheCopy(t *testing.T) {
	sessions := centerSessions()
	for i := range sessions {
		sessions[i].LiveHost = "laptop"
	}
	svc := &stubSessions{sessions: sessions, forkID: "a2"}
	c := openCenter(svc)
	res := press(c, "f")
	picked, ok := res.intent.(sessionPickedMsg)
	if !ok || !picked.ok || picked.sel.Id != "a2" || picked.sel.Name != "Optimize build (fork)" {
		t.Fatalf("fork = %+v", res)
	}
	if picked.sel.LiveHost != "" {
		t.Fatalf("the copy reads live on %q, so it can't open in another directory", picked.sel.LiveHost)
	}
}

func TestAgentCenterNewUsesHighlightedProject(t *testing.T) {
	c := openCenter(&stubSessions{sessions: centerSessions()})
	selectID(t, c, "b")
	res := press(c, "n")
	if msg, ok := res.intent.(agentCenterNewMsg); !ok || msg.workspace != "/src/web" || !res.close {
		t.Fatalf("n = %+v", res)
	}
}

func TestAgentCenterNewWorktreeOpensTheNamedWorktreeInTheBackground(t *testing.T) {
	for _, tc := range []struct{ typed, want string }{
		{"fix-login", `worktree /src/web "fix-login"`},
		{"", `worktree /src/web ""`},
	} {
		svc := &stubSessions{sessions: centerSessions()}
		c := openCenter(svc)
		selectID(t, c, "b")
		c.update(keyMsg("w"))
		for _, r := range tc.typed {
			c.update(keyMsg(string(r)))
		}
		_, cmd := c.update(keyMsg("enter"))
		if !c.loading() || c.busy != "Opening worktree…" || cmd == nil {
			t.Fatalf("%q: enter should show it is opening the worktree", tc.typed)
		}
		if res, _ := c.update(keyMsg("esc")); res.close {
			t.Fatal("keys should wait out the worktree")
		}
		picked, ok := cmd().(sessionPickedMsg)
		if !slices.Equal(svc.actions, []string{tc.want}) || !ok || !picked.worktree {
			t.Fatalf("worktree pick = %+v, actions %v, want %s", picked, svc.actions, tc.want)
		}
	}
}

func TestAgentCenterNewWorktreeAsksForANameAndEscCancels(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	selectID(t, c, "b")
	c.update(keyMsg("w"))
	if view := ansi.Strip(c.view(100, 30)); !strings.Contains(view, "New worktree in /src/web › empty for a random name") || !strings.Contains(view, "enter open") {
		t.Fatalf("w should ask for the worktree's name:\n%s", view)
	}
	if res, cmd := c.update(keyMsg("esc")); res.close || cmd != nil || c.naming || len(svc.actions) > 0 {
		t.Fatalf("esc should only close the name field: close %v, naming %v, actions %v", res.close, c.naming, svc.actions)
	}
}

func TestAgentCenterRename(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	press(c, "r")
	if !strings.Contains(ansi.Strip(c.footer()), "esc back  enter rename") {
		t.Fatalf("rename footer = %q", ansi.Strip(c.footer()))
	}
	c.renameInput.SetValue("")
	press(c, "N", "e", "w", "enter")
	if svc.renamed != [2]string{"a", "New"} {
		t.Fatalf("renamed = %v", svc.renamed)
	}
}

func TestAgentCenterSearch(t *testing.T) {
	c := openCenter(&stubSessions{sessions: centerSessions()})
	press(c, "f3", "l", "o", "g")
	if got := sessionIDs(c); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("search rows = %v", got)
	}
	if c.counts()[filterAll] != 5 {
		t.Fatal("tab counts should ignore the search")
	}
	res := press(c, "enter")
	if picked, ok := res.intent.(sessionPickedMsg); !ok || picked.sel.Id != "b" || c.searching || c.search.Value() != "" {
		t.Fatalf("enter in search = %+v, searching %v", res, c.searching)
	}

	c = openCenter(&stubSessions{sessions: centerSessions()})
	press(c, "/", "x", "/")
	if !c.searching || c.search.Value() != "x/" {
		t.Fatalf("a typed / should join the query, got %q (searching %v)", c.search.Value(), c.searching)
	}
	press(c, "f3")
	if c.searching || len(sessionIDs(c)) != 5 {
		t.Fatal("toggling search off should clear the query")
	}
	press(c, "?")
	if c.mode != modeHelp {
		t.Fatal("? should open the help")
	}
	view := ansi.Strip(c.view(140, 30))
	for _, want := range []string{"New worktree", "Pin/unpin", "backspace"} {
		if !strings.Contains(view, want) {
			t.Fatalf("help missing %q:\n%s", want, view)
		}
	}
	press(c, "esc")
	if c.mode != modeList {
		t.Fatal("esc should leave the help")
	}
}

func TestAgentCenterShowMore(t *testing.T) {
	var sessions []SessionInfo
	now := time.Now()
	for i := range centerPageSize + 5 {
		sessions = append(sessions, SessionInfo{Id: string(rune('A' + i)), Workspace: "/a", UpdatedAt: now.Add(-time.Duration(i) * time.Minute)})
	}
	sessions = append(sessions, SessionInfo{Id: "other", Workspace: "/b", UpdatedAt: now.Add(-time.Hour)})
	c := openCenter(&stubSessions{sessions: sessions})
	if ids := sessionIDs(c); len(ids) != centerPageSize+1 || ids[len(ids)-1] != "other" {
		t.Fatalf("a long project should not hide the next one, got %v", ids)
	}
	for c.rows[c.cursor].kind != rowMore {
		press(c, "down")
	}
	if !strings.Contains(ansi.Strip(c.view(140, 30)), "Show more") {
		t.Fatal("Show more row missing")
	}
	press(c, "enter")
	if n := len(sessionIDs(c)); n != centerPageSize+6 {
		t.Fatalf("after show more %d rows", n)
	}
	if sel, _ := c.selected(); sel.Id != sessions[centerPageSize].Id {
		t.Fatalf("show more should land on the first new session, got %q", sel.Id)
	}
}

func TestAgentCenterDropsAReadOlderThanTheShownOne(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	stale := c.fetchChanges()().(centerListMsg)
	svc.sessions[3].Status = "running"
	c.update(c.fetchChanges()())
	c.update(stale)
	if c.counts()[filterWorking] != 2 {
		t.Fatalf("an older read should not replace a newer one, working = %d", c.counts()[filterWorking])
	}
}

func TestAgentCenterStopLeavesAnotherHostsTask(t *testing.T) {
	sessions := centerSessions()
	sessions[0].Status, sessions[0].LiveHost = "live_elsewhere", "box"
	svc := &stubSessions{sessions: sessions}
	c := openCenter(svc)
	selectID(t, c, "a")
	press(c, "x")
	if len(svc.actions) != 0 || !strings.Contains(c.notice, "box") {
		t.Fatalf("stop on another host's task: actions %v, notice %q", svc.actions, c.notice)
	}
}

func TestAgentCenterDetailsPane(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions(), histories: map[string][]HistoryItem{
		"a": {{Kind: "user", Text: "go"}, {Kind: "assistant", Text: "Merged the build fix."}},
	}}
	c := openCenter(svc)
	view := ansi.Strip(c.view(140, 30))
	for _, want := range []string{"Task details", "Model: m:x/b", "Reasoning: high", "Tokens: 12.5k in · 800 out", "Merged the build fix.", "/src/core", "canary", "Pull request", "✓ example/repository#23375 · Merged", "improve the build"} {
		if !strings.Contains(view, want) {
			t.Fatalf("details missing %q:\n%s", want, view)
		}
	}
	if c.loadDetail() != nil {
		t.Fatal("an unchanged session should not load again")
	}
	selectID(t, c, "b")
	if view := ansi.Strip(c.view(140, 30)); !strings.Contains(view, "Waiting for approval.") || !strings.Contains(view, "No prompt available.") {
		t.Fatalf("a session needing you should say why:\n%s", view)
	}
	svc.sessions[1].WantsAnswer = true
	_, cmd := c.update(c.fetchChanges()())
	settle(c, cmd)
	if view := ansi.Strip(c.view(140, 30)); !strings.Contains(view, "Waiting for an answer.") || strings.Contains(view, "approval") {
		t.Fatalf("a session asking a question should ask for an answer:\n%s", view)
	}
}

func TestAgentCenterPullRequests(t *testing.T) {
	const first = "https://github.com/example/repository/pull/23375"
	const second = "https://github.com/parallelworks/foundation/pull/412"
	const merge = "https://gitlab.example.com/hpc/solvers/mesh-tools/-/merge_requests/7"
	const otherMerge = "https://gitlab.com/example/repository/-/merge_requests/12"
	for _, tt := range []struct {
		name    string
		urls    []string
		heading string
		valid   []string
		labels  []string
	}{
		{name: "none"},
		{name: "one", urls: []string{first}, heading: "Pull request", valid: []string{first}, labels: []string{"example/repository#23375"}},
		{name: "multiple", urls: []string{first, second}, heading: "Pull requests", valid: []string{first, second}, labels: []string{"example/repository#23375", "parallelworks/foundation#412"}},
		{name: "a merge request", urls: []string{merge}, heading: "Merge request", valid: []string{merge}, labels: []string{"hpc/solvers/mesh-tools!7"}},
		{name: "merge requests", urls: []string{merge, otherMerge}, heading: "Merge requests", valid: []string{merge, otherMerge}, labels: []string{"hpc/solvers/mesh-tools!7", "example/repository!12"}},
		{name: "both forges", urls: []string{first, merge}, heading: "Pull requests", valid: []string{first, merge}, labels: []string{"example/repository#23375", "hpc/solvers/mesh-tools!7"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := openCenter(&stubSessions{sessions: []SessionInfo{{Id: "a", Name: "Build", PullRequests: tt.urls}}})
			for _, width := range []int{18, 48} {
				lines := c.detailLines(width)
				var urls, labels []string
				var heading string
				for _, line := range lines {
					plain := ansi.Strip(line)
					if strings.HasPrefix(plain, "Pull request") || strings.HasPrefix(plain, "Merge request") {
						heading = plain
					}
					if matches := osc8SeqRe.FindAllStringSubmatch(line, -1); len(matches) > 0 {
						if len(matches) != 2 || matches[1][1] != "" {
							t.Fatalf("link is not closed on its own line: %q", line)
						}
						urls = append(urls, matches[0][1])
						labels = append(labels, plain)
						if ansi.StringWidth(plain) > width || (width == 18 && !strings.HasSuffix(plain, "…")) {
							t.Fatalf("PR label should fit %d columns: %q", width, plain)
						}
					}
				}
				if heading != tt.heading || !slices.Equal(urls, tt.valid) {
					t.Fatalf("heading = %q, links = %q; want %q, %q", heading, urls, tt.heading, tt.valid)
				}
				if width == 48 && !slices.Equal(labels, tt.labels) {
					t.Fatalf("labels = %q, want %q", labels, tt.labels)
				}
			}
			view := c.view(140, 40)
			for _, url := range tt.valid {
				if !strings.Contains(view, ansi.SetHyperlink(url)) {
					t.Fatalf("view missing terminal link for %q", url)
				}
			}
		})
	}
}

func TestAgentCenterRefreshKeepsSelection(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	press(c, "down")
	svc.sessions[2].UpdatedAt = time.Now().Add(time.Minute) // c moves to the top
	c.update(centerListMsg{gen: c.gen, sessions: svc.sessions})
	if sel, _ := c.selected(); sel.Id != "c" {
		t.Fatalf("selection moved to %q", sel.Id)
	}
	c.update(centerListMsg{gen: c.gen - 1, sessions: nil})
	if len(sessionIDs(c)) == 0 {
		t.Fatal("a superseded refresh should be ignored")
	}
}

func TestAgentCenterLayout(t *testing.T) {
	c := openCenter(&stubSessions{sessions: centerSessions()})
	for _, w := range []int{40, 60, 140} {
		if got := strings.Count(c.view(w, 20), "\n") + 1; got != 20 {
			t.Fatalf("width %d: view is %d lines, want 20", w, got)
		}
	}
	if view := ansi.Strip(c.view(56, 20)); strings.Contains(view, "Updated") || strings.Contains(view, "Task details") {
		t.Fatalf("a narrow list should drop the columns and details:\n%s", view)
	}
	if view := ansi.Strip(c.view(120, 20)); !strings.Contains(view, "Updated") || !strings.Contains(view, "Task details") {
		t.Fatalf("a wide list should show the columns and details:\n%s", view)
	}
	if got := centerTruncate("/a/very/long/path/that/goes/on", 12); got != "/a/ve…oes/on" {
		t.Fatalf("centerTruncate = %q", got)
	}
}

func TestAgentCenterClipsALongTitleShortOfItsStatus(t *testing.T) {
	sessions := centerSessions()
	sessions[1].Name = strings.Repeat("a long title ", 10)
	c := openCenter(&stubSessions{sessions: sessions})
	for line := range strings.SplitSeq(ansi.Strip(c.view(120, 20)), "\n") {
		if list, _, _ := strings.Cut(line, "│"); strings.Contains(list, "a long title") && !strings.Contains(list, "… ") {
			t.Fatalf("the title runs into its status: %q", list)
		}
	}
}

var centerGoldenNow = time.Date(2026, 7, 14, 12, 0, 0, 0, time.UTC)

func goldenCenter() *agentCenterSurface {
	now, pr := centerGoldenNow, "https://github.com/example/repository/pull/23375"
	return openCenter(&stubSessions{
		sessions: []SessionInfo{
			{Id: "a", Name: "Cache Go modules in the docker build", Workspace: "/src/core", Model: "me:anthropic/claude-opus", Effort: "high", Tokens: [2]int64{182400, 9100}, UpdatedAt: now.Add(-12 * time.Minute), Status: "running", Branch: "worktree-build-cache", PullRequests: []string{pr}, PullRequestStates: map[string]string{pr: "open"}, Preview: "the docker build takes 9 minutes, cache the go module downloads"},
			{Id: "b", Name: "Fix the login redirect loop", Workspace: "/src/web", Model: "me:anthropic/claude-sonnet", UpdatedAt: now.Add(-40 * time.Minute), Status: "awaiting_approval"},
			{Id: "c", Name: "Add a scrollbar to the logs panel", Workspace: "/src/core", Model: "me:anthropic/claude-sonnet", UpdatedAt: now.Add(-3 * time.Hour), Hosted: true},
			{Id: "d", Name: "Find out why the nightly end-to-end run times out on the workflow editor", Workspace: "/src/web", Model: "me:anthropic/claude-opus", UpdatedAt: now.Add(-50 * time.Hour)},
			{Id: "e", Name: "Upgrade the Postgres chart to 16", Workspace: "/src/core", Model: "me:anthropic/claude-sonnet", UpdatedAt: now.Add(-6 * 24 * time.Hour), Archived: true},
		},
		histories: map[string][]HistoryItem{"a": {
			{Kind: "user", Text: "the docker build takes 9 minutes, cache the go module downloads"},
			{Kind: "assistant", Text: "Moved `go mod download` into its own layer: a clean build takes **3m 40s**."},
		}},
		worktrees: map[string]serverapi.SessionWorktree{"a": {Root: "/src/core/.agents/worktrees/build-cache", Branch: "worktree-build-cache", Removable: true, FileCount: 2, CommitCount: 1}},
	})
}

// snapshotCenter stops c's clock last, as loading the list sets it to now.
func snapshotCenter(t *testing.T, c *agentCenterSurface, w, h int) {
	t.Helper()
	c.now = centerGoldenNow
	m := sizedFS(t, goldenFS(t), w, h)
	m.openSurface(c)
	snapshot(t, m)
}

func TestGoldenAgentCenter(t *testing.T) {
	snapshotCenter(t, goldenCenter(), 80, 24)
}

func TestGoldenAgentCenterWide(t *testing.T) {
	snapshotCenter(t, goldenCenter(), 120, 30)
}

func TestGoldenAgentCenterDeleteDialog(t *testing.T) {
	c := goldenCenter()
	press(c, "backspace")
	snapshotCenter(t, c, 120, 30)
}

func TestLeftArrowOpensAgentCenter(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 30)
	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	m = updated.(FSModel)
	if _, ok := m.host.owner().(*agentCenterSurface); !ok {
		t.Fatal("← at an empty prompt should open the agents list")
	}
	updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(FSModel)
	if m.host.owner() != nil {
		t.Fatal("esc should go back to the session")
	}
	m.composer.textarea.SetValue("draft")
	updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if updated.(FSModel).host.owner() != nil {
		t.Fatal("← in a draft moves the cursor")
	}
}

// heldLaunchFS is `pw agents` as it starts: on the agents list, in no session yet.
func heldLaunchFS(t *testing.T, agent *stubAgent) FSModel {
	t.Helper()
	agent.mode, agent.heldSession, agent.convHistory = "accept-edits", true, []HistoryItem{}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, AgentCenter: true, Workspace: "/w", SessionWorkspace: "/w"})
	m = sizedFS(t, m, 100, 30)
	requireSurface[*agentCenterSurface](t, m)
	if len(agent.centerActions) != 0 {
		t.Fatalf("opening the agents list started a session: %v", agent.centerActions)
	}
	return m
}

// landHeldStart stands in for the tea runtime: the held session starts off the
// update loop, so the test runs the returned batch and feeds its result back.
func landHeldStart(t *testing.T, model tea.Model, cmd tea.Cmd) FSModel {
	t.Helper()
	m := model.(FSModel)
	if !strings.Contains(footerText(m), "Starting session...") {
		t.Fatalf("the held session is not starting; footer:\n%s", footerText(m))
	}
	for _, msg := range drainBatch(cmd) {
		if landed, ok := msg.(heldSessionMsg); ok {
			next, _ := m.Update(landed)
			return next.(FSModel)
		}
	}
	t.Fatal("the start never landed")
	return m
}

func TestLeavingTheAgentsListStartsTheSessionTheLaunchHeldBack(t *testing.T) {
	for name, k := range map[string]tea.KeyPressMsg{"esc": {Code: tea.KeyEscape}, "new": keyMsg("n")} {
		t.Run(name, func(t *testing.T) {
			agent := &stubAgent{}
			next, cmd := heldLaunchFS(t, agent).Update(k)
			if len(agent.centerActions) != 0 {
				t.Fatalf("the session started on the update loop: %v", agent.centerActions)
			}
			m := landHeldStart(t, next, cmd)
			if m.host.owner() != nil || !slices.Equal(agent.centerActions, []string{"start"}) {
				t.Fatalf("owner %T, actions %v; want the composer on a started session", m.host.owner(), agent.centerActions)
			}
		})
	}
}

func TestOpeningASessionFromTheAgentsListStartsNoOther(t *testing.T) {
	agent := &stubAgent{}
	m := heldLaunchFS(t, agent)
	next, cmd := m.Update(sessionPickedMsg{sel: SessionInfo{Id: "saved-1", Workspace: "/w"}, ok: true})
	m = completeSessionSwitch(t, next.(FSModel), cmd)
	if agent.resumedSession != "saved-1" || len(agent.centerActions) != 0 || m.host.owner() != nil {
		t.Fatalf("resumed %q, actions %v, owner %T; want saved-1 opened and no session started", agent.resumedSession, agent.centerActions, m.host.owner())
	}
}

// A refused resume would otherwise leave the window on the composer in no session.
func TestAFailedResumeFromTheAgentsListStartsTheHeldSession(t *testing.T) {
	agent := &stubAgent{resumeErr: errors.New("session is live in another process")}
	m := heldLaunchFS(t, agent)
	next, cmd := m.Update(sessionPickedMsg{sel: SessionInfo{Id: "saved-1", Workspace: "/w"}, ok: true})
	m = next.(FSModel)
	for _, msg := range drainBatch(cmd) {
		if refused, ok := msg.(resumeSessionResultMsg); ok {
			next, cmd = m.Update(refused)
		}
	}
	m = landHeldStart(t, next, cmd)
	if m.host.owner() != nil || !slices.Equal(agent.centerActions, []string{"start"}) {
		t.Fatalf("owner %T, actions %v; want the composer on a started session", m.host.owner(), agent.centerActions)
	}
	if !hasNotice(m.cur().items, "Failed to resume session: session is live in another process") {
		t.Fatal("the refusal should say why")
	}
}

// The launch has a saved model, so a refused start must not ask for one.
func TestAHeldSessionThatFailsToStartSaysWhy(t *testing.T) {
	agent := &stubAgent{startErr: errors.New("the daemon refused")}
	next, cmd := heldLaunchFS(t, agent).Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m := landHeldStart(t, next, cmd)
	if m.host.owner() != nil || !hasNotice(m.cur().items, "Failed to start a session: the daemon refused") {
		t.Fatalf("owner %T; want the composer back with the failure noted", m.host.owner())
	}
}

func TestAgentCenterFollowsTheChangeFeed(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	c.init()
	// The feed's own reads run here, not under settle, so none is left parked
	// on the channel to swallow a change the test sends.
	c.update(c.watch()())
	if svc.watching != 1 {
		t.Fatalf("opening should subscribe once, watching %d", svc.watching)
	}
	svc.sessions[3].Status = "running"
	svc.changes <- SessionsChange{Ids: []string{svc.sessions[3].Id}, Rows: []SessionInfo{svc.sessions[3]}}
	svc.loadErr = errors.New("a patch must not list every session again")
	c.update(waitForChange(svc.changes, c.gen)())
	if c.counts()[filterWorking] != 2 {
		t.Fatalf("a reported change should patch its row in, working = %d", c.counts()[filterWorking])
	}
	svc.changes <- SessionsChange{Ids: []string{svc.sessions[3].Id}}
	c.update(waitForChange(svc.changes, c.gen)())
	if slices.Contains(sessionIDs(c), svc.sessions[3].Id) {
		t.Fatal("a change with no row should drop the session")
	}
	svc.loadErr = nil

	close(svc.changes)
	c.update(waitForChange(svc.changes, c.gen)())
	if !c.stale || !strings.Contains(ansi.Strip(c.view(140, 30)), "Reconnecting — agent list is stale") {
		t.Fatal("a dropped feed should mark the list stale")
	}
	svc.changes = nil
	c.update(centerReconnectMsg{gen: c.gen})
	c.update(c.watch()())
	if c.stale || svc.watching != 1 {
		t.Fatalf("reconnecting should resubscribe: stale %v, watching %d", c.stale, svc.watching)
	}

	var h surfaceHost
	h.open(c)
	h.remove("agents")
	if svc.watching != 0 {
		t.Fatalf("closing should end the feed, watching %d", svc.watching)
	}
}

// drainBatch runs a command and the batch it returns, but not ticks or feeds
// that would block.
func drainBatch(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		batch, ok := msg.(tea.BatchMsg)
		if !ok {
			return []tea.Msg{msg}
		}
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, drainBatch(c)...)
		}
		return out
	case <-time.After(50 * time.Millisecond):
		return nil
	}
}

func TestAgentCenterShowsAFailedTurnAsNeedingYou(t *testing.T) {
	sessions := centerSessions()
	sessions[2].Error = "provider returned 500"
	sessions[2].Hosted, sessions[2].Status = true, ""
	c := openCenter(&stubSessions{sessions: sessions})
	if c.counts()[filterNeedsYou] != 2 {
		t.Fatalf("a failed task should count under Needs you: %v", c.counts())
	}
	selectID(t, c, "c")
	view := ansi.Strip(c.view(140, 30))
	for _, want := range []string{"Error", "Task encountered an error.", "provider returned 500"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q:\n%s", want, view)
		}
	}
}

func TestAgentCenterOpensATaskLiveElsewhereReadOnly(t *testing.T) {
	sessions := centerSessions()
	sessions[0].Status, sessions[0].LiveHost = "live_elsewhere", "box-2"
	svc := &stubSessions{sessions: sessions, histories: map[string][]HistoryItem{
		"a": {{Kind: "user", Text: "go"}, {Kind: "assistant", Text: "Still compiling."}},
	}}
	c := openCenter(svc)
	res := press(c, "enter")
	snap, ok := res.push.(*snapshotSurface)
	if !ok || res.close || res.intent != nil {
		t.Fatalf("opening a task live elsewhere = %+v, want a snapshot over the list", res)
	}
	view := ansi.Strip(snap.view(100, 20))
	for _, want := range []string{"Read-only snapshot: this task is live on box-2.", "Still compiling."} {
		if !strings.Contains(view, want) {
			t.Fatalf("snapshot missing %q:\n%s", want, view)
		}
	}
	for _, k := range []string{"esc", "left"} {
		key := keyMsg(k)
		if k == "left" {
			key = tea.KeyPressMsg{Code: tea.KeyLeft}
		}
		if res, _ := snap.update(key); !res.close {
			t.Fatalf("%s should leave the snapshot", k)
		}
	}
}

func TestAgentCenterKeymapOverrides(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions(), keymap: map[string][]string{
		"archive": {"A"}, "hide": {}, "toggle_pin": {"P"}, "bogus": {"z"},
	}}
	c := openCenter(svc)
	press(c, "a")
	if c.mode != modeList {
		t.Fatal("a rebound archive should no longer answer to a")
	}
	press(c, "h")
	if !slices.Contains(sessionIDs(c), "a") {
		t.Fatal("an unbound hide should do nothing")
	}
	press(c, "A")
	if c.mode != modeConfirm {
		t.Fatal("A should archive")
	}
	press(c, "esc", "?")
	view := ansi.Strip(c.view(140, 30))
	for _, want := range []string{`A\s+Archive`, `P\s+Pin/unpin`, `—\s+Hide`} {
		if !regexp.MustCompile(want).MatchString(view) {
			t.Fatalf("help should show the bound keys, missing %q:\n%s", want, view)
		}
	}
}

func TestOpenAgentsKeyOpensTheListFromTheChat(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", agentsKeymap: map[string][]string{"open_agents": {"ctrl+g"}}}})
	m = sizedFS(t, m, 100, 30)
	m.composer.textarea.SetValue("a draft")
	updated, _ := m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if _, ok := updated.(FSModel).host.owner().(*agentCenterSurface); !ok {
		t.Fatal("the open_agents key should open the agents list even over a draft")
	}
}

func TestAgentCenterPatchSurvivesAnOlderRead(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	before := slices.Clone(svc.sessions)
	read := c.fetchChanges()
	running := before[3]
	running.Status = "running"
	c.changed(SessionsChange{Ids: []string{running.Id}, Rows: []SessionInfo{running}})
	// The read was sent before the change and lands after it, with the old row.
	svc.sessions = before
	c.update(read())
	if c.counts()[filterWorking] != 2 {
		t.Fatalf("an older read undid the change: working = %d", c.counts()[filterWorking])
	}
	if c.patches != nil {
		t.Fatal("patches outlived the reads they guard against")
	}
}

func TestAgentCenterDialLandingAfterCloseIsEnded(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	c.init()
	dial := c.watch()
	c.closed()
	c.update(dial())
	if svc.watching != 0 || c.stopWatch != nil {
		t.Fatalf("a closed list kept a feed it dialed: watching %d", svc.watching)
	}
}

func TestAgentCenterActionsRunOffTheUpdateLoop(t *testing.T) {
	svc := &stubSessions{sessions: centerSessions()}
	c := openCenter(svc)
	_, cmd := c.update(keyMsg("p"))
	if len(svc.actions) != 0 || c.busy != "Pinning task…" {
		t.Fatalf("pin ran on the update loop: actions %v, busy %q", svc.actions, c.busy)
	}
	if _, held := c.update(keyMsg("x")); held != nil || len(svc.actions) != 0 {
		t.Fatal("a key acted while an action was in flight")
	}
	settle(c, cmd)
	if c.busy != "" || !slices.Equal(svc.actions, []string{"pin a true"}) {
		t.Fatalf("after the pin landed: busy %q, actions %v", c.busy, svc.actions)
	}
	if sel, _ := c.selected(); !sel.Pinned {
		t.Fatal("the landed pin should re-read the list")
	}
}
