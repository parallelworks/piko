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
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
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
	require.ErrorIs(t, steer(t.Context(), p, session.ID, []acp.ContentBlock{acp.TextBlock("steer")}), antigravity.ErrNoTurn, "a conversation with no turn running took a steer")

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
	require.NoError(t, steer(t.Context(), p, session.ID, []acp.ContentBlock{acp.TextBlock("steer")}))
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
	require.ErrorIs(t, steer(t.Context(), p, session.ID, []acp.ContentBlock{acp.TextBlock("steer")}), antigravity.ErrNoTurn, "a turn that ended took a steer")
}

func TestProcessChecksTheImagesItSends(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	p, log := fakeAgy(t, fakeagy.Script{Images: true, Rules: []fakeagy.Rule{
		{When: "go", Steps: []fakeagy.Step{{Call: "Hold"}}},
		{When: "steer", Steps: []fakeagy.Step{{Say: "steered"}}},
	}}, []bridgetool.Tool{heldTool(started, release)})
	session, err := p.New(t.Context())
	require.NoError(t, err)
	mislabelled := acp.ImageBlock("R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7", "image/png")
	damaged := acp.ImageBlock("R0lGODlhAQABAIAA", "image/gif")
	done := make(chan error, 1)
	go func() {
		_, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{mislabelled, damaged, acp.TextBlock("go")}, func(acp.SessionUpdate) {})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the turn ended before its call: %v", err)
	}
	require.NoError(t, steer(t.Context(), p, session.ID, []acp.ContentBlock{mislabelled, damaged, acp.TextBlock("steer")}))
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
	require.Equal(t, [][]string{{"image/gif"}, {"image/gif"}}, types)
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
	require.NoError(t, steer(ctx, p, session.ID, []acp.ContentBlock{acp.TextBlock("steer")}))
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

// stoppedAtCheck ends as soon as its error is first read, which finds none.
type stoppedAtCheck struct {
	context.Context
	stop func()
}

func (c stoppedAtCheck) Err() error {
	err := c.Context.Err()
	c.stop()
	return err
}

func TestProcessCancelReachesAPromptItOvertook(t *testing.T) {
	p, _ := fakeAgy(t, fakeagy.Script{Default: []fakeagy.Step{{Wait: true}}}, nil)
	session, err := p.New(t.Context())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Long enough that the first cancel goes out while the prompt is still being encoded.
	prompt := []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 2<<20))}
	_, err = p.Prompt(stoppedAtCheck{ctx, cancel}, session.ID, prompt, func(acp.SessionUpdate) {})
	require.ErrorIs(t, err, context.Canceled)
	_, err = p.New(t.Context())
	require.NoError(t, err, "agy was shut down rather than stopping the turn")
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
	require.NoError(t, steer(ctx, p, session.ID, []acp.ContentBlock{acp.TextBlock("steer")}))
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
	require.NoError(t, steer(t.Context(), p, session.ID, []acp.ContentBlock{acp.TextBlock("steer")}))
	close(release)
	r := <-done
	require.EqualError(t, r.err, "Antigravity: model unavailable")
	// The fake reports 100 input and 10 output tokens for the prompt the steer ended.
	require.Equal(t, &acp.Usage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110}, r.resp.Usage)
}

// agy passes on a failed request to the model as the reply's text and ends the turn as a finished one.
func TestProcessFailsATurnWhoseRequestToTheModelFailed(t *testing.T) {
	const failure = "RESOURCE_EXHAUSTED (code 429): You have exhausted your quota."
	p, _ := fakeAgy(t, fakeagy.Script{Rules: []fakeagy.Rule{
		{When: "go", Steps: []fakeagy.Step{{Say: "Looking."}, {Call: "Echo"}, {Say: " It says"}, {FailRequest: failure}}},
		{When: "quote", Steps: []fakeagy.Step{{Say: "\n⚠ " + failure + "\n"}}},
	}}, []bridgetool.Tool{{Name: "Echo", Description: "Echo.", Parameters: map[string]any{"properties": map[string]any{}},
		Execute: func(context.Context, bridgetool.Request) (bridgetool.Result, error) {
			return bridgetool.Result{Text: "echoed"}, nil
		}}})
	session, err := p.New(t.Context())
	require.NoError(t, err)
	run := func(prompt string) (string, error) {
		var reply strings.Builder
		_, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock(prompt)}, func(u acp.SessionUpdate) {
			if chunk := u.AgentMessageChunk; chunk != nil && chunk.Content.Text != nil {
				reply.WriteString(chunk.Content.Text.Text)
			}
		})
		return reply.String(), err
	}
	reply, err := run("go")
	require.EqualError(t, err, "Antigravity: "+failure)
	require.Equal(t, "Looking. It says", reply)
	// A model that writes the same is quoting it, which the usage agy then reports for its request shows.
	reply, err = run("quote")
	require.NoError(t, err)
	require.Equal(t, "\n⚠ "+failure+"\n", reply)
}

// agy answers the prompt a steer took over from, and only then is the request that read the steer refused.
func TestProcessFailsASteeredTurnWhoseRequestToTheModelFailed(t *testing.T) {
	const failure = "INVALID_ARGUMENT (code 400): Unable to process input image."
	started, release := make(chan struct{}), make(chan struct{})
	p, _ := fakeAgy(t, fakeagy.Script{Rules: []fakeagy.Rule{
		{When: "go", Steps: []fakeagy.Step{{Call: "Hold"}, {Say: "unsteered"}}},
		{When: "steer", Steps: []fakeagy.Step{{FailRequest: failure}}},
	}}, []bridgetool.Tool{heldTool(started, release)})
	r := steeredPrompt(t, p, func() { <-started }, func() { close(release) })
	require.EqualError(t, r.err, "Antigravity: "+failure)
	refused, ok := errors.AsType[*antigravity.RefusedError](r.err)
	require.True(t, ok, "%T", refused)
	require.Empty(t, r.reply)
	// The usage of the prompt the steer took over from, which says nothing of the refused one.
	require.Equal(t, &acp.Usage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110}, r.resp.Usage)
}

// agy never answers a steer it took while the request that failed was under way.
func TestProcessEndsASteeredTurnAgyLeavesUnanswered(t *testing.T) {
	const failure = "UNAVAILABLE (code 503): The model is overloaded."
	started, release, gate := make(chan struct{}), make(chan struct{}), filepath.Join(t.TempDir(), "gate")
	close(release)
	p, _ := fakeAgy(t, fakeagy.Script{Rules: []fakeagy.Rule{{When: "go", Steps: []fakeagy.Step{{Call: "Hold"}, {FailRequest: failure, Gate: gate}}}}}, []bridgetool.Tool{heldTool(started, release)})
	inFlight := make(chan struct{})
	r := steeredPrompt(t, p, func() { <-inFlight }, func() { require.NoError(t, os.WriteFile(gate, nil, 0o600)) }, func(u acp.SessionUpdate) {
		if u.ToolCallUpdate != nil {
			// The call's result is what the request under way reads.
			time.AfterFunc(200*time.Millisecond, func() { close(inFlight) })
		}
	})
	require.EqualError(t, r.err, "Antigravity: "+failure)
	require.Empty(t, r.reply)
	select {
	case <-p.Exited():
		t.Fatal("agy was shut down rather than told to stop")
	default:
	}
}

// steer steers p's turn, for a test of an agy that takes a steer at once or whose queueing it doesn't look at.
func steer(ctx context.Context, p *antigravity.Process, id string, prompt []acp.ContentBlock) error {
	_, err := p.Steer(ctx, id, prompt, func() {})
	return err
}

// queueingAgy holds a call for "go", then says rest; it answers "steer", which it queues until then, once gate exists, and "another" once gate-another does.
func queueingAgy(t *testing.T, after ...fakeagy.Step) (p *antigravity.Process, started, release chan struct{}, gate string) {
	t.Helper()
	started, release, gate = make(chan struct{}), make(chan struct{}), filepath.Join(t.TempDir(), "gate")
	p, _ = fakeAgy(t, fakeagy.Script{QueueSteers: true, Rules: []fakeagy.Rule{
		{When: "go", Steps: append([]fakeagy.Step{{Call: "Hold"}, {Say: "rest"}}, after...)},
		{When: "steer", Steps: []fakeagy.Step{{Gate: gate}, {Say: "steered"}}},
		{When: "another", Steps: []fakeagy.Step{{Gate: gate + "-another"}, {Say: "steered again"}}},
	}}, []bridgetool.Tool{heldTool(started, release)})
	return p, started, release, gate
}

func TestProcessSaysWhenAgyGoesOnToEachSteerItQueued(t *testing.T) {
	p, started, release, gate := queueingAgy(t)
	session, err := p.New(t.Context())
	require.NoError(t, err)
	var mu sync.Mutex
	var seen []string
	saw := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, what)
	}
	done := make(chan error, 1)
	go func() {
		_, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("go")}, func(u acp.SessionUpdate) {
			if chunk := u.AgentMessageChunk; chunk != nil && chunk.Content.Text != nil {
				saw(chunk.Content.Text.Text)
			}
		})
		done <- err
	}()
	<-started
	for _, s := range []struct{ prompt, gate string }{{"steer", gate}, {"another", gate + "-another"}} {
		queued, err := p.Steer(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock(s.prompt)}, func() {
			saw("on to " + s.prompt)
			assert.NoError(t, os.WriteFile(s.gate, nil, 0o600))
		})
		require.NoError(t, err)
		require.True(t, queued)
	}
	saw("queued")
	close(release)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("agy went on to the steer unnoticed")
	}
	require.Equal(t, []string{"queued", "rest", "on to steer", "steered", "on to another", "steered again"}, seen)
}

func TestProcessNeverGoesOnToAQueuedSteerOfATurnThatEndedFirst(t *testing.T) {
	for name, end := range map[string]func(p *antigravity.Process, cancel context.CancelFunc){
		"stopped":    func(_ *antigravity.Process, cancel context.CancelFunc) { cancel() },
		"agy exited": func(p *antigravity.Process, _ context.CancelFunc) { p.Shutdown() },
	} {
		t.Run(name, func(t *testing.T) {
			p, started, release, _ := queueingAgy(t, fakeagy.Step{Wait: true})
			session, err := p.New(t.Context())
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := p.Prompt(ctx, session.ID, []acp.ContentBlock{acp.TextBlock("go")}, func(acp.SessionUpdate) {})
				done <- err
			}()
			<-started
			var moved atomic.Bool
			queued, err := p.Steer(ctx, session.ID, []acp.ContentBlock{acp.TextBlock("steer")}, func() { moved.Store(true) })
			require.NoError(t, err)
			require.True(t, queued)
			close(release)
			end(p, cancel)
			select {
			case err := <-done:
				require.Error(t, err)
			case <-time.After(15 * time.Second):
				t.Fatal("the turn never ended")
			}
			require.False(t, moved.Load(), "agy went on to a steer of a turn that had ended")
		})
	}
}

// An agy that queues a steer runs it as a turn of its own after one that failed, whose failure is no part of the reply.
func TestProcessDropsAFailureAQueuedSteerCameAfter(t *testing.T) {
	started, release, gate := make(chan struct{}), make(chan struct{}), filepath.Join(t.TempDir(), "gate")
	p, _ := fakeAgy(t, fakeagy.Script{QueueSteers: true, Rules: []fakeagy.Rule{
		{When: "go", Steps: []fakeagy.Step{{Call: "Hold"}, {FailRequest: "UNAVAILABLE (code 503): The model is overloaded."}}},
		{When: "steer", Steps: []fakeagy.Step{{Gate: gate}, {Say: "steered"}}},
	}}, []bridgetool.Tool{heldTool(started, release)})
	go func() {
		<-started
		time.AfterFunc(200*time.Millisecond, func() { close(release) })
	}()
	r := steeredPrompt(t, p, func() { <-started }, func() { require.NoError(t, os.WriteFile(gate, nil, 0o600)) })
	require.NoError(t, r.err)
	require.Equal(t, "steered", r.reply)
}

type steeredResult struct {
	resp  acp.PromptResponse
	reply string
	err   error
}

// steeredPrompt runs the prompt "go" and steers it with "steer" once ready returns, then runs after.
func steeredPrompt(t *testing.T, p *antigravity.Process, ready, after func(), watch ...func(acp.SessionUpdate)) steeredResult {
	t.Helper()
	session, err := p.New(t.Context())
	require.NoError(t, err)
	done := make(chan steeredResult, 1)
	go func() {
		var reply strings.Builder
		resp, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("go")}, func(u acp.SessionUpdate) {
			if chunk := u.AgentMessageChunk; chunk != nil && chunk.Content.Text != nil {
				reply.WriteString(chunk.Content.Text.Text)
			}
			for _, w := range watch {
				w(u)
			}
		})
		done <- steeredResult{resp, reply.String(), err}
	}()
	ready()
	require.NoError(t, steer(t.Context(), p, session.ID, []acp.ContentBlock{acp.TextBlock("steer")}))
	after()
	return <-done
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

func TestProcessStopsATurnWhoseAgyStoppedReading(t *testing.T) {
	t.Parallel()
	// Longer than the longest message the fake reads, so the end of the prompt waits for a read that never comes.
	p, log := fakeAgy(t, fakeagy.Script{Linger: true}, nil)
	session, err := p.New(t.Context())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.Prompt(ctx, session.ID, []acp.ContentBlock{acp.TextBlock(strings.Repeat("x", 11<<20))}, func(acp.SessionUpdate) {})
		done <- err
	}()
	testwait.Within(t, 20*time.Second, "agy to stop reading", func() bool {
		entries, err := fakeagy.ReadLog(log)
		require.NoError(t, err)
		return slices.ContainsFunc(entries, func(e fakeagy.Entry) bool { return e.Method == "linger" })
	})
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(30 * time.Second):
		t.Fatal("the stopped turn waited for an agy that no longer reads")
	}
	<-p.Exited()
}

// fakeAgyConfig runs the fake agy on script for a call that starts an agy of its own.
func fakeAgyConfig(t *testing.T, script fakeagy.Script) antigravity.Config {
	t.Helper()
	executable, err := os.Executable()
	require.NoError(t, err)
	data, err := json.Marshal(script)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "script.json")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return antigravity.Config{Binary: executable, Env: append(os.Environ(), fakeAgyEnv+"=1", fakeagy.ScriptEnv+"="+path)}
}

func TestStartGivesAgysOwnError(t *testing.T) {
	_, _, err := antigravity.Discover(t.Context(), t.TempDir(), fakeAgyConfig(t, fakeagy.Script{StartFail: "the settings file is broken"}))
	require.EqualError(t, err, "Antigravity: the settings file is broken")
	require.NotErrorIs(t, err, antigravity.ErrExited)
}

// A write to an agy that is gone can fail before its connection closes, which must not pass for agy's own answer.
func TestProcessReportsAnAgyThatClosedItsInput(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "agy")
	require.NoError(t, os.WriteFile(binary, []byte(`#!/bin/sh
read -r line
exec <&-
echo 'agy broke' >&2
echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{"fork":{},"resume":{},"close":{}}}}}'
sleep 1
exit 2
`), 0o700))
	home := antigravity.Home(t.TempDir())
	require.NoError(t, os.MkdirAll(home.Workspace(), 0o700))
	p, err := antigravity.Start(t.Context(), antigravity.Config{Binary: binary, Home: home})
	require.NoError(t, err)
	t.Cleanup(p.Shutdown)
	_, err = p.New(t.Context())
	require.ErrorIs(t, err, antigravity.ErrExited)
	require.ErrorContains(t, err, "agy broke")
}

func TestCompleteReportsTheUsageOfAReplyCutShort(t *testing.T) {
	cfg := fakeAgyConfig(t, fakeagy.Script{Default: []fakeagy.Step{{Say: "half a summ"}, {Stop: acp.StopReasonMaxTokens}}})
	reply, err := antigravity.Complete(t.Context(), t.TempDir(), cfg, "", "", "", "hi", nil)
	require.ErrorContains(t, err, "max_tokens")
	require.Equal(t, antigravity.Completion{Usage: &acp.Usage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110}}, reply)
}

func TestCompleteFailsWithItsRequestToTheModel(t *testing.T) {
	cfg := fakeAgyConfig(t, fakeagy.Script{Default: []fakeagy.Step{{FailRequest: "UNAVAILABLE (code 503): The model is overloaded."}}})
	reply, err := antigravity.Complete(t.Context(), t.TempDir(), cfg, "", "", "", "hi", nil)
	require.EqualError(t, err, "Antigravity: UNAVAILABLE (code 503): The model is overloaded.")
	require.Empty(t, reply.Text)
}

func TestCompleteNamesAModelAgyDoesntOffer(t *testing.T) {
	cfg := fakeAgyConfig(t, fakeagy.Script{})
	_, err := antigravity.Complete(t.Context(), t.TempDir(), cfg, "haiku", "", "", "hi", nil)
	require.EqualError(t, err, "Antigravity doesn't offer the model haiku")
	reply, err := antigravity.Complete(t.Context(), t.TempDir(), cfg, "fake-flash", "", "", "hi", nil)
	require.NoError(t, err)
	require.Equal(t, "ok", reply.Text)
}

func TestProcessKeepsAPromptFromOpeningAsAgysCommand(t *testing.T) {
	p, log := fakeAgy(t, fakeagy.Script{Default: []fakeagy.Step{{Say: "ok"}}}, nil)
	session, err := p.New(t.Context())
	require.NoError(t, err)
	image := acp.ImageBlock("R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7", "image/gif")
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
