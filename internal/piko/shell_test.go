package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// shellTurnServer is a model endpoint that answers every request with one
// chunk and keeps the messages each request carried.
type shellTurnServer struct {
	*httptest.Server
	requests atomic.Int64
	mu       sync.Mutex
	messages [][]parallelworks.ChatMessage
}

func newShellTurnServer(t *testing.T) *shellTurnServer {
	s := &shellTurnServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A session loads the model catalog as it starts; only the turns themselves are counted here.
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		s.requests.Add(1)
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []parallelworks.ChatMessage `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		s.messages = append(s.messages, req.Messages)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"on it\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *shellTurnServer) lastMessages() []parallelworks.ChatMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.messages) == 0 {
		return nil
	}
	return s.messages[len(s.messages)-1]
}

func newShellTurnAgent(t *testing.T, srv *shellTurnServer) *Agent {
	a := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
	})
	a.modelMetadataLoaded = true
	return a
}

// The recorded block is the content of the promptless turn that follows it,
// and of that turn only: a second continuation finds nothing new to send.
func TestShellRecordDrivesContinuationTurn(t *testing.T) {
	srv := newShellTurnServer(t)
	a := newShellTurnAgent(t, srv)

	if _, err := a.runShortcut(t.Context(), "echo hello-shell", terminalShortcut("")); err != nil {
		t.Fatalf("runShortcut: %v", err)
	}
	out, err := a.RunTurn(t.Context(), "")
	if err != nil || out != "on it" {
		t.Fatalf("continuation turn = %q, %v", out, err)
	}
	if got := srv.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	msgs := srv.lastMessages()
	if len(msgs) == 0 {
		t.Fatal("request carried no messages")
	}
	last := msgs[len(msgs)-1]
	if last.Role != "user" || !strings.Contains(chatcontent.Text(last.Content), "<shell-input>echo hello-shell</shell-input>") {
		t.Fatalf("request did not end on the shell record: role=%q content=%q", last.Role, chatcontent.Text(last.Content))
	}
	for _, msg := range a.Messages() {
		if msg.Role == "user" && strings.TrimSpace(chatcontent.Text(msg.Content)) == "" {
			t.Error("continuation turn appended an empty user message")
		}
	}

	out, err = a.RunTurn(t.Context(), "")
	if err != nil || out != "" {
		t.Fatalf("second continuation = %q, %v; want silent no-op", out, err)
	}
	if got := srv.requests.Load(); got != 1 {
		t.Errorf("the record was sent again (%d requests)", got)
	}
}

// An interrupted command records nothing, so the continuation has nothing to
// send and skips the request.
func TestInterruptedShellCommandDrivesNoTurn(t *testing.T) {
	srv := newShellTurnServer(t)
	a := newShellTurnAgent(t, srv)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = a.runShortcut(ctx, "echo hello-shell", terminalShortcut(""))
	if out, err := a.RunTurn(t.Context(), ""); err != nil || out != "" {
		t.Fatalf("continuation after interrupt = %q, %v; want silent no-op", out, err)
	}
	if got := srv.requests.Load(); got != 0 {
		t.Errorf("an interrupted command drove a request (%d)", got)
	}
}

// /clear replaces the conversation the record was in; the continuation that
// would have carried it must not run on the fresh one.
func TestClearedShellRecordDrivesNoTurn(t *testing.T) {
	srv := newShellTurnServer(t)
	a := newShellTurnAgent(t, srv)

	if _, err := a.runShortcut(t.Context(), "echo hello-shell", terminalShortcut("")); err != nil {
		t.Fatalf("runShortcut: %v", err)
	}
	a.SetMessages(a.Messages()[:1], nil)
	if out, err := a.RunTurn(t.Context(), ""); err != nil || out != "" {
		t.Fatalf("continuation after clear = %q, %v; want silent no-op", out, err)
	}
	if got := srv.requests.Load(); got != 0 {
		t.Errorf("a cleared record drove a request (%d)", got)
	}
}

func TestShellRunRecordsTranscript(t *testing.T) {
	a := &Agent{workspace: t.TempDir(), shellTasks: newShellTaskRegistry(nil, nil, nil)}

	res, err := a.runShortcut(t.Context(), "echo hello-shell", terminalShortcut(""))
	if err != nil {
		t.Fatalf("runShortcut: %v", err)
	}
	if !strings.Contains(res.output, "hello-shell") {
		t.Fatalf("returned output missing command result: %q", res.output)
	}

	if len(a.messages) != 1 {
		t.Fatalf("expected 1 recorded message, got %d", len(a.messages))
	}
	msg := a.messages[0]
	if msg.Role != "user" {
		t.Errorf("recorded message role = %q, want user", msg.Role)
	}
	content, ok := msg.Content.(string)
	if !ok {
		t.Fatalf("recorded content is not a string: %T", msg.Content)
	}
	if !strings.Contains(content, "<shell-input>echo hello-shell</shell-input>") {
		t.Errorf("transcript missing shell-input tag: %q", content)
	}
	if !strings.Contains(content, "<shell-stdout>") || !strings.Contains(content, "hello-shell") {
		t.Errorf("transcript missing shell-stdout output: %q", content)
	}
}

func TestShellRunRecordsFailureExitCode(t *testing.T) {
	a := &Agent{workspace: t.TempDir(), shellTasks: newShellTaskRegistry(nil, nil, nil)}

	res, err := a.runShortcut(t.Context(), "exit 3", terminalShortcut(""))
	if err != nil {
		t.Fatalf("a nonzero exit must not surface as a Go error: %v", err)
	}
	if !strings.Contains(res.output, "Exit code: 3") {
		t.Errorf("returned output missing exit code: %q", res.output)
	}
	if len(a.messages) != 1 {
		t.Fatalf("expected 1 recorded message, got %d", len(a.messages))
	}
	if content, _ := a.messages[0].Content.(string); !strings.Contains(content, "Exit code: 3") {
		t.Errorf("failure not recorded into transcript: %q", content)
	}
}

func TestShellRunRunsInWorkspace(t *testing.T) {
	dir := t.TempDir()
	a := &Agent{workspace: dir, shellTasks: newShellTaskRegistry(nil, nil, nil)}

	res, err := a.runShortcut(t.Context(), "pwd", terminalShortcut(""))
	if err != nil {
		t.Fatalf("runShortcut: %v", err)
	}
	// macOS symlinks /var → /private/var, so compare on the trailing element.
	if !strings.Contains(res.output, dir) && !strings.HasSuffix(strings.TrimSpace(res.output), strings.TrimPrefix(dir, "/private")) {
		t.Errorf("command did not run in workspace %q: %q", dir, res.output)
	}
}

// The window running a `!` hears its newest lines while it runs.
func TestShellShowsItsOutputWhileItRuns(t *testing.T) {
	srv := newShellTurnServer(t)
	rig := newClientTestRigWithModel(t, srv.URL)
	id := rig.newSession(t)
	ran := rig.runner(t, id)
	release := filepath.Join(t.TempDir(), "release")
	heard := make(chan serverapi.ShellProgress, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = ran.RunShellCommand(t.Context(), fmt.Sprintf("printf 'one\\ntwo\\n'; while [ ! -e %q ]; do sleep 0.05; done", release), func(p serverapi.ShellProgress) { heard <- p })
	}()

	select {
	case p := <-heard:
		if !slices.Equal(p.Tail, []string{"one", "two"}) || p.Lines != 2 {
			t.Errorf("progress = %+v, want both lines", p)
		}
	case <-time.After(10 * time.Second):
		t.Error("no progress while the command ran")
	}
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	<-done
}

// A `!`'s output goes out only when it changes, naming the window and the reply it asked for, and not before the command prints.
func TestShellOutputGoesOutOnlyWhenItChanges(t *testing.T) {
	rig := newClientTestRigWithModel(t, newShellTurnServer(t).URL)
	ls := rig.server.get(rig.newSession(t))
	events, _, stop := ls.watch(0, false)
	t.Cleanup(stop)
	watch := ls.shellOutputWatcher("window-1", "reply-1")
	watch(nil, 0)
	watch([]string{"one"}, 1)
	watch([]string{"one"}, 1)
	watch([]string{"one", "two"}, 2)

	var got []serverapi.ShellProgress
	for drained := false; !drained; {
		select {
		case ev := <-events:
			if ev.Type != serverapi.EventShellProgress {
				continue
			}
			if ev.Client != "window-1" || ev.TurnId != "reply-1" || ev.Seq != 0 {
				t.Errorf("event = %+v, want an ephemeral one naming the window and its reply", ev)
			}
			got = append(got, *ev.ShellProgress)
		default:
			drained = true
		}
	}
	if len(got) != 2 || got[0].Lines != 1 || got[1].Lines != 2 {
		t.Errorf("sent %+v, want the two changes", got)
	}
}

// The session replies to a finished `!`: the window that ran it streams the reply as its own turn, and every other window adopts it.
func TestShellReplyStreamsInEveryWindow(t *testing.T) {
	srv := newShellTurnServer(t)
	rig := newClientTestRigWithModel(t, srv.URL)
	id := rig.newSession(t)
	ran, peer := rig.runner(t, id), rig.runner(t, id)

	res, err := ran.RunShellCommand(t.Context(), "echo hello-shell", nil)
	if err != nil || res.Reply == nil {
		t.Fatalf("RunShellCommand = %+v, %v; want the session's reply", res, err)
	}
	if chunks, done := drainTurn(t, res.Reply.Events); strings.Join(chunks, "") != "on it" || done == nil {
		t.Fatalf("the window that ran it streamed %q, done=%v", strings.Join(chunks, ""), done)
	}
	adopted := awaitUI[tui.TurnStartedMsg](t, peer)
	if chunks, _ := drainTurn(t, adopted.Events); strings.Join(chunks, "") != "on it" {
		t.Fatalf("the other window streamed %q", strings.Join(chunks, ""))
	}
	for drained := false; !drained; {
		select {
		case msg := <-ran.UIEvents():
			if _, ok := msg.(tui.TurnStartedMsg); ok {
				t.Fatal("the window that ran the command adopted its reply a second time")
			}
		default:
			drained = true
		}
	}
	if got := srv.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want the one reply", got)
	}
	if msgs := srv.lastMessages(); !strings.Contains(chatcontent.Text(msgs[len(msgs)-1].Content), "<shell-input>echo hello-shell</shell-input>") {
		t.Errorf("the reply did not carry the record: %q", chatcontent.Text(msgs[len(msgs)-1].Content))
	}
}

// A window whose `!` waits behind another client's turn still streams that turn while it waits.
func TestAWindowWhoseShellWaitsStillShowsTheTurnAhead(t *testing.T) {
	inFlight, stream, held := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	var requests atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A session loads the model catalog as it starts; only the turns themselves are served here.
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if requests.Add(1) == 1 {
			close(inFlight)
			<-stream
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"first \"}}]}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-held:
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(modelSrv.Close)
	t.Cleanup(release)
	rig := newClientTestRigWithModel(t, modelSrv.URL)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	if _, err := newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "first"}); err != nil {
		t.Fatal(err)
	}
	<-inFlight
	// Attached after the message, so the turn's first chunk is the first this window hears of it.
	window := rig.runner(t, id)
	ls.agent.turnMu.Lock()
	ahead := ls.agent.turnDone
	ls.agent.turnMu.Unlock()
	go func() { _, _ = window.RunShellCommand(t.Context(), "echo hello-shell", nil) }()
	testwait.Within(t, 15*time.Second, "the command to wait behind the turn", func() bool {
		ls.agent.turnMu.Lock()
		defer ls.agent.turnMu.Unlock()
		return ls.agent.turnDone != ahead
	})
	close(stream)

	adopted := awaitUI[tui.TurnStartedMsg](t, window)
	release()
	if chunks, _ := drainTurn(t, adopted.Events); strings.Join(chunks, "") != "first answer" {
		t.Errorf("the turn ahead streamed %q", strings.Join(chunks, ""))
	}
}

// ctrl+b moves the window's own `!` into the background shells, where it runs on with no reply; another window's ctrl+b leaves it.
func TestShellMovedToTheBackgroundRunsOnWithNoReply(t *testing.T) {
	srv := newShellTurnServer(t)
	rig := newClientTestRigWithModel(t, srv.URL)
	id := rig.newSession(t)
	ran, peer := rig.runner(t, id), rig.runner(t, id)
	ls := rig.server.get(id)
	t.Cleanup(func() { ls.agent.shellTasks.KillAllAndWait(t.Context()) })
	armed := func() bool {
		ls.agent.shortcutMu.Lock()
		defer ls.agent.shortcutMu.Unlock()
		return ls.agent.shortcutMove != nil
	}

	results := make(chan tui.ShellResult, 1)
	go func() {
		res, _ := ran.RunShellCommand(t.Context(), "sleep 30", nil)
		results <- res
	}()
	testwait.Within(t, 15*time.Second, "the command to start", armed)
	if err := peer.BackgroundCommands(t.Context()); err != nil || !armed() {
		t.Fatalf("another window's move = %v; want the command left where it runs", err)
	}
	if err := ran.BackgroundCommands(t.Context()); err != nil {
		t.Fatal(err)
	}

	res := <-results
	if res.Reply != nil || res.Output != fmt.Sprintf(shortcutMovedNote, "bash-1") {
		t.Fatalf("result = %+v, want the move noted and no reply", res)
	}
	if shells := ls.agent.Shells(); len(shells) != 1 || shells[0].ID != "bash-1" || shells[0].Command != "sleep 30" {
		t.Errorf("background shells = %+v, want the command running as bash-1", shells)
	}
	if got := srv.requests.Load(); got != 0 {
		t.Errorf("requests = %d, want no reply to a command still running", got)
	}
}

// Leaving with a `!` running moves only that window's `!`, and says whether one moved; Bash calls stay where they run.
func TestDetachingMovesOnlyTheWindowsShell(t *testing.T) {
	rig := newClientTestRigWithModel(t, newShellTurnServer(t).URL)
	id := rig.newSession(t)
	ran, peer := rig.runner(t, id), rig.runner(t, id)
	ls := rig.server.get(id)
	t.Cleanup(func() { ls.agent.shellTasks.KillAllAndWait(t.Context()) })
	bashAsked := ls.agent.shellTasks.backgroundAsked()

	results := make(chan tui.ShellResult, 1)
	go func() {
		res, _ := ran.RunShellCommand(t.Context(), "sleep 30", nil)
		results <- res
	}()
	testwait.Within(t, 15*time.Second, "the command to start", func() bool {
		ls.agent.shortcutMu.Lock()
		defer ls.agent.shortcutMu.Unlock()
		return ls.agent.shortcutMove != nil
	})
	if moved, err := peer.DetachShellCommand(t.Context()); err != nil || moved {
		t.Fatalf("another window's detach = %v, %v; want nothing moved", moved, err)
	}
	if moved, err := ran.DetachShellCommand(t.Context()); err != nil || !moved {
		t.Fatalf("the window's detach = %v, %v; want its command moved", moved, err)
	}

	if res := <-results; res.Output != fmt.Sprintf(shortcutMovedNote, "bash-1") {
		t.Errorf("output = %q, want the move noted", res.Output)
	}
	select {
	case <-bashAsked:
		t.Error("detaching moved the Bash calls too")
	default:
	}
}

// A `!` that finishes while a message waits for the turn ahead of it starts no reply; that message's turn reads the record.
func TestShellBehindAQueuedTurnLeavesItsRecordToThatTurn(t *testing.T) {
	inFlight, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	var mu sync.Mutex
	var bodies []string
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A session loads the model catalog as it starts; only the turns themselves are served here.
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		first := len(bodies) == 1
		mu.Unlock()
		if first {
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
	window := rig.runner(t, id)
	conn := newDaemonConn(rig.dial)
	ls := rig.server.get(id)

	if _, err := conn.sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "first"}); err != nil {
		t.Fatal(err)
	}
	<-inFlight
	ls.agent.turnMu.Lock()
	first := ls.agent.turnDone
	ls.agent.turnMu.Unlock()
	results := make(chan tui.ShellResult, 1)
	go func() {
		res, _ := window.RunShellCommand(t.Context(), "echo hello-shell", nil)
		results <- res
	}()
	testwait.Within(t, 15*time.Second, "the command to wait behind the turn", func() bool {
		ls.agent.turnMu.Lock()
		defer ls.agent.turnMu.Unlock()
		return ls.agent.turnDone != first
	})
	if resp, err := conn.sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "second"}); err != nil || !resp.Queued {
		t.Fatalf("second message = %+v, %v; want it queued", resp, err)
	}
	release()

	if res := <-results; res.Reply != nil || !strings.Contains(res.Output, "hello-shell") {
		t.Fatalf("result = %+v, want the output and no reply", res)
	}
	testwait.Within(t, 15*time.Second, "the queued turn to finish", func() bool {
		mu.Lock()
		defer mu.Unlock()
		_, running := ls.turnStarted()
		return !running && len(bodies) == 2
	})
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(bodies[1], "echo hello-shell") || !strings.Contains(bodies[1], "second") {
		t.Errorf("the queued turn's request = %s, want the record and its message", bodies[1])
	}
}

// Deleting a session stops its running `!`, which then records nothing in the closed conversation.
func TestClosingTheSessionStopsARunningShortcut(t *testing.T) {
	dir := t.TempDir()
	a := &Agent{workspace: dir, shellTasks: newShellTaskRegistry(nil, nil, nil)}
	done := make(chan error, 1)
	go func() {
		_, err := a.runShortcut(t.Context(), "touch started; sleep 30", terminalShortcut(""))
		done <- err
	}()
	testwait.Within(t, 10*time.Second, "the command to start", func() bool {
		_, err := os.Stat(filepath.Join(dir, "started"))
		return err == nil
	})
	a.shellTasks.KillAllAndWait(t.Context())
	select {
	case err := <-done:
		if !errors.Is(err, errShellsClosed) {
			t.Errorf("runShortcut = %v, want %v", err, errShellsClosed)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the `!` outlived its session")
	}
	if n := len(a.Messages()); n != 0 {
		t.Errorf("the closed session recorded %d messages", n)
	}
}
