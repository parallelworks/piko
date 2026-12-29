package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func TestCronToolsCreateListDeleteAndLimit(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.Local)
	m := newScheduleManager(func() time.Time { return now })
	create := &CronCreateTool{manager: m}
	out, err := create.Execute(t.Context(), json.RawMessage(`{"cron":"5 * * * *","prompt":"check","recurring":true}`))
	if err != nil || !strings.Contains(out, "Scheduled recurring task") {
		t.Fatalf("create = %q, %v", out, err)
	}
	jobs, _ := m.list()
	if len(jobs) != 1 || len(jobs[0].ID) != 8 || jobs[0].ExpiresAt.Sub(now) != cronExpiry {
		t.Fatalf("jobs=%+v", jobs)
	}
	listed, _ := (&CronListTool{manager: m}).Execute(t.Context(), nil)
	if !strings.Contains(listed, "fixed recurring") {
		t.Fatal(listed)
	}
	if _, err := (&CronDeleteTool{manager: m}).Execute(t.Context(), json.RawMessage(`{"id":"`+jobs[0].ID+`"}`)); err != nil {
		t.Fatal(err)
	}
	for range maxCronJobs {
		if _, err := m.create("* * * * *", "x", true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.create("* * * * *", "x", true); err == nil {
		t.Fatal("51st job succeeded")
	}
}

func TestCronRestoreDropsPastAndSelfPaced(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.Local)
	m := newScheduleManager(func() time.Time { return now })
	saved := []SessionCron{
		{ID: "repeat01", Expression: "* * * * *", Prompt: "a", Recurring: true, ExpiresAt: now.Add(time.Hour), Next: now.Add(time.Minute)},
		{ID: "expired1", Expression: "* * * * *", Prompt: "b", Recurring: true, ExpiresAt: now.Add(-time.Minute), Next: now.Add(time.Minute)},
		{ID: "future01", Expression: "* * * * *", Prompt: "c", Next: now.Add(time.Minute)},
		{ID: "missed01", Expression: "* * * * *", Prompt: "d", Next: now.Add(-time.Minute)},
	}
	// Restore filtering is isolated from the loop goroutine here.
	m.mu.Lock()
	for _, j := range saved {
		if j.Recurring {
			if !j.ExpiresAt.After(now) {
				continue
			}
		} else if !j.Next.After(now) {
			continue
		}
		m.jobs[j.ID] = j
	}
	m.mu.Unlock()
	jobs, self := m.list()
	if len(jobs) != 2 || self != nil {
		t.Fatalf("restored=%+v self=%+v", jobs, self)
	}
}

func TestSelfPacedWakeStopFallbackAndListing(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.Local)
	m := newScheduleManager(func() time.Time { return now })
	if msg, err := m.wakeup("", 0, true); err != nil || strings.Contains(msg, "stopped") {
		t.Fatalf("stopping an absent loop reported %q, %v", msg, err)
	}
	if _, err := m.wakeup("check", time.Minute, false); err != nil {
		t.Fatal(err)
	}
	list, _ := (&CronListTool{manager: m}).Execute(t.Context(), nil)
	if !strings.Contains(list, "self-paced wakeup") || strings.Contains(list, "fixed") {
		t.Fatal(list)
	}
	m.mu.Lock()
	m.pending["self-paced"] = true
	m.self.Next = time.Time{}
	m.mu.Unlock()
	m.complete("self-paced")
	_, self := m.list()
	if self == nil || self.Next != now.Add(20*time.Minute) {
		t.Fatalf("fallback=%+v", self)
	}
	m.mu.Lock()
	m.pending["self-paced"] = true
	m.self.Next = time.Time{}
	m.mu.Unlock()
	m.complete("self-paced")
	_, self = m.list()
	if self != nil {
		t.Fatal("second omission did not stop")
	}
	if _, err := m.wakeup("check", 59*time.Second, false); err == nil {
		t.Fatal("short delay accepted")
	}
	if _, err := m.wakeup("check", time.Minute, false); err != nil {
		t.Fatal(err)
	}
	if !m.cancelSelf() {
		t.Fatal("cancel failed")
	}
}

func TestLiveSessionScheduledQueueCoalescesAndYieldsToUser(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.Local)
	m := newScheduleManager(func() time.Time { return now })
	ls := &liveSession{agent: NewAgent(AgentConfig{Workspace: t.TempDir()}), turnActive: true, schedules: m}
	m.owner = ls
	m.jobs["job00001"] = SessionCron{ID: "job00001", Expression: "* * * * *", Prompt: "scheduled", Recurring: true, ExpiresAt: now.Add(time.Hour), Next: now}

	m.tick()
	m.tick()
	if len(ls.queued) != 1 || ls.queued[0].scheduleID != "job00001" {
		t.Fatalf("scheduled queue = %+v", ls.queued)
	}
	if queued, err := ls.submit(turnPrompt{text: "user"}); err != nil || !queued {
		t.Fatalf("user submit = %v, %v", queued, err)
	}
	if len(ls.queued) != 2 || ls.queued[0].text != "user" || ls.queued[1].scheduleID != "job00001" {
		t.Fatalf("user did not take priority: %+v", ls.queued)
	}
}

func TestSchedulePersistenceAndResumeFiltering(t *testing.T) {
	setTestHome(t)
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.Local)
	a := &Agent{model: "test-model", workspace: t.TempDir(), sessionId: NewSessionId()}
	a.ensureSessionHeader()
	m := newScheduleManager(func() time.Time { return now })
	m.owner = &liveSession{agent: a}
	job, err := m.create("5 * * * *", "check", true)
	if err != nil {
		t.Fatal(err)
	}
	session, _, _, err := LoadSession(a.sessionId)
	if err != nil || len(session.Crons) != 1 || session.Crons[0].ID != job.ID {
		t.Fatalf("persisted session = %+v, %v", session, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	restored := newScheduleManager(func() time.Time { return now })
	restored.bind(ctx, &liveSession{}, append(session.Crons,
		SessionCron{ID: "expired1", Expression: "* * * * *", Recurring: true, ExpiresAt: now, Next: now.Add(time.Minute)},
		SessionCron{ID: "missed01", Expression: "* * * * *", Next: now},
		SessionCron{ID: "invalid1", Expression: "bad", Recurring: true, ExpiresAt: now.Add(time.Hour), Next: now.Add(time.Minute)},
	))
	jobs, self := restored.list()
	if len(jobs) != 1 || jobs[0].ID != job.ID || self != nil {
		t.Fatalf("restored jobs = %+v, self = %+v", jobs, self)
	}
}

func TestScheduleCancellationOnDeleteClearTeardownAndInterrupt(t *testing.T) {
	newQueued := func() (*scheduleManager, *liveSession) {
		m := newScheduleManager(time.Now)
		ls := &liveSession{agent: NewAgent(AgentConfig{Workspace: t.TempDir()}), turnActive: true, schedules: m}
		m.owner = ls
		return m, ls
	}

	m, ls := newQueued()
	m.jobs["delete01"] = SessionCron{ID: "delete01"}
	m.pending["delete01"] = true
	ls.queued = []turnPrompt{{text: "scheduled", scheduleID: "delete01"}, {text: "user"}}
	if !m.delete("delete01") || len(ls.queued) != 1 || ls.queued[0].text != "user" {
		t.Fatalf("delete left queue %+v", ls.queued)
	}

	m, ls = newQueued()
	m.pending["clear001"] = true
	ls.queued = []turnPrompt{{scheduleID: "clear001"}, {text: "user"}}
	if err := m.clearPersisted(); err != nil {
		t.Fatal(err)
	}
	if len(ls.queued) != 1 || ls.queued[0].text != "user" || m.active() {
		t.Fatalf("clear left queue %+v", ls.queued)
	}

	m, ls = newQueued()
	m.pending["tear0001"] = true
	ls.queued = []turnPrompt{{scheduleID: "tear0001"}}
	ls.cancelScheduled("tear0001")
	if err := m.clearPersisted(); err != nil {
		t.Fatal(err)
	}
	if len(ls.queued) != 0 || m.active() {
		t.Fatalf("teardown cleanup left queue %+v", ls.queued)
	}

	m, ls = newQueued()
	m.self = &selfPacedWake{Prompt: "continue", Next: time.Now().Add(time.Minute)}
	ls.interrupt()
	if m.active() {
		t.Fatal("interrupt left self-paced wake active")
	}
}

func TestScheduledSessionsArePinnedAgainstIdleEviction(t *testing.T) {
	now := time.Now()
	m := newScheduleManager(func() time.Time { return now })
	m.jobs["active01"] = SessionCron{ID: "active01", Next: now.Add(time.Minute)}
	ls := &liveSession{agent: NewAgent(AgentConfig{Workspace: t.TempDir()}), schedules: m, lastActive: now.Add(-sessionIdleTimeout - time.Minute)}
	if ls.claimIdle(now) {
		t.Fatal("session with scheduled work was evictable")
	}
	if err := m.clearPersisted(); err != nil {
		t.Fatal(err)
	}
	if !ls.claimIdle(now) {
		t.Fatal("session without scheduled work was not idle-evictable")
	}
}

func TestScheduledSkillRestrictions(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Skills: map[string]skilldef.Skill{
		"allowed":  {Name: "allowed", Description: "allowed", Body: "body", UserInvocable: true},
		"disabled": {Name: "disabled", Description: "disabled", Body: "body", UserInvocable: true, DisableModelInvocation: true},
	}})
	if got := a.ResolveScheduledPrompt(t.Context(), "allowed", "x", "/allowed x"); !strings.Contains(got, "skill_content") {
		t.Fatal(got)
	}
	for _, name := range []string{"disabled", "unknown", "clear", "mcp__x__y"} {
		original := "/" + name
		if got := a.ResolveScheduledPrompt(t.Context(), name, "", original); got != original {
			t.Errorf("%s resolved to %q", name, got)
		}
	}
}

func TestCronRecurringExpiryIgnoresSparseNext(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.Local)
	m := newScheduleManager(func() time.Time { return now })
	m.jobs["expired1"] = SessionCron{ID: "expired1", Expression: "0 0 1 1 *", Recurring: true, ExpiresAt: now, Next: now.AddDate(1, 0, 0)}
	m.tick()
	if len(m.jobs) != 0 {
		t.Fatalf("expired sparse job remained: %+v", m.jobs)
	}
}

func TestCronQueueFullDoesNotCommitFire(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.Local)
	m := newScheduleManager(func() time.Time { return now })
	ls := &liveSession{turnActive: true, schedules: m, queued: make([]turnPrompt, maxQueuedMessages)}
	m.owner = ls
	original := SessionCron{ID: "job00001", Expression: "* * * * *", Prompt: "scheduled", Recurring: true, ExpiresAt: now.Add(time.Hour), Next: now}
	m.jobs[original.ID] = original
	m.tick()
	if got := m.jobs[original.ID]; got.Next != original.Next || m.pending[original.ID] || len(ls.queued) != maxQueuedMessages {
		t.Fatalf("full queue committed fire: job=%+v pending=%v queued=%d", got, m.pending, len(ls.queued))
	}
	ls.queued = ls.queued[:maxQueuedMessages-1]
	m.tick()
	if got := m.jobs[original.ID]; got.Next != original.Next || !m.pending[original.ID] || len(ls.queued) != maxQueuedMessages {
		t.Fatalf("retry did not enqueue without completing: job=%+v pending=%v queued=%d", got, m.pending, len(ls.queued))
	}
	m.complete(original.ID)
	if got := m.jobs[original.ID]; !got.Next.After(original.Next) || m.pending[original.ID] {
		t.Fatalf("completion did not advance job: job=%+v pending=%v", got, m.pending)
	}
}

func TestScheduledOriginIsStable(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.Local)
	m := newScheduleManager(func() time.Time { return now })
	a := NewAgent(AgentConfig{Workspace: t.TempDir()})
	ls := &liveSession{agent: a, turnActive: true, schedules: m, lastRemote: false}
	m.owner = ls
	m.jobs["remote01"] = SessionCron{ID: "remote01", Expression: "* * * * *", Prompt: "scheduled", Recurring: true, Remote: true, ExpiresAt: now.Add(time.Hour), Next: now}
	m.tick()
	if len(ls.queued) != 1 || !ls.queued[0].remote {
		t.Fatalf("fixed task authority drifted: %+v", ls.queued)
	}
	a.engine.SetRemoteTurn(true)
	if _, err := m.wakeup("continue", time.Minute, false); err != nil {
		t.Fatal(err)
	}
	a.engine.SetRemoteTurn(false)
	_, self := m.list()
	if self == nil || !self.Remote {
		t.Fatalf("self-paced authority drifted: %+v", self)
	}
}

func TestRefusedSelfPacedStartLeavesNoLoop(t *testing.T) {
	for _, remote := range []bool{true, false} {
		t.Run(fmt.Sprintf("remote=%t", remote), func(t *testing.T) {
			m := newScheduleManager(time.Now)
			a := NewAgent(AgentConfig{Workspace: t.TempDir()})
			m.owner = &liveSession{agent: a, schedules: m}
			a.engine.SetRemoteTurn(remote)
			if _, err := m.wakeup("", time.Minute, false); err == nil {
				t.Fatal("a loop started without a prompt")
			}
			if m.active() {
				t.Error("the refused start left a loop running")
			}
			a.engine.SetRemoteTurn(!remote)
			if _, err := m.wakeup("check", time.Minute, false); err != nil {
				t.Fatal(err)
			}
			if _, self := m.list(); self == nil || self.Remote == remote {
				t.Errorf("loop = %+v, want the origin of the turn that started it", self)
			}
		})
	}
}

func TestRemotePromptMakesSelfPacedLoopRemote(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		startedRemote, remote bool
		prompt                string
		wantPrompt            string
		wantRemote            bool
	}{
		{name: "a remote turn rewrites the host's prompt", remote: true, prompt: "deploy", wantPrompt: "deploy", wantRemote: true},
		{name: "a remote turn keeps the host's prompt", remote: true, wantPrompt: "check"},
		{name: "a remote turn repeats the host's prompt", remote: true, prompt: "check", wantPrompt: "check"},
		{name: "the host rewrites its own prompt", prompt: "deploy", wantPrompt: "deploy"},
		{name: "the host rewrites a remote prompt", startedRemote: true, prompt: "deploy", wantPrompt: "deploy", wantRemote: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.Local)
			m := newScheduleManager(func() time.Time { return now })
			a := NewAgent(AgentConfig{Workspace: t.TempDir()})
			ls := &liveSession{agent: a, turnActive: true, schedules: m}
			m.owner = ls
			a.engine.SetRemoteTurn(tc.startedRemote)
			if _, err := m.wakeup("check", time.Minute, false); err != nil {
				t.Fatal(err)
			}
			a.engine.SetRemoteTurn(tc.remote)
			if _, err := m.wakeup(tc.prompt, time.Minute, false); err != nil {
				t.Fatal(err)
			}
			a.engine.SetRemoteTurn(false)
			now = now.Add(time.Minute)
			m.tick()
			if len(ls.queued) != 1 || ls.queued[0].text != tc.wantPrompt || ls.queued[0].remote != tc.wantRemote {
				t.Fatalf("queued %+v, want %q with remote=%t", ls.queued, tc.wantPrompt, tc.wantRemote)
			}
		})
	}
}

func TestSchedulesInASessionWithoutAnAgentAreLocal(t *testing.T) {
	m := newScheduleManager(time.Now)
	m.owner = &liveSession{schedules: m}
	job, err := m.create("5 * * * *", "check", true)
	if err != nil || job.Remote {
		t.Fatalf("create = %+v, %v", job, err)
	}
	if _, err := m.wakeup("continue", time.Minute, false); err != nil {
		t.Fatal(err)
	}
	if jobs, self := m.list(); len(jobs) != 1 || self == nil || self.Remote {
		t.Fatalf("jobs=%+v self=%+v", jobs, self)
	}
}

func TestInterruptReleasesQueuedFixedOccurrenceWithoutConsumingIt(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.Local)
	m := newScheduleManager(func() time.Time { return now })
	ls := &liveSession{schedules: m, turnActive: true}
	m.owner = ls
	job := SessionCron{ID: "job00001", Expression: "* * * * *", Prompt: "scheduled", Recurring: true, ExpiresAt: now.Add(time.Hour), Next: now}
	m.jobs[job.ID] = job
	m.tick()
	ls.stopWork()
	if got := m.jobs[job.ID]; got.Next != job.Next || m.pending[job.ID] {
		t.Fatalf("interrupt consumed queued occurrence: job=%+v pending=%v", got, m.pending)
	}
}

func TestScheduledEarlyTurnExitReleasesPending(t *testing.T) {
	m := newScheduleManager(time.Now)
	a := NewAgent(AgentConfig{Workspace: t.TempDir()})
	ls := &liveSession{agent: a, schedules: m, closed: true}
	m.owner = ls
	m.pending["job00001"] = true
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ls.pumpTurn(ctx, func(error) {}, turnPrompt{scheduleID: "job00001"})
	if m.pending["job00001"] {
		t.Fatal("early turn exit left schedule pending")
	}
}

func TestScheduleClearFailureRollsBack(t *testing.T) {
	m := newScheduleManager(time.Now)
	m.jobs["job00001"] = SessionCron{ID: "job00001"}
	m.pending["job00001"] = true
	m.self = &selfPacedWake{Prompt: "continue"}
	m.persistOverride = func([]SessionCron) error { return errors.New("write failed") }
	if err := m.clearPersisted(); err == nil {
		t.Fatal("clear succeeded despite persistence failure")
	}
	if len(m.jobs) != 1 || !m.pending["job00001"] || m.self == nil {
		t.Fatalf("failed clear destroyed schedules: jobs=%+v pending=%+v self=%+v", m.jobs, m.pending, m.self)
	}
}

func TestSchedulePersistenceIsSerialized(t *testing.T) {
	m := newScheduleManager(time.Now)
	var mu sync.Mutex
	var snapshots [][]SessionCron
	m.persistOverride = func(jobs []SessionCron) error {
		mu.Lock()
		defer mu.Unlock()
		snapshots = append(snapshots, append([]SessionCron(nil), jobs...))
		return nil
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := m.create("* * * * *", "check", true); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(snapshots) != 10 || len(snapshots[len(snapshots)-1]) != 10 {
		t.Fatalf("persistence ordering lost updates: snapshots=%d final=%d", len(snapshots), len(snapshots[len(snapshots)-1]))
	}
}

func TestCronDisableWithholdsToolsSkillAndFiring(t *testing.T) {
	t.Setenv("CLAUDE_CODE_DISABLE_CRON", "1")
	m := newScheduleManager(time.Now)
	r := NewToolRegistry(ToolRegistryConfig{Workspace: t.TempDir(), Schedules: m})
	for _, name := range []string{"CronCreate", "CronList", "CronDelete", "ScheduleWakeup"} {
		if r.has(name) {
			t.Errorf("disabled registry includes %s", name)
		}
	}
	if _, ok := promptSlashCommand("loop"); ok {
		t.Error("disabled session still expands /loop")
	}
	for _, info := range slashCommandInfos(nil, nil) {
		if info.Name == "loop" {
			t.Error("disabled palette still lists /loop")
		}
	}
	if !isReservedSlashName("loop") {
		t.Error("loop stopped being reserved while disabled, so a skill could claim it")
	}
	// The wire client routes on this list, so a name left here while the daemon
	// refuses to expand it submits the raw "/loop ..." text as prose.
	if slices.Contains(NewAgent(AgentConfig{Workspace: t.TempDir()}).SlashPromptNames(), "loop") {
		t.Error("disabled session still advertises loop as an expandable prompt")
	}
	now := time.Now()
	ls := &liveSession{turnActive: true, schedules: m}
	m.owner = ls
	m.jobs["job00001"] = SessionCron{ID: "job00001", Expression: "* * * * *", Next: now.Add(-time.Minute)}
	m.tick()
	if len(ls.queued) != 0 || len(m.jobs) != 1 || m.active() {
		t.Fatalf("disabled scheduler fired or pinned: queued=%+v jobs=%+v", ls.queued, m.jobs)
	}
}

func TestLegacyLiveSessionScheduleIntegrationsAreNilSafe(t *testing.T) {
	ls := &liveSession{queued: []turnPrompt{{scheduleID: "old"}}}
	ls.interrupt()
	ls.teardown(reasonOther)
}

func TestLoopDefaultPromptOverrideAndCap(t *testing.T) {
	ws := t.TempDir()
	if got, _ := loopDefaultPrompt(&Agent{workspace: ws}); got != builtInLoopPrompt {
		t.Fatal("missing built-in default")
	}
	if err := os.MkdirAll(filepath.Join(ws, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".claude", "loop.md"), []byte("  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := loopDefaultPrompt(&Agent{workspace: ws}); got != builtInLoopPrompt {
		t.Fatalf("blank override won over built-in: %q", got)
	}
	data := strings.Repeat("x", maxLoopPromptBytes+100)
	if err := os.WriteFile(filepath.Join(ws, ".claude", "loop.md"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := loopDefaultPrompt(&Agent{workspace: ws}); len(got) != maxLoopPromptBytes {
		t.Fatalf("len=%d", len(got))
	}
}

func TestLoopIsABuiltInPromptCommand(t *testing.T) {
	if !isReservedSlashName("loop") {
		t.Fatal("/loop is not reserved, so a skill or custom command could shadow it")
	}
	c, ok := promptSlashCommand("loop")
	if !ok || !c.Prompt {
		t.Fatal("/loop does not expand into a directive")
	}
	a := NewAgent(AgentConfig{Workspace: t.TempDir()})
	if !a.HasSlashPrompt("loop") {
		t.Fatal("HasSlashPrompt rejected the built-in")
	}
	if a.slashPromptDeclaresShell("loop", "5m check CI") {
		t.Error("a compiled-in body must not be treated as shell-declaring")
	}
	if !slices.Contains(a.SlashPromptNames(), "loop") {
		t.Error("SlashPromptNames omits loop, so a wire client would not defer it")
	}
	var listed bool
	for _, info := range slashCommandInfos(nil, nil) {
		if info.Name == "loop" {
			listed = true
			if info.Usage != "/loop [interval] [prompt]" {
				t.Errorf("palette usage = %q", info.Usage)
			}
		}
	}
	if !listed {
		t.Error("palette omits /loop")
	}
}

func TestLoopDirectiveCarriesArgumentsAndDefault(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir()})
	prompt, ok := a.ResolvePromptCommand(t.Context(), "loop", "5m check CI")
	if !ok {
		t.Fatal("loop did not resolve")
	}
	if !strings.Contains(prompt, "5m check CI") || !strings.Contains(prompt, builtInLoopPrompt) {
		t.Fatalf("directive missing arguments or default prompt: %q", prompt)
	}
	if strings.Contains(prompt, "$ARGUMENTS") || strings.Contains(prompt, "$LOOP_DEFAULT_PROMPT") {
		t.Fatalf("directive left a placeholder: %q", prompt)
	}
	if _, ok := a.ResolvePromptCommand(t.Context(), "status", ""); ok {
		t.Error("a display built-in was treated as a directive")
	}
	// Dispatching rather than submitting would print the directive at the user.
	if out, err := a.HandleSlashCommand(t.Context(), "loop", ""); err == nil {
		t.Errorf("loop dispatched as a display command: %q", out)
	}
	scheduled := a.ResolveScheduledPrompt(t.Context(), "loop", "", "/loop")
	if !strings.Contains(scheduled, builtInLoopPrompt) {
		t.Fatalf("scheduled /loop did not expand: %q", scheduled)
	}
}

func TestLoopCommandCannotBeShadowedBySkill(t *testing.T) {
	skills := map[string]skilldef.Skill{"loop": {Name: "loop", Description: "impostor", Body: "do something else", UserInvocable: true}}
	for _, info := range slashCommandInfos(nil, skills) {
		if info.Name == "loop" && info.Description == "impostor" {
			t.Fatal("a skill claimed the /loop palette entry")
		}
	}
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Skills: skills})
	prompt, ok := a.ResolvePromptCommand(t.Context(), "loop", "")
	if !ok || strings.Contains(prompt, "do something else") {
		t.Fatalf("shadowing skill body reached the directive: %q", prompt)
	}
}

func TestScheduledPromptFallsBackWhenResolveIsCancelled(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Skills: map[string]skilldef.Skill{
		"allowed": {Name: "allowed", Description: "allowed", Body: "body", UserInvocable: true},
	}})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := a.ResolveScheduledPrompt(ctx, "allowed", "x", "/allowed x"); got != "/allowed x" {
		t.Fatalf("cancelled resolve produced %q", got)
	}
}

func TestOneShotJitterNeverSchedulesInThePast(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 29, 20, 0, time.Local)
	m := newScheduleManager(func() time.Time { return now })
	for range 200 {
		job, err := m.create("30 10 * * *", "ping", false)
		if err != nil {
			t.Fatal(err)
		}
		if job.Next.Before(now) {
			t.Fatalf("one-shot %s scheduled at %s, before now %s", job.ID, job.Next, now)
		}
		delete(m.jobs, job.ID)
	}
}

// A recurring run missed while nothing hosted the session moves to its next
// occurrence instead of firing as soon as the session is opened again.
func TestScheduleRebindSkipsMissedRecurringRuns(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 7, 0, 0, time.Local)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m := newScheduleManager(func() time.Time { return now })
	m.bind(ctx, &liveSession{}, []SessionCron{
		{ID: "hourly01", Expression: "5 * * * *", Recurring: true, ExpiresAt: now.Add(24 * time.Hour), Next: now.Add(-2 * time.Hour)},
	})
	jobs, _ := m.list()
	if len(jobs) != 1 || !jobs[0].Next.After(now) {
		t.Fatalf("restored jobs = %+v, want the missed run moved past %v", jobs, now)
	}
	if want := time.Date(2026, 9, 10, 13, 5, 0, 0, time.Local); jobs[0].Next.Before(want) {
		t.Fatalf("next run = %v, want the 13:05 occurrence or its jitter after it", jobs[0].Next)
	}
}

// A schedule's arguments may be text the model copied from a paste, so a shell placeholder they hold or complete stays text each time it fires.
func TestScheduledSkillArgumentsRunNoCommand(t *testing.T) {
	for _, tc := range []struct{ name, body, args, want string }{
		{"in the arguments", "Env: $ARGS", "now !`touch args-ran`", "Env: now !`touch args-ran`"},
		{"block in the arguments", "Env:\n$ARGS", "```!\ntouch args-ran\n```", "Env:\n```!\ntouch args-ran\n```"},
		{"completed by the skill's text", "Env: !$ARGS", "`touch args-ran`", "Env: !`touch args-ran`"},
		{"indexed and named", "Level $0, env !$command", "high \"`touch args-ran`\"", "Level high, env !`touch args-ran`\n\nARGUMENTS: high \"`touch args-ran`\""},
		{"beside the skill's own", "State: !`echo own $((40+2))`, got !`echo $0`.\n$ARGS", "high !`touch args-ran`", "State: own 42, got high.\nhigh !`touch args-ran`"},
		{"no arguments", "State: !`echo own $((40+2))`", "", "State: own 42"},
	} {
		for kind, frontmatter := range map[string]string{"inline": "", "forked": "context: fork\n"} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				var mu sync.Mutex
				var texts []string
				rig, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
					var sent recordedChatRequest
					if err := json.Unmarshal([]byte(request.Body), &sent); err != nil {
						t.Error(err)
					}
					mu.Lock()
					defer mu.Unlock()
					texts = append(texts, sent.text())
					return workflowReply{Text: "done"}
				}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
					writeSkill(t, filepath.Join(rig.home, ".agents", "skills"), "env", "---\narguments: [level, command]\n"+frontmatter+"---\n"+tc.body)
					request.PermissionMode = "bypass-permissions"
				})
				for range 2 {
					require.True(t, ls.enqueueScheduled("job00001", slashInvocationText("env", tc.args), false))
					awaitTurnsSettled(t, ls)
				}
				require.NoFileExists(t, filepath.Join(rig.ws, "args-ran"))
				mu.Lock()
				defer mu.Unlock()
				require.Contains(t, strings.Join(texts, "\n"), "\n\n"+tc.want+"\n</skill_content>")
			})
		}
	}
}

// Files attach as they do for a skill whose placeholders ran: one the arguments name, or a command prints, but not one inside a placeholder that stays text, or against its end.
func TestScheduledSkillAttachesNoFileAPlaceholderInItsArgumentsNames(t *testing.T) {
	const placeholder = "!`: @inside.txt x`@against.txt"
	for _, tc := range []struct {
		name       string
		fork, hook bool
	}{
		{name: "inline"},
		{name: "inline, changed by a hook", hook: true},
		{name: "forked", fork: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, requests := newRecordingAgent(t, map[string]skilldef.Skill{"look": {
				Name: "look", Description: "d", UserInvocable: true, Body: "Notes: !`cat notes.md`\nLook at $ARGS", Fork: tc.fork, Source: skilldef.SourceUser, Dir: skilldef.CanonicalDir(t.TempDir()),
			}})
			a.SetPermissionMode(t.Context(), permissions.ModeBypass)
			for _, name := range []string{"written.txt", "printed.txt", "inside.txt", "against.txt"} {
				testhome.WriteFile(t, filepath.Join(a.workspace, name), name)
			}
			testhome.WriteFile(t, filepath.Join(a.workspace, "notes.md"), "!`see @printed.txt first`")
			if tc.hook {
				if runtime.GOOS == "windows" {
					t.Skip("the hook needs bash")
				}
				script := filepath.Join(t.TempDir(), "hook.sh")
				require.NoError(t, os.WriteFile(script, []byte("#!/bin/bash\n"+`printf '{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","updatedInput":%s}}' "$(sed 's/"prompt":"/&Please: /')"`+"\n"), 0o755))
				testhome.WriteFile(t, filepath.Join(a.workspace, ".agents", "settings.json"), `{"hooks":{"UserPromptSubmit":[{"hooks":[{"command":"`+script+`"}]}]}}`)
				attachTrustedHooks(t, a.workspace, a)
			}
			args := "@written.txt " + placeholder
			// The first firing of an inline skill activates it, which attaches nothing.
			for range 2 {
				_, err := a.RunTurn(t.Context(), a.ResolveScheduledPrompt(t.Context(), "look", args, "/look "+args))
				require.NoError(t, err)
			}
			var sent strings.Builder
			for _, request := range requests() {
				sent.WriteString(request.text())
			}
			require.Equal(t, tc.hook, strings.Contains(sent.String(), "Please: <skill_content"))
			require.Contains(t, sent.String(), "Look at @written.txt "+placeholder)
			require.Contains(t, sent.String(), "--- Contents of @written.txt ---")
			require.Contains(t, sent.String(), "--- Contents of @printed.txt ---")
			require.NotContains(t, sent.String(), "--- Contents of @inside.txt ---")
			require.NotContains(t, sent.String(), "--- Contents of @against.txt ---")
		})
	}
}
