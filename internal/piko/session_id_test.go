package piko

import (
	"os"
	"runtime/pprof"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

const filedLate = "filed as the session was cleared"

// lateLines are what a session files outside a turn, which /clear doesn't wait for.
var lateLines = map[string]func(a *Agent){
	"a command's output": func(a *Agent) { a.RecordCommandOutput("goal", "", filedLate) },
	"a notice":           func(a *Agent) { a.announceAs("notice", filedLate) },
}

func savedSession(t *testing.T) *Agent {
	t.Helper()
	setTestHome(t)
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient("https://platform.test"), Model: "me:test/model", SessionId: NewSessionId()})
	agent.SetMessages([]parallelworks.ChatMessage{{Role: "system", Content: "You are piko."}}, nil)
	require.NoError(t, agent.saveHeader())
	return agent
}

func showsLateLine(a *Agent) bool {
	for _, m := range a.snapshotTranscript() {
		if strings.Contains(chatcontent.Text(m.Content), filedLate) {
			return true
		}
	}
	return false
}

func savesLateLine(t *testing.T, id string) bool {
	t.Helper()
	return strings.Contains(sessionFileText(t, id), filedLate)
}

// sessionFileText is what the session's file holds, empty without one.
func sessionFileText(t *testing.T, id string) string {
	t.Helper()
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	if !os.IsNotExist(err) {
		require.NoError(t, err)
	}
	return string(data)
}

// awaitLockWait waits until a goroutine stands at a mutex below the agent's method, which only the goroutines show.
func awaitLockWait(t *testing.T, method string) {
	t.Helper()
	testwait.For(t, method+" to wait for a lock", func() bool {
		var stacks strings.Builder
		_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
		for stack := range strings.SplitSeq(stacks.String(), "\n\n") {
			state, calls, _ := strings.Cut(stack, "\n")
			if strings.Contains(state, "[sync.Mutex.Lock") && strings.Contains(calls, "(*Agent)."+method+"(") {
				return true
			}
		}
		return false
	})
}

// A line that joined the conversation before /clear emptied it belongs in that conversation's file, however late it is written.
func TestALineWrittenAfterAClearStaysWithItsConversation(t *testing.T) {
	for name, file := range lateLines {
		t.Run(name, func(t *testing.T) {
			agent := savedSession(t)
			left, next := agent.SessionId(), NewSessionId()

			// The line waits for the header, which /clear holds as it changes the id.
			agent.headerMu.Lock()
			filed := make(chan struct{})
			go func() {
				defer close(filed)
				file(agent)
			}()
			testwait.For(t, "the line to join the conversation", func() bool { return showsLateLine(agent) })
			agent.setSessionIdLocked(next)
			agent.session, agent.headerSaved = nil, false
			agent.headerMu.Unlock()
			<-filed

			require.True(t, savesLateLine(t, left), "the conversation's file lost the line")
			require.Empty(t, sessionFileText(t, next), "the next session, where nothing was sent, got a file")
		})
	}
}

// A line filed once /clear emptied the conversation, and before the id changed, is in the file of the session left behind, so the next one doesn't show it.
func TestALineFiledBeforeTheIdChangesIsNotInTheNextConversation(t *testing.T) {
	for name, file := range lateLines {
		t.Run(name, func(t *testing.T) {
			agent := savedSession(t)
			left, next := agent.SessionId(), NewSessionId()

			agent.SetMessages(agent.Messages(), nil)
			file(agent)
			agent.startFreshSession(next)

			require.True(t, savesLateLine(t, left))
			require.False(t, savesLateLine(t, next))
			require.False(t, showsLateLine(agent), "the next conversation shows a line its file doesn't hold")
			require.Len(t, agent.Messages(), 1, "the system prompt stays")
		})
	}
}

// A session /clear left before anything was sent has no file, and a line filed late doesn't give it one without a header.
func TestALateLineDoesNotStartAFileForASessionLeftEmpty(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "me:test/model", SessionId: NewSessionId()})
	msg, session := agent.rememberMessage(parallelworks.ChatMessage{Role: "user", Content: filedLate})
	agent.startFreshSession(NewSessionId())
	agent.fileMessage(session, msg)

	for _, id := range []string{session, agent.SessionId()} {
		exists, err := sessionFileExists(id)
		require.NoError(t, err)
		require.False(t, exists)
	}
}

// The id and the conversation change as one, and a line takes both as one: each, stopped here at the id's own lock, holds the conversation's by then.
func TestTheIdAndTheConversationAreTakenTogether(t *testing.T) {
	for name, tc := range map[string]struct {
		do func(a *Agent)
		at string
	}{
		"clear":     {func(a *Agent) { a.startFreshSession(NewSessionId()) }, "setSessionIdLocked"},
		"a message": {func(a *Agent) { a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: filedLate}) }, "SessionId"},
		"a notice":  {func(a *Agent) { a.announceAs("notice", filedLate) }, "SessionId"},
	} {
		t.Run(name, func(t *testing.T) {
			agent := savedSession(t)
			agent.labelMu.Lock()
			done := make(chan struct{})
			go func() {
				defer close(done)
				tc.do(agent)
			}()
			awaitLockWait(t, tc.at)
			free := agent.messagesMu.TryLock()
			if free {
				agent.messagesMu.Unlock()
			}
			agent.labelMu.Unlock()
			<-done
			require.False(t, free, "the conversation can change between the two")
		})
	}
}

var lateUsage = inference.Result{Usage: &parallelworks.Usage{PromptTokens: 5, TotalTokens: 5}}

// A usage record begun as /clear leaves a session where nothing was sent has no file to go to, and starts none.
func TestALateUsageRecordDoesNotStartAFileForASessionLeftEmpty(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "me:test/model", SessionId: NewSessionId()})
	left, next := agent.SessionId(), NewSessionId()

	agent.headerMu.Lock()
	recorded := make(chan struct{})
	go func() {
		defer close(recorded)
		agent.usageRecorder(t.Context(), "hook").record("model", lateUsage, nil, nil)
	}()
	awaitLockWait(t, "usageRecorder")
	agent.setSessionIdLocked(next)
	agent.headerMu.Unlock()
	<-recorded

	require.Empty(t, sessionFileText(t, left))
	require.Empty(t, sessionFileText(t, next))
}

// /clear starts the counts over just before the id changes. Usage recorded between the two is the old session's.
func TestUsageRecordedBeforeTheIdChangesIsNotCountedInTheNextSession(t *testing.T) {
	agent := savedSession(t)
	left, next := agent.SessionId(), NewSessionId()

	agent.usage.resetForSession(next)
	agent.usageRecorder(t.Context(), "hook").record("model", lateUsage, nil, nil)
	agent.startFreshSession(next)

	require.Contains(t, sessionFileText(t, left), `"type":"usage"`)
	input, _ := agent.UsageTokens()
	require.Zero(t, input, "the next session counts usage its file doesn't hold")
}

// With -race, this fails for an id read without its lock.
func TestAWindowCanAskForAnythingAsASessionIsCleared(t *testing.T) {
	for name, ask := range map[string]func(a *Agent){
		"paste": func(a *Agent) { _, _ = a.SaveTextAttachment("a\nb") },
		"image": func(a *Agent) { _, _ = a.SaveImageAttachment(1, []byte("image"), "image/png") },
		"message": func(a *Agent) {
			_, _ = a.sessionPastes([]serverapi.PasteRef{{Id: 1, Placeholder: "[p]"}}, "[p]", false)
		},
		"link":             func(a *Agent) { _ = remoteSessionURL(a) },
		"denials":          func(a *Agent) { _ = a.ReviewDenials() },
		"approval":         func(a *Agent) { _ = a.ApproveReviewDenial("none") },
		"goal":             func(a *Agent) { a.persistGoal() },
		"name":             func(a *Agent) { _ = a.RenameSession("named") },
		"another's name":   func(a *Agent) { _ = a.RenameSavedSession("none", "named") },
		"plan":             func(a *Agent) { a.rememberPlanPath("plan.md") },
		"pull request":     func(a *Agent) { a.recordPullRequest("https://example.test/1") },
		"usage":            func(a *Agent) { _ = a.usageRecorder(t.Context(), "recap") },
		"what a user said": func(a *Agent) { a.persistRetained() },
		"repository":       func(a *Agent) { a.recordRepositoryBaseline(nil) },
		"tools":            func(a *Agent) { _ = a.worktreeTools() },
		"output":           func(a *Agent) { a.RecordCommandOutput("goal", "", "output") },
		"notice":           func(a *Agent) { a.announceAs("notice", "notice") },
		"checkpoints":      func(a *Agent) { _ = a.RewindCheckpoints() },
		"linked file":      func(a *Agent) { _, _ = a.repliesLinkTo("report.md") },
		"goal tools":       func(a *Agent) { _ = a.sessionRoot() },
		"instructions":     func(a *Agent) { a.recordProjectInstructions() },
	} {
		t.Run(name, func(t *testing.T) {
			agent := savedSession(t)
			// Checkpoints and linked files are looked up in the session's file only after a compaction.
			agent.SetMessages(append(agent.Messages(), parallelworks.ChatMessage{Role: "user", Content: compactSummaryMarker + "\nsummary"}), nil)
			agent.SetRemoteControl(true)
			agent.headerMu.Lock()
			asked := make(chan struct{})
			go func() {
				defer close(asked)
				ask(agent)
			}()
			// Nothing orders this against what ask reads before it takes the header's lock.
			agent.setSessionIdLocked(NewSessionId())
			agent.session, agent.headerSaved = nil, false
			agent.headerMu.Unlock()
			<-asked
		})
	}
}
