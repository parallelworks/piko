package piko

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// realAntigravitySession skips unless the developer asks to run the installed, signed-in agy, which spends a little of the account's quota.
func realAntigravitySession(t *testing.T) (*clientTestRig, *liveSession) {
	t.Helper()
	if os.Getenv("PW_TEST_ANTIGRAVITY") != "1" {
		t.Skip("set PW_TEST_ANTIGRAVITY=1 to test a piko session on the installed, signed-in Antigravity CLI")
	}
	rig := newClientTestRig(t)
	// agy finds its sign-in through the real home; piko's own state stays in the test's XDG folders.
	for _, entry := range fakeBuilds.env {
		if home, ok := strings.CutPrefix(entry, "HOME="); ok {
			t.Setenv("HOME", home)
		}
	}
	if err := os.WriteFile(filepath.Join(rig.ws, "notes.txt"), []byte("probe notes: the secret word is pelican\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: serverapi.AntigravityModelPrefix + "gemini-4-hydrogen", PermissionMode: "accept-edits"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return rig, ls
}

func lastReply(t *testing.T, ls *liveSession) string {
	t.Helper()
	for _, m := range slices.Backward(nonSystemMessages(ls.agent.snapshotMessages())) {
		if m.Role == "assistant" && strings.TrimSpace(chatcontent.Text(m.Content)) != "" {
			return chatcontent.Text(m.Content)
		}
	}
	return ""
}

func calledTool(ls *liveSession, name string) bool {
	return slices.ContainsFunc(ls.agent.snapshotMessages(), func(m parallelworks.ChatMessage) bool {
		return slices.ContainsFunc(m.ToolCalls, func(c parallelworks.ToolCall) bool { return c.Function.Name == name })
	})
}

func TestRealAntigravitySeesAnImageAToolReturned(t *testing.T) {
	rig, ls := realAntigravitySession(t)
	// Noise keeps the file past the few KB up to which agy shows an image in a tool result.
	picture := image.NewRGBA(image.Rect(0, 0, 400, 400))
	for y := range 400 {
		for x := range 400 {
			c := color.RGBA{230, 20, 200, 255}
			if y < 100 {
				c = color.RGBA{uint8(rand.IntN(256)), uint8(rand.IntN(256)), uint8(rand.IntN(256)), 255}
			}
			picture.SetRGBA(x, y, c)
		}
	}
	var data bytes.Buffer
	if err := png.Encode(&data, picture); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rig.ws, "picture.png"), data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if msg := turnError(runAntigravityTurn(t, ls, "Read picture.png once with ReadFile. Which colour fills its lower part: green, magenta, blue or orange? Reply with only that word, or with unseen if you can't see the picture.")); msg != "" {
		t.Fatalf("turn failed: %s", msg)
	}
	if reply := lastReply(t, ls); !strings.Contains(strings.ToLower(reply), "magenta") {
		t.Fatalf("reply = %q", reply)
	}
}

func TestRealAntigravityDamagedImageFailsNoTurn(t *testing.T) {
	_, ls := realAntigravitySession(t)
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 300, 300))); err != nil {
		t.Fatal(err)
	}
	for event := range ls.agent.RunTurnStreaming(t.Context(), "Reply with exactly SEEN.", modelimage.Attachment{Data: data.Bytes()[:data.Len()/2], Mime: "image/png"}) {
		if e, ok := event.(AgentStreamEvent); ok && e.Type == "error" {
			t.Fatalf("turn failed: %s", e.Content)
		}
	}
	if msg := turnError(runAntigravityTurn(t, ls, "Reply with exactly AFTER.")); msg != "" {
		t.Fatalf("the turn after failed: %s", msg)
	}
	if reply := lastReply(t, ls); !strings.Contains(reply, "AFTER") {
		t.Fatalf("reply = %q", reply)
	}
}

// A WebP damaged past its first frame passes piko's check, and the model's API refuses each request holding it.
func TestRealAntigravityLeavesOutAnImageTheModelRefused(t *testing.T) {
	_, ls := realAntigravitySession(t)
	damaged, err := base64.StdEncoding.DecodeString("UklGRsAAAABXRUJQVlA4WAoAAAACAAAADwAADwAAQU5JTQYAAAD/////AABBTk1GSAAAAAAAAAAAAA8AAA8AAGQAAAJWUDggMAAAANABAJ0BKhAAEAACADQloAJ0ugH4AAOwAP7w6Pf/ILlhdcjX/yA/5Af8gP/48gAAAEFOTUZEAAAAAAAAAAAADwAADwAAZAAAAFZQOCAsAAAAlAEAnQEqEAAQAAAANCWgAnS6AAOYAP75k2//kB//kB//kB//ID/iF3sgMAA=")
	if err != nil {
		t.Fatal(err)
	}
	clear(damaged[bytes.LastIndex(damaged, []byte("ANMF"))+32:])
	var events []AgentStreamEvent
	for event := range ls.agent.RunTurnStreaming(t.Context(), "Reply with exactly SEEN.", modelimage.Attachment{Data: damaged, Mime: "image/webp"}) {
		if e, ok := event.(AgentStreamEvent); ok {
			events = append(events, e)
		}
	}
	if msg := turnError(events); !strings.Contains(msg, "(code 400)") {
		t.Fatalf("the refused turn ended with %q", msg)
	}
	if msg := turnError(runAntigravityTurn(t, ls, "Reply with exactly AFTER.")); msg != "" {
		t.Fatalf("the turn after failed: %s", msg)
	}
	if reply := lastReply(t, ls); !strings.Contains(reply, "AFTER") {
		t.Fatalf("reply = %q", reply)
	}
}

func TestRealAntigravityPikoSession(t *testing.T) {
	rig, ls := realAntigravitySession(t)

	if msg := turnError(runAntigravityTurn(t, ls, "Read notes.txt in the workspace with your tools, then reply with only the secret word from it.")); msg != "" {
		t.Fatalf("turn failed: %s", msg)
	}
	if !calledTool(ls, "ReadFile") && !calledTool(ls, "Bash") {
		t.Fatalf("Antigravity read the file without piko's tools: %+v", ls.agent.snapshotMessages())
	}
	if reply := lastReply(t, ls); !strings.Contains(strings.ToLower(reply), "pelican") {
		t.Fatalf("reply = %q", reply)
	}
	afterFirst := ls.agent.snapshotMessages()

	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{PermissionMode: new("read-only")}, false); err != nil {
		t.Fatal(err)
	}
	runAntigravityTurn(t, ls, "Create a file named out.txt containing the word flamingo using your tools, then reply with done.")
	if _, err := os.Stat(filepath.Join(rig.ws, "out.txt")); err == nil {
		t.Fatal("a read-only session let Antigravity write a file")
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{PermissionMode: new("accept-edits")}, false); err != nil {
		t.Fatal(err)
	}

	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("owner:provider/model")}, false); err != nil {
		t.Fatal(err)
	}
	if msg := turnError(runAntigravityTurn(t, ls, "Say the word.")); msg != "" {
		t.Fatalf("platform turn failed: %s", msg)
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new(serverapi.AntigravityModelPrefix + "gemini-4-hydrogen")}, false); err != nil {
		t.Fatal(err)
	}
	runAntigravityTurn(t, ls, "What exact one-word reply did the assistant give to my previous message, \"Say the word.\"? Reply with only that word.")
	if reply := lastReply(t, ls); !strings.Contains(strings.ToLower(reply), "answer") {
		t.Fatalf("Antigravity did not see the platform model's turn: %q", reply)
	}

	ls.agent.SetMessages(afterFirst, nil)
	runAntigravityTurn(t, ls, "Without using any tools, what was the secret word you found? Reply with only the word.")
	if reply := lastReply(t, ls); !strings.Contains(strings.ToLower(reply), "pelican") {
		t.Fatalf("the rewound conversation lost the first turn: %q", reply)
	}

	id := ls.id
	rig.server.shutdownAll("other")
	s := newAppServer(t.Context(), rig.sdk, "test")
	defer s.shutdownAll("other")
	resumed, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: rig.ws}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	runAntigravityTurn(t, resumed, "Without using any tools, repeat the secret word once more. Reply with only the word.")
	if reply := lastReply(t, resumed); !strings.Contains(strings.ToLower(reply), "pelican") {
		t.Fatalf("the resumed session lost its conversation: %q", reply)
	}
	// Every call agy made was one of piko's tools, which piko's permissions checked.
	for _, m := range resumed.agent.snapshotMessages() {
		for _, call := range m.ToolCalls {
			if resumed.agent.currentTools().tool(call.Function.Name) == nil && !antigravityPlumbing[call.Function.Name] {
				t.Errorf("Antigravity ran its own tool %s", call.Function.Name)
			}
		}
	}
}
