package piko

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testwait"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// namingMarker picks the naming request out of a turn's own traffic.
const namingMarker = "Give this coding session a title"

// nameTestEnv answers every request with one text delta, so a turn and the
// naming request beside it both complete, and records both for assertions.
type nameTestEnv struct {
	agent    *Agent
	mu       *sync.Mutex
	requests *[]string
}

func newNameTestEnv(t *testing.T, cfg AgentConfig) *nameTestEnv {
	t.Helper()
	setTestHome(t)

	var mu sync.Mutex
	requests := &[]string{}
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		mu.Lock()
		*requests = append(*requests, body)
		mu.Unlock()
		reply := "ok"
		if strings.Contains(body, namingMarker) {
			reply = "Session lease takeover"
		}
		return http.StatusOK, sseText(reply)
	}))
	t.Cleanup(srv.Close)

	cfg.Client = parallelworks.NewClient(srv.URL)
	cfg.Model = "me:test/model"
	cfg.DisableTools = true
	cfg.MaxTurns = 1
	if cfg.Workspace == "" {
		cfg.Workspace = t.TempDir()
	}
	if cfg.SessionId == "" {
		cfg.SessionId = NewSessionId()
	}
	agent := NewAgent(cfg)
	agent.modelMetadataLoaded = true
	// awaitAutoName returns before the label's header write, which would
	// otherwise land in whichever HOME is set once this test's is restored.
	t.Cleanup(func() { _ = agent.Close(t.Context()) })
	return &nameTestEnv{agent: agent, mu: &mu, requests: requests}
}

// namingRequest returns the naming request's body, waiting for the detached
// generation to land.
func (e *nameTestEnv) namingRequest(t *testing.T) string {
	t.Helper()
	var found string
	testwait.For(t, "the naming request", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, req := range *e.requests {
			if strings.Contains(req, namingMarker) {
				found = req
				return true
			}
		}
		return false
	})
	return found
}

// suppressAutoName latches a test whose scripted server answers by request
// ordinal: naming runs off the turn path, so it would otherwise interleave.
func suppressAutoName(a *Agent) {
	a.labelMu.Lock()
	a.autoNameAttempted = true
	a.labelMu.Unlock()
}

func autoNameOf(a *Agent) string {
	_, autoName := a.sessionLabels()
	return autoName
}

// namingAttempted reads the latch nameSession sets inline before it spawns, so
// a test that expects no naming asserts on it rather than waiting out a request
// that is never coming.
func namingAttempted(a *Agent) bool {
	a.labelMu.Lock()
	defer a.labelMu.Unlock()
	return a.autoNameAttempted
}

// awaitHeader waits for the label to reach the file. applyAutoName publishes it
// in memory before it writes, so a test that reads the header off the in-memory
// label races the write.
func awaitHeader(t *testing.T, sessionId string) *Session {
	t.Helper()
	var header *Session
	testwait.For(t, "the generated label to reach the header", func() bool {
		h, _, _, err := LoadSession(sessionId)
		if err != nil || h.AutoName == "" {
			return false
		}
		header = h
		return true
	})
	return header
}

func (e *nameTestEnv) awaitAutoName(t *testing.T) string {
	t.Helper()
	var name string
	testwait.For(t, "the session to be named", func() bool {
		name = autoNameOf(e.agent)
		return name != ""
	})
	return name
}

func TestSessionAutoNameFromFirstRequest(t *testing.T) {
	env := newNameTestEnv(t, AgentConfig{})
	_, err := env.agent.RunTurn(t.Context(), "the session lease goes stale when a compute node dies")
	require.NoError(t, err)

	assert.Equal(t, "Session lease takeover", env.awaitAutoName(t))
	assert.Contains(t, env.namingRequest(t), "the session lease goes stale")

	awaitHeader(t, env.agent.sessionId)
	summary, _, err := summarizeSession(env.agent.sessionId)
	require.NoError(t, err)
	assert.Equal(t, "Session lease takeover", summary.AutoName)
	assert.Equal(t, "the session lease goes stale when a compute node dies", summary.Preview)
}

func TestSessionAutoNameRequestsOriginalCase(t *testing.T) {
	env := newNameTestEnv(t, AgentConfig{})
	_, err := env.agent.generateName(t.Context(), "piko composer text selection", env.agent.usageRecorder(t.Context(), "naming"))
	require.NoError(t, err)

	req := env.namingRequest(t)
	assert.Contains(t, req, "Preserve the casing of names, acronyms, commands, and code identifiers as written, even at the start of the title")
	assert.Contains(t, req, "do not capitalize a word just because it comes first")
	assert.NotContains(t, req, "capitalizing only the first word")
}

func TestNativeSessionNamesWithItsOwnModel(t *testing.T) {
	env := newNameTestEnv(t, AgentConfig{})
	_, err := env.agent.RunTurn(t.Context(), "the session lease goes stale when a compute node dies")
	require.NoError(t, err)
	assert.Contains(t, env.namingRequest(t), `"model":"me:test/model"`)
}

// An unnamed session picked up later — an old transcript, or a first attempt
// that failed — is named after what it opened with, not after "continue".
func TestSessionAutoNameUsesConversationOpener(t *testing.T) {
	env := newNameTestEnv(t, AgentConfig{})
	env.agent.SetMessages([]parallelworks.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "the session lease goes stale when a compute node dies"},
		{Role: "assistant", Content: "looked at it"},
	}, nil)

	_, err := env.agent.RunTurn(t.Context(), "continue")
	require.NoError(t, err)
	env.awaitAutoName(t)

	req := env.namingRequest(t)
	assert.Contains(t, req, "the session lease goes stale")
	assert.NotContains(t, req, "continue")
}

const skillBodyForNaming = "Impeccable design skill. Audit typography, spacing and color before proposing any change."

func newSkillNameTestEnv(t *testing.T) *nameTestEnv {
	t.Helper()
	return newNameTestEnv(t, AgentConfig{Skills: map[string]skilldef.Skill{
		"impeccable": {Name: "impeccable", UserInvocable: true, Body: skillBodyForNaming, Source: skilldef.SourceUser},
	}})
}

// A skill's instructions are the same in every session it opens, so naming
// after them labels each one after the skill instead of what it is about.
func TestSessionAutoNameFromSkillArguments(t *testing.T) {
	env := newSkillNameTestEnv(t)
	prompt, ok := env.agent.ResolveSkill(t.Context(), "impeccable", "the archived session shows no indicator in the terminal")
	require.True(t, ok)
	_, err := env.agent.RunTurn(t.Context(), prompt)
	require.NoError(t, err)
	env.awaitAutoName(t)

	req := env.namingRequest(t)
	assert.Contains(t, req, "the archived session shows no indicator")
	assert.NotContains(t, req, "Audit typography")
	assert.NotContains(t, req, "/impeccable")
}

// A bare skill invocation says nothing about the session, so it is named
// after the first message that does.
func TestSessionAutoNameSkipsBareSkillInvocation(t *testing.T) {
	env := newSkillNameTestEnv(t)
	prompt, ok := env.agent.ResolveSkill(t.Context(), "impeccable", "")
	require.True(t, ok)
	_, err := env.agent.RunTurn(t.Context(), prompt)
	require.NoError(t, err)
	require.False(t, namingAttempted(env.agent), "should not have named the session after the skill")

	_, err = env.agent.RunTurn(t.Context(), "the archived session shows no indicator in the terminal")
	require.NoError(t, err)
	env.awaitAutoName(t)
	req := env.namingRequest(t)
	assert.Contains(t, req, "the archived session shows no indicator")
	assert.NotContains(t, req, "Audit typography")
}

func TestSessionAutoNameSkipped(t *testing.T) {
	tests := []struct {
		name    string
		cfg     AgentConfig
		prompt  string
		prepare func(*Agent)
	}{
		{name: "subagent", cfg: AgentConfig{SubagentDepth: 1}, prompt: "a real request about lease takeover"},
		{
			name:    "no session",
			prompt:  "a real request about lease takeover",
			prepare: func(a *Agent) { a.sessionId = "" },
		},
		{name: "slash command", prompt: "/status and nothing else"},
		{name: "shell input", prompt: "!ls -la some/long/path"},
		{name: "too short", prompt: "hi"},
		{
			name:    "already renamed",
			prompt:  "a real request about lease takeover",
			prepare: func(a *Agent) { a.setSessionName("Chosen by hand") },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newNameTestEnv(t, tc.cfg)
			if tc.prepare != nil {
				tc.prepare(env.agent)
			}
			_, err := env.agent.RunTurn(t.Context(), tc.prompt)
			require.NoError(t, err)
			assert.False(t, namingAttempted(env.agent), "should not have asked the model for a name")
			assert.Empty(t, autoNameOf(env.agent))
		})
	}
}

// The only header a turn writes is the one ensureSessionHeader creates at the
// first message, and that lands long before the naming round trip returns — so
// the generated label has to write its own, or a daemon that goes down before
// the session is evicted loses a label the user already paid for.
func TestGeneratedLabelIsWrittenToTheHeader(t *testing.T) {
	setTestHome(t)
	// The naming reply is held until the turn has returned, which is the ordering
	// a real round trip produces. Reached, not For: this runs on the server's
	// goroutine, which the test does not own.
	var turnDone atomic.Bool
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		if !strings.Contains(body, namingMarker) {
			return http.StatusOK, sseText("ok")
		}
		testwait.Reached(t, "the turn's own header write", turnDone.Load)
		return http.StatusOK, sseText("Session lease takeover")
	}))
	defer srv.Close()

	agent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "me:test/model",
		DisableTools: true, MaxTurns: 1, Workspace: t.TempDir(), SessionId: NewSessionId(),
	})
	agent.modelMetadataLoaded = true

	_, err := agent.RunTurn(t.Context(), "the session lease goes stale when a compute node dies")
	require.NoError(t, err)
	turnDone.Store(true)
	assert.Equal(t, "Session lease takeover", awaitHeader(t, agent.sessionId).AutoName)
}

// A failed attempt re-arms the latch for its own conversation only: /clear may
// have moved the agent on to another that is mid-attempt of its own.
func TestFailedAttemptDoesNotRearmAnotherConversation(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "me:test/model", SessionId: NewSessionId()})
	stale := agent.sessionId

	agent.resetLabels()
	agent.sessionId = NewSessionId()
	agent.labelMu.Lock()
	agent.autoNameAttempted = true
	agent.labelMu.Unlock()

	agent.clearAutoNameAttempt(stale)
	assert.True(t, namingAttempted(agent), "the current conversation's attempt is still in flight")

	agent.clearAutoNameAttempt(agent.sessionId)
	assert.False(t, namingAttempted(agent))
}

func setAutoNameRetryDelays(t *testing.T, delays ...time.Duration) {
	saved := autoNameRetryDelays
	autoNameRetryDelays = delays
	t.Cleanup(func() { autoNameRetryDelays = saved })
}

// failingNamingAgent answers turns, and fails the first failures naming requests.
func failingNamingAgent(t *testing.T, failures int32) (*Agent, *atomic.Int32) {
	t.Helper()
	setTestHome(t)
	var naming atomic.Int32
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		if !strings.Contains(body, namingMarker) {
			return http.StatusOK, sseText("ok")
		}
		if naming.Add(1) <= failures {
			return http.StatusInternalServerError, `{"error":{"message":"nope"}}`
		}
		return http.StatusOK, sseText("Lease takeover")
	}))
	t.Cleanup(srv.Close)

	agent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "me:test/model",
		DisableTools: true, MaxTurns: 1, Workspace: t.TempDir(), SessionId: NewSessionId(),
	})
	agent.modelMetadataLoaded = true
	t.Cleanup(func() { _ = agent.Close(t.Context()) })
	return agent, &naming
}

// A failed attempt is retried in the background rather than left for the next
// message, which may never come.
func TestSessionAutoNameRetriesWithoutAnotherTurn(t *testing.T) {
	setAutoNameRetryDelays(t, 0, 0)
	agent, naming := failingNamingAgent(t, 1)

	_, err := agent.RunTurn(t.Context(), "the session lease goes stale when a compute node dies")
	require.NoError(t, err)
	testwait.For(t, "the retried attempt to name the session", func() bool {
		return autoNameOf(agent) == "Lease takeover"
	})
	assert.EqualValues(t, 2, naming.Load())
}

// A session is worth more than one turn's attempts at a label, so a turn whose
// every attempt failed leaves the latch open for the next.
func TestSessionAutoNameRearmsAfterEveryAttemptFails(t *testing.T) {
	setAutoNameRetryDelays(t, 0, 0)
	agent, naming := failingNamingAgent(t, 3)

	_, err := agent.RunTurn(t.Context(), "the session lease goes stale when a compute node dies")
	require.NoError(t, err)
	testwait.For(t, "the failed attempts to re-arm the latch", func() bool {
		return !namingAttempted(agent)
	})
	assert.EqualValues(t, 3, naming.Load())
	require.Empty(t, autoNameOf(agent))

	_, err = agent.RunTurn(t.Context(), "still stale")
	require.NoError(t, err)
	testwait.For(t, "the next turn's attempt to name the session", func() bool {
		return autoNameOf(agent) == "Lease takeover"
	})
}

// A label the user chose while an attempt was failing ends the retries.
func TestSessionAutoNameStopsRetryingOnceRenamed(t *testing.T) {
	setAutoNameRetryDelays(t, 0, 0)
	agent, naming := failingNamingAgent(t, 1)
	agent.setSessionName("Chosen by hand")

	_, err := agent.generateNameRetrying(t.Context(), agent.sessionId, "the session lease goes stale", agent.usageRecorder(t.Context(), "naming"))
	require.Error(t, err)
	assert.EqualValues(t, 1, naming.Load())
}

// A name that arrives after /clear describes a transcript this agent no longer
// owns, so it is discarded rather than applied to the fresh conversation.
func TestSessionAutoNameDiscardedAfterClear(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "me:test/model", SessionId: NewSessionId()})
	agent.adoptLabels(&Session{Name: "Kept", AutoName: "Generated"})
	stale := agent.sessionId

	// As /clear does: a fresh id, and both labels dropped so the new
	// conversation is named after its own first request.
	agent.startFreshSession(NewSessionId())
	require.Empty(t, agent.SessionLabel())

	agent.applyAutoName(stale, "Names the old conversation")
	assert.Empty(t, autoNameOf(agent))

	agent.applyAutoName(agent.sessionId, "Names this one")
	assert.Equal(t, "Names this one", autoNameOf(agent))
}

// A naming request can outlast its conversation: approving a plan into a fresh
// one right after the first turn clears it while the name is still being asked
// for. Its label, checked against the old id, is then persisted as the id swaps.
func TestFreshSessionIsNotFiledUnderTheHeaderItReplaced(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "me:test/model", SessionId: NewSessionId()})
	require.NoError(t, agent.RenameSession("The conversation left behind"))
	left, fresh := agent.sessionId, NewSessionId()

	agent.startFreshSession(fresh)
	agent.persistLabels()

	_, _, _, err := LoadSession(fresh)
	require.Error(t, err, "nothing is filed under the new id before its first message")
	header, _, _, err := LoadSession(left)
	require.NoError(t, err)
	assert.Equal(t, "The conversation left behind", header.Name)
}

// The race detector's test: between its tries the naming request asks which
// session it names, while a clear swaps it.
func TestClearWhileNamingAsksWhichSessionItNames(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "me:test/model", SessionId: NewSessionId()})
	named := agent.sessionId
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				agent.wantsAutoName(named)
				agent.persistLabels()
			}
		}
	}()
	for range 20 {
		_, err := clearConversation(t.Context(), agent, NewSessionId(), nil)
		require.NoError(t, err)
	}
	close(stop)
	<-stopped
}

// A resumed session that already carries a generated label is not renamed
// behind the user's back.
func TestAdoptLabelsLatchesGeneration(t *testing.T) {
	setTestHome(t)
	env := newNameTestEnv(t, AgentConfig{})
	env.agent.adoptLabels(&Session{AutoName: "Already named"})

	_, err := env.agent.RunTurn(t.Context(), "the session lease goes stale when a compute node dies")
	require.NoError(t, err)
	assert.True(t, namingAttempted(env.agent), "the latch stays set, so nothing renames it later")
	assert.Equal(t, "Already named", autoNameOf(env.agent))
}

// The user's own name always wins, whichever landed first.
func TestRenameWinsOverGeneratedName(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "me:test/model", SessionId: NewSessionId()})
	agent.adoptLabels(&Session{AutoName: "Generated"})
	require.NoError(t, agent.RenameSession("Chosen by hand"))

	assert.Equal(t, "Chosen by hand", agent.SessionLabel())
	header, _, _, err := LoadSession(agent.sessionId)
	require.NoError(t, err)
	assert.Equal(t, "Chosen by hand", header.Name)
	assert.Equal(t, "Generated", header.AutoName, "the generated label is kept, just outranked")
}

func TestSanitizeAutoName(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"plain", "Session lease takeover", "Session lease takeover"},
		{"lowercase command", "piko composer selection", "piko composer selection"},
		{"camel case identifier", "useQuery cache behavior", "useQuery cache behavior"},
		{"acronym", "API response headers", "API response headers"},
		{"decorated lowercase command", "**Title: piko composer selection**", "piko composer selection"},
		{"first line only", "Session lease takeover\nand some rambling", "Session lease takeover"},
		{"leading blank lines", "\n\n  Session lease takeover  ", "Session lease takeover"},
		{"label prefix", "Title: Session lease takeover", "Session lease takeover"},
		{"label prefix any case", "NAME: Session lease takeover", "Session lease takeover"},
		{"session title prefix", "Session title: /agents composer chat", "/agents composer chat"},
		{"session name prefix", "session name: piko composer selection", "piko composer selection"},
		{"decorated session title prefix", "**Session Title: Session lease takeover**", "Session lease takeover"},
		{"quoted", `"Session lease takeover"`, "Session lease takeover"},
		{"markdown emphasis", "**Session lease takeover**", "Session lease takeover"},
		{"decorated label prefix", "**Title: Session lease takeover**", "Session lease takeover"},
		{"spaced decoration", "* Session lease takeover *", "Session lease takeover"},
		{"collapses whitespace", "Session\t lease   takeover", "Session lease takeover"},
		{"strips escapes", "Session \x1b[31mlease\x07 takeover", "Session [31mlease takeover"},
		{"empty", "", ""},
		{"whitespace only", "   \n\t ", ""},
		{
			"past sixty bytes",
			`/agents composer chat "untitled" default title for new sessions`,
			`/agents composer chat "untitled" default title for new sessions`,
		},
		{
			"over long",
			strings.Repeat("takeover ", 20),
			strings.Repeat("takeover ", 20)[:autoNameMaxLen] + "…",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeAutoName(tc.in)
			assert.Equal(t, tc.want, got)
			assert.LessOrEqual(t, len(got), autoNameMaxLen+len("…"))
		})
	}
}

func TestCheapestEffort(t *testing.T) {
	// The catalog lists levels lowest first.
	assert.Equal(t, "none", cheapestEffort([]string{"none", "minimal", "low", "medium", "high"}))
	assert.Equal(t, "minimal", cheapestEffort([]string{"minimal", "low", "medium"}))
	// An unknown model falls back to the provider default.
	assert.Empty(t, cheapestEffort(nil))
}

func TestGenerateSessionNameNeedsAConversation(t *testing.T) {
	setTestHome(t)
	env := newNameTestEnv(t, AgentConfig{})
	_, err := env.agent.GenerateSessionName(t.Context())
	require.ErrorIs(t, err, ErrNoConversationToName)

	env.agent.SetMessages([]parallelworks.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "the session lease goes stale when a compute node dies"},
	}, nil)
	name, err := env.agent.GenerateSessionName(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "Session lease takeover", name)
	// A rename is the user asking, so it lands as the user-set name.
	header, _, _, err := LoadSession(env.agent.sessionId)
	require.NoError(t, err)
	assert.Equal(t, "Session lease takeover", header.Name)
}

func TestHandleRenameGeneratesWithoutArgument(t *testing.T) {
	setTestHome(t)
	env := newNameTestEnv(t, AgentConfig{Mode: permissions.ModeReadOnly})
	out, err := handleRename(t.Context(), env.agent, "  ")
	require.NoError(t, err)
	assert.Contains(t, out, "Nothing to name yet")

	env.agent.SetMessages([]parallelworks.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "the session lease goes stale when a compute node dies"},
	}, nil)
	out, err = handleRename(t.Context(), env.agent, "")
	require.NoError(t, err)
	assert.Contains(t, out, `"Session lease takeover"`)
}

// A generated label survives a later header write, and the user's own name
// outranks it in the listing.
func TestSessionSummaryCarriesBothLabels(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", AutoName: "Session lease takeover"}))
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "why does the lease go stale"}, ""))

	summary, hidden, err := summarizeSession(id)
	require.NoError(t, err)
	assert.False(t, hidden)
	assert.Equal(t, "Session lease takeover", summary.AutoName)
	assert.Equal(t, "why does the lease go stale", summary.Preview)
	assert.Empty(t, summary.Name)

	require.NoError(t, RenameSession(id, "Chosen by hand"))
	summary, _, err = summarizeSession(id)
	require.NoError(t, err)
	assert.Equal(t, "Chosen by hand", summary.Name)
	assert.Equal(t, "Session lease takeover", summary.AutoName)
}

// A header-only session is listable once it has any label, generated included.
func TestGeneratedLabelUnhidesEmptySession(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m"}))
	_, hidden, err := summarizeSession(id)
	require.NoError(t, err)
	require.True(t, hidden)

	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", AutoName: "Session lease takeover"}))
	_, hidden, err = summarizeSession(id)
	require.NoError(t, err)
	assert.False(t, hidden)
}

// Nothing a naming request writes may land after teardown releases the transcript.
func TestCloseStopsTheNamingRequestInFlight(t *testing.T) {
	setTestHome(t)
	srv, arrived := stopOnRequest(t)
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "test", SessionId: NewSessionId(), DisableTools: true})
	agent.modelMetadataLoaded = true

	agent.nameSession(t.Context(), "why does the session lease go stale")
	<-arrived
	require.NoError(t, agent.Close(t.Context()))
	// The server holds the request until the test ends, so only a cancel lets
	// it fail, and only a wait has the failure re-arm the latch before Close returns.
	require.False(t, namingAttempted(agent), "Close returned with the naming request still running")

	agent.nameSession(t.Context(), "why does the session lease go stale")
	assert.False(t, namingAttempted(agent), "a turn after Close started a naming request")

	agent.SetMessages([]parallelworks.ChatMessage{{Role: "user", Content: "why does the session lease go stale"}}, nil)
	_, err := agent.GenerateSessionName(t.Context())
	assert.ErrorIs(t, err, errSessionClosed, "a /rename after Close started a naming request")
}
