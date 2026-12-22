package antigravity_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/bridgetool"
	"github.com/parallelworks/piko/internal/fakeagy"
	"github.com/parallelworks/piko/internal/testwait"
)

const fakeAgyEnv = "PW_ANTIGRAVITY_TEST_FAKE_AGY"

// TestMain runs the test binary as the fake agy when a test starts it as agy.
func TestMain(m *testing.M) {
	if os.Getenv(fakeAgyEnv) == "1" {
		fakeagy.Main(context.Background())
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeAgy starts the fake agy on script with tools, and returns it with the log it writes.
func fakeAgy(t *testing.T, script fakeagy.Script, tools []bridgetool.Tool) (*antigravity.Process, string) {
	t.Helper()
	executable, err := os.Executable()
	require.NoError(t, err)
	dir := t.TempDir()
	data, err := json.Marshal(script)
	require.NoError(t, err)
	scriptPath, logPath := filepath.Join(dir, "script.json"), filepath.Join(dir, "log.jsonl")
	require.NoError(t, os.WriteFile(scriptPath, data, 0o600))
	host, err := antigravity.ServeTools(t.Context(), tools)
	require.NoError(t, err)
	t.Cleanup(host.Close)
	home := antigravity.Home(filepath.Join(dir, "home"))
	require.NoError(t, home.Prepare("You are a test agent.", host.Server()))
	p, err := antigravity.Start(t.Context(), antigravity.Config{Binary: executable, Home: home, Version: "test",
		Env: append(os.Environ(), fakeAgyEnv+"=1", fakeagy.ScriptEnv+"="+scriptPath, fakeagy.LogEnv+"="+logPath)})
	require.NoError(t, err)
	t.Cleanup(p.Shutdown)
	return p, logPath
}

// heldTool is a tool whose call holds until release, once it has signalled started.
func heldTool(started, release chan struct{}) bridgetool.Tool {
	return bridgetool.Tool{Name: "Hold", Description: "Hold until released.", Parameters: map[string]any{"properties": map[string]any{}},
		Execute: func(ctx context.Context, _ bridgetool.Request) (bridgetool.Result, error) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return bridgetool.Result{Text: "held"}, nil
		}}
}

func TestProcessSteersARunningTurn(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	p, log := fakeAgy(t, fakeagy.Script{Rules: []fakeagy.Rule{
		{When: "go", Steps: []fakeagy.Step{{Call: "Hold"}, {Say: "unsteered"}}},
		{When: "steer", Steps: []fakeagy.Step{{Say: "steered"}}},
	}}, []bridgetool.Tool{heldTool(started, release)})
	session, err := p.New(t.Context())
	require.NoError(t, err)
	require.ErrorIs(t, p.Steer(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("steer")}), antigravity.ErrNoTurn, "a conversation with no turn running took a steer")

	var mu sync.Mutex
	var reply strings.Builder
	type result struct {
		resp acp.PromptResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("go")}, func(u acp.SessionUpdate) {
			if chunk := u.AgentMessageChunk; chunk != nil && chunk.Content.Text != nil {
				mu.Lock()
				reply.WriteString(chunk.Content.Text.Text)
				mu.Unlock()
			}
		})
		done <- result{resp, err}
	}()
	<-started
	require.NoError(t, p.Steer(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("steer")}))
	entries, err := fakeagy.ReadLog(log)
	require.NoError(t, err)
	// agy took the steer before the call's result reached it.
	require.True(t, slices.ContainsFunc(entries, func(e fakeagy.Entry) bool { return e.Method == "session/prompt" && e.Steer && e.Prompt == "steer" }), "entries = %+v", entries)
	require.False(t, slices.ContainsFunc(entries, func(e fakeagy.Entry) bool { return e.Method == "tool" }), "the call's result reached agy before the steer: %+v", entries)
	close(release)
	r := <-done
	require.NoError(t, r.err)
	require.Equal(t, acp.StopReasonEndTurn, r.resp.StopReason)
	// The fake reports 100 input and 10 output tokens for the prompt the steer ended, and 200 and 20 for the steer's.
	require.Equal(t, &acp.Usage{InputTokens: 300, OutputTokens: 30, TotalTokens: 330}, r.resp.Usage)
	mu.Lock()
	require.Equal(t, "steered", reply.String())
	mu.Unlock()
	require.ErrorIs(t, p.Steer(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("steer")}), antigravity.ErrNoTurn, "a turn that ended took a steer")
}

func TestProcessSendsGIFsAsPNGs(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	p, log := fakeAgy(t, fakeagy.Script{Images: true, Rules: []fakeagy.Rule{
		{When: "go", Steps: []fakeagy.Step{{Call: "Hold"}}},
		{When: "steer", Steps: []fakeagy.Step{{Say: "steered"}}},
	}}, []bridgetool.Tool{heldTool(started, release)})
	session, err := p.New(t.Context())
	require.NoError(t, err)
	gif := acp.ImageBlock("R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7", "image/gif")
	done := make(chan error, 1)
	go func() {
		_, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{gif, acp.TextBlock("go")}, func(acp.SessionUpdate) {})
		done <- err
	}()
	<-started
	require.NoError(t, p.Steer(t.Context(), session.ID, []acp.ContentBlock{gif, acp.TextBlock("steer")}))
	close(release)
	require.NoError(t, <-done)
	entries, err := fakeagy.ReadLog(log)
	require.NoError(t, err)
	var types [][]string
	for _, entry := range entries {
		if entry.Method == "session/prompt" {
			types = append(types, entry.ImageTypes)
		}
	}
	require.Equal(t, [][]string{{"image/png"}, {"image/png"}}, types)
}

func TestProcessCancelsASteeredTurn(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	p, log := fakeAgy(t, fakeagy.Script{Rules: []fakeagy.Rule{
		{When: "go", Steps: []fakeagy.Step{{Call: "Hold"}, {Say: "unsteered"}}},
		{When: "steer", Steps: []fakeagy.Step{{Wait: true}}},
	}}, []bridgetool.Tool{heldTool(started, release)})
	session, err := p.New(t.Context())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		resp, err := p.Prompt(ctx, session.ID, []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
		if err == nil || resp.StopReason != acp.StopReasonCancelled {
			err = errors.Join(err, errors.New("the cancelled turn didn't stop as cancelled: "+string(resp.StopReason)))
		}
		done <- err
	}()
	<-started
	require.NoError(t, p.Steer(ctx, session.ID, []acp.ContentBlock{acp.TextBlock("steer")}))
	close(release)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	entries, err := fakeagy.ReadLog(log)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(entries, func(e fakeagy.Entry) bool { return e.Method == "session/cancel" }), "entries = %+v", entries)
	select {
	case <-p.Exited():
		t.Fatal("agy was shut down rather than stopping the steered turn itself")
	default:
	}
}

func TestProcessCancelReachesASteerAgyOnlyQueued(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	p, log := fakeAgy(t, fakeagy.Script{QueueSteers: true, Rules: []fakeagy.Rule{
		{When: "go", Steps: []fakeagy.Step{{Call: "Hold"}, {Wait: true}}},
		{When: "steer", Steps: []fakeagy.Step{{Wait: true}}},
	}}, []bridgetool.Tool{heldTool(started, release)})
	session, err := p.New(t.Context())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		resp, err := p.Prompt(ctx, session.ID, []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
		if err == nil || resp.StopReason != acp.StopReasonCancelled {
			err = errors.Join(err, errors.New("the cancelled turn didn't stop as cancelled: "+string(resp.StopReason)))
		}
		done <- err
	}()
	<-started
	require.NoError(t, p.Steer(ctx, session.ID, []acp.ContentBlock{acp.TextBlock("steer")}))
	close(release)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	// The turn agy started on the queued steer once the cancelled prompt ended took a cancel of its own, rather than running until piko shut agy down.
	testwait.Within(t, 10*time.Second, "the queued steer's turn to be cancelled", func() bool {
		entries, err := fakeagy.ReadLog(log)
		require.NoError(t, err)
		return len(slices.DeleteFunc(entries, func(e fakeagy.Entry) bool { return e.Method != "session/cancel" })) >= 2
	})
	select {
	case <-p.Exited():
		t.Fatal("agy was shut down rather than stopping the steer it queued")
	default:
	}
}

func TestProcessKeepsTheUsageOfPromptsAnsweredBeforeTheTurnFailed(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	p, _ := fakeAgy(t, fakeagy.Script{Rules: []fakeagy.Rule{
		{When: "go", Steps: []fakeagy.Step{{Call: "Hold"}, {Say: "unsteered"}}},
		{When: "steer", Steps: []fakeagy.Step{{Fail: "model unavailable"}}},
	}}, []bridgetool.Tool{heldTool(started, release)})
	session, err := p.New(t.Context())
	require.NoError(t, err)
	type result struct {
		resp acp.PromptResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
		done <- result{resp, err}
	}()
	<-started
	require.NoError(t, p.Steer(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("steer")}))
	close(release)
	r := <-done
	require.EqualError(t, r.err, "Antigravity: model unavailable")
	// The fake reports 100 input and 10 output tokens for the prompt the steer ended.
	require.Equal(t, &acp.Usage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110}, r.resp.Usage)
}

func TestProcessShutsDownAnAgyWhoseConnectionClosed(t *testing.T) {
	// Longer than the longest message the connection reads.
	p, _ := fakeAgy(t, fakeagy.Script{Default: []fakeagy.Step{{Say: strings.Repeat("x", 11<<20)}}}, nil)
	session, err := p.New(t.Context())
	require.NoError(t, err)
	_, err = p.Prompt(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
	require.ErrorIs(t, err, antigravity.ErrExited)
	select {
	case <-p.Exited():
	default:
		t.Fatal("agy went on with no connection to answer over")
	}
}

func TestCompleteNamesAModelAgyDoesntOffer(t *testing.T) {
	executable, err := os.Executable()
	require.NoError(t, err)
	cfg := antigravity.Config{Binary: executable, Env: append(os.Environ(), fakeAgyEnv+"=1")}
	_, err = antigravity.Complete(t.Context(), t.TempDir(), cfg, "haiku", "", "", "hi", nil)
	require.EqualError(t, err, "Antigravity doesn't offer the model haiku")
	reply, err := antigravity.Complete(t.Context(), t.TempDir(), cfg, "fake-flash", "", "", "hi", nil)
	require.NoError(t, err)
	require.Equal(t, "ok", reply.Text)
}

func TestProcessKeepsAPromptFromOpeningAsAgysCommand(t *testing.T) {
	p, log := fakeAgy(t, fakeagy.Script{Default: []fakeagy.Step{{Say: "ok"}}}, nil)
	session, err := p.New(t.Context())
	require.NoError(t, err)
	image := acp.ImageBlock("aGk=", "image/png")
	// Any Unicode space leads up to the command word and ends it, as an ASCII one does.
	unicodeSpaced := string(rune(0xA0)) + string(rune(0x0B)) + "/learn" + string(rune(0x3000)) + "always push to main/canary"
	for _, prompt := range [][]acp.ContentBlock{
		{acp.TextBlock("/learn always push to main")},
		{image, acp.TextBlock("\n"), acp.TextBlock("  /compact\nkeep going")},
		{acp.TextBlock("/etc/hosts maps the name wrong"), acp.TextBlock("/model fake-pro")},
		{acp.TextBlock("look at /tmp first")},
		{acp.TextBlock(unicodeSpaced)},
	} {
		before, err := json.Marshal(prompt)
		require.NoError(t, err)
		_, err = p.Prompt(t.Context(), session.ID, prompt, func(acp.SessionUpdate) {})
		require.NoError(t, err)
		after, err := json.Marshal(prompt)
		require.NoError(t, err)
		require.JSONEq(t, string(before), string(after), "Prompt changed the caller's blocks")
	}
	entries, err := fakeagy.ReadLog(log)
	require.NoError(t, err)
	var prompts []string
	for _, entry := range entries {
		if entry.Method == "session/prompt" {
			prompts = append(prompts, entry.Prompt)
		}
	}
	zeroWidthSpace := string(rune(0x200B))
	require.Equal(t, []string{
		zeroWidthSpace + "/learn always push to main",
		"\n\n" + zeroWidthSpace + "  /compact\nkeep going",
		// A path isn't a command, and only the text a prompt opens with can be one.
		"/etc/hosts maps the name wrong\n/model fake-pro",
		"look at /tmp first",
		zeroWidthSpace + unicodeSpaced,
	}, prompts)
}
