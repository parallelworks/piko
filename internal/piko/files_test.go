package piko

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// A web upload streams to the session's files, and is held to the remote ceiling as a paste is.
func TestAttachmentUpload(t *testing.T) {
	s, srv := newTestServer(t)
	on := true
	id := NewSessionId()
	_, err := s.createSession(id, serverapi.CreateSessionRequest{
		Workspace: t.TempDir(), Model: "o:p/m", PermissionMode: "bypass-permissions", RemoteControl: &on,
	}, false, false)
	require.NoError(t, err)

	upload := func(remoteUser string) (int, serverapi.FileUploadResponse) {
		target := srv.URL + "/v1/sessions/" + id + "/attachments?name=" + url.QueryEscape("my clip.mov")
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader("video bytes"))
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
	assert.Equal(t, int64(len("video bytes")), saved.Bytes)
	data, err := os.ReadFile(saved.Path)
	require.NoError(t, err)
	assert.Equal(t, "video bytes", string(data))
}

// A branch takes the files its kept messages name, shared rather than copied, and points them at its own.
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
	named := func(path string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "user", Content: `<video name="clip.mov" path="` + path + `">`}
	}
	require.NoError(t, AppendMessagesBulk(id, []parallelworks.ChatMessage{
		named(kept.Path), {Role: "user", Content: "draft"}, named(dropped.Path),
	}))

	fork, err := s.branchSession(id, serverapi.BranchRequest{HistoryIndex: 1, Kind: "user", ExpectedTotal: 3, HistoryRevision: branchRevision(t, s, id)}, false)
	require.NoError(t, err)
	dir, err := appdirs.CachePath("code-files", fork.Id)
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	forked := filepath.Join(dir, "file-1-kept.mov")
	assert.Equal(t, filepath.Base(forked), entries[0].Name())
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
