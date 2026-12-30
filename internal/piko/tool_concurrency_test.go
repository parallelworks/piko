package piko

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// overlapTool is a read-only stub: it marks its start, then waits for another call's start, which only a call running
// alongside it can give.
type overlapTool struct {
	name    string
	started chan struct{}
	await   <-chan struct{}
	within  time.Duration
	run     func(context.Context) (string, error)
}

func (t overlapTool) Name() string               { return t.name }
func (t overlapTool) Description() string        { return t.name }
func (t overlapTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (t overlapTool) ConcurrencySafe() bool      { return true }
func (t overlapTool) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	if t.started != nil {
		close(t.started)
	}
	if t.run != nil {
		return t.run(ctx)
	}
	if t.await == nil {
		return t.name, nil
	}
	select {
	case <-t.await:
		return t.name + " ran alongside", nil
	case <-time.After(t.within):
		return t.name + " ran alone", nil
	}
}

func toolCall(id, name string) parallelworks.ToolCall {
	return parallelworks.ToolCall{ID: new(id), Function: parallelworks.FunctionCall{Name: name, Arguments: `{}`}}
}

// stubTool is a tool that isn't read-only, running run.
type stubTool struct {
	name string
	run  func(context.Context) (string, error)
}

func (t stubTool) Name() string               { return t.name }
func (t stubTool) Description() string        { return t.name }
func (t stubTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (t stubTool) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	return t.run(ctx)
}

func messageTexts(a *Agent) []string {
	var got []string
	for _, m := range a.Messages() {
		got = append(got, chatcontent.Text(m.Content))
	}
	return got
}

// Read-only calls run together. Each ends as it finishes, the second first here, and
// the results join the conversation in the calls' order.
func TestReadOnlyCallsRunTogetherAndEndAsTheyFinish(t *testing.T) {
	bEnded := make(chan struct{})
	a := dispatchTestAgent(t, ToolRegistryConfig{ExtraTools: []ToolImpl{
		overlapTool{name: "ReadA", await: bEnded, within: 5 * time.Second},
		overlapTool{name: "ReadB"},
		echoTool{},
	}})
	var events []string
	emit := turnEmitter{
		onToolStart: func(name, _, _ string) { events = append(events, "start "+name) },
		onToolEnd: func(name, _, _, _ string, _ bool) {
			events = append(events, "end "+name)
			if name == "ReadB" {
				close(bEnded)
			}
		},
	}

	a.dispatchToolCalls(t.Context(), []parallelworks.ToolCall{toolCall("a", "ReadA"), toolCall("b", "ReadB"), toolCall("e", "Echo")}, emit)

	if want := []string{"ReadA ran alongside", "ReadB", "echoed"}; !slices.Equal(messageTexts(a), want) {
		t.Errorf("results = %q, want %q", messageTexts(a), want)
	}
	if want := []string{"start ReadA", "start ReadB", "end ReadB", "end ReadA", "start Echo", "end Echo"}; !slices.Equal(events, want) {
		t.Errorf("events = %q, want %q", events, want)
	}
}

// However many read-only calls a reply makes, they all run together.
func TestManyReadOnlyCallsRunTogether(t *testing.T) {
	const n = 12
	var started atomic.Int32
	all := make(chan struct{})
	a := dispatchTestAgent(t, ToolRegistryConfig{ExtraTools: []ToolImpl{
		overlapTool{name: "Read", run: func(context.Context) (string, error) {
			if started.Add(1) == n {
				close(all)
			}
			select {
			case <-all:
				return "together", nil
			case <-time.After(5 * time.Second):
				return "held back", nil
			}
		}},
	}})
	calls := make([]parallelworks.ToolCall, n)
	for i := range calls {
		calls[i] = toolCall(strconv.Itoa(i), "Read")
	}

	a.dispatchToolCalls(t.Context(), calls, turnEmitter{})

	if want := slices.Repeat([]string{"together"}, n); !slices.Equal(messageTexts(a), want) {
		t.Errorf("results = %q, want %q", messageTexts(a), want)
	}
}

// A call that isn't read-only runs alone, so the reads on either side of it never overlap.
func TestACallThatIsNotReadOnlySeparatesReads(t *testing.T) {
	bStarted := make(chan struct{})
	a := dispatchTestAgent(t, ToolRegistryConfig{ExtraTools: []ToolImpl{
		overlapTool{name: "ReadA", await: bStarted, within: 100 * time.Millisecond},
		overlapTool{name: "ReadB", started: bStarted},
		echoTool{},
	}})

	a.dispatchToolCalls(t.Context(), []parallelworks.ToolCall{toolCall("a", "ReadA"), toolCall("e", "Echo"), toolCall("b", "ReadB")}, turnEmitter{})

	if want := []string{"ReadA ran alone", "echoed", "ReadB"}; !slices.Equal(messageTexts(a), want) {
		t.Errorf("results = %q, want %q", messageTexts(a), want)
	}
}

// A declined call that stops the turn cuts the calls running alongside it, which get its rejection, as the batch's
// later calls do.
func TestACallThatStopsTheTurnCutsTheCallsAlongsideIt(t *testing.T) {
	declining := make(chan struct{})
	a := dispatchTestAgent(t, ToolRegistryConfig{ExtraTools: []ToolImpl{
		overlapTool{name: "Wait", run: func(ctx context.Context) (string, error) {
			close(declining)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(5 * time.Second):
				return "never cut", nil
			}
		}},
		overlapTool{name: "Decline", run: func(context.Context) (string, error) {
			<-declining
			return "", &approval.Rejection{}
		}},
		echoTool{},
	}})

	_, stopped, _ := a.dispatchToolCalls(t.Context(), []parallelworks.ToolCall{toolCall("w", "Wait"), toolCall("d", "Decline"), toolCall("e", "Echo")}, turnEmitter{})

	rejected := serverapi.RejectedToolUse("")
	if want := []string{rejected, rejected, rejected}; !slices.Equal(messageTexts(a), want) {
		t.Errorf("results = %q, want every call to carry the rejection", messageTexts(a))
	}
	if !stopped {
		t.Error("the declined call didn't stop the turn")
	}
}

// A panic in a call running alongside others is that call's error, not the daemon's end.
func TestAPanicInACallRunningAlongsideOthersIsItsError(t *testing.T) {
	a := dispatchTestAgent(t, ToolRegistryConfig{ExtraTools: []ToolImpl{
		overlapTool{name: "Boom", run: func(context.Context) (string, error) { panic("boom") }},
		overlapTool{name: "ReadB"},
	}})

	a.dispatchToolCalls(t.Context(), []parallelworks.ToolCall{toolCall("x", "Boom"), toolCall("b", "ReadB")}, turnEmitter{})

	if want := []string{"Error: Boom panicked: boom", "ReadB"}; !slices.Equal(messageTexts(a), want) {
		t.Errorf("results = %q, want %q", messageTexts(a), want)
	}
}

// The prompt a call waits at lasts only as long as the call.
func TestAPromptEndsWithItsCall(t *testing.T) {
	events := make(chan any, 1)
	confirm := turnConfirmFunc(t.Context(), events, func(context.Context, string, string, approval.Answer) {})
	callCtx, cut := context.WithCancelCause(t.Context())
	got := make(chan approval.Answer, 1)
	go func() { got <- confirm(callCtx, "GlobSearch", "GlobSearch /data/", outsideFileConfirmReason) }()

	if req := (<-events).(confirmRequestMsg); req.Call != callCtx {
		t.Fatal("the prompt doesn't name the call it lasts for")
	}
	cut(turnstop.ErrCallWithdrawn)
	select {
	case r := <-got:
		if r.Allowed {
			t.Error("a withdrawn prompt allowed its call")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the prompt outlived its call")
	}
}

// The daemon takes a withdrawn call's prompt down, so nobody is left answering it.
func TestTheDaemonWithdrawsAPromptWhoseCallEnded(t *testing.T) {
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	callCtx, cut := context.WithCancel(t.Context())
	result := make(chan approval.Answer, 1)
	go ls.bridgeConfirm(confirmRequestMsg{Tool: "GlobSearch", Command: "GlobSearch /data/", Reason: outsideFileConfirmReason, CallId: "call_g", Result: result, Call: callCtx})
	testwait.Within(t, 5*time.Second, "an approval to be pending", func() bool { return len(ls.pendingApprovals()) > 0 })

	cut()

	if r := <-result; r.Allowed {
		t.Fatal("a withdrawn prompt allowed its call")
	}
	testwait.Within(t, 5*time.Second, "the approval to be withdrawn", func() bool { return len(ls.pendingApprovals()) == 0 })
}

// A withdrawn call's prompt records no decision: the daemon's answer to a prompt it took down isn't a person's.
func TestAWithdrawnPromptRecordsNoDecision(t *testing.T) {
	events := make(chan any, 1)
	remembered := false
	confirm := turnConfirmFunc(t.Context(), events, func(context.Context, string, string, approval.Answer) { remembered = true })
	callCtx, cut := context.WithCancelCause(t.Context())
	got := make(chan approval.Answer, 1)
	go func() { got <- confirm(callCtx, "GlobSearch", "GlobSearch /data/", outsideFileConfirmReason) }()
	req := (<-events).(confirmRequestMsg)

	cut(turnstop.ErrCallWithdrawn)
	req.Result <- approval.Answer{}

	if r := <-got; r.Allowed {
		t.Error("a withdrawn prompt allowed its call")
	}
	if remembered {
		t.Error("the withdrawn prompt recorded a decision nobody made")
	}
}

func TestOnlyReadOnlyToolsRunConcurrently(t *testing.T) {
	a := dispatchTestAgent(t, ToolRegistryConfig{})
	for name, want := range map[string]bool{
		"ReadFile": true, "GlobSearch": true, "GrepSearch": true, "WebFetch": true,
		"Bash": false, "EditFile": false, "WriteFile": false, "TodoWrite": false, "Task": false,
	} {
		if got := a.currentTools().concurrent(name); got != want {
			t.Errorf("concurrent(%s) = %v, want %v", name, got, want)
		}
	}
}

// A shell command that only inspects runs alongside other read-only calls; one that may write, or that runs in the
// background, sets its environment or leaves the sandbox, runs alone.
func TestReadOnlyShellCommandsRunConcurrently(t *testing.T) {
	a := dispatchTestAgent(t, ToolRegistryConfig{})
	for args, want := range map[string]bool{
		`{"command":"ls -la"}`:                              true,
		`{"command":"git log --oneline -3"}`:                true,
		`{"command":"cat a.txt | head -5"}`:                 true,
		`{"command":"ls","workdir":"src","timeout":5000}`:   true,
		`{"command":"ls > out.txt"}`:                        false,
		`{"command":"rm -rf build"}`:                        false,
		`{"command":"go test ./..."}`:                       false,
		`{"command":"ls","run_in_background":true}`:         false,
		`{"command":"ls","env":{"PATH":"/tmp"}}`:            false,
		`{"command":"ls","dangerouslyDisableSandbox":true}`: false,
		`{"command":"  "}`:                                  false,
		`{}`:                                                false,
		`not json`:                                          false,
	} {
		if got := a.currentTools().concurrentCall("Bash", json.RawMessage(args)); got != want {
			t.Errorf("concurrentCall(Bash %s) = %v, want %v", args, got, want)
		}
	}
}
