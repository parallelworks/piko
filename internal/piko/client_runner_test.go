package piko

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/host/hosttest"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/mcpclient"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// clientTestRig hosts a real appServer over httptest plus a fake model
// backend, and dials it the way a runner would dial the daemon socket.
type clientTestRig struct {
	server              *appServer
	httpServer          *httptest.Server
	claudeDisabled      *atomic.Bool
	antigravityDisabled *atomic.Bool
	dial                DaemonDialer
	sdk                 *parallelworks.Client
	ws                  string
	home                string
	modelURL            string
}

func newClientTestRig(t *testing.T) *clientTestRig {
	t.Helper()
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(modelSrv.Close)
	return newClientTestRigWithModel(t, modelSrv.URL)
}

// newClientTestRigWithModel is newClientTestRig against a caller-supplied model
// backend, for tests that need scripted replies rather than one fixed answer.
func newClientTestRigWithModel(t *testing.T, modelURL string, opts ...parallelworks.ClientOption) *clientTestRig {
	t.Helper()
	home := setTestHome(t)
	disabled := &atomic.Bool{}
	antigravityDisabled := &atomic.Bool{}
	opts = append(opts, parallelworks.WithMiddleware(func(req *http.Request, next parallelworks.RoundTripFunc) (*http.Response, error) {
		if req.URL.Path != "/api/code/settings" {
			return next(req)
		}
		body := fmt.Sprintf(`{"settings":{"disableClaudeCode":%t,"disableAntigravity":%t}}`, disabled.Load(), antigravityDisabled.Load())
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	s := newAppServer(t.Context(), parallelworks.NewClient(modelURL, opts...), "test")
	srv := httptest.NewTestServer(t, s.handler())
	t.Cleanup(func() { s.shutdownAll("other") })
	dial := srv.Client().Transport.(*http.Transport).DialContext
	return &clientTestRig{
		server:              s,
		httpServer:          srv,
		claudeDisabled:      disabled,
		antigravityDisabled: antigravityDisabled,
		dial: func(ctx context.Context) (net.Conn, error) {
			return dial(ctx, "tcp", "daemon")
		},
		sdk:      parallelworks.NewClient(modelURL, opts...),
		ws:       t.TempDir(),
		home:     home,
		modelURL: modelURL,
	}
}

// newSession creates a daemon-hosted session ready to run turns against the
// fake model (metadata resolution skipped, as the agent tests do).
func (rig *clientTestRig) newSession(t *testing.T) string {
	t.Helper()
	detail, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{
		Workspace: rig.ws, Model: "o:p/m",
	})
	if err != nil {
		t.Fatal(err)
	}
	skipModelMetadata(rig.server.get(detail.Id).agent)
	return detail.Id
}

func (rig *clientTestRig) runner(t *testing.T, id string) *ClientRunner {
	t.Helper()
	runner, _, err := NewClientRunner(t.Context(), rig.dial, rig.sdk, id, rig.ws, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)
	return runner
}

// drainTurn collects a turn channel until it closes, returning the done event.
func drainTurn(t *testing.T, ch <-chan any) (chunks []string, done *serverapi.StreamEvent) {
	t.Helper()
	deadline := time.After(15 * time.Second)
	for {
		select {
		case evt, ok := <-ch:
			if !ok {
				return chunks, done
			}
			ev, isWire := evt.(wireEvent)
			if !isWire {
				continue
			}
			switch ev.ev.Type {
			case "chunk":
				chunks = append(chunks, ev.ev.Content)
			case "done":
				e := ev.ev
				done = &e
			case "error":
				t.Fatalf("turn errored: %s", ev.ev.Content)
			}
		case <-deadline:
			t.Fatal("turn never finished")
		}
	}
}

func awaitUI[T any](t *testing.T, runner *ClientRunner) T {
	t.Helper()
	deadline := time.After(15 * time.Second)
	for {
		select {
		case msg := <-runner.UIEvents():
			if typed, ok := msg.(T); ok {
				return typed
			}
		case <-deadline:
			var zero T
			t.Fatalf("no %T arrived on the UI feed", zero)
		}
	}
}

// The runner streams its own turn end to end: chunks arrive live and the done
// event carries the turn summary the status line and one-shot mode need.
func TestClientRunnerStreamsOwnTurn(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)

	chunks, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "hello", nil))
	if strings.Join(chunks, "") != "answer" {
		t.Fatalf("streamed chunks = %q, want %q", strings.Join(chunks, ""), "answer")
	}
	if done == nil || done.Content != "answer" || done.Turn == nil {
		t.Fatalf("done event = %+v, want content and a turn summary", done)
	}
	if done.Turn.Model != "o:p/m" {
		t.Errorf("turn model = %q", done.Turn.Model)
	}
	// The turn boundary pushed a state snapshot; the cached status line serves
	// the per-frame getters without a request.
	testwait.Within(t, 5*time.Second, "runner.Model() != \"\"", func() bool { return runner.Model() != "" })
	if runner.Model() != "o:p/m" {
		t.Errorf("cached model = %q", runner.Model())
	}
}

// A window open on a session archived from elsewhere is told, and a message it
// sends after restoring runs in the session again.
func TestClientRunnerHearsItsSessionArchivedAndRestoresIt(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)

	if err := newDaemonConn(rig.dial).archiveSession(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if got := awaitUI[tui.SessionArchivedMsg](t, runner); got.Session != id || got.Remote || got.At.IsZero() {
		t.Fatalf("archived = %+v, want a local archive of %s", got, id)
	}
	if err := runner.RestoreSession(); err != nil {
		t.Fatal(err)
	}
	// Hosted again, so the routes a `!` or shift+tab calls answer, not just a message.
	if rig.server.get(id) == nil {
		t.Fatal("the restored session is not hosted")
	}
	if got := awaitUI[tui.SessionRestoredMsg](t, runner); got.Session != id {
		t.Fatalf("restored = %+v, want %s", got, id)
	}
	if chunks, _ := drainTurn(t, runner.RunTurnStreaming(t.Context(), "hello", nil)); strings.Join(chunks, "") != "answer" {
		t.Fatalf("the restored session streamed %q, want %q", strings.Join(chunks, ""), "answer")
	}

	if err := newDaemonConn(rig.dial).archiveSession(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	awaitUI[tui.SessionArchivedMsg](t, runner)
	if err := newDaemonConn(rig.dial).unarchiveSession(t.Context(), id); err != nil {
		t.Fatalf("restore elsewhere: %v", err)
	}
	if got := awaitUI[tui.SessionRestoredMsg](t, runner); got.Session != id {
		t.Fatalf("restored elsewhere = %+v, want %s", got, id)
	}
}

// A message POST the archive raced binds after the turn was released, so its channel must close rather than wait forever.
func TestPumpClosesATurnBoundWhileArchived(t *testing.T) {
	p := &eventPump{runner: &ClientRunner{ui: make(chan any, 8)}, turns: map[string]*boundTurn{}, approvals: map[string]*clientApproval{}}
	p.beginSubmit()
	p.dispatch(serverapi.StreamEvent{Type: serverapi.EventArchived, Archive: &serverapi.ArchiveChange{At: time.Now()}})
	ch := make(chan any, 1)
	p.bindTurn("turn-1", "", ch)
	if _, open := <-ch; open {
		t.Fatal("a turn bound while archived stayed open")
	}

	p.dispatch(serverapi.StreamEvent{Type: serverapi.EventRestored, Archive: &serverapi.ArchiveChange{At: time.Now()}})
	p.beginSubmit()
	p.bindTurn("turn-2", "", make(chan any, 1))
	if p.turns["turn-2"] == nil {
		t.Fatal("a turn bound after the restore was not routed")
	}
}

// The archive closes the feed before the turn it stops can send its end, so
// the window's turn must still end rather than stream forever.
func TestArchiveMidTurnEndsTheWindowsTurn(t *testing.T) {
	release := make(chan struct{})
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Only the turn's reply hangs; the model list read before it would wait out its timeout.
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(modelSrv.Close)
	rig := newClientTestRigWithModel(t, modelSrv.URL)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	// Ahead of the daemon's shutdown, which would wait out a model call still parked here.
	t.Cleanup(func() { close(release) })

	turn := runner.RunTurnStreaming(t.Context(), "hello", nil)
	deadline := time.After(15 * time.Second)
	for streaming := false; !streaming; {
		select {
		case evt, ok := <-turn:
			if !ok {
				t.Fatal("the turn ended before the archive")
			}
			ev, _ := evt.(wireEvent)
			streaming = ev.ev.Type == "chunk"
		case <-deadline:
			t.Fatal("the turn never streamed")
		}
	}
	if err := newDaemonConn(rig.dial).archiveSession(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	for open := true; open; {
		select {
		case _, open = <-turn:
		case <-deadline:
			t.Fatal("the archived turn never ended in the window")
		}
	}
	awaitUI[tui.SessionArchivedMsg](t, runner)
}

// The daemon owns tool naming, so attaching installs the headers it serves;
// without them the transcript falls back to wire names and key: "value" args.
func TestAttachInstallsDaemonToolHeaders(t *testing.T) {
	tui.SetToolHeaders(nil)
	t.Cleanup(func() { tui.SetToolHeaders(nil) })

	rig := newClientTestRig(t)
	rig.runner(t, rig.newSession(t))

	want := serverapi.ToolHeader{Label: "Update", Arg: "path"}
	if got := tui.ToolHeaderFor("EditFile"); got != want {
		t.Errorf("EditFile header = %+v, want %+v", got, want)
	}
}

// A turn another client starts streams live into every attached runner: the
// watcher gets a TurnStartedMsg whose channel carries the same event flow its
// own turns would.
func TestClientRunnerAdoptsForeignTurn(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	watcher := rig.runner(t, id)

	// Another client: a bare connection posting a message.
	if _, err := newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "hi"}); err != nil {
		t.Fatal(err)
	}

	started := awaitUI[tui.TurnStartedMsg](t, watcher)
	if started.Session != tui.RootSessionID || started.Events == nil {
		t.Fatalf("unexpected TurnStartedMsg: %+v", started)
	}
	chunks, done := drainTurn(t, started.Events)
	if strings.Join(chunks, "") != "answer" || done == nil {
		t.Fatalf("foreign turn stream = %q done=%v", strings.Join(chunks, ""), done)
	}
}

// A result queued mid-turn waits the turn out, then reaches every window as one continuation.
func TestBackgroundResultWakesEveryWindowAfterTheTurn(t *testing.T) {
	inFlight := make(chan struct{})
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	var requests atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The session's background model-catalog and context-window loads must not count as the turn's request.
		if r.URL.Path == "/api/openai/v1/models" {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/chat/completions") && requests.Add(1) == 1 {
			close(inFlight)
			select {
			case <-held:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(modelSrv.Close)
	t.Cleanup(release)
	rig := newClientTestRigWithModel(t, modelSrv.URL)
	id := rig.newSession(t)
	windows := []*ClientRunner{rig.runner(t, id), rig.runner(t, id)}

	if _, err := newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-inFlight:
	case <-time.After(15 * time.Second):
		t.Fatal("the turn never reached the model")
	}
	ls := rig.server.get(id)
	ls.agent.queueSubagentOutcome(subagentOutcome{id: "task-1", description: "build", content: "done"}, ls.agent.currentSubagentEpoch())
	testwait.Within(t, 15*time.Second, "the wake to find the turn running and re-arm", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return ls.wakeGen >= 2
	})
	release()

	for i, window := range windows {
		hello := awaitUI[tui.TurnStartedMsg](t, window)
		if chunks, done := drainTurn(t, hello.Events); strings.Join(chunks, "") != "answer" || done == nil {
			t.Fatalf("window %d: the running turn streamed %q, done=%v", i, strings.Join(chunks, ""), done)
		}
		wake := awaitUI[tui.TurnStartedMsg](t, window)
		select {
		case evt := <-wake.Events:
			if ev, ok := evt.(tui.AgentEvent); !ok || ev.GetType() != "subagent_delivered" || ev.GetID() != "task-1" || !strings.HasPrefix(ev.GetNotice(), "[Background subagent task-1 (build) completed") {
				t.Fatalf("window %d: the continuation opened with %#v, want task-1's delivery", i, evt)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("window %d: the continuation never streamed", i)
		}
		if _, done := drainTurn(t, wake.Events); done == nil {
			t.Fatalf("window %d: the continuation never finished", i)
		}
	}
	if ls.agent.PendingSubagentWork() {
		t.Error("the result is still pending after the continuation")
	}
}

// Approval envelopes come back as the modal messages the TUI already renders,
// and the reply channel posts the answer over REST; first answer wins.
func TestClientRunnerConfirmRoundTrip(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	ls := rig.server.get(id)

	type result struct {
		answer serverapi.ApprovalAnswer
		ok     bool
	}
	got := make(chan result, 1)
	go func() {
		answer, ok := ls.requestApproval(t.Context(), serverapi.ApprovalRequest{
			Kind: serverapi.ApprovalKindConfirm, Command: "rm -rf build", Reason: "dangerous", CallId: "c1",
		}, nil)
		got <- result{answer, ok}
	}()

	confirm := awaitUI[tui.ConfirmRequestMsg](t, runner)
	if confirm.Command != "rm -rf build" || confirm.Done == nil || confirm.CallID != "c1" {
		t.Fatalf("unexpected confirm: %+v", confirm)
	}
	confirm.Result <- tui.ConfirmResult{Allowed: true}

	select {
	case r := <-got:
		if !r.ok || !r.answer.Allowed {
			t.Fatalf("approval resolved %+v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("approval never resolved")
	}
	// The resolution event must close Done so a prompt answered elsewhere is
	// dismissed locally.
	select {
	case <-confirm.Done:
	case <-time.After(10 * time.Second):
		t.Fatal("Done never closed after resolution")
	}
}

// Plan approvals round-trip as the modal message the TUI renders, carrying the
// channel its pane watches. TestPlanApprovalAppliesModeDaemonSide is the one
// that goes through the daemon's callback instead.
func TestClientRunnerPlanApprovalRoundTrip(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	ls := rig.server.get(id)

	type result struct {
		answer serverapi.ApprovalAnswer
		ok     bool
	}
	got := make(chan result, 1)
	go func() {
		answer, ok := ls.requestApproval(t.Context(), serverapi.ApprovalRequest{
			Kind: serverapi.ApprovalKindPlan, Plan: "the plan", PlanPath: "/tmp/plan.md",
		}, nil)
		got <- result{answer, ok}
	}()

	plan := awaitUI[tui.PlanRequestMsg](t, runner)
	if plan.Plan != "the plan" || plan.Path != "/tmp/plan.md" || plan.Done == nil {
		t.Fatalf("unexpected plan request: %+v", plan)
	}
	plan.Response <- tui.PlanDecision{Approved: true, Mode: "accept-edits", Feedback: "ship it"}

	select {
	case r := <-got:
		if !r.ok || !r.answer.Allowed || r.answer.Mode != "accept-edits" || r.answer.Feedback != "ship it" {
			t.Fatalf("plan answer = %+v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("plan approval never resolved")
	}
}

// A question round-trips the same way, carrying the resolution channel its
// prompt watches.
func TestClientRunnerAskRoundTrip(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	ls := rig.server.get(id)

	questions := []serverapi.AskQuestion{
		{Question: "which auth method?", Options: []serverapi.AskOption{{Label: "OAuth", Description: "sign in through the provider"}, {Label: "API key"}}},
		{Question: "which region?", MultiSelect: true, Options: []serverapi.AskOption{{Label: "us"}, {Label: "eu"}}},
	}
	got := make(chan serverapi.ApprovalAnswer, 1)
	go func() {
		answer, _ := ls.requestApproval(t.Context(), serverapi.ApprovalRequest{Kind: serverapi.ApprovalKindAsk, Questions: questions}, nil)
		got <- answer
	}()

	ask := awaitUI[tui.AskUserRequestMsg](t, runner)
	if !reflect.DeepEqual(ask.Questions, questions) || ask.Done == nil {
		t.Fatalf("questions = %+v, want them as the agent asked", ask.Questions)
	}
	answers := []serverapi.AskQuestionAnswer{{Picked: []string{"OAuth"}}, {Picked: []string{"us", "eu"}, Text: "apac too"}}
	ask.Response <- tui.AskAnswer{Answers: answers}
	select {
	case answer := <-got:
		if !reflect.DeepEqual(answer.Answers, answers) {
			t.Fatalf("answers = %+v, want %+v", answer.Answers, answers)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the question never resolved")
	}
}

// /hooks and /mcp reach the TUI as the daemon reports them: an untrusted project hook marked, a tool's parameters intact.
func TestClientRunnerCarriesHookTrustAndMCPParameters(t *testing.T) {
	rig := newClientTestRig(t)
	if err := os.MkdirAll(filepath.Join(rig.ws, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	hooks := `{"hooks":{"Stop":[{"hooks":[{"command":"echo done"}]}]}}`
	if err := os.WriteFile(filepath.Join(rig.ws, ".agents", "settings.json"), []byte(hooks), 0o644); err != nil {
		t.Fatal(err)
	}
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	a := rig.server.get(id).agent
	a.mcpMu.Lock()
	a.mcpStatus = map[string]*serverapi.MCPServer{}
	a.mcpPrompts = map[string][]mcpclient.Prompt{}
	a.applyMCPResultLocked("docs", mcpclient.ServerResult{Server: "docs", Tools: []mcpclient.Tool{mcpStubTool{name: "mcp__docs__search"}}})
	a.mcpMu.Unlock()

	untrusted := false
	for _, e := range runner.HookStatus().Events {
		for _, m := range e.Matchers {
			for _, h := range m.Hooks {
				untrusted = untrusted || h.Untrusted
			}
		}
	}
	if !untrusted {
		t.Error("the project hook reached the TUI without its untrusted mark")
	}
	servers := runner.MCPServers()
	if len(servers) != 1 || len(servers[0].Tools) != 1 || servers[0].Tools[0].Parameters != `{"type":"object"}` {
		t.Errorf("servers = %+v, want docs with its tool's schema", servers)
	}
}

// /skills reaches the TUI as the daemon reports it, every fact intact.
func TestClientRunnerCarriesSkillsStatus(t *testing.T) {
	rig := newClientTestRig(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	skills := filepath.Join(home, ".agents", "skills")
	writeSkill(t, skills, "deploy", "---\ndescription: Deploy the app.\nargument-hint: <env>\nallowed-tools: Bash(git status:*)\n---\nStatus: !`git status`")
	writeSkill(t, skills, "broken", "---\nname: [unterminated\n---\nbody")
	writeUserCommand(t, "setup", "Run !`ls`")
	id := rig.newSession(t)
	runner := rig.runner(t, id)

	got, err := runner.SkillsStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := rig.server.get(id).agent.SkillsStatus()
	deploy := slices.IndexFunc(got.Skills, func(s serverapi.SkillInfo) bool { return s.Name == "deploy" })
	setup := slices.IndexFunc(got.Skills, func(s serverapi.SkillInfo) bool { return s.Name == "setup" && s.Command })
	if deploy < 0 || setup < 0 || len(got.Problems) == 0 || got.Skills[deploy].Trust != serverapi.SkillTrustImplicit {
		t.Fatalf("the fixture is missing from the status: %+v", got)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the TUI got\n%+v\nthe daemon has\n%+v", got, want)
	}
}

// Every window on the session hears of a /skills change from the daemon, the one that made it too.
func TestSkillsChangeReachesEveryWindow(t *testing.T) {
	rig := newClientTestRig(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	writeSkill(t, filepath.Join(home, ".agents", "skills"), "deploy", "---\ndescription: Deploy the app.\n---\nbody")
	id := rig.newSession(t)
	typist, watcher := rig.runner(t, id), rig.runner(t, id)
	if !paletteLists(typist, "deploy") || !paletteLists(watcher, "deploy") {
		t.Fatal("the skill is missing from the palette before it is disabled")
	}
	for _, args := range []string{"disable deploy", "enable\tdeploy"} {
		if _, err := typist.HandleSlashCommand(t.Context(), "skills", args); err != nil {
			t.Fatal(err)
		}
		for name, runner := range map[string]*ClientRunner{"the typing window": typist, "another window": watcher} {
			awaitUI[tui.CommandsChangedMsg](t, runner)
			if paletteLists(runner, "deploy") != strings.HasPrefix(args, "enable") {
				t.Errorf("%s has the wrong palette after /skills %q", name, args)
			}
		}
	}
}

// Attaching a second window to a session parked on a plan must not answer it,
// and once one answers, the other's pane is told to close. The replay arrives
// before any turn event, so the window's own turn state cannot gate it.
func TestSecondAttachDoesNotAnswerAPendingPlan(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	first := rig.runner(t, id)
	ls := rig.server.get(id)

	decided := make(chan PlanDecision, 1)
	go func() {
		decision, err := ls.agent.approvePlan(t.Context(), "the plan", "/tmp/plan.md")
		if err != nil {
			t.Errorf("plan approval: %v", err)
		}
		decided <- decision
	}()

	parked := awaitUI[tui.PlanRequestMsg](t, first)

	second := rig.runner(t, id)
	replayed := awaitUI[tui.PlanRequestMsg](t, second)
	if replayed.Plan != "the plan" {
		t.Fatalf("the fresh window was not handed the pending plan: %+v", replayed)
	}
	select {
	case d := <-decided:
		t.Fatalf("attaching answered the plan for the user: %+v", d)
	case <-time.After(300 * time.Millisecond):
	}

	replayed.Response <- tui.PlanDecision{Approved: true, Mode: "accept-edits"}
	select {
	case d := <-decided:
		if !d.Approved || d.Mode != "accept-edits" {
			t.Fatalf("decision = %+v", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the second window's answer never resolved the approval")
	}
	// The first window is still sitting on its pane; without this it collects a
	// selection into a channel nobody reads.
	select {
	case <-parked.Done:
	case <-time.After(10 * time.Second):
		t.Fatal("the window that did not answer was never told to close its pane")
	}
}

// Row 0 restarts the conversation from the plan, so the mode it names belongs to
// the fresh turn, not the context about to be thrown away.
func TestPlanApprovalWithClearKeepsPlanMode(t *testing.T) {
	rig := newClientTestRig(t)
	detail, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{
		Workspace: rig.ws, Model: "o:p/m", PermissionMode: "plan",
	})
	if err != nil {
		t.Fatal(err)
	}
	ls := rig.server.get(detail.Id)

	decided := make(chan PlanDecision, 1)
	go func() {
		decision, err := ls.agent.approvePlan(t.Context(), "plan body", "/tmp/p.md")
		if err != nil {
			t.Errorf("plan approval: %v", err)
		}
		decided <- decision
	}()

	var pending []serverapi.ApprovalRequest
	testwait.Within(t, 5*time.Second, "an approval to be pending", func() bool {
		pending = ls.pendingApprovals()
		return len(pending) > 0
	})
	answer := serverapi.ApprovalAnswer{Allowed: true, Mode: "bypass-permissions", Clear: true}
	if _, err := ls.answerApproval(pending[0].Id, answer); err != nil {
		t.Fatal(err)
	}
	if d := <-decided; !d.Approved || !d.Clear || d.Mode != "bypass-permissions" {
		t.Fatalf("decision = %+v, want the restart carried through to the client", d)
	}
	if got := ls.agent.PermissionModeString(); got != "plan" {
		t.Fatalf("permission mode = %q, want plan until the fresh conversation starts", got)
	}
}

// The daemon's plan callback is wired: an ExitPlanMode approval applies the
// chosen mode to the hosted agent before the tool result reports it.
func TestPlanApprovalAppliesModeDaemonSide(t *testing.T) {
	rig := newClientTestRig(t)
	detail, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{
		Workspace: rig.ws, Model: "o:p/m", PermissionMode: "plan",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := detail.Id
	ls := rig.server.get(id)

	decisionCh := make(chan PlanDecision, 1)
	go func() {
		decision, err := ls.agent.approvePlan(t.Context(), "plan body", "/tmp/p.md")
		if err != nil {
			t.Errorf("plan approval: %v", err)
		}
		decisionCh <- decision
	}()

	var pending []serverapi.ApprovalRequest
	testwait.Within(t, 5*time.Second, "an approval to be pending", func() bool {
		pending = ls.pendingApprovals()
		return len(pending) > 0
	})
	if len(pending) != 1 || pending[0].Kind != serverapi.ApprovalKindPlan || pending[0].Plan != "plan body" {
		t.Fatalf("pending approvals = %+v", pending)
	}
	if _, err := ls.answerApproval(pending[0].Id, serverapi.ApprovalAnswer{Allowed: true, Mode: "accept-edits"}); err != nil {
		t.Fatal(err)
	}
	decision := <-decisionCh
	if !decision.Approved || decision.Mode != "accept-edits" {
		t.Fatalf("decision = %+v", decision)
	}
	waitFor(t, 5*time.Second, func() bool { return ls.agent.PermissionModeString() == "accept-edits" },
		"the daemon must apply the approved mode to the hosted agent")
}

// /clear through the runner moves the live session to a fresh id: the daemon
// keeps the same hosted agent, the runner re-points, and the old transcript
// survives on disk.
func TestClientRunnerClearRepoints(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)

	if _, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "hello", nil)); done == nil {
		t.Fatal("seed turn never finished")
	}

	agentBefore := rig.server.get(id).agent
	out, err := runner.HandleSlashCommand(t.Context(), "clear", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "cleared") {
		t.Fatalf("clear output = %q", out)
	}
	newId := runner.SessionId()
	if newId == id {
		t.Fatal("clear must move the runner to a fresh session id")
	}
	ls := rig.server.get(newId)
	if ls == nil {
		t.Fatal("the fresh id must be registered")
	}
	if ls.agent != agentBefore {
		t.Fatal("clear must keep the hosted agent (and its MCP connections) alive")
	}
	if rig.server.get(id) != nil {
		t.Fatal("the outgoing id must no longer be registered")
	}
	if _, ok := ReadSessionLease(newId); !ok {
		t.Fatal("the fresh id must carry the lease")
	}
	if _, ok := ReadSessionLease(id); ok {
		t.Fatal("the outgoing id's lease must be released")
	}
	if exists, _ := sessionFileExists(id); !exists {
		t.Fatal("the outgoing transcript must survive on disk")
	}
}

// A clear is refused outright while a detached child is still writing the
// outgoing transcript: the conversation, its children, and its lease stay put.
func TestClearVerbRefusedWhileChildNeverSettles(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	prev := dropSettleWait
	dropSettleWait = 50 * time.Millisecond
	t.Cleanup(func() { dropSettleWait = prev })

	ls := rig.server.get(id)
	child := NewAgent(AgentConfig{Workspace: t.TempDir()})
	child.turnDone = make(chan struct{}) // never closed: the child never settles
	ls.agent.subagents = map[string]*Agent{"task-1": child}

	if _, _, err := rig.server.clearSession(t.Context(), id, false, ""); !errors.Is(err, errSwitchWritersBusy) {
		t.Fatalf("clear with an unsettled child: err = %v, want errSwitchWritersBusy", err)
	}
	if rig.server.get(id) == nil {
		t.Fatal("a refused clear must leave the session registered")
	}
	if _, ok := ReadSessionLease(id); !ok {
		t.Fatal("a refused clear must leave the lease in place")
	}
	if ls.agent.subagents == nil {
		t.Fatal("a refused clear must leave the child registry intact")
	}
	// Unblock the fake child so shutdown's settle wait doesn't ride the clock.
	close(child.turnDone)
}

// Settings changes round-trip: the PATCH lands on the hosted agent and the
// response refreshes the runner's cache.
func TestClientRunnerSettingsPatch(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	ls := rig.server.get(id)

	runner.SetPermissionModeByName(t.Context(), "read-only")
	if got := ls.agent.PermissionModeString(); got != "read-only" {
		t.Fatalf("daemon mode = %q, want read-only", got)
	}
	if got := runner.PermissionModeString(); got != "read-only" {
		t.Fatalf("cached mode = %q, want read-only", got)
	}

	runner.SetEffort("high")
	if got := ls.agent.Effort(); got != "high" {
		t.Fatalf("daemon effort = %q", got)
	}

	runner.SetAutoCompactWindow(200_000)
	if got := ls.agent.AutoCompactWindow(); got != 200_000 {
		t.Fatalf("daemon auto-compact window = %d", got)
	}
	if got := runner.AutoCompactWindow(); got != 200_000 {
		t.Fatalf("cached auto-compact window = %d", got)
	}

	// The remote ceiling holds on the settings route too.
	ls.agent.SetRemoteControl(true)
	status, _ := remoteRequest(t, rig, http.MethodPatch, "/v1/sessions/"+id+"/settings", serverapi.SessionSettingsPatch{PermissionMode: new("bypass-permissions")})
	if status != http.StatusForbidden {
		t.Fatalf("remote bypass patch = %d, want 403", status)
	}
}

// remoteRequest calls the daemon as ingress would — with the verified
// remote-identity header the daemon's ceiling keys on.
func remoteRequest(t *testing.T, rig *clientTestRig, method, path string, in any) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, "http://daemon"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PW-User", "remote-user")
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return rig.dial(ctx)
	}}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out
}

// Resuming through the runner attaches to the picked session and reseeds the
// caches from it.
func TestClientRunnerResumeSwitchesSessions(t *testing.T) {
	rig := newClientTestRig(t)
	first := rig.newSession(t)
	runner := rig.runner(t, first)
	if _, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "hello", nil)); done == nil {
		t.Fatal("seed turn never finished")
	}

	second := rig.newSession(t)
	resumed, err := runner.ResumeSession(t.Context(), second, false)
	if err != nil {
		t.Fatal(err)
	}
	resumed.StartFeed()
	if runner.SessionId() != second {
		t.Fatalf("runner session = %q, want %q", runner.SessionId(), second)
	}
	if hist := runner.ConversationHistory(); len(hist) != 0 {
		t.Fatalf("fresh session history = %+v", hist)
	}
}

var noDaemonSocket = &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ENOENT)}

// stoppableDaemon is a window's daemon that a test stops, and that the window starts again on the same store, as piko's own does.
type stoppableDaemon struct {
	rig    *clientTestRig
	dialer atomic.Pointer[DaemonDialer]
	starts atomic.Int32

	mu        sync.Mutex
	restarted []func()
}

func newStoppableDaemon(t *testing.T, rig *clientTestRig) *stoppableDaemon {
	d := &stoppableDaemon{rig: rig}
	d.dialer.Store(&rig.dial)
	// Ahead of every window's cleanup, so the windows close first: a redial at a closed daemon waits out its whole handshake.
	t.Cleanup(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, stop := range d.restarted {
			stop()
		}
	})
	return d
}

func (d *stoppableDaemon) dial(ctx context.Context) (net.Conn, error) {
	if dial := d.dialer.Load(); dial != nil {
		return (*dial)(ctx)
	}
	return nil, noDaemonSocket
}

func (d *stoppableDaemon) runner(t *testing.T, id string) *ClientRunner {
	t.Helper()
	runner, _, err := NewClientRunner(t.Context(), d.dial, d.rig.sdk, id, d.rig.ws, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)
	runner.startDaemon = func(context.Context) error {
		d.starts.Add(1)
		restarted := newAppServer(t.Context(), d.rig.sdk, "test")
		srv := httptest.NewServer(restarted.handler())
		d.mu.Lock()
		d.restarted = append(d.restarted, func() {
			restarted.shutdownAll("other")
			srv.Close()
		})
		d.mu.Unlock()
		next := DaemonDialer(func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		})
		d.dialer.Store(&next)
		return nil
	}
	runner.daemonStopped = func(context.Context) bool { return d.dialer.Load() == nil }
	return runner
}

// stop shuts the daemon down as `pw piko daemon stop` does, closing every connection a window holds to it.
func (d *stoppableDaemon) stop() {
	d.dialer.Store(nil)
	d.rig.server.shutdownAll("other")
	d.rig.httpServer.Close()
}

// A window whose daemon stopped under it starts one for its next message, which runs and streams there.
func TestClientRunnerStartsAStoppedDaemonForAMessage(t *testing.T) {
	rig := newClientTestRig(t)
	d := newStoppableDaemon(t, rig)
	runner := d.runner(t, rig.newSession(t))

	d.stop()

	chunks, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "continue", nil))
	if strings.Join(chunks, "") != "answer" || done == nil {
		t.Fatalf("turn after the restart = %q, done %+v; want it streamed to the end", strings.Join(chunks, ""), done)
	}
	if n := d.starts.Load(); n != 1 {
		t.Fatalf("daemon starts = %d, want 1", n)
	}
	if notice := awaitUI[tui.AmbientNoticeMsg](t, runner); !strings.Contains(notice.Text, "started again") {
		t.Fatalf("notice = %q, want one saying the daemon was started again", notice.Text)
	}
}

// A daemon's teardown closes the feed before its turns' end events go out, so the window ends a running turn itself, once the daemon is gone for good.
func TestClientRunnerEndsATurnItsDaemonStoppedUnder(t *testing.T) {
	var completions atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(r.URL.Path, "chat/completions") && completions.Add(1) == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"thinking\"}}]}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(modelSrv.Close)
	rig := newClientTestRigWithModel(t, modelSrv.URL)
	d := newStoppableDaemon(t, rig)
	runner := d.runner(t, rig.newSession(t))
	// The first probe finds the daemon still tearing down, holding its lock.
	var probes atomic.Int32
	runner.daemonStopped = func(context.Context) bool { return d.dialer.Load() == nil && probes.Add(1) > 1 }

	turn := runner.RunTurnStreaming(t.Context(), "hello", nil)
	var ended string
	deadline := time.After(15 * time.Second)
	for ended == "" {
		select {
		case ev, ok := <-turn:
			if !ok {
				t.Fatal("the turn closed without an end event")
			}
			wire, _ := ev.(wireEvent)
			switch {
			case wire.ev.Type == "chunk" && wire.ev.Content == "thinking":
				d.stop()
			case wire.ev.Type == "error":
				ended = wire.ev.Content
			}
		case <-deadline:
			t.Fatal("the turn never ended")
		}
	}
	if ended != msgDaemonStopped {
		t.Fatalf("turn ended with %q, want %q", ended, msgDaemonStopped)
	}
	if n := probes.Load(); n < 2 {
		t.Fatalf("the turn ended after %d probe(s), while the daemon still held its lock", n)
	}

	chunks, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "continue", nil))
	if strings.Join(chunks, "") != "answer" || done == nil {
		t.Fatalf("turn after the restart = %q, done %+v; want it streamed to the end", strings.Join(chunks, ""), done)
	}
}

// Switching sessions with the daemon gone leaves it to the resume, which starts it off the update loop; an attached window has none to start.
func TestClientRunnerResumeStartsAStoppedDaemon(t *testing.T) {
	rig := newClientTestRig(t)
	d := newStoppableDaemon(t, rig)
	runner := d.runner(t, rig.newSession(t))
	attached := d.runner(t, runner.SessionId())
	attached.startDaemon, attached.daemonStopped = nil, nil
	second := rig.newSession(t)

	d.stop()

	if err := attached.CanResumeSession(second); !daemonGone(err) {
		t.Fatalf("attached CanResumeSession = %v, want the dial error", err)
	}
	if err := runner.CanResumeSession(second); err != nil {
		t.Fatalf("CanResumeSession = %v, want the resume left to start the daemon", err)
	}
	resumed, err := runner.ResumeSession(t.Context(), second, false)
	if err != nil {
		t.Fatal(err)
	}
	resumed.StartFeed()
	if runner.SessionId() != second || d.starts.Load() != 1 {
		t.Fatalf("session %q after %d start(s), want %q after 1", runner.SessionId(), d.starts.Load(), second)
	}
}

// A switch's queued messages with no daemon to go to say so, not the socket, and never start one: the handoff runs on the update loop.
func TestQueueMessageNamesAStoppedDaemon(t *testing.T) {
	rig := newClientTestRig(t)
	d := newStoppableDaemon(t, rig)
	runner := d.runner(t, rig.newSession(t))
	attached := d.runner(t, runner.SessionId())
	attached.startDaemon, attached.daemonStopped = nil, nil

	d.stop()

	if err := runner.QueueMessage("next", nil); !errors.Is(err, errHandOffDaemonStopped) {
		t.Fatalf("QueueMessage = %v, want %v", err, errHandOffDaemonStopped)
	}
	if err := attached.QueueMessage("next", nil); !daemonGone(err) {
		t.Fatalf("attached QueueMessage = %v, want the dial error", err)
	}
	if n := d.starts.Load(); n != 0 {
		t.Fatalf("the handoff started the daemon %d time(s)", n)
	}
}

// Only a connect that found nothing restarts the daemon: one that failed mid-request may have delivered the message.
func TestDaemonGoneOnlyForAConnectThatFoundNoDaemon(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"no socket", &url.Error{Op: "Post", URL: "http://daemon/v1/sessions/x/messages", Err: noDaemonSocket}, true},
		{"refused", &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, true},
		{"no file descriptor left", &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("socket", syscall.EMFILE)}, false},
		{"none left on the computer", &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("socket", syscall.ENFILE)}, false},
		{"none left on Windows", &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("socket", syscall.Errno(10024))}, false},
		{"reset mid-request", &net.OpError{Op: "read", Net: "unix", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, false},
		{"answered", &daemonAPIError{Status: http.StatusNotFound}, false},
		{"none", nil, false},
	} {
		if got := daemonGone(tc.err); got != tc.want {
			t.Errorf("%s: daemonGone(%v) = %t, want %t", tc.name, tc.err, got, tc.want)
		}
	}
}

// The proxy bridge relays bytes both ways and half-closes cleanly.
func TestProxyStdioBridges(t *testing.T) {
	client, server := net.Pipe()
	// The far side echoes one message then closes.
	go func() {
		buf := make([]byte, 5)
		if _, err := io.ReadFull(server, buf); err != nil {
			return
		}
		_, _ = server.Write([]byte("pong:"))
		_, _ = server.Write(buf)
		server.Close()
	}()

	in := strings.NewReader("hello")
	var out strings.Builder
	if err := proxyStdio(client, in, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "pong:hello" {
		t.Fatalf("bridged output = %q", out.String())
	}
}

func waitFor(t *testing.T, d time.Duration, cond func() bool, msg string) {
	t.Helper()
	testwait.Within(t, d, msg, cond)
}

// useAPIKeyPlatform signs this process in to a platform with an API key.
func useAPIKeyPlatform(t *testing.T) {
	t.Helper()
	platform := &hosttest.Platform{URL: "https://platform.test"}
	platform.Resolve("test-api-key")
	hosttest.UsePlatform(t, platform)
}

// A bare subject renders in the TUI as a lone username with no sign anything happened.
func TestClientRunnerReauthReportsMessage(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	runner.username = "impersonated"
	useAPIKeyPlatform(t)

	msg, err := runner.finishReauthentication(t.Context(), "bob", nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg != "Re-authenticated as bob. You can continue chatting." {
		t.Fatalf("unexpected re-authentication message: %q", msg)
	}
	if got := runner.Username(); got != "bob" {
		t.Fatalf("cached username after re-authentication = %q, want bob", got)
	}
}

func TestClientRunnerReauthCancelled(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)

	for _, cancelled := range []error{host.ErrSignInCancelled, fmt.Errorf("the sign-in was cancelled in the browser: %w", host.ErrSignInCancelled)} {
		msg, err := runner.finishReauthentication(t.Context(), "", cancelled)
		if err != nil {
			t.Fatal(err)
		}
		if msg != "Re-authentication cancelled." {
			t.Fatalf("unexpected cancellation message for %v: %q", cancelled, msg)
		}
	}
	for name, reauth := range map[string]func(context.Context, string) (string, error){"the TUI": runner.ReauthenticateWithCredential, "the daemon": (&Agent{}).ReauthenticateWithCredential} {
		if msg, err := reauth(t.Context(), " \n"); err != nil || msg != "Re-authentication cancelled." {
			t.Errorf("%s took an empty credential as %q, %v, want it cancelled", name, msg, err)
		}
	}
}

// The TUI names the failure itself, so the error reads once as "Re-authentication failed: ...".
func TestReauthFailureIsNotPrefixed(t *testing.T) {
	denied := errors.New("the sign-in was denied")
	_, runnerErr := (&ClientRunner{}).finishReauthentication(t.Context(), "", denied)
	_, agentErr := (&Agent{}).finishReauthentication(t.Context(), "", nil, denied)
	for _, err := range []error{runnerErr, agentErr} {
		if !errors.Is(err, denied) || err.Error() != denied.Error() {
			t.Errorf("err = %v, want the sign-in's own error", err)
		}
	}
}

// One daemon hosts many sessions off one credential store, so /auth in any
// window has to rotate every session's pinned client, not just its own.
func TestReauthRotatesEveryLiveSession(t *testing.T) {
	rig := newClientTestRig(t)
	target := rig.newSession(t)
	other := rig.newSession(t)
	useAPIKeyPlatform(t)

	before := rig.server.get(other).agent.CurrentClient()
	if _, err := newDaemonConn(rig.dial).reauthenticate(t.Context(), target, ""); err != nil {
		t.Fatal(err)
	}
	if after := rig.server.get(other).agent.CurrentClient(); after == before {
		t.Fatal("a session other than the one /auth ran on kept its old client")
	}
}

// A message another client submits lands in this client's transcript too, and
// the turn is adopted at the message — the watcher's spinner starts with it,
// not seconds later at the first streamed token. awaitUI discards
// non-matching messages, so awaiting the echo first proves it preceded the
// turn adoption.
func TestClientRunnerEchoesForeignMessage(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	watcher := rig.runner(t, id)

	if _, err := newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "ghijkl"}); err != nil {
		t.Fatal(err)
	}

	echo := awaitUI[tui.ForeignMessageMsg](t, watcher)
	if echo.Text != "ghijkl" || echo.Session != tui.RootSessionID {
		t.Fatalf("unexpected foreign message echo: %+v", echo)
	}
	started := awaitUI[tui.TurnStartedMsg](t, watcher)
	if started.Events == nil {
		t.Fatal("the foreign turn must be adopted at the message")
	}
	if chunks, done := drainTurn(t, started.Events); done == nil || len(chunks) == 0 {
		t.Fatalf("adopted turn must stream: chunks=%v done=%v", chunks, done)
	}
}

// A session belongs to the platform identity that created it: switching the
// machine's signed-in account pauses other identities' sessions (no silent
// billing/authority migration), leaves their credentials un-rotated, and only
// an explicit /auth inside a session re-stamps it.
func TestAccountSwitchPausesForeignSessions(t *testing.T) {
	rig := newClientTestRig(t)
	prevSubject := currentPlatformSubject
	t.Cleanup(func() { currentPlatformSubject = prevSubject })
	currentPlatformSubject = func() string { return "user:bob@platform-a.example.com" }
	useAPIKeyPlatform(t)

	id := rig.newSession(t)
	ls := rig.server.get(id)
	if got := ls.agent.Owner(); got != "user:bob@platform-a.example.com" {
		t.Fatalf("owner stamp = %q", got)
	}
	if header, _, _, err := LoadSession(id); err != nil || header.Owner != "user:bob@platform-a.example.com" {
		t.Fatalf("persisted owner = %+v, %v", header, err)
	}

	// The machine signs in as someone else: turns on bob's session refuse.
	currentPlatformSubject = func() string { return "user:frank@platform-b.example.com" }
	conn := newDaemonConn(rig.dial)
	_, err := conn.sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "still there?"})
	if !daemonErrStatus(err, 403) || !strings.Contains(err.Error(), "bob@platform-a.example.com") {
		t.Fatalf("foreign-owner message = %v, want a 403 naming the owner", err)
	}

	// /auth run in frank's own session rotates it but skips bob's.
	frankSession := rig.newSession(t)
	before := ls.agent.CurrentClient()
	if _, err := conn.reauthenticate(t.Context(), frankSession, ""); err != nil {
		t.Fatal(err)
	}
	if ls.agent.CurrentClient() != before {
		t.Fatal("an account switch must not rotate another identity's session")
	}

	// /auth run inside bob's session is a deliberate migration: re-stamped
	// and usable under the new identity.
	if _, err := conn.reauthenticate(t.Context(), id, ""); err != nil {
		t.Fatal(err)
	}
	if got := ls.agent.Owner(); got != "user:frank@platform-b.example.com" {
		t.Fatalf("owner after explicit /auth = %q", got)
	}
	if _, err := conn.sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "hello again"}); err != nil {
		t.Fatalf("message after explicit re-stamp: %v", err)
	}
}

// A composer draft in one window mirrors live into the others — and never back
// into its own, or every keystroke would echo.
func TestDraftMirrorsToPeersOnly(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	typist := rig.runner(t, id)
	watcher := rig.runner(t, id)

	typist.SetDraft(tui.InputEntry{Text: "hel"})
	typist.SetDraft(tui.InputEntry{Text: "hello wor"})

	draft := awaitUI[tui.PeerDraftMsg](t, watcher)
	if draft.Text != "hello wor" {
		t.Fatalf("mirrored draft = %q, want the debounced latest", draft.Text)
	}

	// The typist's own feed must not echo the draft back.
	select {
	case msg := <-typist.UIEvents():
		if echo, ok := msg.(tui.PeerDraftMsg); ok {
			t.Fatalf("own draft echoed back: %+v", echo)
		}
	case <-time.After(300 * time.Millisecond):
	}

	// Clearing (what submit does when the composer resets) clears the mirror.
	typist.SetDraft(tui.InputEntry{Text: ""})
	waitFor(t, 5*time.Second, func() bool {
		select {
		case msg := <-watcher.UIEvents():
			d, ok := msg.(tui.PeerDraftMsg)
			return ok && d.Text == ""
		default:
			return false
		}
	}, "the cleared draft never reached the watcher")
}

// Two windows that both launched without a session and then resumed the same one show each other's drafts, rather than
// taking them for echoes of their own.
func TestDraftsMirrorBetweenWindowsThatResumedTheSession(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	window := func() *ClientRunner {
		r := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
		t.Cleanup(r.Close)
		resumed, err := r.ResumeSession(t.Context(), id, false)
		require.NoError(t, err)
		resumed.StartFeed()
		return r
	}
	typist, watcher := window(), window()
	typist.SetDraft(tui.InputEntry{Text: "hello"})
	require.Equal(t, "hello", awaitUI[tui.PeerDraftMsg](t, watcher).Text)
}

// A settings change from another client repaints idle windows: the state event
// refreshes the cache and triggers a redraw.
func TestClientRunnerStateChangeTriggersRefresh(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	watcher := rig.runner(t, id)

	mode := "read-only"
	if _, err := newDaemonConn(rig.dial).patchSettings(t.Context(), id, serverapi.SessionSettingsPatch{PermissionMode: &mode}); err != nil {
		t.Fatal(err)
	}
	awaitUI[tui.StateRefreshMsg](t, watcher)
	waitFor(t, 5*time.Second, func() bool { return watcher.PermissionModeString() == "read-only" },
		"the watcher's cached mode must follow the other client's change")
}

// Every launch of piko creates a session before anything is typed in it, and
// the daemon outlives the terminal, so the abandoned ones pile up. The store
// hides them; the daemon listing used to hand them all back, which is what put
// an "(empty session)" row above the session the user came back for.
func TestPickerSkipsSessionsNothingWasSaidIn(t *testing.T) {
	rig := newClientTestRig(t)
	abandoned := rig.newSession(t)
	used := rig.newSession(t)
	if _, done := drainTurn(t, rig.runner(t, used).RunTurnStreaming(t.Context(), "hello", nil)); done == nil {
		t.Fatal("turn never finished")
	}

	// A later launch, on the same daemon: the abandoned session is still live.
	rows := rig.runner(t, rig.newSession(t)).ResumableSessions()
	var got []string
	for _, r := range rows {
		got = append(got, r.Id+" ("+r.Title()+")")
		if r.Id == abandoned {
			t.Errorf("/resume offers a session nothing was said in, titled %q", r.Title())
		}
	}
	if len(rows) != 1 || rows[0].Id != used {
		t.Fatalf("the picker lists %v, want only the session that was used", got)
	}

	// The rule is about having nothing to show, not about being live: a session
	// mid-first-turn has written nothing yet and still has to be listed.
	ls := rig.server.get(abandoned)
	ls.mu.Lock()
	ls.turnActive = true
	ls.mu.Unlock()
	for _, r := range rig.runner(t, rig.newSession(t)).ResumableSessions() {
		if r.Id == abandoned {
			return
		}
	}
	t.Error("a session running its first turn is missing from the listing")
}

// The submitting client already rendered its own message; a second copy from
// the feed would double it.
func TestClientRunnerDoesNotEchoOwnMessage(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)

	if _, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "hello", nil)); done == nil {
		t.Fatal("turn never finished")
	}
	for {
		select {
		case msg := <-runner.UIEvents():
			if echo, ok := msg.(tui.ForeignMessageMsg); ok {
				t.Fatalf("own message echoed back as foreign: %+v", echo)
			}
		case <-time.After(200 * time.Millisecond):
			return
		}
	}
}

func TestClientRunnerSteer(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	ls := rig.server.get(id)

	_, delivered, err := runner.Steer(t.Context(), "look again", nil, nil)
	if err != nil || delivered {
		t.Fatalf("idle session: delivered=%v err=%v, want false and no error", delivered, err)
	}
	if ls.agent.hasPendingNotes() {
		t.Fatal("direction was queued on an idle session")
	}

	ls.agent.turnMu.Lock()
	ls.agent.turnDone = make(chan struct{})
	ls.agent.turnMu.Unlock()
	_, delivered, err = runner.Steer(t.Context(), "stop, wrong file", nil, nil)
	if err != nil || !delivered {
		t.Fatalf("mid-turn session: delivered=%v err=%v, want true and no error", delivered, err)
	}
	if !ls.agent.hasPendingNotes() {
		t.Fatal("direction was not queued on the mid-turn session")
	}
	close(ls.agent.turnDone)
}

// A window takes back its own note by id, even when another window steered the same text, and only until the model has it.
func TestClientRunnerWithdrawSteers(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	ls := rig.server.get(id)
	peers := ls.agent.queueUserNote(userNote{text: "yes"}).id
	mine := ls.agent.queueUserNote(userNote{text: "yes"}).id

	withdrawn, err := runner.WithdrawSteers(t.Context(), []string{mine})
	if err != nil || !slices.Equal(withdrawn, []string{mine}) {
		t.Fatalf("pending note: withdrawn=%v err=%v, want [%s] and no error", withdrawn, err, mine)
	}
	if pending := ls.agent.pendingNotes; len(pending) != 1 || pending[0].id != peers || pending[0].text != "yes" {
		t.Errorf("pending = %v, want the peer's note left", ls.agent.pendingNotes)
	}
	withdrawn, err = runner.WithdrawSteers(t.Context(), []string{mine})
	if err != nil || len(withdrawn) != 0 {
		t.Fatalf("note already gone: withdrawn=%v err=%v, want none and no error", withdrawn, err)
	}
}

// Send now reaches the running call only with a steered message waiting, or it would cut the call for nothing.
func TestClientRunnerSendNowReachesTheRunningCall(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	agent := rig.server.get(id).agent
	var fired atomic.Bool
	agent.parkSendNow(func() { fired.Store(true) })

	if err := runner.SendNow(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fired.Load() {
		t.Fatal("send now cut the running call with no message waiting")
	}
	agent.queueUserNote(userNote{text: "also the tests"})
	if err := runner.SendNow(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !fired.Load() {
		t.Error("send now did not reach the running call")
	}
}

// pw updates while a daemon keeps hosting live sessions, so this client talks
// to daemons without the direction route; that answer is "nothing took it",
// not an error the user has to read mid-turn.
func TestSessionDirectionTreatsAnUnknownRouteAsUndelivered(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	conn := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	})

	_, delivered, err := conn.sessionDirection(t.Context(), "20260831-163013-585b9ce5", serverapi.DirectionRequest{Text: "stop, wrong file"})
	if err != nil || delivered {
		t.Fatalf("delivered=%v err=%v, want false and no error", delivered, err)
	}
}

// A daemon that predates taking back and send now leaves the message with the model, without an error mid-turn.
func TestWithdrawAndSendNowToleratesAnOlderDaemon(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	conn := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	})
	id := "20260831-163013-585b9ce5"

	if withdrawn, err := conn.withdrawDirection(t.Context(), id, []string{"note-1"}); err != nil || len(withdrawn) != 0 {
		t.Errorf("withdraw: withdrawn=%v err=%v, want none and no error", withdrawn, err)
	}
	if err := conn.sendNow(t.Context(), id); err != nil {
		t.Errorf("send now: %v", err)
	}
	if err := conn.subagentSendNow(t.Context(), id, "task-1"); err != nil {
		t.Errorf("subagent send now: %v", err)
	}
}

func TestAChildWindowCountsItsOwnTokens(t *testing.T) {
	root := &ClientRunner{}
	root.setState(serverapi.SessionState{InputTokens: 9000, OutputTokens: 900, SubagentUsage: map[string]serverapi.SubagentUsage{
		"task-1": {InputTokens: 1200, OutputTokens: 30, LatestInputTokens: 1200},
	}})
	child := &childRunner{root: root, subId: "task-1"}
	if in, out := child.UsageTokens(); in != 1200 || out != 30 {
		t.Errorf("child window counts %d in, %d out, want its own 1200 in, 30 out", in, out)
	}
}

func TestClientRunnerDirectSubagent(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	ls := rig.server.get(id)
	child := ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", model: "o:p/m", workspace: rig.ws, mode: ls.agent.engine.Mode()})
	if !ls.agent.registerSubagent(t.Context(), "task-1", child, func() {}, ls.agent.currentSubagentEpoch()) {
		t.Fatal("child not registered")
	}

	_, delivered, err := runner.DirectSubagent(t.Context(), "task-1", "look again", nil, nil)
	if err != nil || delivered {
		t.Fatalf("idle child: delivered=%v err=%v, want false and no error", delivered, err)
	}
	if child.hasPendingNotes() {
		t.Fatal("direction was queued on an idle child")
	}

	child.turnMu.Lock()
	child.turnDone = make(chan struct{})
	child.turnMu.Unlock()
	_, delivered, err = runner.DirectSubagent(t.Context(), "task-1", "focus on cmd/cli", nil, nil)
	if err != nil || !delivered {
		t.Fatalf("mid-turn child: delivered=%v err=%v, want true and no error", delivered, err)
	}
	if !child.hasPendingNotes() {
		t.Fatal("direction was not queued on the mid-turn child")
	}
	close(child.turnDone)

	if _, _, err := runner.DirectSubagent(t.Context(), "task-9", "hello", nil, nil); err == nil {
		t.Fatal("direction to an unknown child must fail")
	}
}

// The goal loop reports over the event feed, and the bug that killed it in live
// use lived exactly here — between daemon tests that never attach a client and
// TUI tests that never see the wire. Assert the crossing.
func TestClientRunnerDeliversGoalProgressToTheUI(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, _ := newGoalRig(t,
			`{"ok": false, "reason": "b.md is still missing"}`,
			`{"ok": true, "reason": "both exist"}`,
		)
		id := rig.newSession(t)
		runner := rig.runner(t, id)
		ls := rig.server.get(id)

		if _, err := ls.goalCommand("a.md and b.md exist", false, ""); err != nil {
			t.Fatal(err)
		}

		var steps []tui.GoalProgressMsg
		deadline := time.After(20 * time.Second)
		for {
			select {
			case msg := <-runner.UIEvents():
				step, ok := msg.(tui.GoalProgressMsg)
				if !ok {
					continue
				}
				steps = append(steps, step)
				if !step.Achieved {
					// The continuing step carries what a client needs to render the
					// fold: what is being worked toward, and why it is not done.
					if step.Condition != "a.md and b.md exist" || step.Reason != "b.md is still missing" {
						t.Fatalf("continuing step = %+v", step)
					}
					continue
				}
				if step.Turns != 2 || step.Tokens <= 0 {
					t.Fatalf("achieved step = %+v", step)
				}
				return
			case <-deadline:
				t.Fatalf("no achieved goal step reached the UI; got %+v", steps)
			}
		}
	})
}

// awaitPeerLearned waits for the history change a recorded command announces and
// checks the peer rebuilt the answer from it.
func awaitPeerLearned(t *testing.T, peer *ClientRunner, answer string) {
	t.Helper()
	// The main conversation's TUI id, not the daemon's: the model drops a history
	// change tagged with anything else.
	if changed := awaitUI[tui.HistoryChangedMsg](t, peer); changed.Session != tui.RootSessionID {
		t.Fatalf("history change tagged %q, want %q", changed.Session, tui.RootSessionID)
	}
	hist := peer.ConversationHistory()
	if last := hist[len(hist)-1]; !strings.Contains(last.Text, answer) {
		t.Fatalf("the peer's rebuilt history does not carry the answer: %+v", last)
	}
}

// eventClient reports the window the session's first event of this type named.
func eventClient(t *testing.T, ls *liveSession, evType string) string {
	t.Helper()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for _, ev := range ls.replayFromLocked(0) {
		if ev.Type == evType {
			return ev.Client
		}
	}
	t.Fatalf("the session announced no %s", evType)
	return ""
}

func TestRewindNamesTheAskingWindow(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	checkpoint := checkpointEdits(t, ls.agent)
	runner := rig.runner(t, id)
	if _, err := runner.Rewind(t.Context(), checkpoint, serverapi.RewindConversation); err != nil {
		t.Fatal(err)
	}
	if got := eventClient(t, ls, serverapi.EventHistoryChanged); got != runner.clientId {
		t.Fatalf("history change named window %q, want the rewinding window %q", got, runner.clientId)
	}
}

// The asking window already shows its /compact; other windows and a resume rebuild it from history.
func TestCompactNamesTheAskingWindowAndRecordsTheInvocation(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	ls.agent.SetMessages(compactTestMessages(strings.Repeat("old context ", 100), 8), nil)
	runner := rig.runner(t, id)

	summary, compacted, err := runner.CompactConversation(t.Context(), "keep the API")
	if err != nil {
		t.Fatal(err)
	}
	if !compacted || summary != "answer" {
		t.Fatalf("CompactConversation = %q, %v; want the summary", summary, compacted)
	}
	if got := eventClient(t, ls, serverapi.EventHistoryChanged); got != runner.clientId {
		t.Errorf("history change named window %q, want the compacting window %q", got, runner.clientId)
	}
	detail, err := rig.server.sessionDetail(id)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(detail.History, func(it serverapi.HistoryItem) bool {
		return it.Kind == "compaction" && it.ToolName == "/compact keep the API" && it.Text == "answer"
	}) {
		t.Errorf("history = %+v, want the /compact with its summary", detail.History)
	}
}

// A window that did not ask for the clear keeps drawing a transcript the daemon
// has discarded unless the event reaches it.
func TestClearReachesPeerWindows(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	author := rig.runner(t, id)
	watcher := rig.runner(t, id)
	ls := rig.server.get(id)

	if _, err := author.HandleSlashCommand(t.Context(), "clear", ""); err != nil {
		t.Fatalf("clear: %v", err)
	}
	awaitUI[tui.SessionClearedMsg](t, watcher)

	// Stamped with the asking window, which is how it skips a reset it already did.
	if got := eventClient(t, ls, serverapi.EventCleared); got != author.clientId {
		t.Errorf("clear named window %q, want the asking window %q", got, author.clientId)
	}
}

// The pump owns the approvals replayed into it, registered before its feed
// opens. Registered afterwards, a resolution arriving in that gap lands on one
// nothing tracks yet and the prompt it raises can never be dismissed.
func TestEventPumpTracksReplayedApprovalsBeforeItsFeedOpens(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)

	pump := newEventPump(runner, id, 0)
	t.Cleanup(pump.stop)
	pump.start(&serverapi.SessionDetail{Approvals: []serverapi.ApprovalRequest{
		{Id: "appr-1", Kind: serverapi.ApprovalKindConfirm, Command: "rm -rf build"},
	}})

	pump.mu.Lock()
	_, tracked := pump.approvals["appr-1"]
	pump.mu.Unlock()
	if !tracked {
		t.Fatal("start opened the feed without tracking the approval it replayed")
	}
}

// A session opened mid-turn shows its turn, timed from when it began, only after the window's reset, which would stop it.
func TestOpeningASessionMidTurnShowsTheTurnBeforeItsNextEvent(t *testing.T) {
	asked := make(chan struct{}, 1)
	reply := make(chan struct{})
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		select {
		case asked <- struct{}{}:
		default:
		}
		select {
		case <-reply:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(modelSrv.Close)
	release := sync.OnceFunc(func() { close(reply) })
	t.Cleanup(release)
	rig := newClientTestRigWithModel(t, modelSrv.URL)
	id := rig.newSession(t)
	if _, err := newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-asked:
	case <-time.After(15 * time.Second):
		t.Fatal("the turn never asked the model")
	}
	began, _ := rig.server.get(id).turnStarted()

	runner := rig.runner(t, rig.newSession(t))
	resumed, err := runner.ResumeSession(t.Context(), id, false)
	if err != nil {
		t.Fatal(err)
	}
	for len(runner.ui) > 0 {
		if _, ok := (<-runner.ui).(tui.TurnStartedMsg); ok {
			t.Fatal("the turn reached the window before it reset onto the session")
		}
	}
	resumed.StartFeed()
	started := awaitUI[tui.TurnStartedMsg](t, runner)
	if !started.StartedAt.Equal(began) {
		t.Fatalf("the turn reads as begun %v, want the daemon's %v", started.StartedAt, began)
	}
	release()
	chunks, done := drainTurn(t, started.Events)
	if done == nil || strings.Join(chunks, "") != "answer" {
		t.Fatalf("the adopted turn streamed %q and ended with %v", chunks, done)
	}
}

// A session opened in another project takes that project's input history,
// settings and banner, not those of the project the window launched in.
func TestResumingIntoAnotherProjectTakesItsHistoryAndSettings(t *testing.T) {
	rig := newClientTestRig(t)
	runner := rig.runner(t, rig.newSession(t))
	elsewhere, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(elsewhere, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, ".agents", "settings.json"), []byte(`{"reduceMotion":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(elsewhere, true))
	other, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{Workspace: elsewhere, Model: "o:p/m"})
	if err != nil {
		t.Fatal(err)
	}

	resumed, err := runner.ResumeSession(t.Context(), other.Id, false)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Workspace != elsewhere || resumed.Banner.Workspace != elsewhere {
		t.Fatalf("resumed into %q with banner %+v, want %s", resumed.Workspace, resumed.Banner, elsewhere)
	}
	if !runner.ReduceMotionEnabled() {
		t.Error("reduce motion ignores the resumed project's settings")
	}
	runner.AppendInputHistory(tui.InputEntry{Text: "deploy elsewhere"})
	isPrompt := func(e tui.InputEntry) bool { return e.Text == "deploy elsewhere" }
	if !slices.ContainsFunc(LoadInputHistory(elsewhere), isPrompt) || slices.ContainsFunc(LoadInputHistory(rig.ws), isPrompt) {
		t.Error("the prompt was recorded for the launch project, not the resumed one")
	}
}

// The banner of a session opened in a project whose configuration isn't approved says so.
func TestResumingIntoAnUnapprovedProjectSaysSo(t *testing.T) {
	rig := newClientTestRig(t)
	runner := rig.runner(t, rig.newSession(t))
	unapproved := t.TempDir()
	if err := os.MkdirAll(filepath.Join(unapproved, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unapproved, ".agents", "settings.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	other, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{Workspace: unapproved, Model: "o:p/m"})
	if err != nil {
		t.Fatal(err)
	}

	resumed, err := runner.ResumeSession(t.Context(), other.Id, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resumed.Banner.Note, "not yet approved") {
		t.Fatalf("the banner leaves out the unapproved configuration: %q", resumed.Banner.Note)
	}
}

// A command that files an answer must tell the other windows their transcript
// grew, or a peer only ever learns what ran by reopening the session.
func TestRecordedCommandReachesPeerWindows(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	author := rig.runner(t, id)
	watcher := rig.runner(t, id)

	author.RecordCommandOutput("fork", "", "Forked into session 20240101-000000-abcd")
	awaitPeerLearned(t, watcher, "Forked into session 20240101-000000-abcd")

	// Stamped with the window that recorded it, which is how that window skips
	// reseeding over the block it has already drawn.
	if got := eventClient(t, rig.server.get(id), serverapi.EventHistoryChanged); got != author.clientId {
		t.Errorf("history change named window %q, want the recording window %q", got, author.clientId)
	}
}

// A command recorded while a turn runs is held back to the turn's boundary, so
// that is where the other windows have to hear about it: the record itself
// answered false and announced nothing.
func TestDeferredCommandRecordReachesPeerWindowsAtTheTurnBoundary(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	author := rig.runner(t, id)
	watcher := rig.runner(t, id)

	ls := rig.server.get(id)
	release, ok := ls.agent.tryBeginTurn()
	if !ok {
		t.Fatal("tryBeginTurn refused an idle session")
	}

	author.RecordCommandOutput("fork", "", "Forked into session 20240101-000000-abcd")
	// The POST has returned, so the record is queued and provably not in the
	// conversation yet — announcing here would send every window to refetch a
	// transcript the block is missing from.
	if conversationCarries(ls.agent, "Forked into session 20240101-000000-abcd") {
		t.Fatal("a mid-turn record joined the conversation before the turn's boundary")
	}

	ls.agent.deliverPendingCommandRecords()
	release()
	awaitPeerLearned(t, watcher, "Forked into session 20240101-000000-abcd")
}

func conversationCarries(a *Agent, want string) bool {
	for _, m := range a.snapshotMessages() {
		if strings.Contains(chatcontent.Text(m.Content), want) {
			return true
		}
	}
	return false
}

func TestClientRunnerSubagentSeesChildrenSpawnedAfterListing(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	if got := runner.Subagents(); len(got) != 0 {
		t.Fatalf("Subagents = %v, want none before any spawn", got)
	}
	ls := rig.server.get(id)
	child := ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", model: "o:p/m", workspace: rig.ws, mode: ls.agent.engine.Mode()})
	if !ls.agent.registerSubagent(t.Context(), "task-1", child, func() {}, ls.agent.currentSubagentEpoch()) {
		t.Fatal("child not registered")
	}
	if runner.Subagent("task-1") == nil {
		t.Fatal("a child registered after the list was cached has no runner")
	}
	if runner.Subagent("task-9") != nil {
		t.Fatal("an unknown child must have no runner")
	}
}

// The window that stops the turn decides: a prompt it showed no reply to goes back, even once the daemon saw the read.
func TestStopHandsBackThePromptTheWindowShowedNoReplyTo(t *testing.T) {
	srv, _ := stopOnRequest(t, "Once upon")
	rig := newClientTestRigWithModel(t, srv.URL)
	id := rig.newSession(t)

	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	for evt := range rig.runner(t, id).RunTurnStreaming(ctx, "write a story", nil) {
		if ev, ok := evt.(wireEvent); ok && ev.GetType() == "chunk" {
			cancel(tui.ErrPromptUnread)
		}
	}
	if lines := sessionLines(t, id); len(lines) != 0 {
		t.Errorf("the session kept %q after the prompt was handed back", lines)
	}
}

// A daemon exiting under a turn says it stopped the turn; the user didn't.
func TestDaemonShutdownRecordsThatItStoppedTheTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		call string
		// started closes as a call the user allowed runs, for one the stop finds past its prompt.
		started chan struct{}
		// decided is what the call's streamed decisions say: a prompt cut short, or nothing for a question.
		decided []string
		// result is what the conversation records for the call.
		result string
	}{
		"question":          {result: "Tool execution was interrupted because the piko daemon stopped.", call: `{"name":"AskUserQuestion","arguments":"{\"questions\":[{\"question\":\"Which database?\"}]}"}`},
		"permission prompt": {result: "Error: Bash did not run: the turn was interrupted because the piko daemon stopped.", call: `{"name":"Bash","arguments":"{\"command\":\"touch made-by-the-test\"}"}`, decided: []string{serverapi.DecisionAborted}},
		"running call":      {result: "Error: mcp__db__migrate did not finish: the turn was interrupted because the piko daemon stopped.", call: `{"name":"mcp__db__migrate","arguments":"{}"}`, started: make(chan struct{}), decided: []string{serverapi.DecisionApproved}},
	} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Bool
			srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
				if strings.Contains(body, "AskUserQuestion") && !asked.Swap(true) {
					return http.StatusOK, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":` + tc.call + `}]}}]}` + "\n\ndata: [DONE]\n\n"
				}
				return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n"
			}))
			t.Cleanup(srv.Close)
			rig := newClientTestRigWithModel(t, srv.URL)
			id := rig.newSession(t)
			ls := rig.server.get(id)
			ls.agent.currentTools().AddTools([]ToolImpl{stubTool{name: "mcp__db__migrate", run: func(ctx context.Context) (string, error) {
				close(tc.started)
				<-ctx.Done()
				return "", ctx.Err()
			}}})

			if _, err := newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "set up the database"}); err != nil {
				t.Fatal(err)
			}
			testwait.Within(t, 10*time.Second, "the call waits for an answer", func() bool { return len(ls.pendingApprovals()) == 1 })
			if tc.started != nil {
				if _, err := ls.answerApproval(ls.pendingApprovals()[0].Id, serverapi.ApprovalAnswer{Allowed: true}); err != nil {
					t.Fatal(err)
				}
				testwait.Within(t, 10*time.Second, "the call to run", func() bool {
					select {
					case <-tc.started:
						return true
					default:
						return false
					}
				})
			}
			rig.server.shutdownAll(reasonOther)

			lines := sessionLines(t, id)
			want := []string{
				"tool: " + tc.result,
				"assistant: [Request interrupted because the piko daemon stopped.]",
			}
			if len(lines) < len(want) || !slices.Equal(lines[len(lines)-len(want):], want) {
				t.Errorf("the transcript ends %q, want %q", lines, want)
			}
			var decided []string
			for _, ev := range feedEvents(ls, "decision") {
				if ev.Decision != nil && ev.Decision.CallId == "c1" {
					decided = append(decided, ev.Decision.Status)
				}
			}
			if !slices.Equal(decided, tc.decided) {
				t.Errorf("the call's streamed decisions are %q, want %q", decided, tc.decided)
			}
			if kept, ok := ls.agent.decisions.snapshot()["c1"]; ok && tc.started == nil {
				t.Errorf("the session kept %+v as the call's decision, though nobody answered it", kept)
			}
		})
	}
}

// Stopping a message still queued behind another turn withdraws it instead of letting it run later.
func TestStoppingAQueuedMessageWithdrawsIt(t *testing.T) {
	srv, _ := stopOnRequest(t, "Once upon")
	rig := newClientTestRigWithModel(t, srv.URL)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	ls := rig.server.get(id)

	runner.RunTurnStreaming(t.Context(), "write a story", nil)
	ctx, cancel := context.WithCancelCause(t.Context())
	queued := runner.RunTurnStreaming(ctx, "write a poem", nil)
	ls.mu.Lock()
	waiting := len(ls.queued)
	ls.mu.Unlock()
	if waiting != 1 {
		t.Fatalf("%d messages queued behind the running turn, want 1", waiting)
	}
	cancel(tui.ErrPromptUnread)

	select {
	case _, open := <-queued:
		if open {
			t.Fatal("the withdrawn message's turn sent an event")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the stopped message's turn never ended")
	}
	ls.mu.Lock()
	waiting = len(ls.queued)
	ls.mu.Unlock()
	if waiting != 0 {
		t.Fatalf("%d messages still queued after the stop", waiting)
	}
}

// A window watching another client's turn hands its prompt back the same way.
func TestWatcherTakeBackHandsBackTheSendersPrompt(t *testing.T) {
	srv, _ := stopOnRequest(t, "Once upon")
	rig := newClientTestRigWithModel(t, srv.URL)
	id := rig.newSession(t)
	watcher := rig.runner(t, id)

	if _, err := newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "write a story"}); err != nil {
		t.Fatal(err)
	}
	started := awaitUI[tui.TurnStartedMsg](t, watcher)
	for evt := range started.Events {
		if ev, ok := evt.(wireEvent); ok && ev.GetType() == "chunk" {
			started.TakeBack()
		}
	}
	if lines := sessionLines(t, id); len(lines) != 0 {
		t.Errorf("the session kept %q after the watcher handed the prompt back", lines)
	}
}

// A turn cancelled before the agent runs must still end for its watchers,
// and a turn cancelled while it runs must still deliver its terminal event.
func TestCancelledTurnStillEndsForWatchers(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)

	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(nil)
	ls.mu.Lock()
	ls.turnActive = true
	ls.turnId = "tn-early"
	ls.mu.Unlock()
	ls.pumpTurn(ctx, cancel, turnPrompt{turnId: "tn-early"})
	ls.mu.Lock()
	last := ls.events[len(ls.events)-1]
	ls.mu.Unlock()
	if last.Type != "done" || last.TurnId != "tn-early" || !last.Interrupted {
		t.Fatalf("last event = %+v, want an interrupted done for tn-early", last)
	}
	if got := ls.status(); got != serverapi.SessionStatusIdle {
		t.Fatalf("status = %q, want idle", got)
	}

	for range 20 {
		cancelledCtx, cancelRun := context.WithCancel(t.Context())
		cancelRun()
		terminal := false
		for msg := range ls.agent.RunTurnStreaming(cancelledCtx, "hi") {
			if ev, ok := msg.(AgentStreamEvent); ok && (ev.Type == "done" || ev.Type == "error") {
				terminal = true
			}
		}
		if !terminal {
			t.Fatal("a cancelled turn delivered no terminal event")
		}
	}
}

func TestDeferredRemoteControlChoice(t *testing.T) {
	for _, defaultOn := range []bool{false, true} {
		t.Run(fmt.Sprintf("default=%v", defaultOn), func(t *testing.T) {
			rig := newClientTestRig(t)
			noSaveErr(t, settings.SaveCodeRemoteNewSessions(defaultOn))
			runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
			t.Cleanup(runner.Close)
			if runner.RemoteControl() != defaultOn {
				t.Fatal("deferred state does not reflect the owner's default")
			}
			runner.SetRemoteControl(!defaultOn)
			runner.deferredPatch(serverapi.SessionSettingsPatch{Model: new("o:p/m")})
			if err := runner.ensureSession(); err != nil {
				t.Fatal(err)
			}
			if runner.RemoteControl() != !defaultOn {
				t.Fatal("creation discarded the explicit /rc choice")
			}
		})
	}
}

func TestResumeAppliesExplicitRemoteControl(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	for _, enabled := range []bool{true, false} {
		spec := sessionSpec{workspace: rig.ws, resumeId: id, create: serverapi.CreateSessionRequest{RemoteControl: new(enabled)}}
		detail, err := spec.open(t.Context(), newDaemonConn(rig.dial))
		if err != nil {
			t.Fatal(err)
		}
		if detail.RemoteControl != enabled || rig.server.get(id).agent.RemoteControl() != enabled {
			t.Fatalf("resume did not apply --remote=%v", enabled)
		}
	}
}

func TestClientRunnerRemotePolicyUsesDaemon(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	runner.remote = true
	runner.SetRemoteControlNewSessions(true)
	runner.SetRemoteStart(true)
	runner.CycleRemoteCeiling()
	state, err := runner.conn.sessionState(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	policy := state.RemotePolicy
	if !policy.NewSessions || !policy.Start || policy.MaxPermissionMode != "bypass-permissions" {
		t.Fatalf("daemon policy was not updated: %+v", policy)
	}
	runner.SetRemoteCeiling("accept-edits")
	if got := runner.RemoteControlStatus().Ceiling; got != "accept-edits" {
		t.Fatalf("SetRemoteCeiling left the ceiling at %s", got)
	}
	policy = runner.snapshotState().RemotePolicy
	// A different client machine's file must not replace the daemon's cached policy.
	noSaveErr(t, settings.SaveCodeRemoteStart(false))
	noSaveErr(t, settings.SaveCodeRemoteNewSessions(false))
	noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("read-only"))
	if got := runner.RemoteControlStatus(); !got.NewSessions || !got.RemoteStart || got.Ceiling != policy.MaxPermissionMode {
		t.Fatalf("remote policy read the client's file: %+v", got)
	}
}

func TestDeferredRunnerOpensSavedSessionsWithoutChangingDefaults(t *testing.T) {
	rig := newClientTestRig(t)
	id := NewSessionId()
	seedSession(t, id, "saved work")
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, true)
	t.Cleanup(runner.Close)
	result, err := runner.EnableExistingRemoteControl()
	if err != nil || result != (serverapi.EnableExistingResult{Enabled: 1}) {
		t.Fatalf("open existing sessions: %+v, %v", result, err)
	}
	if runner.currentSession() != "" || runner.RemoteControl() || runner.RemoteControlStatus().NewSessions {
		t.Fatal("opening existing sessions changed the pending session or its default")
	}
}

func TestRemotePolicyPatchesRequireLocalOrigin(t *testing.T) {
	_, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	for _, patch := range []serverapi.RemotePolicyPatch{
		{NewSessions: new(true)},
		{Start: new(true)},
		{MaxPermissionMode: new("bypass-permissions")},
	} {
		body, err := json.Marshal(patch)
		if err != nil {
			t.Fatal(err)
		}
		if status, body := do(t, http.MethodPatch, remote.URL+"/v1/remote-policy", bytes.NewReader(body)); status != http.StatusForbidden {
			t.Fatalf("remote patch: %d %s", status, body)
		}
	}
	if policy := loadRemotePolicy(); policy.newSessionsOn || policy.remoteStart || policy.ceiling != permissions.DefaultRemoteCeiling {
		t.Fatalf("rejected request changed policy: %+v", policy)
	}
}

func TestEmptyRemotePolicyPatchWritesNothing(t *testing.T) {
	_, local := newTestServer(t)
	if status, body := do(t, http.MethodPatch, local.URL+"/v1/remote-policy", strings.NewReader("{}")); status != http.StatusOK {
		t.Fatalf("empty patch: %d %s", status, body)
	}
	codePath, err := appdirs.ConfigPath("code.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(codePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an empty patch wrote %s: %v", codePath, err)
	}
}

func TestDeferredRemotePolicyUsesDaemon(t *testing.T) {
	rig := newClientTestRig(t)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, true)
	t.Cleanup(runner.Close)
	runner.SetRemoteControlNewSessions(true)
	runner.SetRemoteStart(true)
	policy, err := runner.conn.remotePolicy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !policy.NewSessions || !policy.Start || !runner.RemoteControl() {
		t.Fatalf("deferred policy not applied: %+v", policy)
	}
	runner.SetRemoteControl(false)
	runner.SetRemoteControlNewSessions(false)
	runner.SetRemoteControlNewSessions(true)
	if runner.RemoteControl() {
		t.Fatal("changing defaults overwrote the explicit /rc off choice")
	}
	if runner.currentSession() != "" {
		t.Fatal("changing machine policy must not create a session")
	}
}

func writeUserCommand(t *testing.T, name, body string) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".claude", "commands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func paletteLists(runner *ClientRunner, name string) bool {
	return slices.ContainsFunc(runner.PaletteCommands(), func(c tui.SlashCommandInfo) bool { return c.Name == name })
}

// A launch that waits for a model lists the built-ins at once, and the user's
// own commands once its session has loaded them.
func TestDeferredLaunchPaletteFillsInWithItsSession(t *testing.T) {
	rig := newClientTestRig(t)
	writeUserCommand(t, "deploy", "Deploy the app.")
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
	t.Cleanup(runner.Close)
	if !paletteLists(runner, "remote-control") || paletteLists(runner, "deploy") {
		t.Fatalf("before the session exists, the palette should hold the built-ins only: %v", runner.PaletteCommands())
	}

	runner.SetModel("o:p/m")
	told := false
	for !told {
		select {
		case msg := <-runner.UIEvents():
			_, told = msg.(tui.CommandsChangedMsg)
		default:
			t.Fatal("creating the session did not tell the TUI its commands changed")
		}
	}
	if !paletteLists(runner, "deploy") {
		t.Fatalf("the palette lacks the user's command once the session exists: %v", runner.PaletteCommands())
	}
}

// The model pick that creates the session is announced once it exists; an effort picked before it is applied without a line.
func TestDeferredLaunchPicksAreAnnouncedOnceTheSessionExists(t *testing.T) {
	rig := newClientTestRig(t)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
	t.Cleanup(runner.Close)
	runner.SetEffort("high")
	runner.SaveEffortPreference("high")
	runner.SetModel("o:p/m")
	runner.SaveModelPreference("o:p/m")

	agent := rig.server.get(runner.SessionId()).agent
	if got, want := announced(agent), []string{"Model: o:p/m"}; !slices.Equal(got, want) {
		t.Fatalf("announced %q, want %q", got, want)
	}
	if agent.Effort() != "high" {
		t.Errorf("effort = %q, want the high picked before the session existed", agent.Effort())
	}
}

// A launch held back in the agents list already has its model, so picking that model again starts the session without a line.
func TestDeferredLaunchRepickOfItsModelSaysNothing(t *testing.T) {
	rig := newClientTestRig(t)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"}, rig.ws, false)
	t.Cleanup(runner.Close)
	runner.SetModel("o:p/m")
	runner.SaveModelPreference("o:p/m")

	if got := announced(rig.server.get(runner.SessionId()).agent); len(got) != 0 {
		t.Fatalf("announced %q, want nothing", got)
	}
}

// webSessionIds lists the sessions the web app shows for the rig's daemon.
func webSessionIds(t *testing.T, rig *clientTestRig) []string {
	t.Helper()
	status, body := remoteRequest(t, rig, http.MethodGet, "/v1/sessions", nil)
	if status != http.StatusOK {
		t.Fatalf("remote listing: %d %s", status, body)
	}
	var rows []serverapi.Session
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.Id
	}
	return ids
}

// `pw agents` and `pw piko -r` open on a picker, in no session: one created at
// launch showed on the web as untitled for as long as the picker stayed up.
func TestPickerLaunchStartsItsSessionOnceTheWindowLeavesThePicker(t *testing.T) {
	for name, spec := range map[string]sessionSpec{
		"pw agents":  {resumePicker: true, agentCenter: true},
		"pw piko -r": {resumePicker: true, create: serverapi.CreateSessionRequest{Effort: "max"}},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newClientTestRig(t)
			noSaveErr(t, settings.SaveCodeModel("o:p/m"))
			noSaveErr(t, settings.SaveCodeRemoteNewSessions(true))
			spec.workspace, spec.create.Workspace = rig.ws, rig.ws
			runner, detail, err := spec.connect(t.Context(), rig.dial, rig.sdk, config.Load(rig.ws))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(runner.Close)
			if detail != nil || runner.SessionId() != "" || !runner.HoldsSession() {
				t.Fatalf("the launch is in session %q, holding one back %v, before the window left the picker", runner.SessionId(), runner.HoldsSession())
			}
			if ids := webSessionIds(t, rig); len(ids) != 0 {
				t.Fatalf("the web lists %v while the window is still on the picker", ids)
			}

			started, err := runner.StartSession()
			if err != nil || !started {
				t.Fatalf("leaving the picker started no session: %v, %v", started, err)
			}
			id := runner.SessionId()
			if rig.server.get(id) == nil || runner.Model() != "o:p/m" || runner.startedSession() != id {
				t.Fatalf("session %q on model %q, remembered as %q; want one live session on the saved model", id, runner.Model(), runner.startedSession())
			}
			if got, want := rig.server.get(id).agent.Effort(), cmp.Or(spec.create.Effort, serverapi.DefaultEffort); got != want {
				t.Errorf("effort = %q, want %q: the level the launch was given, else the default", got, want)
			}
			testwait.Within(t, 5*time.Second, "the web to list the session the window is now in", func() bool {
				return slices.Equal(webSessionIds(t, rig), []string{id})
			})
			if again, err := runner.StartSession(); runner.HoldsSession() || again || err != nil || runner.SessionId() != id {
				t.Fatalf("a second start: %v, %v, session %q; want the first session kept", again, err, runner.SessionId())
			}
		})
	}
}

// `pw piko attach <resource>` names no workspace to create a session in, so creating one at launch refused the launch.
func TestAttachPickerLaunchOpensInNoSession(t *testing.T) {
	rig := newClientTestRig(t)
	noSaveErr(t, settings.SaveCodeModel("o:p/m"))
	saved := rig.newSession(t)
	runner, detail, err := sessionSpec{resumePicker: true, resource: "my-cluster"}.connect(t.Context(), rig.dial, rig.sdk, config.Load(""))
	if err != nil {
		t.Fatalf("the launch was refused before its picker opened: %v", err)
	}
	t.Cleanup(runner.Close)
	if detail != nil || runner.SessionId() != "" {
		t.Fatalf("the launch is in session %q before one was picked", runner.SessionId())
	}
	resumed, err := runner.ResumeSession(t.Context(), saved, false)
	if err != nil {
		t.Fatal(err)
	}
	resumed.StartFeed()
	if runner.SessionId() != saved || runner.HoldsSession() {
		t.Fatalf("picked %q, in %q, still holding one back %v", saved, runner.SessionId(), runner.HoldsSession())
	}
}

// With no model saved the session waits for the model picker, whatever the window opened on.
func TestPickerLaunchWithNoModelWaitsForOne(t *testing.T) {
	rig := newClientTestRig(t)
	spec := sessionSpec{workspace: rig.ws, resumePicker: true, agentCenter: true, create: serverapi.CreateSessionRequest{Workspace: rig.ws}}
	runner, _, err := spec.connect(t.Context(), rig.dial, rig.sdk, config.Load(rig.ws))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)
	if started, err := runner.StartSession(); runner.HoldsSession() || started || err != nil || runner.SessionId() != "" {
		t.Fatalf("start with no model: %v, %v, session %q; want it left for the model picker", started, err, runner.SessionId())
	}
	runner.SetModel("o:p/m")
	if id := runner.SessionId(); id == "" || runner.startedSession() != id {
		t.Fatalf("picking a model created %q, remembered as %q", id, runner.startedSession())
	}
}

// Exit deletes an unused session only when this launch created it.
func TestLaunchRemembersTheSessionItCreatedNotOneItResumed(t *testing.T) {
	rig := newClientTestRig(t)
	fresh := sessionSpec{workspace: rig.ws, create: serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"}}
	runner, detail, err := fresh.connect(t.Context(), rig.dial, rig.sdk, config.Load(rig.ws))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)
	if runner.startedSession() != detail.Id {
		t.Fatalf("remembered %q, want the created session %q", runner.startedSession(), detail.Id)
	}
	resumed, _, err := sessionSpec{workspace: rig.ws, resumeId: detail.Id}.connect(t.Context(), rig.dial, rig.sdk, config.Load(rig.ws))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(resumed.Close)
	if resumed.startedSession() != "" {
		t.Fatalf("a resume remembered %q as its own to delete", resumed.startedSession())
	}
}

// A create whose attach fails leaves the window in no session, so the next trigger has to be able to create one.
func TestAHeldSessionWhoseAttachFailsCanStillStart(t *testing.T) {
	rig := newClientTestRig(t)
	noSaveErr(t, settings.SaveCodeModel("o:p/m"))
	daemon := rig.server.handler()
	var refused atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/attach") && refused.CompareAndSwap(false, true) {
			http.Error(w, "the daemon is busy", http.StatusServiceUnavailable)
			return
		}
		daemon.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	dial := func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	spec := sessionSpec{workspace: rig.ws, resumePicker: true, agentCenter: true, create: serverapi.CreateSessionRequest{Workspace: rig.ws}}
	runner, _, err := spec.connect(t.Context(), dial, rig.sdk, config.Load(rig.ws))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)

	if started, err := runner.StartSession(); started || err == nil || runner.SessionId() != "" {
		t.Fatalf("a start whose attach was refused: %v, %v, session %q; want the refusal and no session", started, err, runner.SessionId())
	}
	if !runner.HoldsSession() {
		t.Fatal("the refused start left the launch with no session to start")
	}
	started, err := runner.StartSession()
	if err != nil || !started || rig.server.get(runner.SessionId()) == nil {
		t.Fatalf("the next start: %v, %v, session %q; want a live session", started, err, runner.SessionId())
	}
	if _, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "hello", nil)); done == nil {
		t.Fatal("the first prompt never finished")
	}
}

// Bypass joins the cycle only of the session that started in it, and a launch still holding its session back has started none.
func TestASessionOpenedInPlaceOfTheLaunchsOwnDoesNotInheritItsBypass(t *testing.T) {
	rig := newClientTestRig(t)
	saved := rig.newSession(t)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, PermissionMode: permissions.ModeBypass.String()}, rig.ws, false)
	t.Cleanup(runner.Close)
	runner.bypassCycle = true
	resumed, err := runner.ResumeSession(t.Context(), saved, false)
	if err != nil {
		t.Fatal(err)
	}
	resumed.StartFeed()
	if runner.bypassCycle {
		t.Error("a session opened before the launch's own existed has bypass in its cycle, which only the launch's own session started in")
	}
}

func forkRig(t *testing.T) (*clientTestRig, string, *ClientRunner) {
	t.Helper()
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	if err := runner.RenameSavedSession(id, "hello"); err != nil {
		t.Fatal(err)
	}
	if _, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "hello", nil)); done == nil {
		t.Fatal("the first turn did not finish")
	}
	return rig, id, runner
}

func savedMessages(t *testing.T, id string) []string {
	t.Helper()
	_, messages, _, err := LoadSession(id)
	if err != nil {
		t.Fatal(err)
	}
	texts := make([]string, len(messages))
	for i, msg := range messages {
		texts[i] = fmt.Sprintf("%s: %v", msg.Role, msg.Content)
	}
	return texts
}

// requireForkAnswered waits for the copy's turn on "go on", run with no client attached.
func requireForkAnswered(t *testing.T, parent, copyID string) {
	t.Helper()
	want := append(savedMessages(t, parent), "user: go on", "assistant: answer")
	testwait.Within(t, 15*time.Second, "the copy's turn to finish with no client attached", func() bool {
		_, messages, _, err := LoadSession(copyID)
		return err == nil && len(messages) == len(want)
	})
	if got := savedMessages(t, copyID); !slices.Equal(got, want) {
		t.Fatalf("the copy holds %q, want %q", got, want)
	}
	if session, _, _, _ := LoadSession(copyID); session.Name != "hello ⑂ go on" {
		t.Errorf("the copy is named %q", session.Name)
	}
}

const forkedOnGoOn = `⑂ Forked this conversation into "hello ⑂ go on", which is working on your prompt in this same checkout, since it isn't in a git repository.`

func TestForkSessionStartsTheCopyOnItsPrompt(t *testing.T) {
	_, id, runner := forkRig(t)
	before := savedMessages(t, id)

	res, err := runner.ForkSession("go on", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != forkedOnGoOn {
		t.Errorf("output = %q, want %q", res.Output, forkedOnGoOn)
	}
	requireForkAnswered(t, id, res.Id)
	if runner.SessionId() != id || !slices.Equal(savedMessages(t, id), before) {
		t.Error("forking changed this window's session")
	}
}

func TestForkSessionWithoutAPromptLeavesTheCopyIdle(t *testing.T) {
	rig, id, runner := forkRig(t)

	for _, prompt := range []string{"", " \n"} {
		res, err := runner.ForkSession(prompt, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want := "⑂ Forked this conversation into a new session in this same checkout, since it isn't in a git repository."; res.Output != want {
			t.Errorf("fork %q: output = %q, want %q", prompt, res.Output, want)
		}
		if rig.server.get(res.Id) != nil {
			t.Errorf("fork %q: a copy with no prompt was started", prompt)
		}
		if got, want := savedMessages(t, res.Id), savedMessages(t, id); !slices.Equal(got, want) {
			t.Errorf("fork %q: the copy holds %q, want %q", prompt, got, want)
		}
	}
}

// A fork while a turn runs copies the conversation up to the last reply at once, and leaves the turn running.
func TestForkMidTurnCopiesUpToTheLastReply(t *testing.T) {
	release := make(chan struct{})
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		body, _ := io.ReadAll(r.Body)
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		if !bytes.Contains(body, []byte("second question")) {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"first answer\"}}]}\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
			fmt.Fprint(w, "data: [DONE]\n\n")
		}
	}))
	t.Cleanup(modelSrv.Close)
	rig := newClientTestRigWithModel(t, modelSrv.URL)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	if err := runner.RenameSavedSession(id, "hello"); err != nil {
		t.Fatal(err)
	}
	drainTurn(t, runner.RunTurnStreaming(t.Context(), "first question", nil))
	lastReply := savedMessages(t, id)
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	// Ahead of the daemon's shutdown, which would wait out a model call still parked here.
	t.Cleanup(finish)

	turn := runner.RunTurnStreaming(t.Context(), "second question", nil)
	deadline := time.After(15 * time.Second)
	for streaming := false; !streaming; {
		select {
		case evt, ok := <-turn:
			if !ok {
				t.Fatal("the second turn ended before the fork")
			}
			ev, _ := evt.(wireEvent)
			streaming = ev.ev.Type == "chunk"
		case <-deadline:
			t.Fatal("the second turn never streamed")
		}
	}

	if res, err := runner.BranchSession(); err == nil || res.Id != "" {
		t.Fatalf("/branch during a turn = %+v, %v; want no partial copy", res, err)
	}
	res, err := runner.ForkSession("", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "without the turn still running here") {
		t.Errorf("output = %q, want it to say the running turn stays out", res.Output)
	}
	if got := savedMessages(t, res.Id); !slices.Equal(got, lastReply) {
		t.Errorf("the copy holds %q, want the conversation up to the last reply, %q", got, lastReply)
	}
	finish()
	if _, done := drainTurn(t, turn); done == nil {
		t.Fatal("the turn the fork left running did not finish")
	}
}

// A session dropped for a lost lease may already be another holder's, so the
// fork copies its header as saved rather than writing it first.
func TestForkLeavesAClosedSessionsHeaderAlone(t *testing.T) {
	rig, id, runner := forkRig(t)
	runner.SetPermissionModeByName(t.Context(), "read-only")
	ls := rig.server.get(id)
	ls.mu.Lock()
	ls.closed = true
	ls.mu.Unlock()
	t.Cleanup(func() {
		ls.mu.Lock()
		ls.closed = false
		ls.mu.Unlock()
	})

	if _, err := runner.ForkSession("", nil); err != nil {
		t.Fatal(err)
	}
	if session, _, _, _ := LoadSession(id); session.PermissionMode == "read-only" {
		t.Error("the fork wrote a closed session's header")
	}
}

// The web composer sends /fork through /commands, which runs the same fork.
func TestForkCommandForksAsTheTUIDoes(t *testing.T) {
	_, id, runner := forkRig(t)

	out, err := runner.HandleSlashCommand(t.Context(), "fork", "go on")
	if err != nil {
		t.Fatal(err)
	}
	if out != forkedOnGoOn {
		t.Fatalf("output = %q, want %q", out, forkedOnGoOn)
	}
	sessions, err := runner.AgentSessions()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(sessions, func(s tui.SessionInfo) bool { return s.Name == "hello ⑂ go on" })
	if i < 0 {
		t.Fatalf("no copy listed: %+v", sessions)
	}
	requireForkAnswered(t, id, sessions[i].Id)
}

func TestForkCommandWithNothingSaidCopiesNothing(t *testing.T) {
	rig := newClientTestRig(t)
	runner := rig.runner(t, rig.newSession(t))
	dir, err := SessionDir()
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadDir(dir)

	out, err := runner.HandleSlashCommand(t.Context(), "fork", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Nothing to fork yet. Send a message first."; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	if after, _ := os.ReadDir(dir); len(after) != len(before) {
		t.Errorf("the store went from %d entries to %d", len(before), len(after))
	}
}

// A remote origin's prompt reaches the copy as its message would: the copy
// keeps the parent's remote control and mode, so it starts below the ceiling
// and is refused above it.
func TestRemoteForkPromptAnswersToTheCeiling(t *testing.T) {
	for _, c := range []struct {
		mode    string
		started bool
	}{
		{"read-only", true},
		{"bypass-permissions", false},
	} {
		t.Run(c.mode, func(t *testing.T) {
			rig, id, runner := forkRig(t)
			rig.server.get(id).agent.SetRemoteControl(true)
			runner.SetPermissionModeByName(t.Context(), c.mode)

			status, body := remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+id+"/fork", serverapi.ForkRequest{Prompt: "go on"})
			if status != http.StatusOK {
				t.Fatalf("remote fork = %d %s", status, body)
			}
			var res serverapi.ForkResponse
			if err := json.Unmarshal(body, &res); err != nil {
				t.Fatal(err)
			}
			if session, _, _, _ := LoadSession(res.Id); !session.RemoteControl || session.PermissionMode != c.mode {
				t.Errorf("the copy is at %q with remote control %v, want its parent's %q and on", session.PermissionMode, session.RemoteControl, c.mode)
			}
			if c.started {
				requireForkAnswered(t, id, res.Id)
				return
			}
			if !strings.HasPrefix(res.Output, "⑂ Forked this conversation into a new session ") || !strings.Contains(res.Output, " Your prompt could not be sent to the copy: ") {
				t.Errorf("output = %q, want the ceiling's refusal", res.Output)
			}
			if got, want := savedMessages(t, res.Id), savedMessages(t, id); !slices.Equal(got, want) {
				t.Errorf("a copy above the ceiling ran: %q", got)
			}
		})
	}
}

// Before a model is chosen there is no session to load skills, which /skills says rather than listing none.
func TestDeferredLaunchSkillsWaitForAModel(t *testing.T) {
	rig := newClientTestRig(t)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
	t.Cleanup(runner.Close)
	if _, err := runner.SkillsStatus(t.Context()); err == nil || !strings.Contains(err.Error(), "model is chosen") {
		t.Fatalf("before the session exists, skills fail with %v, want a word on choosing a model", err)
	}
	runner.SetModel("o:p/m")
	if _, err := runner.SkillsStatus(t.Context()); err != nil {
		t.Fatalf("skills still fail once the session exists: %v", err)
	}
}

func TestResumingBeforeAModelIsChosenDrivesTheResumedSession(t *testing.T) {
	rig := newClientTestRig(t)
	writeUserCommand(t, "deploy", "Deploy the app.")
	id := rig.newSession(t)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
	t.Cleanup(runner.Close)
	resumed, err := runner.ResumeSession(t.Context(), id, false)
	if err != nil {
		t.Fatal(err)
	}
	resumed.StartFeed()
	if !paletteLists(runner, "deploy") {
		t.Fatalf("the palette lacks the resumed session's command: %v", runner.PaletteCommands())
	}
	drainTurn(t, runner.RunTurnStreaming(t.Context(), "hello", nil))
	if got := runner.currentSession(); got != id {
		t.Fatalf("the first prompt went to a new session %s, not the resumed %s", got, id)
	}
}

// A window that switches sessions mid-turn lets go of the turn, and the TUI's
// cancel of it then stops nothing: the session keeps running it.
func TestSwitchingSessionsLeavesTheOutgoingTurnRunning(t *testing.T) {
	release := make(chan struct{})
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(modelSrv.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	rig := newClientTestRigWithModel(t, modelSrv.URL)
	outgoing, next := rig.newSession(t), rig.newSession(t)
	runner := rig.runner(t, outgoing)
	conn := newDaemonConn(rig.dial)

	ctx, cancel := context.WithCancel(t.Context())
	runner.RunTurnStreaming(ctx, "hello", nil)
	testwait.Within(t, 5*time.Second, "the outgoing turn runs", func() bool {
		detail, err := conn.sessionDetail(t.Context(), outgoing)
		return err == nil && detail.Status == serverapi.SessionStatusRunning
	})
	resumed, err := runner.ResumeSession(t.Context(), next, false)
	if err != nil {
		t.Fatal(err)
	}
	resumed.StartFeed()
	cancel()
	testwait.Never(t, 200*time.Millisecond, "the switch's cancel stops the outgoing turn", func() bool {
		detail, err := conn.sessionDetail(t.Context(), outgoing)
		return err != nil || detail.Status != serverapi.SessionStatusRunning
	})
	close(release)
	testwait.Within(t, 5*time.Second, "the outgoing turn finishes on its own", func() bool {
		detail, err := conn.sessionDetail(t.Context(), outgoing)
		return err == nil && detail.Status != serverapi.SessionStatusRunning
	})
}

func TestClientRunnerSkipsModesAnOlderDaemonLacks(t *testing.T) {
	rig := newClientTestRig(t)
	runner := rig.runner(t, rig.newSession(t))
	if !runner.acceptsMode(permissions.ModeAuto) {
		t.Fatal("this daemon reports auto mode")
	}

	runner.modes = serverapi.LegacyPermissionModes
	if got := runner.nextMode(permissions.ModeAcceptEdits, false); got != permissions.ModePlan {
		t.Errorf("accept-edits cycles to %v on a daemon without auto, want plan", got)
	}
	if got := runner.nextMode(permissions.ModeAcceptEdits, true); got != permissions.ModeBypass {
		t.Errorf("the ceiling cycles to %v on a daemon without auto, want bypass-permissions", got)
	}
	if got := runner.approvalMode("auto"); got != "accept-edits" {
		t.Errorf("a plan approved into auto answers %q on a daemon without it, want accept-edits", got)
	}
	if got := runner.approvalMode("accept-edits"); got != "accept-edits" {
		t.Errorf("approvalMode(accept-edits) = %q", got)
	}
}

func TestClientRunnerResumingBypassKeepsItInTheCycle(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	if runner.bypassCycle {
		t.Fatal("a session that never ran in bypass keeps it out of the cycle")
	}
	runner.SetPermissionModeByName(t.Context(), permissions.ModeBypass.String())
	if _, _, err := runner.attach(id, false); err != nil {
		t.Fatal(err)
	}
	if !runner.bypassCycle {
		t.Error("reopening a bypass session keeps bypass in the cycle")
	}
}

func TestClientRunnerBypassStaysWithItsSession(t *testing.T) {
	rig := newClientTestRig(t)
	bypassed := rig.newSession(t)
	runner := rig.runner(t, bypassed)
	runner.SetPermissionModeByName(t.Context(), permissions.ModeBypass.String())
	if _, _, err := runner.attach(bypassed, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runner.attach(rig.newSession(t), false); err != nil {
		t.Fatal(err)
	}
	if runner.bypassCycle {
		t.Error("a session opened after a bypass one keeps bypass out of its cycle")
	}

	runner.bypassLaunch = true
	if _, _, err := runner.attach(rig.newSession(t), false); err != nil {
		t.Fatal(err)
	}
	if !runner.bypassCycle {
		t.Error("a launch with --dangerously-skip-permissions keeps bypass in every session's cycle")
	}
}

func TestALaunchInBypassKeepsItOnceItsSessionExists(t *testing.T) {
	rig := newClientTestRig(t)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, PermissionMode: permissions.ModeBypass.String()}, rig.ws, false)
	t.Cleanup(runner.Close)
	runner.bypassCycle = true
	runner.SetPermissionModeByName(t.Context(), permissions.ModeReadOnly.String())
	runner.SetModel("o:p/m")
	if runner.currentSession() == "" {
		t.Fatal("choosing a model creates the launch's session")
	}
	if !runner.bypassCycle {
		t.Error("a launch that started in bypass keeps it in the cycle of the session its first prompt creates")
	}
}

// A feed that dials a session's id after a /clear moved it, as a window does when its first dial or a reconnect lands late, still reaches the session and learns its new id.
func TestAFeedDialedAfterAClearStillReachesTheSession(t *testing.T) {
	rig := newClientTestRig(t)
	oldId := rig.newSession(t)
	ls := rig.server.get(oldId)
	ls.mu.Lock()
	cursor := ls.seq
	ls.mu.Unlock()
	newId, _, err := rig.server.clearLive(t.Context(), ls, "", nil)
	if err != nil {
		t.Fatal(err)
	}

	if rig.server.hosting(oldId, 0) != nil {
		t.Error("a viewer opening the cleared conversation from its transcript is moved to the session that replaced it")
	}
	conn, err := newDaemonConn(rig.dial).dialEvents(t.Context(), oldId, cursor)
	if err != nil {
		t.Fatalf("dialing the cleared id: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		var ev serverapi.StreamEvent
		if err := conn.ReadJSON(&ev); err != nil {
			t.Fatalf("the feed on the cleared id ended before its cleared event: %v", err)
		}
		if ev.Type == serverapi.EventCleared {
			if ev.NewId != newId {
				t.Errorf("cleared event names %q, want %q", ev.NewId, newId)
			}
			break
		}
	}

	ls.dropSelfHoldingClaim("test")
	if rig.server.hosting(oldId, cursor) != nil {
		t.Error("the cleared id still leads to a session that is no longer hosted")
	}
	rig.server.mu.Lock()
	_, remembered := rig.server.clearedTo[oldId]
	rig.server.mu.Unlock()
	if remembered {
		t.Error("the cleared id still holds a session that is no longer hosted")
	}
}

// A cleared conversation resumed under its own id no longer leads to the session that replaced it, even once it stops being hosted.
func TestAResumedClearedIdNoLongerLeadsToItsReplacement(t *testing.T) {
	rig := newClientTestRig(t)
	oldId := rig.newSession(t)
	if _, _, err := rig.server.clearLive(t.Context(), rig.server.get(oldId), "", nil); err != nil {
		t.Fatal(err)
	}
	resumed, err := rig.server.ensureLive(oldId, rig.ws, false)
	if err != nil {
		t.Fatal(err)
	}
	resumed.dropSelfHoldingClaim("test")
	if rig.server.hosting(oldId, 1) != nil {
		t.Error("a feed on the resumed conversation's id reaches the session its earlier clear moved to")
	}
}

// A watcher handed over to a session that a /clear then moved lets go of it on leaving, even once the cleared id is resumed.
func TestAHandedOverWatcherLeavesTheSessionAClearMovedOffItsId(t *testing.T) {
	rig := newClientTestRig(t)
	oldId := rig.newSession(t)
	rig.server.get(oldId).dropSelf("test")
	_, _, unwatch := rig.server.watchSession(oldId, 0)
	ls, err := rig.server.ensureLive(oldId, rig.ws, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rig.server.clearLive(t.Context(), ls, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.server.ensureLive(oldId, rig.ws, false); err != nil {
		t.Fatal(err)
	}

	unwatch()
	ls.mu.Lock()
	watchers := len(ls.watchers)
	ls.mu.Unlock()
	if watchers != 0 {
		t.Errorf("the cleared session still holds %d watchers that left, which keep it from ever going idle", watchers)
	}
}

// A clear a window's previous feed was still delivering when the window opened another session leaves that session in place.
func TestAClearOfASessionTheWindowLeftDoesNotMoveIt(t *testing.T) {
	rig := newClientTestRig(t)
	runner := rig.runner(t, rig.newSession(t))
	runner.mu.Lock()
	superseded := runner.pump
	runner.mu.Unlock()
	opened := rig.newSession(t)
	if _, _, err := runner.attach(opened, false); err != nil {
		t.Fatal(err)
	}

	superseded.dispatch(serverapi.StreamEvent{Type: serverapi.EventCleared, Seq: 1 << 62, NewId: NewSessionId()})
	if got := runner.SessionId(); got != opened {
		t.Errorf("the window moved to %q, the conversation that replaced the session it left, instead of staying on %q", got, opened)
	}
}

// A window's feed follows its session across a /clear, so a reconnect after the mapping on the daemon is gone still reaches it.
func TestAWindowsFeedRedialsTheIdAClearMovedItTo(t *testing.T) {
	rig := newClientTestRig(t)
	runner := rig.runner(t, rig.newSession(t))
	if _, err := runner.HandleSlashCommand(t.Context(), "clear", ""); err != nil {
		t.Fatal(err)
	}
	newId := runner.SessionId()
	if _, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "hello", nil)); done == nil {
		t.Fatal("the cleared session's first turn never finished")
	}

	rig.server.get(newId).dropSelf("test")
	if _, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "again", nil)); done == nil {
		t.Error("a turn on the cleared session never reached the window whose feed reconnected once the daemon stopped hosting it")
	}
}

// A window that redials a cleared id after the clear's event aged out of the buffer is handed the latest clear behind the truncation marker, so it follows every clear since to the session's current id.
func TestAWindowRedialingPastAnAgedOutClearMovesToTheNewId(t *testing.T) {
	for name, clears := range map[string]int{"one clear": 1, "two clears": 2} {
		t.Run(name, func(t *testing.T) {
			rig := newClientTestRig(t)
			oldId := rig.newSession(t)
			ls := rig.server.get(oldId)
			runner := rig.runner(t, oldId)
			runner.mu.Lock()
			pump := runner.pump
			runner.mu.Unlock()
			pump.stop()
			pump.mu.Lock()
			cursor := pump.cursor
			pump.mu.Unlock()

			var newId string
			for range clears {
				id, _, err := rig.server.clearLive(t.Context(), ls, "", nil)
				if err != nil {
					t.Fatal(err)
				}
				newId = id
			}
			for range eventBufferCap + 1 {
				ls.emit(serverapi.StreamEvent{Type: serverapi.EventHistoryChanged})
			}

			redial := newEventPump(runner, oldId, cursor)
			runner.mu.Lock()
			runner.pump = redial
			runner.mu.Unlock()
			redial.start(&serverapi.SessionDetail{})
			testwait.Within(t, 10*time.Second, "the redialed window to adopt the new id", func() bool {
				return runner.SessionId() == newId
			})
		})
	}
}

// The latest clear is replayed once: a feed whose cursor the buffer still covers gets it in sequence and no copy.
func TestAFollowedFeedGetsAClearStillBufferedOnce(t *testing.T) {
	rig := newClientTestRig(t)
	oldId := rig.newSession(t)
	ls := rig.server.get(oldId)
	ls.emit(serverapi.StreamEvent{Type: serverapi.EventHistoryChanged})
	ls.mu.Lock()
	cursor := ls.seq
	ls.mu.Unlock()
	if _, _, err := rig.server.clearLive(t.Context(), ls, "", nil); err != nil {
		t.Fatal(err)
	}
	_, replay, unwatch := rig.server.watchSession(oldId, cursor)
	defer unwatch()
	cleared := 0
	for _, ev := range replay {
		if ev.Type == serverapi.EventCleared {
			cleared++
		}
	}
	if cleared != 1 {
		t.Errorf("replay = %+v, want the clear exactly once", replay)
	}
}

// The terminal tries an upload again only when its connection failed, which it tells from the session's refusal by the error.
func TestImageUploadTellsALostConnectionFromARefusal(t *testing.T) {
	rig := newClientTestRig(t)
	var down atomic.Bool
	runner, _, err := NewClientRunner(t.Context(), func(ctx context.Context) (net.Conn, error) {
		if down.Load() {
			return nil, errors.New("remote proxy exited: gone")
		}
		return rig.dial(ctx)
	}, rig.sdk, rig.newSession(t), rig.ws, true)
	require.NoError(t, err)
	t.Cleanup(runner.Close)

	var lost *url.Error
	_, err = runner.SaveImageAttachment(1, nil, "image/png")
	require.EqualError(t, err, "image data is required")
	require.NotErrorAs(t, err, &lost)

	down.Store(true)
	runner.conn.http.CloseIdleConnections()
	_, err = runner.SaveImageAttachment(1, []byte("image"), "image/png")
	require.ErrorAs(t, err, &lost)
	require.EqualError(t, lost.Err, "remote proxy exited: gone")
}

// Some of what an upload is answered with passes: a session that moves between daemons, a reply cut off. The path means nothing to a session on another machine, so Enter tries the upload again.
func TestEnterSendsAnImageWhoseUploadFirstFailed(t *testing.T) {
	image := filepath.Join(t.TempDir(), "shot.png")
	writeTestPNG(t, image)
	for name, answer := range map[string]http.HandlerFunc{
		"moving between daemons": func(w http.ResponseWriter, _ *http.Request) {
			problem.Write(w, problems.LiveElsewhere.New("the piko daemon running this session did not answer; try again"))
		},
		"reply cut off": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"path":`)
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var sent []string
			rig, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
				mu.Lock()
				defer mu.Unlock()
				sent = append(sent, request.Body)
				return workflowReply{Text: "seen"}
			})
			target, err := url.Parse("http://daemon")
			require.NoError(t, err)
			forward := httputil.NewSingleHostReverseProxy(target)
			forward.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return rig.dial(ctx) }}
			var uploads atomic.Int32
			between := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/images") && uploads.Add(1) == 1 {
					answer(w, r)
					return
				}
				forward.ServeHTTP(w, r)
			}))
			t.Cleanup(between.Close)
			runner, _, err := NewClientRunner(t.Context(), func(ctx context.Context) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", between.Listener.Addr().String())
			}, rig.sdk, ls.id, rig.ws, true)
			require.NoError(t, err)
			t.Cleanup(runner.Close)

			var window tea.Model = tui.NewFullscreenModel(tui.Config{Ctx: t.Context(), Agent: runner})
			window, _ = window.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
			window, _ = window.Update(tea.PasteMsg{Content: "see " + image + " "})
			window, _ = window.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
			require.EqualValues(t, 1, uploads.Load(), "a key doesn't send again what the session refused")
			_, send := window.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			runCommands(send)
			testwait.For(t, "the model to be asked", func() bool {
				mu.Lock()
				defer mu.Unlock()
				return len(sent) > 0
			})
			awaitTurnsSettled(t, ls)
			mu.Lock()
			defer mu.Unlock()
			require.Contains(t, sent[0], "data:image/png")
			require.NotContains(t, sent[0], image)
		})
	}
}

// A daemon that starts again loads no session until something is sent to one, and an image dropped into a window on another machine is sent before its message.
func TestImageDroppedAfterTheDaemonRestartsReachesTheModel(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	rig, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
		mu.Lock()
		defer mu.Unlock()
		if !strings.Contains(request.Body, namingMarker) {
			sent = append(sent, request.Body)
		}
		return workflowReply{Text: "seen"}
	})
	image := filepath.Join(t.TempDir(), "shot.png")
	writeTestPNG(t, image)
	d := newStoppableDaemon(t, rig)
	runner := d.runner(t, ls.id)
	// The proxy a window on another machine connects through starts the daemon, not the window.
	start := runner.startDaemon
	runner.remote, runner.startDaemon, runner.daemonStopped = true, nil, nil
	d.stop()
	require.NoError(t, start(t.Context()))
	conn := newDaemonConn(d.dial)
	_, err := conn.permissionRules(t.Context(), ls.id, "")
	require.True(t, daemonErrStatus(err, http.StatusNotFound), "want the session not live, got %v", err)

	var window tea.Model = tui.NewFullscreenModel(tui.Config{Ctx: t.Context(), Agent: runner})
	window, _ = window.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	window, _ = window.Update(tea.PasteMsg{Content: "see " + image + " "})
	_, send := window.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	runCommands(send)

	testwait.For(t, "the turn to end", func() bool {
		detail, err := conn.sessionDetail(t.Context(), ls.id)
		return err == nil && detail.Status != serverapi.SessionStatusRunning && slices.ContainsFunc(detail.History, func(item serverapi.HistoryItem) bool { return item.Text == "seen" })
	})
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, sent, 1)
	require.Equal(t, 1, strings.Count(sent[0], "data:image/png"))
	require.NotContains(t, sent[0], image)
}

func runCommands(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, next := range batch {
			runCommands(next)
		}
	}
}
