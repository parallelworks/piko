package code

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/httpheaders"
	"github.com/parallelworks/core/internal/testwait"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// handoffTestDaemonEnv makes this test binary, run as `code daemon run`, the
// daemon a handoff test's updated binary starts.
const handoffTestDaemonEnv = "PW_CODE_HANDOFF_TEST_DAEMON"

// handoffTestHostnameEnv renames the machine under that daemon, and
// handoffTestHostKeyEnv has it name the machine its own way, as one taking
// over from an older build does.
const (
	handoffTestHostnameEnv = "PW_CODE_HANDOFF_TEST_HOSTNAME"
	handoffTestHostKeyEnv  = "PW_CODE_HANDOFF_TEST_HOST_KEY"
)

func runHandoffTestDaemon() {
	if name := os.Getenv(handoffTestHostnameEnv); name != "" {
		hostname = func() (string, error) { return name, nil }
		hardwareKey = func() (string, bool) { return "", false }
	}
	if key := os.Getenv(handoffTestHostKeyEnv); key != "" {
		hostKey = func() string { return key }
	}
	handoffCheckInterval, handoffReleaseInterval = 20*time.Millisecond, 10*time.Millisecond
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s := newAppServer(ctx, parallelworks.NewClient("http://localhost:0"), "successor")
	if err := s.serve(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// postHandoff posts body to the handoff route at url and returns the status.
func postHandoff(t *testing.T, url string, body any, header http.Header) int {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(req.Header, header)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// The successor adopts a session handed over to it as the old daemon ran it:
// the mode, the terminal its hooks target and its self-paced loop carry over,
// and SessionStart does not fire again for a session that never ended.
func TestSuccessorAdoptsAHandedOverSessionAsItRan(t *testing.T) {
	s, srv := newTestServer(t)
	// Resolved, as adoption resolves it: hooks are trusted per real path.
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "started")
	if err := os.MkdirAll(filepath.Join(ws, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	hooksJSON := fmt.Sprintf(`{"hooks":{"SessionStart":[{"hooks":[{"command":"touch %s"}]}]}}`, marker)
	if err := os.WriteFile(filepath.Join(ws, ".agents", "settings.json"), []byte(hooksJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveTrustedHooksFingerprint(ws, projectHooksFingerprint(LoadHookLayers(ws))); err != nil {
		t.Fatal(err)
	}
	seed := func() string {
		id := NewSessionId()
		if err := SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: ws, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""); err != nil {
			t.Fatal(err)
		}
		return id
	}
	id := seed()
	wake := &selfPacedWake{Prompt: "check the build", Next: time.Now().Add(10 * time.Minute)}
	record := handedOverSession{Mode: "read-only", TerminalEnv: map[string]string{"TERM_PROGRAM": "WezTerm"}, SelfWake: wake}
	forwarded := http.Header{daemonForwardedHeader: {"1"}}

	if code := postHandoff(t, srv.URL+"/v1/sessions/"+id+"/handoff", record, nil); code != http.StatusNotFound {
		t.Fatalf("a record no daemon sent answered %d, want 404", code)
	}
	remote := http.Header{daemonForwardedHeader: {"1"}, httpheaders.UserHeader: {"someone"}}
	if code := postHandoff(t, srv.URL+"/v1/sessions/"+id+"/handoff", record, remote); code == http.StatusNoContent {
		t.Fatal("a remote origin's record was taken")
	}
	if _, ok := s.peekUnload(id); ok {
		t.Fatal("a record no daemon sent was kept")
	}
	if code := postHandoff(t, srv.URL+"/v1/sessions/"+id+"/handoff", record, forwarded); code != http.StatusNoContent {
		t.Fatalf("the handoff record answered %d", code)
	}
	if code := postHandoff(t, srv.URL+"/v1/sessions/"+id+"/adopt", nil, forwarded); code != http.StatusNoContent {
		t.Fatalf("the adoption answered %d", code)
	}

	ls := s.get(id)
	if ls == nil {
		t.Fatal("the handed-over session is not hosted")
	}
	if got := ls.agent.PermissionModeString(); got != "read-only" {
		t.Fatalf("mode = %q, want the handed-over read-only", got)
	}
	if got := ls.agent.terminalEnv.get()["TERM_PROGRAM"]; got != "WezTerm" {
		t.Fatalf("hooks target terminal %q, want the handed-over WezTerm", got)
	}
	if _, self := ls.schedules.list(); self == nil || self.Prompt != wake.Prompt || !self.Next.Equal(wake.Next) {
		t.Fatalf("self-paced loop = %+v, want %+v", self, wake)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("SessionStart fired again for a session that moved daemons")
	}

	if _, err := s.ensureLive(seed(), "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("SessionStart did not fire for a session nothing handed over: %v", err)
	}
}

// A session handed over while its turn waited at a usage limit resumes that wait as soon as the successor adopts
// it, without warning of the limit again, and goes on with the task its transcript left once the limit resets.
func TestSuccessorResumesAHandedOverUsageLimitWait(t *testing.T) {
	url, limited, requests := usageLimitedModel(t)
	s, srv := newTestServerFor(t, url)
	id := NewSessionId()
	if err := SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "summarize the build log"}, ""); err != nil {
		t.Fatal(err)
	}
	waits := stubUsageLimitWait(t)
	stub := waitForUsageLimit
	waitForUsageLimit = func(ctx context.Context, at time.Time, keepWaiting func() bool) error {
		limited.Store(false)
		return stub(ctx, at, keepWaiting)
	}
	resumeAt := time.Now().Add(6 * 24 * time.Hour).Truncate(time.Second)
	record := handedOverSession{Mode: "accept-edits", LimitWait: &handedOffLimitWait{ResumeAt: resumeAt}}
	forwarded := http.Header{daemonForwardedHeader: {"1"}}
	if code := postHandoff(t, srv.URL+"/v1/sessions/"+id+"/handoff", record, forwarded); code != http.StatusNoContent {
		t.Fatalf("the handoff record answered %d", code)
	}
	if code := postHandoff(t, srv.URL+"/v1/sessions/"+id+"/adopt", nil, forwarded); code != http.StatusNoContent {
		t.Fatalf("the adoption answered %d", code)
	}
	ls := s.get(id)
	if ls == nil {
		t.Fatal("the handed-over session is not hosted")
	}

	var end *serverapi.StreamEvent
	testwait.Within(t, 10*time.Second, "the resumed turn to finish", func() bool {
		end = endOfTurn(ls, "!")
		return end != nil
	})
	if end.Type != "done" {
		t.Fatalf("the resumed turn ended with %s %q", end.Type, end.Content)
	}
	if len(waits.at) != 1 || !waits.at[0].Equal(resumeAt) {
		t.Fatalf("waited until %v, want once until %v", waits.at, resumeAt)
	}
	// Adoption names the untitled session too, which isn't the turn's request.
	turns := slices.DeleteFunc(requests(), func(body string) bool { return strings.Contains(body, "Give this coding session a title") })
	if len(turns) != 1 || !strings.Contains(turns[0], "summarize the build log") {
		t.Fatalf("the turn sent %d requests, want one after the wait carrying the transcript's prompt", len(turns))
	}
	for _, ev := range sessionEvents(ls) {
		if ev.Type == "warning" {
			t.Fatalf("the resumed wait warned again: %q", ev.Content)
		}
	}
	if got := promptCount(ls.agent, "summarize the build log"); got != 1 {
		t.Fatalf("the prompt appears %d times, want once", got)
	}
}
