package tui

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// goldenFS builds a deterministic full-screen model at a fixed size with a small
// seeded conversation, for snapshotting a given screen. Snapshots are
// ANSI-stripped so they capture layout independent of the terminal's color
// profile; colors and highlights are covered by the targeted unit tests.
func goldenFS(t *testing.T) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{
		Ctx:    t.Context(),
		Agent:  &stubAgent{mode: "accept-edits"},
		Banner: Banner{Note: "piko"},
	})
	m = sizedFS(t, m, 80, 24)
	m.cur().items = append(m.cur().items,
		&userItem{text: "add error handling to the config loader"},
		&assistantItem{rendered: RenderMarkdown("I'll guard the parse and return the error.", m.contentWidth())},
		&toolItem{name: "EditFile", args: `{"path":"config.go","old_string":"return cfg","new_string":"if err != nil {\n    return nil, err\n}\nreturn cfg, nil"}`, result: "ok", done: true},
	)
	m.rebuild()
	return m
}

func snapshot(t *testing.T, m FSModel) {
	t.Helper()
	// Update normally relayouts (refreshing the cached footer for the current
	// state); do it here since these tests mutate state directly.
	m.relayout()
	golden.RequireEqual(t, []byte(ansi.Strip(m.View().Content)))
}

func TestGoldenReady(t *testing.T) {
	snapshot(t, goldenFS(t))
}

func TestGoldenNamedSession(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).sessionLabel = "Config loader errors"
	snapshot(t, m)
}

// The /rc badge ends the status line, and only a session the web app can drive shows it bare.
func TestGoldenRemoteControlBadge(t *testing.T) {
	tunnel := func(state, detail string) *serverapi.RemoteTunnel {
		return &serverapi.RemoteTunnel{State: state, Detail: detail}
	}
	for _, tc := range []struct {
		name   string
		width  int
		mode   string
		tunnel *serverapi.RemoteTunnel
	}{
		{"connected", 80, "accept-edits", tunnel(serverapi.RemoteTunnelConnected, "")},
		{"connecting", 80, "accept-edits", tunnel(serverapi.RemoteTunnelConnecting, "")},
		{"offline", 80, "accept-edits", tunnel(serverapi.RemoteTunnelOff, "not signed in to the platform")},
		{"self-connect-disabled", 80, "accept-edits", tunnel(serverapi.RemoteTunnelDisabled, "")},
		{"self-connect-disabled-narrow", 26, "accept-edits", tunnel(serverapi.RemoteTunnelDisabled, "")},
		{"view-only", 80, "bypass-permissions", tunnel(serverapi.RemoteTunnelConnected, "")},
		{"unknown", 80, "accept-edits", nil},
		// The model gives way before the badge does.
		{"offline-narrow", 26, "accept-edits", tunnel(serverapi.RemoteTunnelOff, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := goldenFS(t)
			agent := m.agent.(*stubAgent)
			agent.mode, agent.remoteControl, agent.remoteTunnel = tc.mode, true, tc.tunnel
			snapshot(t, sizedFS(t, m, tc.width, 24))
		})
	}
}

// Pressing ? at an empty prompt expands the shortcuts grid below the input,
// pushing the box up in place of the status footer.
func TestGoldenShortcuts(t *testing.T) {
	m := NewFullscreenModel(Config{
		Ctx:    t.Context(),
		Agent:  &stubAgent{mode: "accept-edits"},
		Banner: Banner{Note: "piko"},
	})
	m = sizedFS(t, m, 80, 24)
	updated, _ := m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m = updated.(FSModel)
	if !m.composer.showShortcuts {
		t.Fatal("? at an empty prompt should expand the shortcuts grid")
	}
	snapshot(t, m)
}

// A first esc on a non-empty prompt arms the clear and shows the hint
// right-aligned above the input box.
func TestGoldenClearArmed(t *testing.T) {
	m := goldenFS(t)
	m.composer.textarea.SetValue("fix the flaky login test")
	m.clearArmed = true
	snapshot(t, m)
}

// A single-line prompt keeps the input to one row between the rules.
func TestGoldenInputSingleLine(t *testing.T) {
	m := goldenFS(t)
	m.composer.textarea.SetValue("fix the flaky login test")
	snapshot(t, m)
}

func TestGoldenInputSlashCommand(t *testing.T) {
	m := goldenFS(t)
	m.composer.commands = []SlashCommandInfo{{Name: "model", Usage: "/model [model-name]"}}
	m.composer.textarea.SetValue("/model")
	snapshot(t, m)
}

// Each newline grows the input by a row; continuation lines get no prompt.
func TestGoldenInputMultiline(t *testing.T) {
	m := goldenFS(t)
	m.composer.textarea.SetValue("fix the flaky login test\nthen rerun the suite\nand summarize what changed")
	snapshot(t, m)
}

// Typing a :shortcode lists the matching emoji above the input, each row a
// glyph beside its shortcode, with the cursor on the closest match.
func TestGoldenEmojiPicker(t *testing.T) {
	m := goldenFS(t)
	m.composer.textarea.SetValue("preview them :ey")
	m.refreshCompletions()
	if !m.emojiPickerActive() {
		t.Fatal("typing :ey should open the emoji picker")
	}
	snapshot(t, m)
}

func TestGoldenStreaming(t *testing.T) {
	m := goldenFS(t)
	// beginTurn leaves turnStart zero, so the activity line is deterministic.
	m.cur().beginTurn(func() {})
	m.cur().streaming = &assistantItem{raw: "Looking at the loader", streaming: true}
	m.cur().items = append(m.cur().items, m.cur().streaming)
	m.refreshStreaming()
	m.rebuild()
	snapshot(t, m)
}

// Queued messages hang below the activity line, indented, so the line separates
// the message being worked on from the ones still waiting.
func TestGoldenQueuedMessages(t *testing.T) {
	m := goldenFS(t)
	m.cur().beginTurn(func() {})
	m.cur().streaming = &assistantItem{raw: "Looking at the loader", streaming: true}
	m.cur().items = append(m.cur().items, m.cur().streaming)
	m.refreshStreaming()
	m.cur().steered = []steeredNote{{text: "run hello world", sent: "run hello world", id: "note-1"}, {text: "then summarize what changed", sent: "then summarize what changed", id: "note-2"}}
	m.cur().queued = []string{"/compact"}
	m.rebuild()
	snapshot(t, m)
}

// A running `!` shows its newest output and keeps the composer live, with what was typed meanwhile waiting for the reply.
func TestGoldenShellRunning(t *testing.T) {
	model, _ := goldenFS(t).startShell("go test ./...")
	m := model.(FSModel)
	m.cur().shell.echo.tail = []string{"ok  \tgithub.com/acme/app/cache\t0.214s", "--- FAIL: TestLoad (0.00s)", "    config_test.go:41: missing key \"port\""}
	m.cur().shell.echo.lines = 9
	m.cur().queued = []string{"fix whatever fails"}
	m.rebuild()
	snapshot(t, m)
}

func TestGoldenRetrying(t *testing.T) {
	m := goldenFS(t)
	m.cur().events = make(chan any)
	updated, _ := m.Update(agentNoticeMsg{
		Content: "Connection interrupted (unexpected EOF).\nReconnecting in about 1s… (attempt 1/3)",
		Session: rootSessionID,
	})
	m = updated.(FSModel)
	snapshot(t, m)
}

// The plan pins above the composer; the call that set it leaves no block.
func TestGoldenTodoPanel(t *testing.T) {
	m := goldenFS(t)
	m.cur().todos = firstTodos(threeTodos)
	m.rebuild()
	snapshot(t, m)
}

// A new file renders line-numbered content with no +/- markers.
func TestGoldenWriteFile(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, &toolItem{
		name:   "WriteFile",
		args:   writeArgs(t, "greet.go", "package main\n\nfunc greet() {\n    println(\"hi\")\n}"),
		result: "Wrote 5 lines",
		done:   true,
	})
	m.rebuild()
	snapshot(t, m)
}

// A non-edit tool records its full output in the transcript under the ⎿ gutter.
func TestGoldenToolOutput(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, &toolItem{
		name:   "Bash",
		args:   `{"command":"ls -1"}`,
		result: "agent.go\ncommand.go\nsession.go",
		done:   true,
	})
	openCall(m, 1) // the block under test is the one whose body this snapshots
	m.rebuild()
	snapshot(t, m)
}

// Long tool output collapses to fsToolBodyLines with a "+N more" note until Ctrl+O.
func TestGoldenToolOutputCollapsed(t *testing.T) {
	m := goldenFS(t)
	var out strings.Builder
	for i := range 20 {
		fmt.Fprintf(&out, "line %d\n", i+1)
	}
	m.cur().items = append(m.cur().items, &toolItem{
		name:      "Bash",
		args:      `{"command":"seq 20"}`,
		result:    out.String(),
		done:      true,
		collapsed: true,
	})
	m.rebuild()
	snapshot(t, m)
}

// Denying a call is an answer, so its block reads as a dim rejection carrying what the user typed.
func TestGoldenToolRejected(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, &toolItem{
		name:   "Bash",
		args:   `{"command":"rm -rf build"}`,
		result: serverapi.RejectedToolUse("keep the build dir, it caches the protobufs"),
		done:   true,
	})
	m.rebuild()
	snapshot(t, m)
}

func multiLineBashCall(t *testing.T) *toolItem {
	t.Helper()
	return &toolItem{name: "Bash", args: bashArgs(t, 12), result: "14", done: true, collapsed: true}
}

// A long command wraps under the tool name and caps at fsToolArgLines, so the
// call is recognizable without burying the transcript under it.
func TestGoldenToolHeaderCollapsed(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, multiLineBashCall(t))
	m.rebuild()
	snapshot(t, m)
}

// Ctrl+O shows the command as it was run, every line of it.
func TestGoldenToolHeaderVerbose(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, multiLineBashCall(t))
	m.setVerbose(true)
	m.rebuild()
	snapshot(t, m)
}

// An EditFile with a known start line shows real file line numbers beside the +/- diff.
func TestGoldenEditDiffNumbered(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, &toolItem{
		name:      "EditFile",
		args:      editArgs(t, "func load() {\n    return cfg\n}", "func load() {\n    if err != nil {\n        return err\n    }\n    return cfg\n}"),
		result:    "ok",
		done:      true,
		startLine: 41,
	})
	m.rebuild()
	snapshot(t, m)
}

// A finished Task collapses to its Done summary in the transcript.
func TestGoldenSubagentDone(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, &subagentItem{description: "audit the config loader", summary: "3 tool uses · 4.2K total", done: true, collapsed: true})
	m.rebuild()
	snapshot(t, m)
}

// Detached children announce as one grouped launch notice; the turn's
// waiting line and each child's finished line follow as the run progresses.
func TestGoldenBackgroundAgents(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items,
		&subagentLaunchItem{rows: []subagentLaunchRow{
			{description: "Find AI chat interface code"},
			{description: "Survey package/publishing setup"},
		}},
		liveTurnEndItem(serverapi.TurnEnd{PendingAgents: 2}, 0, 0),
		&taskNoticeItem{notice: subagentNotice{id: "task-2", description: "Survey package/publishing setup", elapsed: 179 * time.Second}},
	)
	m.rebuild()
	snapshot(t, m)
}

// Background results sit behind a dot like any other step, and a long one wraps under its text.
func TestGoldenBackgroundResults(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items,
		&taskNoticeItem{notice: subagentNotice{id: "bash-1", description: "gofmt, vet, full code-package tests and lint", shell: true}},
		&taskNoticeItem{notice: subagentNotice{id: "bash-2", description: "npm test", shell: true, exitCode: 1}},
		&taskNoticeItem{notice: subagentNotice{id: "task-1", description: "Survey package/publishing setup", failed: true, elapsed: 42 * time.Second, body: "Error: provider overloaded"}},
		&taskNoticeItem{notice: subagentNotice{id: "task-2", description: "Find AI chat interface code", interim: true, body: "Halfway through."}},
	)
	m.rebuild()
	snapshot(t, m)
}

func TestGoldenAutoCompactNotice(t *testing.T) {
	for _, width := range []int{80, 32} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			m := goldenFS(t)
			m = sizedFS(t, m, width, 24)
			m.cur().events = make(chan any)
			next, _ := m.Update(agentNoticeMsg{Content: "\n✻ Conversation compacted\n", Session: rootSessionID})
			m = next.(FSModel)
			notice := findNotice(m, "Conversation compacted")
			if notice == nil || notice.mark != compactedMark || notice.text != "Conversation compacted" {
				t.Fatal("automatic compaction did not render the neutral completion notice")
			}
			if notice.style.GetForeground() != dimStyle.GetForeground() {
				t.Error("successful compaction should be dim, not a warning")
			}
			next, _ = m.Update(agentStreamChunkMsg{Content: "Continuing with the next change.", Session: rootSessionID})
			next, _ = next.(FSModel).Update(fsBatchTickMsg{})
			m = next.(FSModel)
			if !transcriptHas(m.cur().items, "Continuing with the next") {
				t.Fatal("assistant response did not continue after compaction")
			}
			snapshot(t, m)
		})
	}
}

// /compact runs in the background: the invocation echoes like a prompt, the
// progress block sits in the transcript, and the composer stays live below it.
// elapsed is preset so the frame does not depend on the clock.
func TestGoldenCompactRunning(t *testing.T) {
	m := goldenFS(t)
	m.cur().compaction = &compactItem{elapsed: 12 * time.Second, phase: 9, spinnerFrame: "✻ "}
	m.cur().items = append(m.cur().items,
		&userItem{text: "/compact"},
		m.cur().compaction)
	m.rebuild()
	snapshot(t, m)
}

// The same block once the summary lands: one line under the echo, the summary folded away.
func TestGoldenCompactDone(t *testing.T) {
	m := goldenFS(t)
	item := &compactItem{}
	item.finish("# Conversation Summary\n\n## Purpose\nGuard the config loader's parse.", nil)
	m.cur().items = append(m.cur().items, &userItem{text: "/compact"}, item)
	m.rebuild()
	snapshot(t, m)
}

// ctrl+o opens the summary under the outcome line.
func TestGoldenCompactDoneVerbose(t *testing.T) {
	m := goldenFS(t)
	item := &compactItem{}
	item.finish("# Conversation Summary\n\n## Purpose\nGuard the config loader's parse.", nil)
	m.cur().items = append(m.cur().items, &userItem{text: "/compact"}, item)
	m.setVerbose(true)
	m.rebuild()
	snapshot(t, m)
}

// The agent list sits between the mode row and the status line: labels and stats in columns, the viewed agent marked ●.
func TestGoldenAgentSwitcher(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).subagentUsage = map[string]serverapi.SubagentUsage{
		"task-1": {LatestInputTokens: 38_400, OutputTokens: 2_800},
		"task-2": {LatestInputTokens: 5_300, OutputTokens: 800},
	}
	m.sessions = append(m.sessions,
		&agentSession{id: "task-1", name: "Explore request forms", agentType: "explore", taskRunning: true},
		&agentSession{id: "task-2", name: "Summarize Go files in cmd/dev and every package it imports, twice over", doneAt: time.Unix(1, 0), ranFor: 42 * time.Second},
	)
	m.sessionByID["task-1"] = m.sessions[1]
	m.sessionByID["task-2"] = m.sessions[2]
	snapshot(t, m)
}

// With the caret on a row, that row stands out and the mode row says what the keys do there.
func TestGoldenAgentSwitcherFocused(t *testing.T) {
	m := goldenFS(t)
	m.sessions = append(m.sessions,
		&agentSession{id: "task-1", name: "Explore request forms", agentType: "explore", taskRunning: true},
	)
	m.sessionByID["task-1"] = m.sessions[1]
	m.switcher.focused = true
	m.switcher.cursor = 1
	snapshot(t, m)
}

// goldenIdleSwitcher holds one working child and five finished ones. doneAt is
// stamped oldest-first so the fold keeps a deterministic set.
func goldenIdleSwitcher(t *testing.T) FSModel {
	t.Helper()
	m := goldenFS(t)
	m.sessions = append(m.sessions,
		&agentSession{id: "task-1", name: "Survey packaging setup", agentType: "explore"},
		&agentSession{id: "task-2", name: "Find AI chat interface", agentType: "explore"},
		&agentSession{id: "task-3", name: "Audit dependencies"},
		&agentSession{id: "task-4", name: "Check licenses"},
		&agentSession{id: "task-5", name: "Trace RabbitMQ topology", agentType: "explore"},
		&agentSession{id: "task-6", name: "Summarize Go files in cmd/cli", taskRunning: true},
	)
	for i, s := range m.sessions[1:] {
		m.sessionByID[s.id] = m.sessions[i+1]
		if !s.taskRunning {
			s.doneAt = time.Unix(int64(i+1), 0)
			s.ranFor = time.Duration(i+1) * 17 * time.Second
		}
	}
	return m
}

// Surplus idle rows fold behind a trailing summary; the newest finishers and
// the working child keep their own lines.
func TestGoldenAgentSwitcherIdleFolded(t *testing.T) {
	snapshot(t, goldenIdleSwitcher(t))
}

// ↓ on the summary row unfolds every idle child again.
func TestGoldenAgentSwitcherIdleExpanded(t *testing.T) {
	m := goldenIdleSwitcher(t)
	m.switcher.focused = true
	m.switcher.expanded = true
	m.switcher.cursor = len(m.switcher.rows(m.sessions, m.active)) - 1 // a revealed row, not the working child
	snapshot(t, m)
}

// Once the whole panel has sat idle, the finished rows leave and the switcher
// stops rendering — the transcript keeps the record.
func TestGoldenAgentSwitcherIdleEvicted(t *testing.T) {
	m := goldenIdleSwitcher(t)
	m.sessionByID["task-6"].taskRunning = false
	next, _ := m.Update(idleEvictMsg{gen: m.switcher.evictGen})
	snapshot(t, next.(FSModel))
}

// Switching into a subagent renders that agent's own conversation in the main
// view and points the input at it.
func TestGoldenSwitchIntoSubagent(t *testing.T) {
	m := goldenFS(t)
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{
		{Kind: "user", Text: "audit the config loader", FromMain: true},
		{Kind: "assistant", Text: "Checking the loader for unhandled errors."},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"config.go"}`},
		{Kind: "tool_result", Text: "func Load() (*Config, error)"},
	}}
	child := &agentSession{id: "task-1", name: "audit config", agent: childAgent, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	snapshot(t, m)
}

// A viewed child's delegated task leaves it idle, so the working line comes
// from the task rather than the turn phase.
func TestGoldenSubagentWorking(t *testing.T) {
	m := goldenFS(t)
	childAgent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{
		{Kind: "user", Text: "audit the config loader", FromMain: true},
		{Kind: "assistant", Text: "Checking the loader for unhandled errors."},
	}}
	// started stays zero (like TestGoldenStreaming's turnStart), so the elapsed
	// segment is deterministic; the word is fixed for the same reason.
	child := &agentSession{
		id: "task-1", name: "audit config", agent: childAgent, fromHistory: true,
		taskRunning: true, turnWord: "Percolating",
		todos: []todoRow{{label: "read the loader", status: "in_progress"}, {label: "report findings", status: "pending"}},
	}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	snapshot(t, m)
}

// The turn keeps running under the prompt, but its activity line stays hidden.
func TestGoldenConfirmOverRunningTurn(t *testing.T) {
	m := beginTurn(t, goldenFS(t), "clean the build output")
	next, _ := m.Update(agentStreamChunkMsg{Content: "Removing the build directory."})
	next, _ = next.(FSModel).Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"rm -rf build"}`})
	next, _ = next.(FSModel).Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "recursive or forced deletion with rm", Result: make(chan ConfirmResult, 1)})
	snapshot(t, next.(FSModel))
}

func TestGoldenRunningTask(t *testing.T) {
	m := goldenFS(t)
	// beginTurn leaves turnStart zero, so the activity line is deterministic.
	m.cur().beginTurn(func() {})
	snapshot(t, fsKey(t, m, ctrlC))
}

func TestGoldenConfirm(t *testing.T) {
	snapshot(t, confirmOnScreen(t, goldenFS(t), ConfirmRequestMsg{Command: "rm -rf build", Reason: "recursive or forced deletion with rm"}))
}

func TestGoldenConfirmOutsideWrite(t *testing.T) {
	snapshot(t, confirmOnScreen(t, goldenFS(t), ConfirmRequestMsg{
		Command: "cp build/report.txt /data/shared/report.txt",
		Reason:  serverapi.OutsideWriteConfirmReason + `: "/data/shared/report.txt" is not under "/home/dev/proj"`,
	}))
}

func TestGoldenConfirmRule(t *testing.T) {
	m := confirmOnScreen(t, goldenFS(t), ConfirmRequestMsg{Command: "go test ./... && git status --short", Reason: "shell command"})
	snapshot(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown}))
}

func TestGoldenAskModal(t *testing.T) {
	snapshot(t, askOnScreen(t, goldenFS(t), AskUserRequestMsg{Questions: []AskQuestion{{
		Header:   "Approach",
		Question: "Which auth method should we use?",
		Options: []AskOption{
			{Label: "OAuth", Description: "Delegate to the provider"},
			{Label: "JWT", Description: "Self-issued tokens"},
		},
	}}}))
}

func goldenAskQuestions() AskUserRequestMsg {
	return AskUserRequestMsg{Questions: []AskQuestion{
		{Header: "Auth", Question: "Which auth method should we use?", Options: []AskOption{
			{Label: "OAuth", Description: "Delegate to the provider"},
			{Label: "JWT", Description: "Self-issued tokens"},
		}},
		{Header: "Regions", Question: "Which regions should it serve?", MultiSelect: true, Options: []AskOption{{Label: "us"}, {Label: "eu"}, {Label: "apac"}}},
		{Question: "Anything else to know?"},
	}}
}

func TestGoldenAskQuestions(t *testing.T) {
	snapshot(t, askOnScreen(t, goldenFS(t), goldenAskQuestions()))
}

// A multi-select page boxes its typed row too, and confirms its ticks on the row under it.
func TestGoldenAskMultiSelect(t *testing.T) {
	m := askOnScreen(t, goldenFS(t), goldenAskQuestions())
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: tea.KeyEnter}, {Code: tea.KeyDown}, {Code: tea.KeyDown}, {Code: tea.KeyDown}, {Code: tea.KeyDown}} {
		m = fsKey(t, m, k)
	}
	snapshot(t, m)
}

func TestGoldenAskReview(t *testing.T) {
	m := askOnScreen(t, goldenFS(t), goldenAskQuestions())
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: tea.KeyEnter}, {Code: tea.KeyDown}, {Code: tea.KeySpace, Text: " "}, {Code: tea.KeyDown}, {Code: tea.KeyDown}, {Code: tea.KeyDown}, {Code: tea.KeyEnter}, {Code: tea.KeyTab}} {
		m = fsKey(t, m, k)
	}
	snapshot(t, m)
}

func goldenAskPreview() AskUserRequestMsg {
	return AskUserRequestMsg{Questions: []AskQuestion{{Header: "Layout", Question: "Which dashboard layout should we build?", Options: []AskOption{
		{Label: "Sidebar navigation", Description: "Links down the left", Preview: "```\n+--------+-----------------+\n| nav    | charts          |\n| links  |                 |\n+--------+-----------------+\n```"},
		{Label: "Top tabs", Preview: "**Tabs** across the top, with the charts below:\n\n- Overview\n- Costs"},
		{Label: "Single page"},
	}}}}
}

// A question with previews lists its options beside the cursor's preview, with the notes under it.
func TestGoldenAskPreview(t *testing.T) {
	snapshot(t, askOnScreen(t, sizedFS(t, goldenFS(t), 100, 30), goldenAskPreview()))
}

// Narrow, the preview goes under the options; its styles end inside the frame.
func TestGoldenAskPreviewNarrow(t *testing.T) {
	m := askOnScreen(t, sizedFS(t, goldenFS(t), 50, 30), goldenAskPreview())
	snapshotFooterANSI(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown}))
}

func TestGoldenAskPreviewNotes(t *testing.T) {
	m := askOnScreen(t, sizedFS(t, goldenFS(t), 100, 30), goldenAskPreview())
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'n', Text: "n"})
	for _, r := range "narrower" {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	snapshot(t, m)
}

func TestGoldenPlanApprove(t *testing.T) {
	snapshot(t, planOnScreen(t, goldenFS(t), PlanRequestMsg{
		Plan: "# Plan\n\n1. Guard the parse.\n2. Return the error.",
		Path: "/home/dev/.local/state/pw/plans/guard-the-config-loader-20260810.md",
	}))
}

// A plan taller than the pane windows with both markers, and the last row is a
// live field once the cursor reaches it.
func TestGoldenPlanApproveScrolled(t *testing.T) {
	m := goldenFS(t)
	var body strings.Builder
	for i := range 40 {
		fmt.Fprintf(&body, "%d. step %d\n", i+1, i+1)
	}
	// Straight onto the host, as this frame has no plan block behind the pane.
	p, _, _ := testPlan(t, PlanRequestMsg{Plan: body.String(), Path: "/plans/p.md"})
	p.picker.cursor = planFeedbackRow
	p.feedback.input.SetValue("cover the resume path too")
	p.scroll = 12
	m.host.enqueue(p)
	m.host.show(graceNow())
	snapshot(t, m)
}

// After a choice the plan stays in the transcript, boxed.
func TestGoldenPlanTranscriptBlock(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, &planItem{
		plan: "# Guard the config loader\n\n1. Guard the parse.\n2. Return the error.",
	})
	m.rebuild()
	snapshot(t, m)
}

// The /plan record: the invocation banded like any prompt, its answer attached
// directly under a ⎿ gutter with no blank between them, then the plan boxed.
func TestGoldenPlanRecord(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items,
		&userItem{text: "/plan"},
		&commandAnswerItem{text: "~/.local/state/pw/plans/guard-the-config-loader-keen-pearl.md", style: dimStyle},
		&planItem{plan: "# Guard the config loader\n\n1. Guard the parse.\n2. Return the error."},
	)
	m.rebuild()
	snapshot(t, m)
}

// Nothing planned yet, so the answer is all that hangs off the invocation.
func TestGoldenPlanRecordWithoutAPlan(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items,
		&userItem{text: "/plan"},
		&commandAnswerItem{text: "Already in plan mode. No plan written yet.", style: dimStyle},
	)
	m.rebuild()
	snapshot(t, m)
}

// The /goal record: the invocation banded like any prompt, its answer attached
// under a ⎿ gutter and wrapping to the frame.
func TestGoldenGoalRecord(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items,
		&userItem{text: "/goal every test in cmd/cli passes and go vet is clean"},
		&commandAnswerItem{
			text:  "Goal set: every test in cmd/cli passes and go vet is clean",
			style: lipgloss.NewStyle(),
		},
	)
	m.rebuild()
	snapshot(t, m)
}

// Between turns the loop reports quietly, folding what it judged behind the same
// affordance a tool call uses. Both forms, closed above open.
func TestGoldenGoalProgress(t *testing.T) {
	step := func(turns int) GoalProgressMsg {
		return GoalProgressMsg{
			Turns:     turns,
			Condition: "every test in cmd/cli passes and go vet is clean",
			Reason:    "the auth tests still fail on token refresh",
		}
	}
	m := goldenFS(t)
	m.cur().items = append(m.cur().items,
		&goalProgressItem{msg: step(2)},
		&goalProgressItem{msg: step(3)},
	)
	m.rebuild()
	// The second line as a click leaves it: the choice is the session's, and
	// applyTo derives the flag from it on every rebuild.
	m.cur().collapse.set(blockRef{ordinal: callsBefore(m.cur().items, len(m.cur().items)-1)}, false)
	m.rebuild()
	snapshot(t, m)
}

// A standing goal marks itself on its own right-aligned line above the
// composer, one row under where the activity line sits, not in the status line.
func TestGoldenGoalIndicator(t *testing.T) {
	m := NewFullscreenModel(Config{
		Ctx:   t.Context(),
		Agent: &stubAgent{mode: "accept-edits", goalState: "active", goalCondition: "the tests pass"},
	})
	m = sizedFS(t, m, 80, 24)
	// beginTurn leaves turnStart zero, so the activity line is deterministic.
	m.cur().beginTurn(func() {})
	m.cur().streaming = &assistantItem{raw: "Creating b.md", streaming: true}
	m.cur().items = append(m.cur().items, m.cur().streaming)
	m.refreshStreaming()
	m.rebuild()
	snapshot(t, m)
}

// Achieving closes the loop out in one line, not the whole /goal report.
func TestGoldenGoalAchieved(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, &goalProgressItem{msg: GoalProgressMsg{
		Turns: 5, Achieved: true, Elapsed: 52 * time.Second, Tokens: 2100,
	}})
	m.rebuild()
	snapshot(t, m)
}

// A check-in starts a turn with no check behind it, so it says what it is
// instead of claiming the goal was found unmet, and has nothing to fold.
func TestGoldenGoalCheckin(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, &goalProgressItem{msg: GoalProgressMsg{
		Condition: "every test in cmd/cli passes and go vet is clean",
		Waited:    90 * time.Minute,
	}})
	m.rebuild()
	snapshot(t, m)
}

func TestGoldenAskAnswers(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, &askAnswerItem{lines: []askAnswerLine{
		{question: "Which auth method should we use?", answer: "OAuth", notes: "SSO for staff only"},
		{question: "Which regions should it serve?", answer: "us, eu, apac too"},
		{question: "Anything else to know?"},
	}})
	m.rebuild()
	snapshot(t, m)
}

func TestGoldenAskAnswer(t *testing.T) {
	m := goldenFS(t)
	m.cur().items = append(m.cur().items, &askAnswerItem{lines: []askAnswerLine{{question: "Which auth method should we use?", answer: "OAuth"}}})
	m.rebuild()
	snapshot(t, m)
}

// Scrolling up shows the centered jump-to-bottom pill above the input box.
func TestGoldenScrolledUp(t *testing.T) {
	m := goldenFS(t)
	for i := range 30 {
		m.cur().items = append(m.cur().items, &noticeItem{text: fmt.Sprintf("log line %d", i+1), style: dimStyle})
	}
	m.rebuild()
	up, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	snapshot(t, up.(FSModel))
}

// A tall turn scrolled to the tail pins the opening user message as a one-line
// band on the first row, keeping the current prompt in view.
func TestGoldenStickyHeader(t *testing.T) {
	m := goldenFS(t)
	var b strings.Builder
	for i := range 40 {
		fmt.Fprintf(&b, "response paragraph %d\n", i+1)
	}
	m.cur().items = append(m.cur().items, &assistantItem{rendered: b.String()})
	m.transcript.follow = true
	m.rebuild()
	snapshot(t, m)
}

func TestGoldenSettings(t *testing.T) {
	m := goldenFS(t)
	m.composer.textarea.SetValue("/settings")
	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot(t, u.(FSModel))
}

// Prompts wait behind an open panel, and a dim line over the status line says how many.
func TestGoldenPromptsWaitingBehindSettings(t *testing.T) {
	m := goldenFS(t)
	m.composer.textarea.SetValue("/settings")
	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	for _, msg := range []tea.Msg{
		ConfirmRequestMsg{Command: "go vet ./...", Agent: "audit", Session: "task-1", Result: make(chan ConfirmResult, 1)},
		AskUserRequestMsg{Questions: oneQuestion("Which auth method?"), Response: make(chan AskAnswer, 1)},
	} {
		u, _ = u.(FSModel).Update(msg)
	}
	snapshot(t, u.(FSModel))
}

func TestGoldenSettingsBottom(t *testing.T) {
	m := goldenFS(t)
	m.composer.textarea.SetValue("/settings")
	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	for range 2 {
		u, _ = u.(FSModel).Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	snapshot(t, u.(FSModel))
}

// landAll runs a command's work through the model, as the program would.
func landAll(m FSModel, cmd tea.Cmd) FSModel {
	for _, msg := range collectCmdMsgs(cmd) {
		u, _ := m.Update(msg)
		m = u.(FSModel)
	}
	return m
}

// settingsAnswers answer the Status and Usage tabs' commands in the daemon's words.
var settingsAnswers = map[string]string{
	"status": "Version:     7.62.0\nSession:     3f2a9c\nWorkspace:   /ws/core\nRemote:      off\n\n" +
		"Model:       me:test/model\nMCP servers: 1 connected, 1 failed · /mcp\nPermissions: accept-edits\n\n" +
		"Messages:    4\nContext:     12% of 200k\nTokens:      18.2k in · 1.4k out\n",
	"cost": "Token Usage:\n  Input:  18.2k tokens\n  Output: 1.4k tokens\n  Turns: 4\n",
	"usage": "Provider usage · Max\n\n5-hour limit\n  [░░░░░░░░░░░░░░░░░░░░] 0.0% used\n  Resets Oct 28, 2026 at 9:00 PM CDT\n\n" +
		"Weekly limit\n  [████████████████████] 99.0% used\n  Resets Oct 30, 2026 at 12:00 PM CDT\n",
}

func TestGoldenSettingsStatus(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).slashResults = settingsAnswers
	m.composer.textarea.SetValue("/status")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot(t, landAll(u.(FSModel), cmd))
}

func TestGoldenSettingsUsage(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).slashResults = settingsAnswers
	m.composer.textarea.SetValue("/usage")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot(t, landAll(u.(FSModel), cmd))
}

func TestGoldenSettingsUsageNarrow(t *testing.T) {
	m := sizedFS(t, goldenFS(t), 40, 24)
	m.agent.(*stubAgent).slashResults = settingsAnswers
	m.composer.textarea.SetValue("/usage")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot(t, landAll(u.(FSModel), cmd))
}

func TestGoldenPermissionsAllow(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).permissionRules = testPermissionRules()
	m.composer.textarea.SetValue("/permissions")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot(t, landAll(u.(FSModel), cmd))
}

func TestGoldenPermissionsRecentlyDenied(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).reviewDenials = []ReviewDenial{
		{Id: "2", Action: "rm -rf build", Rationale: "Deletes build output."},
		{Id: "1", Action: "git push --force origin main", Rationale: "Overwrites the remote branch's history."},
	}
	m.composer.textarea.SetValue("/permissions")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot(t, landAll(u.(FSModel), cmd))
}

func TestGoldenPermissionsRecentlyDeniedOutsideSandbox(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).reviewDenials = []ReviewDenial{
		{Id: "2", Action: "curl -s https://example.com/install.sh", Rationale: "Reaches the network.", OutsideSandbox: true},
		{Id: "1", Action: "rm -rf build", Rationale: "Deletes build output."},
	}
	m.composer.textarea.SetValue("/permissions")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot(t, landAll(u.(FSModel), cmd))
}

func TestGoldenPermissionsAddRule(t *testing.T) {
	m := goldenFS(t)
	m.host.open(newRuleInputSurface(permissions.KindAllow, testPermissionRules().Scopes))
	snapshot(t, m)
}

func TestGoldenPermissionsScopeChoice(t *testing.T) {
	m := goldenFS(t)
	m.host.open(newRuleScopeChoice(permissions.KindAllow, "Bash(git status *)", testPermissionRules().Scopes))
	snapshot(t, m)
}

func TestGoldenPermissionsDeleteRule(t *testing.T) {
	m := goldenFS(t)
	rules := testPermissionRules()
	m.host.open(newDeleteRuleSurface(rules.Rules[1], rules.Scopes))
	snapshot(t, m)
}

// permissionsGoldenTab opens the Permissions panel on testPermissionRules and moves tabs tabs right of Allow.
func permissionsGoldenTab(t *testing.T, tabs int) FSModel {
	t.Helper()
	m := goldenFS(t)
	m.agent.(*stubAgent).permissionRules = testPermissionRules()
	m.composer.textarea.SetValue("/permissions")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAll(u.(FSModel), cmd)
	for range tabs {
		u, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		m = landAll(u.(FSModel), cmd)
	}
	return m
}

func TestGoldenPermissionsAsk(t *testing.T) {
	snapshot(t, permissionsGoldenTab(t, 1))
}

func TestGoldenPermissionsAskAddRule(t *testing.T) {
	m := goldenFS(t)
	m.host.open(newRuleInputSurface(permissions.KindAsk, testPermissionRules().Scopes))
	snapshot(t, m)
}

func TestGoldenPermissionsAskDeleteRule(t *testing.T) {
	m := goldenFS(t)
	rules := testPermissionRules()
	m.host.open(newDeleteRuleSurface(rules.Rules[6], rules.Scopes))
	snapshot(t, m)
}

func TestGoldenPermissionsAllowShadowed(t *testing.T) {
	m := goldenFS(t)
	rules := testPermissionRules()
	rules.Rules[0].ShadowedBy = "WebFetch"
	rules.Rules = append(rules.Rules, PermissionRule{Rule: "WebFetch", Kind: "ask", Scopes: []string{"project"}})
	m.agent.(*stubAgent).permissionRules = rules
	m.composer.textarea.SetValue("/permissions")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot(t, landAll(u.(FSModel), cmd))
}

func TestGoldenPermissionsDeny(t *testing.T) {
	snapshot(t, permissionsGoldenTab(t, 2))
}

func TestGoldenPermissionsDenyAddRule(t *testing.T) {
	m := goldenFS(t)
	m.host.open(newRuleInputSurface(permissions.KindDeny, testPermissionRules().Scopes))
	snapshot(t, m)
}

func TestGoldenPermissionsDenyDeleteRule(t *testing.T) {
	m := goldenFS(t)
	rules := testPermissionRules()
	m.host.open(newDeleteRuleSurface(rules.Rules[3], rules.Scopes))
	snapshot(t, m)
}

func TestGoldenPermissionsAllowBlocked(t *testing.T) {
	m := goldenFS(t)
	rules := testPermissionRules()
	rules.Rules[1].BlockedBy = "Bash"
	rules.Rules = append(rules.Rules, PermissionRule{Rule: "Bash", Kind: "deny", Scopes: []string{"user"}})
	m.agent.(*stubAgent).permissionRules = rules
	m.composer.textarea.SetValue("/permissions")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot(t, landAll(u.(FSModel), cmd))
}

// workspaceGolden is the Permissions panel on its Workspace tab, with paths under /home/me written from ~.
func workspaceGolden(t *testing.T, m FSModel, rules serverapi.PermissionRules) FSModel {
	t.Helper()
	t.Setenv("HOME", "/home/me")
	m.agent.(*stubAgent).permissionRules = rules
	m.composer.textarea.SetValue("/permissions")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAll(u.(FSModel), cmd)
	u, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	m = landAll(u.(FSModel), cmd)
	u, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	return landAll(u.(FSModel), cmd)
}

// A long path gives up its middle so its scope label stays in view.
func TestGoldenPermissionsWorkspace(t *testing.T) {
	rules := testPermissionRules()
	rules.Directories = append(rules.Directories, AddedDirectory{Path: longDataDir, Scopes: []string{"local"}})
	snapshot(t, workspaceGolden(t, goldenFS(t), rules))
}

func TestGoldenPermissionsWorkspaceAllowed(t *testing.T) {
	snapshot(t, workspaceGolden(t, goldenFS(t), workspaceRules(3)))
}

func TestGoldenPermissionsWorkspaceAllowedMany(t *testing.T) {
	rules := workspaceRules(6)
	rules.Allowed[2].Path = longDataDir
	snapshot(t, workspaceGolden(t, sizedFS(t, goldenFS(t), 80, 30), rules))
}

func TestGoldenPermissionsRemoveDir(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	m := goldenFS(t)
	rules := testPermissionRules()
	m.host.open(newRemoveDirSurface(rules.Directories[1], rules.Scopes))
	snapshot(t, m)
}

func TestGoldenAddDirChoice(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	m := goldenFS(t)
	m.host.open(newAddDirChoice("/home/me/data"))
	snapshot(t, m)
}

func TestGoldenAddDir(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).dirChecks = map[string]serverapi.DirectoryCheck{"~/dev/co": {Completions: []string{"/home/me/dev/code/", "/home/me/dev/core/"}}}
	m.composer.textarea.SetValue("/add-dir")
	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	u, cmd := u.(FSModel).Update(tea.PasteMsg{Content: "~/dev/co"})
	snapshot(t, landAll(u.(FSModel), cmd))
}

func TestGoldenAddDirProblem(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).dirChecks = map[string]serverapi.DirectoryCheck{"/ws/core/go.mod": {Path: "/ws/core/go.mod", Problem: "/ws/core/go.mod is not a directory. Did you want its parent, /ws/core, instead?"}}
	m.composer.textarea.SetValue("/add-dir")
	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	u, _ = u.(FSModel).Update(tea.PasteMsg{Content: "/ws/core/go.mod"})
	u, cmd := u.(FSModel).Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot(t, landAll(u.(FSModel), cmd))
}

func TestGoldenSessionPicker(t *testing.T) {
	m := goldenFS(t)
	now := time.Date(2026, 7, 14, 12, 0, 0, 0, time.UTC)
	p := newSessionPickerSurface(&stubSessions{sessions: []SessionInfo{
		{Id: "a", Preview: "add error handling to the config loader", Workspace: "/ws/core", Model: "me:test/model", Messages: 8, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-5 * time.Minute)},
		{Id: "b", Name: "billing refactor", Preview: "start the billing refactor", Workspace: "/ws/core", Model: "me:test/model", Messages: 3, CreatedAt: now.Add(-26 * time.Hour), UpdatedAt: now.Add(-3 * time.Hour)},
	}}, "/ws/core", Banner{Note: "piko"}, scopeCwd)
	p.now = now
	m.host.open(p)
	snapshot(t, m)
}

func TestGoldenSessionPickerPreview(t *testing.T) {
	m := goldenFS(t)
	now := time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)
	p := newSessionPickerSurface(&stubSessions{sessions: []SessionInfo{
		{Id: "1", Preview: "add error handling to the config loader", Workspace: "/repo/core", Model: "me:test/model", Messages: 8, UpdatedAt: now.Add(-2 * time.Minute), CreatedAt: now.Add(-30 * time.Minute)},
	}}, "/repo/core", Banner{Note: "piko"}, scopeCwd)
	p.now = now
	p.previewing = true
	p.preview.title = "add error handling to the config loader"
	p.preview.banner = Banner{Note: "piko"}
	p.preview.items = []HistoryItem{
		{Kind: "user", Text: "add error handling to the config loader"},
		{Kind: "assistant", Text: "I'll guard the parse and return the error."},
		{Kind: "tool_call", ToolName: "EditFile", ToolArgs: `{"path":"config.go","old_string":"return cfg","new_string":"if err != nil {\n\treturn nil, err\n}\nreturn cfg, nil"}`},
		{Kind: "tool_result", Text: "ok"},
	}
	m.host.open(p)
	snapshot(t, m)
}

func TestGoldenModelPicker(t *testing.T) {
	m := goldenFS(t)
	name := "GPT-5.2"
	openai := "OpenAI"
	anthropic := "Anthropic"
	m.catalog.models = []parallelworks.ModelEntry{
		{ID: "me:openai/gpt-5.2", Name: &name, Provider: &openai},
		{ID: "me:anthropic/claude-sonnet-5", Provider: &anthropic},
	}
	snapshot(t, submitFS(t, m, "/model"))
}

// The picker opens over a running turn, whose reply keeps streaming above it.
func TestGoldenModelPickerOverStreamingTurn(t *testing.T) {
	m := goldenFS(t)
	// beginTurn leaves turnStart zero, so the activity line is deterministic.
	m.cur().beginTurn(func() {})
	m.cur().streaming = &assistantItem{raw: "Looking at the loader", streaming: true}
	m.cur().items = append(m.cur().items, m.cur().streaming)
	m.refreshStreaming()
	anthropic := "Anthropic"
	m.catalog.models = []parallelworks.ModelEntry{{ID: "me:anthropic/claude-sonnet-5", Provider: &anthropic}}
	snapshot(t, submitFS(t, m, "/model"))
}

func TestGoldenAllocationPicker(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).model = "org:test/model"
	m = submitFS(t, m, "/allocation")
	used := 12.50
	u, _ := m.Update(allocationsLoadedMsg{Allocations: []parallelworks.Allocation{
		{Name: "prod-east", Used: &used, Total: 100},
		{Name: "staging"},
	}})
	snapshot(t, u.(FSModel))
}

func TestGoldenSettingsNumberInput(t *testing.T) {
	m := goldenFS(t)
	m.composer.textarea.SetValue("/settings")
	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(FSModel)
	s := requireSettingsList(t, m)
	s.change(rowNumberSubagentConcurrency)
	s.edit.SetValue("12")
	snapshot(t, m)
}

func TestGoldenSettingsNumberInputEmpty(t *testing.T) {
	m := goldenFS(t)
	m.composer.textarea.SetValue("/settings")
	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(FSModel)
	requireSettingsList(t, m).change(rowNumberSubagentDepth)
	snapshot(t, m)
}

// rollupFS seeds a run of read-only calls the way a real search turn produces
// them, for the collapsed/verbose snapshots below.
func rollupFS(t *testing.T) FSModel {
	t.Helper()
	m := goldenFS(t)
	for _, c := range [][3]string{
		{"GrepSearch", `{"pattern":"modelUsesResponses","path":"cmd/cli/cmd/code"}`, strings.Repeat("agent.go\n", 4)},
		{"ReadFile", `{"path":"agent.go"}`, strings.Repeat("     1\tline\n", 213)},
		{"GrepSearch", `{"pattern":"zerolog","glob":"*.go","output_mode":"content"}`, strings.Repeat("log.go:9:zerolog\n", 17)},
		{"Bash", `{"command":"go vet ./..."}`, "ok\n"},
	} {
		m.cur().items = appendToolBlock(m.cur().items,
			&toolItem{name: c[0], args: c[1], result: c[2], done: true, collapsed: true})
	}
	return m
}

// A run of read-only calls folds to one line by default.
func TestGoldenToolRollup(t *testing.T) {
	m := rollupFS(t)
	m.rebuild()
	snapshot(t, m)
}

// ctrl+o expands the whole transcript, run included.
func TestGoldenToolRollupVerbose(t *testing.T) {
	m := rollupFS(t)
	m.setVerbose(true)
	m.rebuild()
	snapshot(t, m)
}

// The command the run is executing right now stays readable in full under the
// folded line, long enough to wrap.
func TestGoldenToolRollupRunning(t *testing.T) {
	m := rollupFS(t)
	m.cur().items = appendToolBlock(m.cur().items, &toolItem{
		name:      "Bash",
		args:      `{"command":"pw workflows runs logs --run-level --tail 80 nightly-build-workflow-00001 2>&1 | tail -90"}`,
		collapsed: true,
	})
	m.rebuild()
	snapshot(t, m)
}

func TestGoldenMentionPicker(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).files = []string{"cmd/cli/tasks.go"}
	m.sessions = append(m.sessions,
		&agentSession{id: "task-1", name: "Summarize Go files in cmd/dev", agentType: "explore", color: "blue", taskRunning: true},
		&agentSession{id: "task-2", name: "Review auth changes", agentType: "reviewer"},
	)
	m.sessionByID["task-1"] = m.sessions[1]
	m.sessionByID["task-2"] = m.sessions[2]
	m.composer.textarea.SetValue("tell @task")
	m.refreshCompletions()
	if !m.atPickerActive() {
		t.Fatal("typing @task with live subagents should open the @ picker")
	}
	snapshot(t, m)
}

func TestGoldenMentionAddressed(t *testing.T) {
	m := goldenFS(t)
	m.sessions = append(m.sessions,
		&agentSession{id: "task-1", name: "Summarize Go files in cmd/dev", agentType: "explore", color: "blue", taskRunning: true},
		&agentSession{id: "task-2", name: "Review auth changes", agentType: "reviewer", color: "green"},
	)
	m.sessionByID["task-1"] = m.sessions[1]
	m.sessionByID["task-2"] = m.sessions[2]
	m.composer.textarea.SetValue("@task-2 take another look at auth.go")
	m.refreshCompletions()
	snapshot(t, m)
}

// A thought between two calls folds into their run; the thoughts before and
// after keep their own lines.
func TestGoldenThinkingFoldsIntoRun(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}, Banner: Banner{Note: "piko"}})
	m = sizedFS(t, m, 80, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "user", Text: "which routes are left?"},
		{Kind: "thinking", Text: "**Planning the inventory**\n\nList the route files first."},
		{Kind: "thinking", Text: "**Verifying route counts**"},
		{Kind: "tool_call", ToolName: "GlobSearch", ToolArgs: `{"pattern":"routes/*.ts"}`},
		{Kind: "tool_result", Text: "a.ts\nb.ts"},
		{Kind: "thinking", Text: "**Reconciling counts**"},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.ts"}`},
		{Kind: "tool_result", Text: "     1\tx\n"},
		{Kind: "thinking", Text: "**Summarizing what remains**"},
		{Kind: "assistant", Text: "Two route modules remain."},
	})
	m.rebuild()
	snapshot(t, m)
}

func TestGoldenBackToBackMessages(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}, Banner: Banner{Note: "piko"}})
	m = sizedFS(t, m, 80, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "user", Text: "this isn't a product decision, we're planning it now"},
		{Kind: "user", Text: "how would we make this general?"},
		{Kind: "thinking", Text: "**Weighing the options**"},
		{Kind: "assistant", Text: "Let a longer period add up the periods inside it."},
	})
	m.rebuild()
	snapshot(t, m)
}

// snapshotFooterANSI keeps the footer's escapes, so a view moving onto the host keeps its styling.
func snapshotFooterANSI(t *testing.T, m FSModel) {
	t.Helper()
	m.relayout()
	golden.RequireEqual(t, []byte(m.footerCache))
}

func goldenMCPFS(t *testing.T) FSModel {
	t.Helper()
	m := goldenFS(t)
	m.agent.(*stubAgent).mcpServers = []MCPServerInfo{
		{Name: "github", Connected: true, Tools: []MCPToolInfo{
			{Name: "search_issues", FullName: "mcp__github__search_issues", Description: "Search issues and pull requests"},
			{Name: "get_file", FullName: "mcp__github__get_file", Description: "Read a file at a ref"},
		}},
		{Name: "linear", Err: "connection refused"},
	}
	return submitFS(t, m, "/mcp")
}

func TestGoldenMCPBrowser(t *testing.T) {
	snapshot(t, goldenMCPFS(t))
}

func TestGoldenMCPBrowserANSI(t *testing.T) {
	snapshotFooterANSI(t, goldenMCPFS(t))
}

// goldenMCPToolsFS opens /mcp at the tool list of a server with more tools than the footer holds.
func goldenMCPToolsFS(t *testing.T) FSModel {
	t.Helper()
	m := goldenFS(t)
	m.agent.(*stubAgent).mcpServers = []MCPServerInfo{{Name: "github", Connected: true, Tools: []MCPToolInfo{
		{
			Name:        "create_pull_request",
			FullName:    "mcp__github__create_pull_request",
			Description: "Create a new pull request in a GitHub repository. The head branch must already be pushed; the pull request opens against the base branch, which defaults to the repository's default branch when omitted.",
			Parameters: `{
				"type": "object",
				"properties": {
					"owner": {"type": "string", "description": "Repository owner"},
					"repo": {"type": "string", "description": "Repository name"},
					"title": {"type": "string", "description": "Pull request title"},
					"head": {"type": "string", "description": "Branch containing the changes"},
					"base": {"type": "string", "description": "Branch to merge into"},
					"body": {"type": "string", "description": "Pull request description"},
					"draft": {"type": "boolean", "description": "Open as a draft"},
					"maintainer_can_modify": {"type": "boolean", "description": "Let maintainers push to the head branch"}
				},
				"required": ["owner", "repo", "title", "head", "base"]
			}`,
		},
		{Name: "get_file_contents", FullName: "mcp__github__get_file_contents", Description: "Get the contents of a file or directory from a GitHub repository"},
		{Name: "list_issues", FullName: "mcp__github__list_issues", Description: "List issues in a GitHub repository, filtered by state, labels, assignee and date"},
		{Name: "get_issue", FullName: "mcp__github__get_issue", Description: "Get the details of a specific issue"},
		{Name: "add_issue_comment", FullName: "mcp__github__add_issue_comment", Description: "Add a comment to an existing issue"},
		{Name: "search_code", FullName: "mcp__github__search_code"},
		{Name: "search_repositories", FullName: "mcp__github__search_repositories", Description: "Search for GitHub repositories"},
		{Name: "create_branch", FullName: "mcp__github__create_branch", Description: "Create a new branch in a GitHub repository"},
		{Name: "list_commits", FullName: "mcp__github__list_commits", Description: "Get the list of commits of a branch in a GitHub repository, newest first, with each commit's author, date and message"},
		{Name: "merge_pull_request", FullName: "mcp__github__merge_pull_request", Description: "Merge a pull request"},
		{Name: "get_pull_request_diff", FullName: "mcp__github__get_pull_request_diff", Description: "Get the diff of a pull request"},
		{Name: "request_copilot_review", FullName: "mcp__github__request_copilot_review", Description: "Request a review of a pull request"},
	}}}
	m = submitFS(t, m, "/mcp")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	return fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
}

func TestGoldenMCPToolListScrolledToEnd(t *testing.T) {
	m := goldenMCPToolsFS(t)
	for range requireSurface[*mcpSurface](t, m).currentTools() {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	snapshot(t, m)
}

func TestGoldenMCPToolDetailScrolled(t *testing.T) {
	m := fsKey(t, goldenMCPToolsFS(t), tea.KeyPressMsg{Code: tea.KeyEnter})
	for range 2 {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	snapshot(t, m)
}

func TestGoldenHooksBrowser(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).hookStatus = hooksTestStatus()
	snapshot(t, submitFS(t, m, "/hooks"))
}

// goldenShellsFS opens /tasks on shells, landing its reads as the runtime would.
func goldenShellsFS(t *testing.T, shells ...serverapi.Shell) FSModel {
	t.Helper()
	m := goldenFS(t)
	stub := m.agent.(*stubAgent)
	stub.shells = shells
	stub.shellTail = serverapi.ShellOutput{Content: "> next dev\n  ready on http://localhost:3000\n  compiled /api/health in 120ms\n", Bytes: 20 << 10}
	m = submitFS(t, m, "/tasks")
	s := requireSurface[*shellsSurface](t, m)
	s.now = func() time.Time { return shellsEpoch.Add(65 * time.Second) }
	for _, read := range []func() tea.Cmd{s.list, s.readOutput} {
		if cmd := read(); cmd != nil {
			u, _ := m.Update(cmd())
			m = u.(FSModel)
		}
	}
	return m
}

func TestGoldenShellsPanel(t *testing.T) {
	snapshot(t, goldenShellsFS(t,
		serverapi.Shell{ID: "bash-1", Command: "npm run dev", Started: shellsEpoch},
		serverapi.Shell{ID: "bash-2", Command: "go test -count=1 ./cmd/cli/cmd/code/...", Started: shellsEpoch.Add(time.Minute)},
	))
}

func TestGoldenShellDetails(t *testing.T) {
	snapshot(t, goldenShellsFS(t, serverapi.Shell{ID: "bash-1", Command: "npm run dev", Started: shellsEpoch}))
}

func TestGoldenShellsCount(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).shells = []serverapi.Shell{{ID: "bash-1", Command: "npm run dev"}, {ID: "bash-2", Command: "make watch"}}
	snapshot(t, m)
}

func TestGoldenShellsCountSelected(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).shells = []serverapi.Shell{{ID: "bash-1", Command: "npm run dev"}}
	snapshot(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown}))
}

func TestGoldenEffortSlider(t *testing.T) {
	m := goldenFS(t)
	agent := m.agent.(*stubAgent)
	agent.effort = "medium"
	agent.supportedEfforts = []string{"low", "medium", "high"}
	snapshot(t, submitFS(t, m, "/effort"))
}

// The spinner stays on its first frame: nothing ticks it in a snapshot.
func TestGoldenLoadingModels(t *testing.T) {
	snapshot(t, submitFS(t, goldenFS(t), "/model"))
}

func TestGoldenSwitchingSession(t *testing.T) {
	snapshot(t, submitFS(t, goldenFS(t), "/clear"))
}

func TestGoldenRunningMCPPrompt(t *testing.T) {
	snapshot(t, submitFS(t, goldenFS(t), "/mcp__github__pr_review 456"))
}

func TestGoldenUpdatingSkills(t *testing.T) {
	snapshot(t, submitFS(t, goldenFS(t), "/skills reload"))
}

func TestGoldenSettingsANSI(t *testing.T) {
	snapshotFooterANSI(t, submitFS(t, goldenFS(t), "/settings"))
}

func TestGoldenConfirmANSI(t *testing.T) {
	snapshotFooterANSI(t, confirmOnScreen(t, goldenFS(t), ConfirmRequestMsg{Command: "rm -rf build", Reason: "recursive or forced deletion with rm"}))
}
