package piko

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestDaemonAcceptsSlowImageUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := newGoalRigWithHandler(t, http.NotFoundHandler())
		id := rig.newSession(t)
		data := encodedPNG(t, 2, 2)
		body, err := json.Marshal(serverapi.ImageUploadRequest{Seq: 1, Mime: "image/png", Data: data})
		require.NoError(t, err)

		reader, writer := io.Pipe()
		defer reader.Close()
		go func() {
			defer writer.Close()
			if _, err := writer.Write(body[:1]); err != nil {
				return
			}
			synctest.Sleep(6 * time.Second) // Longer than Huma's default body-read deadline.
			_, _ = writer.Write(body[1:])
		}()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, rig.httpServer.URL+"/v1/sessions/"+id+"/images", reader)
		require.NoError(t, err)
		req.ContentLength = int64(len(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := rig.httpServer.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		response, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(response))
		var saved serverapi.ImageUploadResponse
		require.NoError(t, json.Unmarshal(response, &saved))
		got, err := os.ReadFile(saved.Path)
		require.NoError(t, err)
		require.Equal(t, data, got)
	})
}

func TestImagePreviewsSurviveHistoryReload(t *testing.T) {
	var data bytes.Buffer
	require.NoError(t, jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 1200, 400)), nil))
	content := multimodalContent("Here is the image", []modelimage.Attachment{{Data: data.Bytes(), Mime: "image/jpeg"}})
	raw, err := json.Marshal(content)
	require.NoError(t, err)
	var reloaded any
	require.NoError(t, json.Unmarshal(raw, &reloaded))
	for _, content := range []any{content, reloaded} {
		for _, role := range []string{"user", "tool"} {
			history := messagesToHistory([]parallelworks.ChatMessage{{Role: role, Content: content}}, nil)
			require.Len(t, history, 1)
			require.Len(t, history[0].Images, 1)
			preview := history[0].Images[0]
			require.Equal(t, "image/jpeg", preview.Mime)
			require.LessOrEqual(t, len(preview.Data), 256<<10)
			cfg, _, err := image.DecodeConfig(bytes.NewReader(preview.Data))
			require.NoError(t, err)
			require.Equal(t, 640, cfg.Width)
			require.InDelta(t, 3.0, float64(cfg.Width)/float64(cfg.Height), 0.02)
		}
	}
}

func TestContentImagePreviewsRejectInvalidAndRemoteURLs(t *testing.T) {
	for _, url := range []string{"https://example.com/image.png", "file:///tmp/image.png", "data:image/png;base64,broken"} {
		content := []chatcontent.Part{{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: url}}}
		require.Empty(t, contentImagePreviews(content))
	}
	require.Empty(t, imagePreviews([]modelimage.Attachment{{Data: []byte("not an image")}}))
}

type imageResultTool struct{ data []byte }

func (t imageResultTool) Name() string               { return "image" }
func (t imageResultTool) Description() string        { return "image" }
func (t imageResultTool) Parameters() map[string]any { return nil }
func (t imageResultTool) Execute(_ context.Context, _ json.RawMessage) (string, error) {
	return "text only", nil
}
func (t imageResultTool) ExecuteContent(_ context.Context, _ json.RawMessage) (string, []serverapi.ImageContent, error) {
	return "image output", []serverapi.ImageContent{{Mime: "image/png", Data: t.data}}, nil
}

func TestExecuteToolPreservesImageContent(t *testing.T) {
	im := image.NewRGBA(image.Rect(0, 0, 2, 2))
	im.Set(0, 0, color.RGBA{R: 255, A: 255})
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, im))
	result, err := executeTool(t.Context(), imageResultTool{data: data.Bytes()}, nil)
	require.NoError(t, err)
	require.Equal(t, "image output", result.Text)
	require.Len(t, result.Images, 1)
	require.Equal(t, data.Bytes(), result.Images[0].Data)
	require.Equal(t, "image/png", result.Images[0].Mime)
}

// A tool's image is fitted to the model's size limit, and one over the 25 MiB limit is named in the text instead of being decoded.
func TestToolImagesAreFittedOrLeftOut(t *testing.T) {
	result, err := executeTool(t.Context(), imageResultTool{data: encodedPNG(t, modelimage.MaxDim+100, 20)}, nil)
	require.NoError(t, err)
	require.Equal(t, "image output", result.Text)
	require.Len(t, result.Images, 1)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(result.Images[0].Data))
	require.NoError(t, err)
	require.Equal(t, modelimage.MaxDim, cfg.Width)

	// The decoders skip what follows a picture, so this one could still be read.
	huge := make([]byte, modelimage.MaxReadBytes+1)
	copy(huge, encodedPNG(t, 20, 20))
	result, err = executeTool(t.Context(), imageResultTool{data: huge}, nil)
	require.NoError(t, err)
	require.Equal(t, "image output\nTool image exceeds the 25MiB image limit.", result.Text)
	require.Empty(t, result.Images)
}

// A damaged image still starts as a PNG does, but reaches the model neither from ReadFile nor from a prompt that names it.
func TestADamagedImageIsNotSentToTheModel(t *testing.T) {
	ws := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ws, "shot.png"), encodedPNG(t, 20, 20)[:20], 0o600))

	result, err := executeTool(t.Context(), &ReadFileTool{workspace: ws}, json.RawMessage(`{"path":"shot.png"}`))
	require.NoError(t, err)
	require.Empty(t, result.Images)
	require.Equal(t, "Error: shot.png appears to be a binary file", result.Text)

	_, images := (&Agent{workspace: ws}).resolveFileRefs("look at @shot.png")
	require.Empty(t, images)
}

func TestImageEventCountsTowardReplayBudget(t *testing.T) {
	require.Equal(t, 1024+len("image/png"), eventPayloadBytes(serverapi.StreamEvent{Images: []serverapi.ImageContent{{Mime: "image/png", Data: make([]byte, 1024)}}}))
}

func TestImageResultsStreamAndRemainInHistory(t *testing.T) {
	setTestHome(t)
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 1200, 400))))
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"image-call\",\"function\":{\"name\":\"image\",\"arguments\":\"{}\"}}]}}]}\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(server.URL), Model: "test"})
	agent.modelMetadataLoaded = true
	agent.tools.AddTools([]ToolImpl{imageResultTool{data: data.Bytes()}})
	var previews []serverapi.ImageContent
	for event := range agent.RunTurnStreaming(t.Context(), "Show the image") {
		if event, ok := event.(AgentStreamEvent); ok {
			require.NotEqual(t, "error", event.Type, event.Content)
			if event.Type == "images" {
				previews = append(previews, event.Images...)
			}
		}
	}
	require.Len(t, previews, 1)
	for _, item := range agent.ConversationHistory() {
		if item.Kind == "tool_result" {
			require.Equal(t, previews, item.Images)
			return
		}
	}
	t.Fatal("image result was missing from history")
}

func encodedPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, image.NewRGBA(image.Rect(0, 0, width, height))))
	return data.Bytes()
}

func TestImagePreviewsNameTheirOriginals(t *testing.T) {
	original := encodedPNG(t, 2880, 1800)
	images := []modelimage.Attachment{{Data: original, Mime: "image/png"}, {Data: original, Mime: "image/png"}}
	streamed := imagePreviews(images)
	history := messagesToHistory([]parallelworks.ChatMessage{{Role: "user", Content: multimodalContent("two shots", images)}}, nil)
	require.Len(t, history, 1)
	require.Equal(t, streamed, history[0].Images)
	require.Len(t, streamed, 2)
	require.Equal(t, serverapi.OriginalRef(original, 0), streamed[0].Ref)
	require.Equal(t, serverapi.OriginalRef(original, 1), streamed[1].Ref)
	for _, preview := range streamed {
		require.Equal(t, "image/png", preview.OriginalMime)
		require.Equal(t, len(original), preview.OriginalSize)
		require.Regexp(t, serverapi.OriginalRefPattern, preview.Ref)
		require.Equal(t, serverapi.ImageDigest(original), serverapi.OriginalRefDigest(preview.Ref))
	}
}

func seedImageSession(t *testing.T, id string, remoteControl bool, content any) {
	t.Helper()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: "/w", RemoteControl: remoteControl, CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: content}, ""))
}

type imageReply struct {
	status int
	header http.Header
	body   []byte
}

func getImage(t *testing.T, base, id, ref string) imageReply {
	t.Helper()
	return getImageAt(t, base+"/v1/sessions/"+id+"/images/"+ref)
}

func getImageAt(t *testing.T, url string) imageReply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return imageReply{status: resp.StatusCode, header: resp.Header, body: body}
}

func TestSessionImageServesTheOriginal(t *testing.T) {
	_, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	original := encodedPNG(t, 2880, 1800)
	content := multimodalContent("look", []modelimage.Attachment{{Data: original, Mime: "image/png"}})
	openId, closedId := "20240101-000000-1a1a", "20240101-000000-2b2b"
	seedImageSession(t, openId, true, content)
	seedImageSession(t, closedId, false, content)
	detail := getJSON[serverapi.SessionDetail](t, local.URL+"/v1/sessions/"+openId)
	require.Len(t, detail.History, 1)
	require.Len(t, detail.History[0].Images, 1)
	ref := detail.History[0].Images[0].Ref

	for name, base := range map[string]string{"local": local.URL, "remote": remote.URL} {
		reply := getImage(t, base, openId, ref)
		require.Equal(t, http.StatusOK, reply.status, "%s: %s", name, reply.body)
		require.Equal(t, original, reply.body, name)
		require.Equal(t, "image/png", reply.header.Get("Content-Type"), name)
		require.Equal(t, "nosniff", reply.header.Get("X-Content-Type-Options"), name)
		require.Equal(t, "private, max-age=31536000, immutable", reply.header.Get("Cache-Control"), name)
	}

	reply := getImage(t, local.URL, closedId, ref)
	require.Equal(t, http.StatusOK, reply.status, "the owner reads a session without remote control: %s", reply.body)
	reply = getImage(t, remote.URL, closedId, ref)
	require.Equal(t, http.StatusForbidden, reply.status, "%s", reply.body)
	require.Contains(t, string(reply.body), string(problems.RemoteControlOff.Code))

	other := serverapi.OriginalRef(encodedPNG(t, 4, 4), 0)
	require.Equal(t, http.StatusNotFound, getImage(t, local.URL, openId, other).status)
	require.Equal(t, http.StatusNotFound, getImage(t, local.URL, "20249999-999999-ffff", ref).status)
	for _, bad := range []string{"abc", serverapi.ImageDigest(original), serverapi.ImageDigest(original) + "-01", strings.ToUpper(ref)} {
		require.Equal(t, http.StatusBadRequest, getImage(t, local.URL, openId, bad).status, bad)
	}
}

func TestSessionImageRefusesWhatIsNotARasterImage(t *testing.T) {
	_, srv := newTestServer(t)
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	id := "20240101-000000-3c3c"
	seedImageSession(t, id, true, []chatcontent.Part{{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(svg)}}})
	require.Equal(t, http.StatusNotFound, getImage(t, srv.URL, id, serverapi.OriginalRef(svg, 0)).status)
}

func TestSessionImageReadsALiveSession(t *testing.T) {
	s, srv := newTestServer(t)
	unsaved, saved := encodedPNG(t, 30, 20), encodedPNG(t, 20, 30)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)

	// A turn holds its prompt out of the transcript until the model takes it.
	ls.agent.messagesMu.Lock()
	ls.agent.messages = append(ls.agent.messages, parallelworks.ChatMessage{Role: "user", Content: multimodalContent("unsaved", []modelimage.Attachment{{Data: unsaved, Mime: "image/png"}})})
	ls.agent.messagesMu.Unlock()
	reply := getImage(t, srv.URL, id, serverapi.OriginalRef(unsaved, 0))
	require.Equal(t, http.StatusOK, reply.status, "%s", reply.body)
	require.Equal(t, unsaved, reply.body)

	ls.agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: multimodalContent("saved", []modelimage.Attachment{{Data: saved, Mime: "image/png"}})})
	ls.agent.hibernate()
	reply = getImage(t, srv.URL, id, serverapi.OriginalRef(saved, 0))
	require.Equal(t, http.StatusOK, reply.status, "hibernated: %s", reply.body)
	require.Equal(t, saved, reply.body)
}

func TestSessionImageOpensAnEchoedImageThatNeverJoinedTheConversation(t *testing.T) {
	s, srv := newTestServer(t)
	blocked := encodedPNG(t, 24, 16)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)

	previews := ls.agent.echoedImages.previews([]modelimage.Attachment{{Data: blocked, Mime: "image/png"}})
	require.Len(t, previews, 1)
	reply := getImage(t, srv.URL, id, previews[0].Ref)
	require.Equal(t, http.StatusOK, reply.status, "%s", reply.body)
	require.Equal(t, blocked, reply.body)
}

func TestEchoedImagesDropTheOldestPastTheirBudget(t *testing.T) {
	var echoed echoedImages
	data := make([]byte, maxEchoedImageBytes/3+1)
	for _, digest := range []string{"first", "second", "third"} {
		echoed.remember(digest, data)
	}
	_, kept := echoed.find("first")
	require.False(t, kept)
	for _, digest := range []string{"second", "third"} {
		_, kept = echoed.find(digest)
		require.True(t, kept, digest)
	}
	echoed.remember("whole", make([]byte, maxEchoedImageBytes+1))
	_, kept = echoed.find("whole")
	require.False(t, kept, "an image over the whole budget is not kept")
}

func TestSessionImageMissDoesNotReadAnUnchangedFileAgain(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	_, srv := newTestServer(t)
	first, later := encodedPNG(t, 12, 8), encodedPNG(t, 8, 12)
	id := "20240101-000000-4d4d"
	seedImageSession(t, id, true, multimodalContent("first", []modelimage.Attachment{{Data: first, Mime: "image/png"}}))
	laterRef := serverapi.OriginalRef(later, 0)
	require.Equal(t, http.StatusNotFound, getImage(t, srv.URL, id, laterRef).status)

	path, err := sessionFilePath(id)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(path, 0))
	require.Equal(t, http.StatusNotFound, getImage(t, srv.URL, id, laterRef).status, "the index answers a miss without the file")
	require.NoError(t, os.Chmod(path, 0o600))

	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: multimodalContent("later", []modelimage.Attachment{{Data: later, Mime: "image/png"}})}, ""))
	reply := getImage(t, srv.URL, id, laterRef)
	require.Equal(t, http.StatusOK, reply.status, "a changed file is read again: %s", reply.body)
	require.Equal(t, later, reply.body)
}

var imageNotePattern = regexp.MustCompile(`\[Image not shown, read it from ([^\]]+)\]`)

// requestImages returns the images a chat request sends whole and the files its notes name.
func requestImages(t *testing.T, body string) (sent [][]byte, notes []string) {
	t.Helper()
	var request struct {
		Messages []parallelworks.ChatMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &request))
	for _, message := range request.Messages {
		for _, image := range contentImages(message.Content) {
			sent = append(sent, image.Data)
		}
		for _, note := range imageNotePattern.FindAllStringSubmatch(chatcontent.Text(message.Content), -1) {
			notes = append(notes, note[1])
		}
	}
	return sent, notes
}

const seenReply = "data: {\"choices\":[{\"delta\":{\"content\":\"seen\"}}]}\n\ndata: [DONE]\n\n"

func imageTurnAgent(t *testing.T) (*Agent, *[]string) {
	t.Helper()
	return recordingAgent(t, t.TempDir(), func(string) (int, string) { return http.StatusOK, seenReply })
}

// recordingAgent works in workspace against a gateway that records each chat request and answers it with answer.
func recordingAgent(t *testing.T, workspace string, answer func(body string) (int, string)) (*Agent, *[]string) {
	t.Helper()
	setTestHome(t)
	var requests []string
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		if !strings.Contains(body, `"messages"`) {
			return http.StatusOK, seenReply
		}
		requests = append(requests, body)
		return answer(body)
	}))
	t.Cleanup(srv.Close)
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "m", Workspace: workspace, SessionId: NewSessionId()})
	suppressAutoName(agent)
	return agent, &requests
}

// Every later request names an image by the same file, so a prompt cache holds.
func TestEarlierTurnsImagesGoOutAsNotes(t *testing.T) {
	agent, requests := imageTurnAgent(t)
	first, second := encodedPNG(t, 4, 4), encodedPNG(t, 6, 6)
	_, err := agent.RunTurn(t.Context(), "look at [Image #1]", modelimage.Attachment{Placeholder: "[Image #1]", Mime: "image/png", Data: first})
	require.NoError(t, err)
	_, err = agent.RunTurn(t.Context(), "and [Image #2]", modelimage.Attachment{Placeholder: "[Image #2]", Mime: "image/png", Data: second})
	require.NoError(t, err)
	_, err = agent.RunTurn(t.Context(), "compare them")
	require.NoError(t, err)
	require.Len(t, *requests, 3)

	sent, notes := requestImages(t, (*requests)[0])
	require.Equal(t, [][]byte{first}, sent)
	require.Empty(t, notes)

	sent, notes = requestImages(t, (*requests)[1])
	require.Equal(t, [][]byte{second}, sent)
	require.Len(t, notes, 1)
	saved, err := os.ReadFile(notes[0])
	require.NoError(t, err)
	require.Equal(t, first, saved)
	require.True(t, agent.ownsSessionFile(notes[0]), "reading a saved image back would ask first")

	sent, later := requestImages(t, (*requests)[2])
	require.Empty(t, sent)
	require.Len(t, later, 2)
	require.Equal(t, notes[0], later[0])
	saved, err = os.ReadFile(later[1])
	require.NoError(t, err)
	require.Equal(t, second, saved)

	var kept int64
	for _, message := range agent.snapshotMessages() {
		kept += countImageParts(message.Content)
	}
	require.EqualValues(t, 2, kept, "the transcript lost an image the requests left out")
}

// A note held for the next turn leads it, so its image is that turn's own.
func TestHeldNoteImageGoesOutWithTheTurnItLeads(t *testing.T) {
	agent, requests := imageTurnAgent(t)
	image := encodedPNG(t, 4, 4)
	agent.queueUserNote(userNote{text: "see [Image #1]", images: []modelimage.Attachment{{Placeholder: "[Image #1]", Mime: "image/png", Data: image}}})
	_, err := agent.RunTurn(t.Context(), "go on")
	require.NoError(t, err)
	require.Len(t, *requests, 1)
	sent, _ := requestImages(t, (*requests)[0])
	require.Equal(t, [][]byte{image}, sent)
}

// Without ReadFile the model could not follow a note.
func TestEarlierImagesStayWholeWithoutTools(t *testing.T) {
	agent, requests := imageTurnAgent(t)
	agent.setToolsDisabled(true)
	image := encodedPNG(t, 4, 4)
	_, err := agent.RunTurn(t.Context(), "look at [Image #1]", modelimage.Attachment{Placeholder: "[Image #1]", Mime: "image/png", Data: image})
	require.NoError(t, err)
	_, err = agent.RunTurn(t.Context(), "and again")
	require.NoError(t, err)
	require.Len(t, *requests, 2)
	sent, notes := requestImages(t, (*requests)[1])
	require.Equal(t, [][]byte{image}, sent)
	require.Empty(t, notes)
}

// A handoff keeps its prompt unanswered, so the next model still needs its images.
func TestResumedTurnSendsItsKeptPromptImages(t *testing.T) {
	agent, requests := imageTurnAgent(t)
	image := encodedPNG(t, 4, 4)
	agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: multimodalContent("look at [Image #1]", []modelimage.Attachment{{Mime: "image/png", Data: image}})})
	agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(switchedModelReminder)})
	_, err := agent.RunTurn(context.WithValue(t.Context(), resumedTurnKey{}, true), "")
	require.NoError(t, err)
	require.Len(t, *requests, 1)
	sent, notes := requestImages(t, (*requests)[0])
	require.Equal(t, [][]byte{image}, sent)
	require.Empty(t, notes)
}

// A note's file is named by the image's bytes, since a transcript image's declared type is not checked.
func TestImageNoteNamesItsFileByTheBytes(t *testing.T) {
	agent, _ := imageTurnAgent(t)
	note := agent.imageNote("data:image/x/../../../escape;base64," + base64.StdEncoding.EncodeToString(encodedPNG(t, 4, 4)))
	path := imageNotePattern.FindStringSubmatch(note)
	require.Len(t, path, 2, note)
	require.True(t, agent.ownsSessionFile(path[1]), "the copy left the session's images: %s", path[1])
	require.True(t, strings.HasSuffix(path[1], ".png"), path[1])
}

// The mime comes from the fitted bytes, not from what the client sent.
func TestUploadedImagesAreFittedForTheModel(t *testing.T) {
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	path, err := ls.agent.SaveImageAttachment(1, encodedPNG(t, 3000, 100), "image/png")
	require.NoError(t, err)

	images, err := ls.imageAttachments([]serverapi.ImageRef{{Placeholder: "[Image #1]", Path: path, Mime: "image/jpeg"}})
	require.NoError(t, err)
	require.Len(t, images, 1)
	require.Equal(t, "image/png", images[0].Mime)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(images[0].Data))
	require.NoError(t, err)
	require.Equal(t, modelimage.MaxDim, cfg.Width)
}
