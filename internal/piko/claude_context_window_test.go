package piko

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestClaudeTurnLearnsUnknownContextWindowOnce(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	lookups := filepath.Join(t.TempDir(), "lookups")
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	t.Setenv("PW_CLAUDE_CONTEXT_LOG", lookups)
	require.Zero(t, a.platformContextWindow())

	_, err := a.RunTurn(t.Context(), "inspect")
	require.NoError(t, err)
	require.EqualValues(t, 1_000_000, a.platformContextWindow())
	require.Contains(t, a.usage.StatusLine(), "/1.0M ctx")
	_, err = a.RunTurn(t.Context(), "inspect again")
	require.NoError(t, err)
	log, err := os.ReadFile(lookups)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(log), "\n"), "Claude Code was asked again for a window it already reported")
	require.True(t, strings.HasSuffix(strings.TrimSpace(string(log)), " sonnet"), "lookup did not ask about the selected model: %q", log)

	next := NewAgent(AgentConfig{Model: "claude-code/sonnet", ClaudeAccount: "work", Workspace: t.TempDir()})
	t.Cleanup(func() { next.Close(t.Context()) })
	require.EqualValues(t, 1_000_000, next.platformContextWindow(), "a new session did not reuse the window Claude Code reported")
}

func TestClaudeContextWindowSurvivesPlatformCatalogAndFollowsAccount(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	a.resolveClaudeContextWindow(t.Context())
	require.EqualValues(t, 1_000_000, a.platformContextWindow())

	a.SetModelCatalog([]parallelworks.ModelEntry{{ID: "o:p/native", ContextWindow: new(int64(300_000))}})
	require.EqualValues(t, 1_000_000, a.platformContextWindow(), "a platform catalog refresh dropped the Claude model's window")
	a.SetModel("o:p/native")
	require.EqualValues(t, 300_000, a.platformContextWindow())
	a.SetModel("claude-code/sonnet")
	require.EqualValues(t, 1_000_000, a.platformContextWindow())

	_, err := claudecode.CreateAccountConfig(t.Context(), "personal")
	require.NoError(t, err)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "200000")
	a.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new("personal")})
	require.Zero(t, a.platformContextWindow())
	a.resolveClaudeContextWindow(t.Context())
	require.EqualValues(t, 200_000, a.platformContextWindow())
	a.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new("work")})
	require.EqualValues(t, 1_000_000, a.platformContextWindow(), "switching back did not restore the account's reported window")
}

func TestClaudeContextLookupFailureIsNotRetriedEveryTurn(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	processes := filepath.Join(t.TempDir(), "metadata")
	t.Setenv("PW_CLAUDE_MODELS_COUNT", processes)
	a.resolveClaudeContextWindow(t.Context())
	a.resolveClaudeContextWindow(t.Context())
	require.Zero(t, a.platformContextWindow())
	data, err := os.ReadFile(processes)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(data), "fetch"))
}

func TestClaudeContextLookupRespectsClaudePolicy(t *testing.T) {
	for _, source := range []string{"organization", "local"} {
		t.Run(source, func(t *testing.T) {
			rig := newClientTestRig(t)
			installClaudeTestBinary(t)
			processes := filepath.Join(t.TempDir(), "metadata")
			t.Setenv("PW_CLAUDE_MODELS_COUNT", processes)
			t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
			a := NewAgent(AgentConfig{Client: rig.sdk, Model: "claude-code/sonnet", Workspace: rig.ws})
			suppressAutoName(a)
			t.Cleanup(func() { a.Close(t.Context()) })
			if source == "organization" {
				rig.claudeDisabled.Store(true)
			} else {
				path, err := settings.FilePath()
				require.NoError(t, err)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte(`{"disableClaudeCode":true}`), 0o600))
			}
			a.resolveClaudeContextWindow(t.Context())
			require.NoFileExists(t, processes)
			require.Zero(t, a.platformContextWindow())
		})
	}
}

func TestClaudeResultWindowIsReusedByLaterSessions(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	var event claudecode.Event
	require.NoError(t, json.Unmarshal([]byte(`{"type":"result","modelUsage":{"sonnet":{"contextWindow":200000}}}`), &event))
	usage := claudeExchangeUsage{account: a.ClaudeAccount()}
	usage.observe(a, event)
	usage.finish(t.Context(), a, a.Model(), claudecode.Config{})

	next := NewAgent(AgentConfig{Model: a.Model(), ClaudeAccount: "work", Workspace: t.TempDir()})
	t.Cleanup(func() { next.Close(t.Context()) })
	require.EqualValues(t, 200_000, next.platformContextWindow())
}

func TestClaudeSessionReportsItsContextWindowBeforeAnyTurn(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet"}, false, false)
	require.NoError(t, err)
	testwait.For(t, "the opened session to report Claude's window", func() bool { return ls.agent.platformContextWindow() == 1_000_000 })
	require.Contains(t, ls.maybeEmitState().UsageStatusLine, "/1.0M ctx")

	runner := rig.runner(t, ls.id)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "200000")
	runner.SetModel("claude-code/opus")
	testwait.For(t, "a model picked in the picker to report its window", func() bool { return ls.agent.platformContextWindow() == 200_000 })

	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "400000")
	_, err = runner.HandleSlashCommand(t.Context(), "model", "haiku")
	require.NoError(t, err)
	testwait.For(t, "a model typed with /model to report its window", func() bool { return ls.agent.platformContextWindow() == 400_000 })

	startTestTurn(ls)
	runner.SetModel("claude-code/claude-opus-5")
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "500000")
	ls.finishTurn()
	testwait.For(t, "a model held for the turn's end to report its window", func() bool { return ls.agent.platformContextWindow() == 500_000 })
}

// A teardown waits for the Claude Code process the metadata load started: its
// cancel only interrupts it, and the CLI keeps writing its config directory
// while it unwinds.
func TestTeardownWaitsForTheMetadataQuery(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	gate, lookups := t.TempDir(), filepath.Join(t.TempDir(), "lookups")
	t.Setenv("PW_CLAUDE_METADATA_GATE", gate)
	t.Setenv("PW_CLAUDE_CONTEXT_WINDOW", "1000000")
	t.Setenv("PW_CLAUDE_CONTEXT_LOG", lookups)
	_, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet"}, false, false)
	require.NoError(t, err)
	testwait.For(t, "the metadata query to start", func() bool { _, err := os.Stat(filepath.Join(gate, "started")); return err == nil })

	down := make(chan struct{})
	go func() {
		rig.server.shutdownAll("other")
		close(down)
	}()
	testwait.For(t, "the teardown to interrupt the query", func() bool {
		_, err := os.Stat(filepath.Join(gate, "interrupted"))
		return err == nil
	})
	teardownReturned := func() bool {
		select {
		case <-down:
			return true
		default:
			return false
		}
	}
	testwait.Never(t, 200*time.Millisecond, "the teardown returned while its query was still running", teardownReturned)
	require.NoError(t, os.WriteFile(filepath.Join(gate, "release"), nil, 0600))
	testwait.For(t, "the teardown to return once the query was released", teardownReturned)
	answered, err := os.ReadFile(lookups)
	require.NoError(t, err, "the query did not answer before the teardown returned")
	require.Contains(t, string(answered), "sonnet")
}

func TestClaudeContextLookupWaitEndsWithTheTurn(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	require.Zero(t, a.platformContextWindow())
	a.modelMetadataMu.Lock()
	a.claudeContextLookup = make(chan struct{})
	a.modelMetadataMu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	returned := make(chan struct{})
	go func() {
		a.resolveClaudeContextWindow(ctx)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("a canceled turn kept waiting for another window lookup")
	}
}

// skipModelMetadata marks a live session's model metadata loaded under its lock, which its background window lookup also writes.
func skipModelMetadata(a *Agent) {
	a.modelMetadataMu.Lock()
	a.modelMetadataLoaded = true
	a.modelMetadataMu.Unlock()
}
