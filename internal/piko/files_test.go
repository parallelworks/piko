package piko

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttachedFileName(t *testing.T) {
	long := strings.Repeat("é", 150) + ".mov"
	for name, want := range map[string]string{
		"IMG_0042.MOV":                   "IMG_0042.MOV",
		"../../etc/passwd":               "passwd",
		`C:\Users\me\clip one.mov`:       "clip one.mov",
		"":                               "file",
		"..":                             "file",
		" \t":                            "file",
		"a\x00b\nc:d.txt":                "a_b_c_d.txt",
		"Tom & Jerry's.mov":              "Tom _ Jerry_s.mov",
		"clip$(id)`id`.mov":              "clip_(id)_id_.mov",
		"clip\u0085\u2028\u2029x.mov":    "clip___x.mov",
		"clip\u202evom.exe":              "clip_vom.exe",
		"a\u2066b\u200fc.mov":            "a_b_c.mov",
		"x\u1fefid\u1fef.mov":            "x_id_.mov",
		"＄(id)｀id｀＼..／x≮.mov":            "_(id)_id__.._x_.mov",
		"\u1100\u1161\u11a8.mov":         "\uac01.mov",
		long:                             strings.Repeat("é", maxFileNameRunes-4) + ".mov",
		strings.Repeat("日", 90) + ".mov": strings.Repeat("日", (maxFileNameBytes-4)/3) + ".mov",
		"x." + strings.Repeat("y", 40):   "x." + strings.Repeat("y", 40),
	} {
		got := attachedFileName(name)
		assert.Equal(t, want, got, "%q", name)
		assert.LessOrEqual(t, len(got), maxFileNameBytes, "Linux refuses a name past 255 bytes")
	}
}

func TestSaveFileAttachmentNumbersAndKeepsTheName(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	first, err := a.SaveFileAttachment("clip.mov", strings.NewReader("frames"))
	require.NoError(t, err)
	second, err := a.SaveFileAttachment("clip.mov", strings.NewReader("more"))
	require.NoError(t, err)

	assert.Equal(t, "file-1-clip.mov", filepath.Base(first.Path))
	assert.Equal(t, "file-2-clip.mov", filepath.Base(second.Path))
	assert.Equal(t, int64(6), first.Bytes)
	data, err := os.ReadFile(first.Path)
	require.NoError(t, err)
	assert.Equal(t, "frames", string(data))
	assert.True(t, a.ownsSessionFile(first.Path), "the agent reads an attached file without asking")
}

func TestSaveFileAttachmentRefusals(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	_, err := a.SaveFileAttachment("empty.mov", strings.NewReader(""))
	require.ErrorIs(t, err, errFileEmpty)

	held, err := appdirs.CacheFile("code-files", a.sessionId, "file-1-big.mov")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(held, nil, 0o600))
	require.NoError(t, os.Truncate(held, maxSessionFileBytes-4))
	_, err = a.SaveFileAttachment("over.mov", strings.NewReader("12345"))
	require.ErrorIs(t, err, errFileQuota)

	require.NoError(t, os.Truncate(held, maxSessionFileBytes))
	_, err = a.SaveFileAttachment("full.mov", strings.NewReader("1"))
	require.ErrorIs(t, err, errFileQuota)

	dir, err := appdirs.CachePath("code-files", a.sessionId)
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "a refused upload leaves no file behind")
}

// Uploads at once share the session's room, so together they never pass its quota, even through a second agent the
// daemon runs on the session, as when it adopts an evicted session again.
func TestSaveFileAttachmentSharesTheQuotaAcrossUploads(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId()}
	other := &Agent{sessionId: a.sessionId}
	held, err := appdirs.CacheFile("code-files", a.sessionId, "file-1-big.mov")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(held, nil, 0o600))
	require.NoError(t, os.Truncate(held, maxSessionFileBytes-10))

	body, sending := io.Pipe()
	first := make(chan error, 1)
	go func() {
		_, err := a.SaveFileAttachment("first.mov", body)
		first <- err
	}()
	_, err = sending.Write([]byte("1"))
	require.NoError(t, err)
	second, err := other.SaveFileAttachment("second.mov", strings.NewReader("12345"))
	require.NoError(t, err)
	_, err = sending.Write([]byte("234567890"))
	require.NoError(t, err)
	require.NoError(t, sending.Close())
	require.ErrorIs(t, <-first, errFileQuota, "the first upload stops at the room the second left it")

	dir := filepath.Dir(held)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	total := int64(0)
	for _, e := range entries {
		info, err := e.Info()
		require.NoError(t, err)
		total += info.Size()
	}
	assert.Equal(t, int64(maxSessionFileBytes-10+5), total)
	assert.FileExists(t, second.Path)
}

// An upload under way when /clear moves its agent to a new session stays held to the session it arrives in.
func TestSaveFileAttachmentKeepsItsSessionsQuotaAcrossAClear(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId()}
	cleared := a.sessionId
	held, err := appdirs.CacheFile("code-files", cleared, "file-1-big.mov")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(held, nil, 0o600))
	require.NoError(t, os.Truncate(held, maxSessionFileBytes-10))

	body, sending := io.Pipe()
	first := make(chan error, 1)
	go func() {
		_, err := a.SaveFileAttachment("first.mov", body)
		first <- err
	}()
	_, err = sending.Write([]byte("1"))
	require.NoError(t, err)
	a.sessionId = NewSessionId()
	_, err = a.SaveFileAttachment("fresh.mov", strings.NewReader("12345"))
	require.NoError(t, err)
	_, err = sending.Write([]byte("2345678901"))
	require.NoError(t, err)
	require.NoError(t, sending.Close())
	require.ErrorIs(t, <-first, errFileQuota, "the cleared session's files stay within its quota")
	entries, err := os.ReadDir(filepath.Dir(held))
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

// Files arriving at once hold only what they have written, so small ones never crowd each other out.
func TestSaveFileAttachmentsArriveTogether(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId()}
	done := make(chan error, 5)
	var sending []*io.PipeWriter
	for i := range cap(done) {
		body, w := io.Pipe()
		sending = append(sending, w)
		go func() {
			_, err := a.SaveFileAttachment(fmt.Sprintf("clip-%d.mov", i), body)
			_ = body.CloseWithError(err)
			done <- err
		}()
		_, err := w.Write([]byte("frame"))
		require.NoError(t, err)
	}
	for _, w := range sending {
		require.NoError(t, w.Close())
	}
	for range sending {
		require.NoError(t, <-done)
	}
}

// A file takes the name its message names only once whole, so a daemon stopping mid-upload leaves nothing that passes
// for it, and what such an upload left is cleared once its time is up.
func TestSaveFileAttachmentNamesTheFileOnceWhole(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId()}
	require.NoError(t, SaveSession(&Session{Id: a.sessionId, Model: "m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	cut, err := appdirs.CacheFile("code-files", a.sessionId, ".file-1-cut.mov.part")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cut, []byte("cut short"), 0o600))
	expired := time.Now().Add(-serverapi.FileUploadTimeout - time.Minute)
	require.NoError(t, os.Chtimes(cut, expired, expired))
	elsewhere := filepath.Join(filepath.Dir(cut), ".file-2-elsewhere.mov.part")
	require.NoError(t, os.WriteFile(elsewhere, []byte("still uploading"), 0o600))
	names := func(session string) []string {
		dir, err := appdirs.CachePath("code-files", session)
		require.NoError(t, err)
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		var out []string
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}

	body, sending := io.Pipe()
	type result struct {
		saved serverapi.FileUploadResponse
		err   error
	}
	done := make(chan result, 1)
	go func() {
		saved, err := a.SaveFileAttachment("clip.mov", body)
		done <- result{saved, err}
	}()
	_, err = sending.Write([]byte("half"))
	require.NoError(t, err)
	assert.Equal(t, []string{".file-2-elsewhere.mov.part", ".file-3-clip.mov.part"}, names(a.sessionId), "an upload another daemon is still making keeps its number")
	fork, err := forkSavedSession(a.sessionId, "")
	require.NoError(t, err)
	assert.Empty(t, names(fork.Id), "a fork takes whole files only")

	_, err = sending.Write([]byte(" and the rest"))
	require.NoError(t, err)
	require.NoError(t, sending.Close())
	r := <-done
	require.NoError(t, r.err)
	assert.Equal(t, "file-3-clip.mov", filepath.Base(r.saved.Path))
	assert.Equal(t, []string{".file-2-elsewhere.mov.part", "file-3-clip.mov"}, names(a.sessionId))
	data, err := os.ReadFile(r.saved.Path)
	require.NoError(t, err)
	assert.Equal(t, "half and the rest", string(data))
}

// An upload that runs out of time is the client's to retry, not a daemon failure.
func TestSaveFileAttachmentOutOfTime(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId()}
	_, err := a.SaveFileAttachment("slow.mov", io.MultiReader(strings.NewReader("some"), iotest.ErrReader(yamux.ErrTimeout)))
	p, ok := errors.AsType[*problem.Problem](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, http.StatusRequestTimeout, p.Status)
	dir, err := appdirs.CachePath("code-files", a.sessionId)
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)

	held := filepath.Join(dir, "file-1-big.mov")
	require.NoError(t, os.WriteFile(held, nil, 0o600))
	require.NoError(t, os.Truncate(held, maxSessionFileBytes-2))
	_, err = a.SaveFileAttachment("over.mov", &lastBytesTimeout{data: "12345"})
	require.ErrorIs(t, err, errFileQuota, "the bytes that came with the timeout were refused first")
}

// lastBytesTimeout hands over its bytes with the timeout, as a chunked body can.
type lastBytesTimeout struct{ data string }

func (r *lastBytesTimeout) Read(p []byte) (int, error) {
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, yamux.ErrTimeout
}

// A web upload streams to the session's files, and is held to the remote ceiling as a paste is.
func TestAttachmentUpload(t *testing.T) {
	s, srv := newTestServer(t)
	on := true
	id := NewSessionId()
	_, err := s.createSession(id, serverapi.CreateSessionRequest{
		Workspace: t.TempDir(), Model: "o:p/m", PermissionMode: "bypass-permissions", RemoteControl: &on,
	}, false, false)
	require.NoError(t, err)

	// Past huma's 1MiB default for a body it reads itself.
	video := strings.Repeat("video bytes ", 200_000)
	upload := func(remoteUser string) (int, serverapi.FileUploadResponse) {
		target := srv.URL + "/v1/sessions/" + id + "/attachments?name=" + url.QueryEscape("my clip.mov")
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(video))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "video/quicktime")
		if remoteUser != "" {
			req.Header.Set("X-PW-User", remoteUser)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		var out serverapi.FileUploadResponse
		if resp.StatusCode == http.StatusOK {
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		}
		return resp.StatusCode, out
	}
	status, _ := upload("web-user")
	assert.Equal(t, http.StatusForbidden, status)

	status, saved := upload("")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "file-1-my clip.mov", filepath.Base(saved.Path))
	assert.Equal(t, int64(len(video)), saved.Bytes)
	data, err := os.ReadFile(saved.Path)
	require.NoError(t, err)
	assert.Equal(t, video, string(data))
}

// A branch takes the files its kept messages name, and the ones the prompt it hands back for its composer names, shared
// rather than copied, and points its messages at its own.
func TestBranchKeepsTheFilesItsMessagesName(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	defer s.shutdownAll("test")
	id := NewSessionId()
	a := &Agent{sessionId: id}
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	kept, err := a.SaveFileAttachment("kept.mov", strings.NewReader("kept"))
	require.NoError(t, err)
	dropped, err := a.SaveFileAttachment("dropped.mov", strings.NewReader("dropped"))
	require.NoError(t, err)
	drafted, err := a.SaveFileAttachment("drafted.mov", strings.NewReader("drafted"))
	require.NoError(t, err)
	named := func(path string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "user", Content: `<video name="clip.mov" path="` + path + `">`}
	}
	// Another session's file-2 is not this session's.
	elsewhere := filepath.Join(filepath.Dir(filepath.Dir(dropped.Path)), "20200101-000000-abcd", filepath.Base(dropped.Path))
	// Beside a paste, the path is in the typed text around the paste's pointer.
	withPaste, _ := pointerMessage(t, a, `<video name="old.mov" path="`+elsewhere+`"> <video name="clip.mov" path="`+kept.Path+`"> `, "notes")
	require.NoError(t, AppendMessagesBulk(id, []parallelworks.ChatMessage{
		withPaste, named(drafted.Path), named(dropped.Path),
	}))

	fork, err := s.branchSession(id, serverapi.BranchRequest{HistoryIndex: 1, Kind: "user", ExpectedTotal: 3, HistoryRevision: branchRevision(t, s, id)}, false)
	require.NoError(t, err)
	dir, err := appdirs.CachePath("code-files", fork.Id)
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{"file-1-kept.mov", "file-3-drafted.mov"}, names, "the session's files its kept messages and its draft name")
	forked := filepath.Join(dir, "file-1-kept.mov")
	original, err := os.Stat(kept.Path)
	require.NoError(t, err)
	linked, err := os.Stat(forked)
	require.NoError(t, err)
	assert.True(t, os.SameFile(original, linked), "the branch copied a file it could share")

	_, msgs, _, err := LoadSession(fork.Id)
	require.NoError(t, err)
	require.NotEmpty(t, msgs)
	assert.Contains(t, promptText(msgs[0]), forked)
}

// A command's record hands back the command as typed, so a branch at one keeps the files its invocation names.
func TestBranchKeepsTheFilesACommandHandsBackNames(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record func(t *testing.T, id, path string)
		index  int
	}{
		{"goal", func(t *testing.T, id, path string) {
			require.NoError(t, AppendMessagesBulk(id, []parallelworks.ChatMessage{{
				Role: "user", Content: `<command-input>/goal watch <video path="` + path + `"></command-input>` + "\n<command-stdout>Goal set.</command-stdout>",
			}}))
		}, 0},
		{"compact", func(t *testing.T, id, path string) {
			require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "first"}, ""))
			PersistCompaction(id, []parallelworks.ChatMessage{{Role: "user", Content: compactSummaryMarker + "first"}}, SessionCompaction{Summary: "one", Command: "/compact keep " + path}, nil)
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
			defer s.shutdownAll("test")
			id := NewSessionId()
			a := &Agent{sessionId: id}
			require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}))
			saved, err := a.SaveFileAttachment("clip.mov", strings.NewReader("frames"))
			require.NoError(t, err)
			tc.record(t, id, saved.Path)
			history, err := s.readSavedTranscript(id, true)
			require.NoError(t, err)
			require.Contains(t, history.history[tc.index].ToolName, saved.Path)

			fork, err := s.branchSession(id, serverapi.BranchRequest{HistoryIndex: tc.index, Kind: "user", ExpectedTotal: len(history.history), HistoryRevision: branchRevision(t, s, id)}, false)
			require.NoError(t, err)
			dir, err := appdirs.CachePath("code-files", fork.Id)
			require.NoError(t, err)
			assert.FileExists(t, filepath.Join(dir, "file-1-clip.mov"), "the branch keeps the file the command it hands back names")
		})
	}
}

// A branch keeps the files a kept skill, prompt or /compact names as typed and points it at its own copies, so a branch
// of the branch at it keeps the file the prompt it hands back names.
func TestBranchKeepsTheFilesAKeptCommandNames(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record func(t *testing.T, id, path string)
		index  int
	}{
		{"skill", func(t *testing.T, id, path string) {
			msg := parallelworks.ChatMessage{Role: "user", Content: "<skill_content>Watch " + path + "</skill_content>"}
			markSkillInvocationMessage(&msg, `/watch <video path="`+path+`">`)
			require.NoError(t, AppendMessagesBulk(id, []parallelworks.ChatMessage{msg, {Role: "assistant", Content: "Watched."}}))
		}, 0},
		{"prompt", func(t *testing.T, id, path string) {
			msg := parallelworks.ChatMessage{Role: "user", Content: "Describe the video."}
			markSkillInvocationMessage(&msg, `/mcp__media__describe <video path="`+path+`">`)
			require.NoError(t, AppendMessagesBulk(id, []parallelworks.ChatMessage{msg, {Role: "assistant", Content: "Described."}}))
		}, 0},
		{"compact", func(t *testing.T, id, path string) {
			require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "first"}, ""))
			PersistCompaction(id, []parallelworks.ChatMessage{{Role: "user", Content: compactSummaryMarker + "first"}}, SessionCompaction{Summary: "one", Command: "/compact keep " + path}, nil)
			require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "Kept."}, ""))
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
			defer s.shutdownAll("test")
			id := NewSessionId()
			a := &Agent{sessionId: id}
			require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}))
			saved, err := a.SaveFileAttachment("clip.mov", strings.NewReader("frames"))
			require.NoError(t, err)
			tc.record(t, id, saved.Path)
			history, err := s.readSavedTranscript(id, true)
			require.NoError(t, err)
			last := len(history.history) - 1
			require.Equal(t, "assistant", history.history[last].Kind)

			branch, err := s.branchSession(id, serverapi.BranchRequest{HistoryIndex: last, Kind: "assistant", ExpectedTotal: len(history.history), HistoryRevision: branchRevision(t, s, id)}, false)
			require.NoError(t, err)
			dir, err := appdirs.CachePath("code-files", branch.Id)
			require.NoError(t, err)
			copied := filepath.Join(dir, "file-1-clip.mov")
			assert.FileExists(t, copied)
			history, err = s.readSavedTranscript(branch.Id, true)
			require.NoError(t, err)
			shown := history.history[tc.index]
			assert.Contains(t, shown.Text+shown.ToolName, copied, "the branch shows the command naming its own copy")

			again, err := s.branchSession(branch.Id, serverapi.BranchRequest{HistoryIndex: tc.index, Kind: "user", ExpectedTotal: len(history.history), HistoryRevision: branchRevision(t, s, branch.Id)}, false)
			require.NoError(t, err)
			dir, err = appdirs.CachePath("code-files", again.Id)
			require.NoError(t, err)
			assert.FileExists(t, filepath.Join(dir, "file-1-clip.mov"), "a branch at the command keeps the file it hands back")
		})
	}
}
