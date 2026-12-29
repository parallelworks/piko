package piko

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
)

// capturePipe runs fn with one of the process's standard streams redirected to
// a pipe and returns what it printed.
func capturePipe(t *testing.T, stream **os.File, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := *stream
	*stream = w
	defer func() { *stream = orig }()
	done := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(r)
		r.Close()
		done <- string(data)
	}()
	fn()
	w.Close()
	*stream = orig
	return <-done
}

// captureStdout runs fn with os.Stdout redirected to a pipe and returns what
// it printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	return capturePipe(t, &os.Stdout, fn)
}

// One-shot mode drives a daemon-hosted turn end to end and reproduces the JSON
// envelope from the done event's turn summary.
func TestOneShotOverDaemonJSONEnvelope(t *testing.T) {
	rig := newClientTestRig(t)
	// The turn starts before the test can reach the hosted agent, so the fake
	// model must serve whatever metadata probes the agent makes too; the rig's
	// SSE handler answers every path, which the metadata loader tolerates.

	prevPrompt, prevFormat := flagPrompt, flagOutputFormat
	flagPrompt, flagOutputFormat = "hello", "json"
	t.Cleanup(func() { flagPrompt, flagOutputFormat = prevPrompt, prevFormat })

	spec := sessionSpec{
		workspace: rig.ws,
		create:    serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"},
	}
	var runErr error
	out := captureStdout(t, func() {
		runErr = runOneShot(t.Context(), newDaemonConn(rig.dial), spec)
	})
	if runErr != nil {
		t.Fatalf("runOneShot: %v", runErr)
	}
	var envelope JSONOutput
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatalf("stdout is not the JSON envelope: %v\n%s", err, out)
	}
	if envelope.Message != "answer" || envelope.Model != "o:p/m" || envelope.SessionId == "" {
		t.Fatalf("envelope = %+v", envelope)
	}
	if envelope.Iterations < 1 {
		t.Errorf("iterations = %d", envelope.Iterations)
	}
	// The session stays resumable after the one-shot, exactly as before.
	if exists, _ := sessionFileExists(envelope.SessionId); !exists {
		t.Error("one-shot must leave a resumable transcript")
	}
}

// Text mode keeps the answer alone on stdout, so `pw piko -p … > out` captures
// just the result.
func TestOneShotOverDaemonTextStdout(t *testing.T) {
	rig := newClientTestRig(t)

	prevPrompt, prevFormat := flagPrompt, flagOutputFormat
	flagPrompt, flagOutputFormat = "hello", "text"
	t.Cleanup(func() { flagPrompt, flagOutputFormat = prevPrompt, prevFormat })

	spec := sessionSpec{
		workspace: rig.ws,
		create:    serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"},
	}
	var runErr error
	out := captureStdout(t, func() {
		runErr = runOneShot(t.Context(), newDaemonConn(rig.dial), spec)
	})
	if runErr != nil {
		t.Fatalf("runOneShot: %v", runErr)
	}
	if strings.TrimSpace(out) != "answer" {
		t.Fatalf("stdout = %q, want the bare answer", out)
	}
}

// -p heads its tool blocks with the daemon-served label, so a run reads
// ● Glob(*.go) rather than the wire name and a generic key: "value".
func TestOneShotOverDaemonUsesDaemonToolHeaders(t *testing.T) {
	var called atomic.Bool
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		// Only turn requests carry the tool schema; the title and metadata
		// probes race alongside them and must not claim the one tool call.
		if strings.Contains(body, "GlobSearch") && !called.Swap(true) {
			return http.StatusOK, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"GlobSearch","arguments":"{\"pattern\":\"*.go\"}"}}]}}]}` + "\n\ndata: [DONE]\n\n"
		}
		return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n"
	}))
	t.Cleanup(srv.Close)
	rig := newClientTestRigWithModel(t, srv.URL)

	tui.SetToolHeaders(nil)
	t.Cleanup(func() { tui.SetToolHeaders(nil) })
	prevPrompt, prevFormat := flagPrompt, flagOutputFormat
	flagPrompt, flagOutputFormat = "find the go files", "text"
	t.Cleanup(func() { flagPrompt, flagOutputFormat = prevPrompt, prevFormat })

	spec := sessionSpec{
		workspace: rig.ws,
		create:    serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"},
	}
	var runErr error
	diagnostics := capturePipe(t, &os.Stderr, func() {
		_ = captureStdout(t, func() {
			runErr = runOneShot(t.Context(), newDaemonConn(rig.dial), spec)
		})
	})
	if runErr != nil {
		t.Fatalf("runOneShot: %v", runErr)
	}
	if !strings.Contains(diagnostics, "● Glob(*.go)") {
		t.Errorf("stderr never heads the call with the daemon's label:\n%s", diagnostics)
	}
}

// A subagent's own tool calls show on stderr, attributed to its task, while
// stdout still carries the main answer and nothing else.
func TestOneShotOverDaemonShowsSubagentStepsOnStderrOnly(t *testing.T) {
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		// Only the child's own prompt carries the marker; the main turn's Task call repeats the prompt text.
		child := strings.Contains(body, taskFromMainMarker)
		switch {
		case child && strings.Contains(body, "child-evidence-42"):
			return http.StatusOK, sseText("child report")
		case child:
			return http.StatusOK, sseToolCall("ReadFile", map[string]string{"path": "notes.txt"})
		case strings.Contains(body, "child report"):
			return http.StatusOK, sseText("answer")
		case strings.Contains(body, "please-delegate-now") && strings.Contains(body, `"name":"Task"`):
			// In the foreground, so the main turn waits on the child.
			return http.StatusOK, sseToolCall("Task", map[string]any{"description": "count files", "prompt": "child-work-item", "background": false})
		}
		return http.StatusOK, sseText("answer")
	}))
	t.Cleanup(srv.Close)
	rig := newClientTestRigWithModel(t, srv.URL)
	if err := os.WriteFile(filepath.Join(rig.ws, "notes.txt"), []byte("child-evidence-42\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tui.SetToolHeaders(nil)
	t.Cleanup(func() { tui.SetToolHeaders(nil) })
	prevPrompt, prevFormat := flagPrompt, flagOutputFormat
	flagPrompt, flagOutputFormat = "please-delegate-now", "text"
	t.Cleanup(func() { flagPrompt, flagOutputFormat = prevPrompt, prevFormat })

	spec := sessionSpec{
		workspace: rig.ws,
		create:    serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"},
	}
	var runErr error
	var out string
	diagnostics := capturePipe(t, &os.Stderr, func() {
		out = captureStdout(t, func() {
			runErr = runOneShot(t.Context(), newDaemonConn(rig.dial), spec)
		})
	})
	if runErr != nil {
		t.Fatalf("runOneShot: %v", runErr)
	}
	if out != "answer\n" {
		t.Fatalf("stdout = %q, want the main answer alone", out)
	}
	for _, want := range []string{"● Task(count files)", "  count files → Read(notes.txt)", "  ⎿ count files: 1 tool use"} {
		if !strings.Contains(diagnostics, want) {
			t.Errorf("stderr is missing %q:\n%s", want, diagnostics)
		}
	}
}

// `pw agents` listing works with no daemon running: the store is read
// directly, and a fresh foreign lease marks its session live on that host.
func TestListAgentSessionsStoreFallback(t *testing.T) {
	setShortStateDir(t)
	seedSession(t, "20240101-000000-a1a1", "first question")
	seedSession(t, "20240101-000000-b2b2", "second question")
	writeLeaseFile(t, "20240101-000000-b2b2", SessionLease{
		Host: "other-node", Pid: 4242,
		AcquiredAt: time.Now(), HeartbeatAt: time.Now(),
	})

	sessions, err := ListAgentSessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	byId := map[string]serverapi.Session{}
	for _, s := range sessions {
		byId[s.Id] = s
	}
	if got := byId["20240101-000000-a1a1"]; got.Status != serverapi.SessionStatusIdle {
		t.Errorf("unleased session status = %q, want idle", got.Status)
	}
	if got := byId["20240101-000000-b2b2"]; got.Status != serverapi.SessionStatusLiveElsewhere || got.LiveHost != "other-node" {
		t.Errorf("leased session = %+v, want live_elsewhere on other-node", got)
	}
}

// The daemon's health self-check catches a deleted or swapped executable, so
// the next client can heal what would otherwise be silent macOS TLS death.
func TestDaemonHealthTracksExecutable(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/exe"
	if err := os.WriteFile(path, []byte("one"), 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &appServer{execPath: path, execInfo: info}

	if got := s.daemonHealth(); got != "" {
		t.Fatalf("healthy daemon reports %q", got)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if got := s.daemonHealth(); got != serverapi.HealthExecutableDeleted {
		t.Fatalf("deleted executable reports %q", got)
	}
	if err := os.WriteFile(path, []byte("two"), 0o755); err != nil {
		t.Fatal(err)
	}
	if handoffSupported {
		// It hands itself over, so only a binary that failed to take over leaves it for a client to replace.
		if got := s.daemonHealth(); got != "" {
			t.Fatalf("a daemon that hands itself over reports %q", got)
		}
		s.refuseBinary()
	}
	if got := s.daemonHealth(); got != serverapi.HealthExecutableReplaced {
		t.Fatalf("replaced executable reports %q", got)
	}

	// A deleted executable forces replacement even with live sessions; a
	// swapped one waits for idle.
	if replace, _ := daemonReplacementNeeded(&serverapi.Status{Health: serverapi.HealthExecutableDeleted, Sessions: 3}); !replace {
		t.Error("deleted executable must be replaced despite live sessions")
	}
	if replace, _ := daemonReplacementNeeded(&serverapi.Status{Health: serverapi.HealthExecutableReplaced, Sessions: 3}); replace {
		t.Error("swapped executable must wait for idle")
	}
	if replace, _ := daemonReplacementNeeded(&serverapi.Status{Health: serverapi.HealthExecutableReplaced, Sessions: 0}); !replace {
		t.Error("swapped executable must be replaced once idle")
	}
	if replace, _ := daemonReplacementNeeded(&serverapi.Status{}); replace {
		t.Error("a healthy daemon must be left alone")
	}
}

// A protocol-stale daemon that still hosts live sessions is never restarted
// out from under its clients; the caller is told to resolve it.
func TestEnsureDaemonRefusesStaleBusyDaemon(t *testing.T) {
	setShortStateDir(t)
	socketPath, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable: %v", err)
	}
	if err := appdirs.EnsureParent(socketPath); err != nil {
		t.Fatal(err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", socketPath)
	if err != nil {
		t.Skipf("cannot bind test socket: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	stale := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(serverapi.Status{
			ProtocolVersion: serverapi.ProtocolVersion - 1,
			Version:         "old", Pid: 4242, Sessions: 2,
		})
	})}
	go func() { _ = stale.Serve(ln) }()
	t.Cleanup(func() { _ = stale.Close() })

	err = ensureDaemon(t.Context())
	if err == nil || !strings.Contains(err.Error(), "live session") {
		t.Fatalf("ensureDaemon against a busy stale daemon: err = %v, want a live-session refusal", err)
	}
}

// A plan-mode -p run has nobody to approve the plan, so the denial has to be
// terminal: feedback lands ExitPlanMode on revise-and-call-again and, with no
// turn cap, the run replans until the context is spent. The file still lands.
func TestOneShotPlanModeDeniesTerminallyAndKeepsThePlan(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	planned := false
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, body)
		if !planned && strings.Contains(body, "ExitPlanMode") {
			planned = true
			return http.StatusOK, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"ExitPlanMode","arguments":"{\"plan\":\"# Plan\\n\\nDo the thing.\"}"}}]}}]}` + "\n\ndata: [DONE]\n\n"
		}
		return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n"
	}))
	t.Cleanup(srv.Close)
	rig := newClientTestRigWithModel(t, srv.URL)

	prevPrompt, prevFormat := flagPrompt, flagOutputFormat
	flagPrompt, flagOutputFormat = "plan the work", "text"
	t.Cleanup(func() { flagPrompt, flagOutputFormat = prevPrompt, prevFormat })

	spec := sessionSpec{
		workspace: rig.ws,
		create:    serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", PermissionMode: "plan"},
	}
	var runErr error
	diagnostics := capturePipe(t, &os.Stderr, func() {
		_ = captureStdout(t, func() {
			runErr = runOneShot(t.Context(), newDaemonConn(rig.dial), spec)
		})
	})
	if runErr != nil {
		t.Fatalf("runOneShot: %v", runErr)
	}
	mu.Lock()
	sawPlanCall := planned
	mu.Unlock()
	if !sawPlanCall {
		t.Fatal("the model never called ExitPlanMode, so the run proves nothing")
	}

	dir, err := statedirs.Plans()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil || len(saved) != 1 {
		t.Fatalf("plan files under %s = %v (%v), want exactly the one this run wrote", dir, saved, err)
	}
	if body, err := os.ReadFile(saved[0]); err != nil || !strings.Contains(string(body), "Do the thing.") {
		t.Fatalf("saved plan = %q (%v)", body, err)
	}
	if !strings.Contains(diagnostics, saved[0]) {
		t.Errorf("stderr never names the plan file:\n%s", diagnostics)
	}

	mu.Lock()
	defer mu.Unlock()
	transcript := strings.Join(bodies, "\n")
	if strings.Contains(transcript, "Revise the plan and call ExitPlanMode again") {
		t.Error("the run was told to revise and call again, which it can never get approved")
	}
	if !strings.Contains(transcript, "Wait for their direction") {
		t.Errorf("the plan denial was not the terminal one; requests were:\n%s", transcript)
	}
}
