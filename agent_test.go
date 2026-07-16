package code

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func writeTestPNG(t *testing.T, path string) {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResolveFileRefsAttachesImages(t *testing.T) {
	ws := t.TempDir()
	writeTestPNG(t, filepath.Join(ws, "shot.png"))
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("hello notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.png")
	writeTestPNG(t, outside)

	a := &Agent{workspace: ws}
	text, imgs := a.resolveFileRefs("look at @shot.png @notes.txt @" + outside)

	if len(imgs) != 2 {
		t.Fatalf("want 2 image attachments (in-workspace + outside), got %d", len(imgs))
	}
	for _, im := range imgs {
		if !strings.HasPrefix(im.Mime, "image/") || len(im.Data) == 0 {
			t.Errorf("bad attachment: mime=%q bytes=%d", im.Mime, len(im.Data))
		}
	}
	if !strings.Contains(text, "Contents of @notes.txt") || !strings.Contains(text, "hello notes") {
		t.Errorf("text ref should be inlined, got: %q", text)
	}
	if strings.Contains(text, "Contents of @shot.png") {
		t.Errorf("image ref must not be inlined as text, got: %q", text)
	}
}

func TestResolveFileRefsAttachesNonPNGFormats(t *testing.T) {
	ws := t.TempDir()

	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "shot.jpg"), jpg.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	var g bytes.Buffer
	if err := gif.Encode(&g, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "anim.gif"), g.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	a := &Agent{workspace: ws}
	_, imgs := a.resolveFileRefs("look at @shot.jpg and @anim.gif")

	if len(imgs) != 2 {
		t.Fatalf("want 2 attachments (jpeg + gif), got %d — a decoder is likely unregistered", len(imgs))
	}
	for _, im := range imgs {
		if !strings.HasPrefix(im.Mime, "image/") || len(im.Data) == 0 {
			t.Errorf("bad attachment: mime=%q bytes=%d", im.Mime, len(im.Data))
		}
	}
}

func TestSearchFilesBrowsesPaths(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "Downloads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Downloads", "crystal.jpeg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Downloads", "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	a := &Agent{workspace: t.TempDir()}

	// Listing home surfaces the directory with a trailing slash (so selecting it keeps browsing).
	if got := a.SearchFiles("~/"); !slices.Contains(got, "~/Downloads/") {
		t.Errorf("~/ should list Downloads/, got %v", got)
	}
	// Browsing into the directory filters by the partial basename, keeps the ~ form.
	got := a.SearchFiles("~/Downloads/cr")
	if !slices.Contains(got, "~/Downloads/crystal.jpeg") {
		t.Errorf("~/Downloads/cr should match crystal.jpeg, got %v", got)
	}
	if slices.Contains(got, "~/Downloads/notes.txt") {
		t.Errorf("~/Downloads/cr should not match notes.txt, got %v", got)
	}
}

func TestSearchFilesBrowsesParent(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "proj")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "shared"), 0o755); err != nil {
		t.Fatal(err)
	}

	a := &Agent{workspace: ws}
	got := a.SearchFiles("..") // #16705: bare @.. must list the folder above
	if !slices.Contains(got, "../shared/") {
		t.Errorf("@.. should list ../shared/, got %v", got)
	}
	if !slices.Contains(got, "../proj/") {
		t.Errorf("@.. should list ../proj/ (the workspace itself), got %v", got)
	}
}

func TestMultimodalContent(t *testing.T) {
	if got := multimodalContent("hi", nil); got != "hi" {
		t.Errorf("no images should return the plain string, got %#v", got)
	}
	imgs := []tui.ImageAttachment{{Mime: "image/png", Data: []byte("x")}}
	parts, ok := multimodalContent("look", imgs).([]contentPart)
	if !ok {
		t.Fatalf("with images should return []contentPart, got %T", multimodalContent("look", imgs))
	}
	if len(parts) != 2 || parts[0].Type != "text" || parts[1].Type != "image_url" {
		t.Fatalf("unexpected parts: %#v", parts)
	}
	if !strings.HasPrefix(parts[1].ImageURL.URL, "data:image/png;base64,") {
		t.Errorf("bad data URL: %q", parts[1].ImageURL.URL)
	}
}

func TestWithoutImagePartsStripsToolRole(t *testing.T) {
	msgs := []parallelworks.ChatMessage{{
		Role: "tool",
		Content: []contentPart{
			{Type: "text", Text: "img"},
			{Type: "image_url", ImageURL: &imageURLPart{URL: "data:image/png;base64,x"}},
		},
	}}
	out, stripped := withoutImageParts(msgs)
	if !stripped {
		t.Fatal("expected image parts stripped from a tool-role message")
	}
	if _, isStr := out[0].Content.(string); !isStr {
		t.Errorf("tool content should downgrade to string, got %T", out[0].Content)
	}
}

func TestResolveFileRefsExpandsTilde(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeTestPNG(t, filepath.Join(home, "crystal.jpeg"))

	a := &Agent{workspace: t.TempDir()}
	_, imgs := a.resolveFileRefs("attach @~/crystal.jpeg")
	if len(imgs) != 1 {
		t.Fatalf("want 1 image from ~ ref, got %d", len(imgs))
	}
	if !strings.HasPrefix(imgs[0].Mime, "image/") || len(imgs[0].Data) == 0 {
		t.Errorf("bad attachment: mime=%q bytes=%d", imgs[0].Mime, len(imgs[0].Data))
	}
}

func TestResolveFileRefsMultipleRefsInOneMessage(t *testing.T) {
	ws := t.TempDir()
	writeTestPNG(t, filepath.Join(ws, "a.png"))
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "b.jpg"), jpg.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("hello notes"), 0o644); err != nil {
		t.Fatal(err)
	}

	a := &Agent{workspace: ws}
	// Refs written in prose with trailing commas/period, a duplicate (deduped),
	// and a mix of two images + a text file in one message.
	text, imgs := a.resolveFileRefs("compare @a.png, @b.jpg, and @a.png, plus @notes.txt.")
	if len(imgs) != 2 {
		t.Fatalf("want 2 images (a.png, b.jpg; duplicate a.png deduped), got %d", len(imgs))
	}
	if !strings.Contains(text, "hello notes") {
		t.Errorf("text ref @notes.txt not inlined alongside the images: %q", text)
	}
}

func TestResolveFileRefsAbsoluteTextRefNotReRooted(t *testing.T) {
	ws := t.TempDir()
	// A workspace file whose basename collides with an absolute path.
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("workspace readme"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &Agent{workspace: ws}
	text, _ := a.resolveFileRefs("see @/README.md")
	if strings.Contains(text, "workspace readme") {
		t.Error("@/README.md (absolute) must not be re-rooted into the workspace's README.md")
	}
}

func TestResolveFileRefsOutsideTextRefRejected(t *testing.T) {
	ws := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("top secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &Agent{workspace: ws}
	text, imgs := a.resolveFileRefs("read @" + outside)
	if len(imgs) != 0 {
		t.Fatalf("text file should not attach as image, got %d", len(imgs))
	}
	if strings.Contains(text, "top secret") {
		t.Error("outside-workspace text ref must not be inlined")
	}
}

func TestConversationHistoryCollapsesInlinedFileContents(t *testing.T) {
	ws := t.TempDir()
	writeTestPNG(t, filepath.Join(ws, "shot.png"))
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("SECRET FILE BODY"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &Agent{workspace: ws}
	expanded, imgs := a.resolveFileRefs("compare @shot.png with @notes.txt please")
	a.messages = []parallelworks.ChatMessage{
		{Role: "user", Content: multimodalContent(expanded, imgs)},
	}

	items := a.ConversationHistory()
	if len(items) != 1 || items[0].Kind != "user" {
		t.Fatalf("history = %+v, want one user item", items)
	}
	disp := items[0].Text
	if strings.Contains(disp, "SECRET FILE BODY") {
		t.Errorf("transcript must not dump inlined file contents: %q", disp)
	}
	for _, ref := range []string{"@shot.png", "@notes.txt"} {
		if !strings.Contains(disp, ref) {
			t.Errorf("transcript dropped the %s the user typed: %q", ref, disp)
		}
	}

	// The strip is display-only: the model still receives the inlined contents
	// and the pasted image part in a.messages.
	if !strings.Contains(contentText(a.messages[0].Content), "SECRET FILE BODY") {
		t.Error("model message must retain the inlined file contents")
	}
	parts, ok := a.messages[0].Content.([]contentPart)
	if !ok {
		t.Fatalf("content = %T, want []contentPart carrying the image", a.messages[0].Content)
	}
	if !slices.ContainsFunc(parts, func(p contentPart) bool { return p.Type == "image_url" }) {
		t.Error("image part must survive in the model message")
	}
}

func TestStripFileRefContents(t *testing.T) {
	cases := map[string]struct{ in, want string }{
		"no refs":       {"just a prompt", "just a prompt"},
		"one ref":       {"do @a.txt\n\n--- Contents of @a.txt ---\nbody", "do @a.txt"},
		"multiple refs": {"do @a.txt @b.txt\n\n--- Contents of @a.txt ---\nA\n\n--- Contents of @b.txt ---\nB", "do @a.txt @b.txt"},
	}
	for name, tc := range cases {
		if got := stripFileRefContents(tc.in); got != tc.want {
			t.Errorf("%s: stripFileRefContents(%q) = %q, want %q", name, tc.in, got, tc.want)
		}
	}
}

func TestTurnConfirmRoutesThroughEventChannel(t *testing.T) {
	events := make(chan any, 1)
	var approved []string
	confirm := turnConfirmFunc(t.Context(), events, func(cmd string) { approved = append(approved, cmd) })

	done := make(chan struct{})
	var allowed bool
	go func() {
		defer close(done)
		allowed, _ = confirm("mkdir /tmp/x", "out-of-workspace")
	}()

	req := (<-events).(tui.ConfirmRequestMsg)
	if req.Command != "mkdir /tmp/x" || req.Reason != "out-of-workspace" {
		t.Errorf("unexpected request: %+v", req)
	}
	req.Result <- tui.ConfirmResult{Allowed: true, AllowDir: true}
	<-done

	if !allowed {
		t.Error("approved command reported as denied")
	}
	if len(approved) != 1 || approved[0] != "mkdir /tmp/x" {
		t.Errorf("AllowDir should approve the command's paths, got %v", approved)
	}
}

func TestTurnConfirmDeniesWhenCancelledBeforeSend(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	confirm := turnConfirmFunc(ctx, make(chan any), nil) // unbuffered: send would block forever
	if allowed, _ := confirm("ls", "shell command"); allowed {
		t.Error("cancelled context must deny")
	}
}

func TestTurnConfirmDeniesWhenCancelledAwaitingAnswer(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	events := make(chan any, 1)
	confirm := turnConfirmFunc(ctx, events, nil)

	go func() {
		<-events // prompt delivered but never answered
		cancel() // e.g. the user pressed Esc
	}()
	if allowed, _ := confirm("ls", "shell command"); allowed {
		t.Error("cancellation while awaiting an answer must deny")
	}
}

func TestRecordInterruptionAppendsMarker(t *testing.T) {
	a := &Agent{messages: []parallelworks.ChatMessage{
		{Role: "user", Content: "do a long task"},
		{Role: "assistant", Content: "on it"},
	}}
	a.recordInterruption()

	last := a.messages[len(a.messages)-1]
	if last.Role != "assistant" {
		t.Fatalf("marker role = %q, want assistant", last.Role)
	}
	if s, _ := last.Content.(string); !strings.Contains(s, "interrupted") {
		t.Errorf("marker content = %v, want an interruption note", last.Content)
	}
}

func TestRecordCommandOutputRecordsInformationalCommand(t *testing.T) {
	a := &Agent{}
	a.RecordCommandOutput("cost", "", "Total: 1,234 tokens ($0.05)")

	if len(a.messages) != 1 {
		t.Fatalf("expected 1 recorded message, got %d", len(a.messages))
	}
	m := a.messages[0]
	if m.Role != "user" {
		t.Errorf("role = %q, want user", m.Role)
	}
	s, _ := m.Content.(string)
	if !strings.Contains(s, "<command-input>/cost</command-input>") {
		t.Errorf("content missing command-input tag: %q", s)
	}
	if !strings.Contains(s, "Total: 1,234 tokens") {
		t.Errorf("content missing command output: %q", s)
	}
}

func TestRecordCommandOutputSkipsControlAndEmpty(t *testing.T) {
	a := &Agent{}
	a.RecordCommandOutput("clear", "", "Conversation cleared") // not marked Record
	a.RecordCommandOutput("help", "", "usage: ...")            // not marked Record
	a.RecordCommandOutput("cost", "", "   ")                   // empty output

	if len(a.messages) != 0 {
		t.Fatalf("expected no recorded messages, got %d", len(a.messages))
	}
}

func TestRecordInterruptionClosesDanglingToolCalls(t *testing.T) {
	id1, id2 := "call_1", "call_2"
	a := &Agent{messages: []parallelworks.ChatMessage{
		{Role: "user", Content: "do it"},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: &id1}, {ID: &id2}}},
	}}
	a.recordInterruption()

	closed := map[string]bool{}
	for _, m := range a.messages {
		if m.Role == "tool" && m.ToolCallID != nil {
			closed[*m.ToolCallID] = true
		}
	}
	if !closed["call_1"] || !closed["call_2"] {
		t.Errorf("dangling tool calls not closed: %v", closed)
	}
	if last := a.messages[len(a.messages)-1]; last.Role != "assistant" {
		t.Errorf("interruption marker should be last, got role %q", last.Role)
	}
}

// The session file is created lazily on the first message, so quitting without
// sending one leaves nothing behind. Once the file exists the header write must
// be a no-op so it can't clobber a /rename.
func TestEnsureSessionHeaderCreatesFileLazily(t *testing.T) {
	home := setTestHome(t)

	a := &Agent{model: "test-model", workspace: home, sessionId: NewSessionId()}

	if a.HasSavedSession() {
		t.Fatal("session file should not exist before the first message")
	}

	a.ensureSessionHeader()
	session, _, err := LoadSession(a.sessionId)
	if err != nil {
		t.Fatalf("LoadSession after ensureSessionHeader: %v", err)
	}
	if session.Model != "test-model" {
		t.Errorf("header model = %q, want %q", session.Model, "test-model")
	}

	if err := a.RenameSession("keeper"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	a.ensureSessionHeader()
	session, _, err = LoadSession(a.sessionId)
	if err != nil {
		t.Fatalf("LoadSession after rename: %v", err)
	}
	if session.Name != "keeper" {
		t.Errorf("re-ensuring clobbered the rename, name = %q", session.Name)
	}
}

// Headers are append-only and last-write-wins, so the header written at turn
// end must carry the name; a /rename would otherwise vanish after the next turn.
func TestRenameSurvivesTurnEnd(t *testing.T) {
	setTestHome(t)

	a := &Agent{model: "test-model", workspace: t.TempDir(), sessionId: NewSessionId(), usage: &UsageTracker{}}
	if err := a.RenameSession("keeper"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}

	a.compactAndSave(t.Context())
	session, _, err := LoadSession(a.sessionId)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if session.Name != "keeper" {
		t.Errorf("turn-end header dropped the rename, name = %q", session.Name)
	}
	if session.CreatedAt.IsZero() {
		t.Error("turn-end header dropped CreatedAt")
	}

	// A later process must seed its header state from disk, not fabricate it.
	b := &Agent{model: "test-model", workspace: a.workspace, sessionId: a.sessionId, usage: &UsageTracker{}}
	b.compactAndSave(t.Context())
	session, _, err = LoadSession(a.sessionId)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if session.Name != "keeper" {
		t.Errorf("fresh agent's turn-end header dropped the rename, name = %q", session.Name)
	}
}

// compactAndSave creates the session file, so it must record that the file now
// exists — otherwise the next append re-stats it needlessly.
func TestCompactAndSaveMarksHeaderSaved(t *testing.T) {
	setTestHome(t)

	a := &Agent{model: "test-model", workspace: t.TempDir(), sessionId: NewSessionId(), usage: &UsageTracker{}}
	if a.headerSaved {
		t.Fatal("headerSaved should start false")
	}
	a.compactAndSave(t.Context())
	if !a.headerSaved {
		t.Error("compactAndSave created the file but left headerSaved false")
	}
}

// A seeded header lets the turn-end write preserve a loaded Name without
// re-reading the transcript, while still reflecting the agent's current fields.
func TestSeedSessionHeaderPreservesLoadedName(t *testing.T) {
	setTestHome(t)

	id := NewSessionId()
	if err := SaveSession(&Session{Id: id, Name: "loaded", Model: "old-model"}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	loaded, _, err := LoadSession(id)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}

	a := &Agent{model: "new-model", workspace: t.TempDir(), sessionId: id, usage: &UsageTracker{}}
	a.SeedSessionHeader(loaded)
	a.compactAndSave(t.Context())

	session, _, err := LoadSession(id)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if session.Name != "loaded" {
		t.Errorf("seeded name not preserved, got %q", session.Name)
	}
	if session.Model != "new-model" {
		t.Errorf("header should reflect the agent's current model, got %q", session.Model)
	}
}

// WaitForTurn must block until the in-flight turn goroutine signals done, so a
// slash command can't mutate session state while an interrupted turn is draining.
func TestWaitForTurnBlocksUntilDone(t *testing.T) {
	a := &Agent{}
	a.WaitForTurn() // no turn in flight: must return immediately

	done := make(chan struct{})
	a.turnDone = done
	released := make(chan struct{})
	go func() {
		a.WaitForTurn()
		close(released)
	}()

	select {
	case <-released:
		t.Fatal("WaitForTurn returned before the turn's done channel closed")
	case <-time.After(20 * time.Millisecond):
	}

	close(done)
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("WaitForTurn did not return after done closed")
	}
}

// ResumeLoadedSession seeds the agent from an already-loaded session (no second
// disk read) and marks the header saved.
func TestResumeLoadedSessionSeedsFromMemory(t *testing.T) {
	setTestHome(t)

	loaded := &Session{Id: NewSessionId(), Name: "kept", Model: "old-model", CreatedAt: time.Now()}
	msgs := []parallelworks.ChatMessage{{Role: "user", Content: "hi"}}

	a := NewAgent(AgentConfig{Model: "start-model", Workspace: t.TempDir(), Mode: permissions.ModeReadOnly})
	a.ResumeLoadedSession(loaded, msgs)

	if a.sessionId != loaded.Id {
		t.Errorf("sessionId = %q, want %q", a.sessionId, loaded.Id)
	}
	if a.model != "old-model" {
		t.Errorf("model = %q, want old-model (adopted from the loaded session)", a.model)
	}
	if !a.headerSaved {
		t.Error("a resumed session's file exists, so headerSaved should be true")
	}
	if len(a.messages) != 2 || a.messages[0].Role != "system" || a.messages[1].Role != "user" {
		t.Errorf("expected [system, user] messages, got %+v", a.messages)
	}
}

// /clear starts an unpersisted session: no file until the next message, and no
// header state leaking from the old session.
func TestClearStartsUnpersistedSession(t *testing.T) {
	setTestHome(t)

	a := &Agent{model: "test-model", workspace: t.TempDir(), sessionId: NewSessionId(), usage: &UsageTracker{}}
	if err := a.RenameSession("old"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	oldId := a.sessionId

	if _, err := handleClear(t.Context(), a, ""); err != nil {
		t.Fatalf("handleClear: %v", err)
	}
	if a.sessionId == oldId {
		t.Fatal("clear should assign a new session id")
	}
	if a.HasSavedSession() {
		t.Error("cleared session should not persist a file until the next message")
	}

	a.ensureSessionHeader()
	session, _, err := LoadSession(a.sessionId)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if session.Name != "" {
		t.Errorf("old session name leaked into the new session: %q", session.Name)
	}
}

// A 400 from a non-vision model must strip images on the wire only: retry now,
// strip pre-flight later, keep history's images for a post-switch vision model.
func TestRunTurnRetriesWithoutImagesWhenProviderRejectsThem(t *testing.T) {
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, string(body))
		if strings.Contains(string(body), "image_url") && strings.Contains(string(body), "glm-4.6") {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"code":"1210","message":"messages.content.type is invalid, allowed values: ['text']"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"a red square\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	var streamed strings.Builder
	agent := NewAgent(AgentConfig{
		Client:       parallelworks.NewClient(srv.URL),
		Model:        "glm-4.6",
		DisableTools: true,
		OnContent:    func(s string) { streamed.WriteString(s) },
	})
	agent.modelMetadataLoaded = true

	content, err := agent.RunTurn(t.Context(), "whats this picture of [Image #1]", tui.ImageAttachment{
		Placeholder: "[Image #1]",
		Mime:        "image/png",
		Data:        []byte("fakepng"),
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if content != "a red square" {
		t.Errorf("content = %q", content)
	}
	if len(requests) != 2 {
		t.Fatalf("expected the failed request and one retry, got %d requests", len(requests))
	}
	if strings.Contains(requests[1], "image_url") {
		t.Error("retry request still contains image content")
	}
	if !strings.Contains(requests[1], "whats this picture of [Image #1]") {
		t.Error("retry request lost the prompt text")
	}
	if !strings.Contains(streamed.String(), "rejected image input") {
		t.Errorf("user was not told about the downgrade: %q", streamed.String())
	}
	if _, ok := agent.messages[0].Content.([]contentPart); !ok {
		t.Errorf("history must keep its images, got %T", agent.messages[0].Content)
	}

	// A later turn with a new image on the same model strips pre-flight: no
	// failed request, and the user is told the image was withheld.
	if _, err := agent.RunTurn(t.Context(), "and [Image #2]?", tui.ImageAttachment{
		Placeholder: "[Image #2]",
		Mime:        "image/png",
		Data:        []byte("fakepng2"),
	}); err != nil {
		t.Fatalf("second RunTurn: %v", err)
	}
	if len(requests) != 3 {
		t.Fatalf("second turn should send exactly 1 request, got %d total", len(requests))
	}
	if strings.Contains(requests[2], "image_url") {
		t.Error("second turn should strip images pre-flight")
	}
	if !strings.Contains(streamed.String(), "withheld") {
		t.Errorf("user was not told the new image was withheld: %q", streamed.String())
	}

	// Switching to a vision model re-sends the full history's images — the
	// paste-on-wrong-model-then-switch flow must not lose them.
	agent.SetModel("gpt-5-mini")
	if _, err := agent.RunTurn(t.Context(), "now describe both"); err != nil {
		t.Fatalf("post-switch RunTurn: %v", err)
	}
	if len(requests) != 4 {
		t.Fatalf("post-switch turn should send exactly 1 request, got %d total", len(requests))
	}
	if !strings.Contains(requests[3], "image_url") {
		t.Error("post-switch request should carry the history's images again")
	}
}

// A 400 on a turn with no image content anywhere must surface as-is, not retry.
func TestRunTurnBadRequestWithoutImagesDoesNotRetry(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"message":"bad request"}`)
	}))
	defer srv.Close()

	agent := NewAgent(AgentConfig{
		Client:       parallelworks.NewClient(srv.URL),
		Model:        "glm-4.6",
		DisableTools: true,
	})
	agent.modelMetadataLoaded = true

	if _, err := agent.RunTurn(t.Context(), "hello"); err == nil {
		t.Fatal("expected the 400 to surface")
	}
	if requests != 1 {
		t.Errorf("expected exactly 1 request, got %d", requests)
	}
}

func TestWithoutImageParts(t *testing.T) {
	messages := []parallelworks.ChatMessage{
		{Role: "user", Content: "plain text"},
		{Role: "user", Content: []contentPart{
			{Type: "text", Text: "see [Image #1]"},
			{Type: "image_url", ImageURL: &imageURLPart{URL: "data:image/png;base64,x"}},
		}},
		{Role: "user", Content: []any{
			map[string]any{"type": "text", "text": "reloaded [Image #2]"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "u"}},
		}},
	}

	stripped, hadImages := withoutImageParts(messages)
	if !hadImages {
		t.Fatal("expected images to be stripped")
	}
	if stripped[0].Content != "plain text" {
		t.Errorf("string content must be untouched, got %v", stripped[0].Content)
	}
	if stripped[1].Content != "see [Image #1]" {
		t.Errorf("parts content should collapse to text, got %v", stripped[1].Content)
	}
	if stripped[2].Content != "reloaded [Image #2]" {
		t.Errorf("reloaded content should collapse to text, got %v", stripped[2].Content)
	}
	if _, ok := messages[1].Content.([]contentPart); !ok {
		t.Errorf("original messages must keep their images, got %T", messages[1].Content)
	}
	if _, again := withoutImageParts(stripped); again {
		t.Error("second pass should find nothing to strip")
	}
}

// A model that rejects both tool payloads and image parts must recover via the
// combined no-images no-tools retry, latching both downgrades for later turns.
func TestRunTurnComposesToolAndImageDowngrades(t *testing.T) {
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, string(body))
		strict := strings.Contains(string(body), `"model":"strict-model"`)
		if strict && (strings.Contains(string(body), "image_url") || strings.Contains(string(body), `"tools"`)) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"message":"no tools or images"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	agent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL),
		Model:  "strict-model",
	})
	agent.modelMetadataLoaded = true

	content, err := agent.RunTurn(t.Context(), "look at [Image #1]", tui.ImageAttachment{
		Placeholder: "[Image #1]",
		Mime:        "image/png",
		Data:        []byte("fakepng"),
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if content != "ok" {
		t.Errorf("content = %q", content)
	}
	if len(requests) != 4 {
		t.Fatalf("expected original + no-tools + no-images + neither, got %d requests", len(requests))
	}
	last := requests[3]
	if strings.Contains(last, "image_url") || strings.Contains(last, `"tools"`) {
		t.Errorf("final retry should drop both tools and images: %s", last)
	}
	if !agent.disableTools || !agent.stripImages {
		t.Errorf("both downgrades should latch, got disableTools=%v stripImages=%v", agent.disableTools, agent.stripImages)
	}

	if _, err := agent.RunTurn(t.Context(), "again"); err != nil {
		t.Fatalf("second RunTurn: %v", err)
	}
	if len(requests) != 5 {
		t.Fatalf("latched turn should send exactly 1 request, got %d total", len(requests))
	}

	// Switching models clears both latches: the history's image and the tool
	// definitions go back on the wire.
	agent.SetModel("capable-model")
	if _, err := agent.RunTurn(t.Context(), "and now"); err != nil {
		t.Fatalf("post-switch RunTurn: %v", err)
	}
	if len(requests) != 6 {
		t.Fatalf("post-switch turn should send exactly 1 request, got %d total", len(requests))
	}
	if !strings.Contains(requests[5], "image_url") || !strings.Contains(requests[5], `"tools"`) {
		t.Error("post-switch request should carry images and tools again")
	}
}
