package piko

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func daemonPost(t *testing.T, rig *clientTestRig, path string, body any, remote bool) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	if remote {
		request.Header.Set("X-PW-User", "owner")
	}
	response := httptest.NewRecorder()
	rig.server.handler().ServeHTTP(response, request)
	return response
}

// The image goes up while the reader types, and the session started after takes it without its bytes.
func TestAStagedImageIsSavedWithTheSessionByItsToken(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	data := encodedPNG(t, 3, 2)

	staged := daemonPost(t, rig, "/v1/images", serverapi.StagedImageRequest{Mime: "image/png", Data: data}, false)
	require.Equal(t, http.StatusOK, staged.Code, staged.Body.String())
	var stagedImage serverapi.StagedImageResponse
	require.NoError(t, json.Unmarshal(staged.Body.Bytes(), &stagedImage))
	require.Regexp(t, `^[0-9a-f]{32}$`, stagedImage.Token)

	saved := daemonPost(t, rig, "/v1/sessions/"+id+"/images", serverapi.ImageUploadRequest{Seq: 2, Mime: "image/png", Staged: stagedImage.Token}, false)
	require.Equal(t, http.StatusOK, saved.Code, saved.Body.String())
	var savedImage serverapi.ImageUploadResponse
	require.NoError(t, json.Unmarshal(saved.Body.Bytes(), &savedImage))
	assert.Equal(t, "image-2.png", filepath.Base(savedImage.Path))
	got, err := os.ReadFile(savedImage.Path)
	require.NoError(t, err)
	assert.Equal(t, data, got)

	both := daemonPost(t, rig, "/v1/sessions/"+id+"/images", serverapi.ImageUploadRequest{Seq: 3, Mime: "image/png", Data: data, Staged: stagedImage.Token}, false)
	assert.Equal(t, http.StatusUnprocessableEntity, both.Code, both.Body.String())

	gone := daemonPost(t, rig, "/v1/sessions/"+id+"/images", serverapi.ImageUploadRequest{Seq: 4, Mime: "image/png", Staged: "0123456789abcdef0123456789abcdef"}, false)
	require.Equal(t, http.StatusUnprocessableEntity, gone.Code, gone.Body.String())
	var p problem.Problem
	require.NoError(t, json.Unmarshal(gone.Body.Bytes(), &p))
	assert.Equal(t, problem.Code("image_invalid"), p.Code)
	assert.Equal(t, "the staged image is gone; send its data instead", p.Detail)

	status, err := newDaemonConn(rig.dial).status(t.Context())
	require.NoError(t, err)
	assert.True(t, status.StagedImages)
}

// Staging an image is the first half of starting a session, which the owner may not allow from the platform.
func TestStagingAnImageRemotelyNeedsRemoteStart(t *testing.T) {
	rig := newClientTestRig(t)
	image := serverapi.StagedImageRequest{Mime: "image/png", Data: encodedPNG(t, 2, 2)}

	refused := daemonPost(t, rig, "/v1/images", image, true)
	require.Equal(t, http.StatusForbidden, refused.Code, refused.Body.String())
	assert.Contains(t, refused.Body.String(), "remote_start_off")

	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	allowed := daemonPost(t, rig, "/v1/images", image, true)
	assert.Equal(t, http.StatusOK, allowed.Code, allowed.Body.String())
}

// restartDaemon has the rig's daemon start again, with no session live.
func restartDaemon(t *testing.T, rig *clientTestRig) {
	t.Helper()
	rig.server.shutdownAll("other")
	restarted := newAppServer(t.Context(), rig.sdk, "test")
	t.Cleanup(func() { restarted.shutdownAll("other") })
	rig.server = restarted
}

// An image goes up ahead of the message that carries it, so it makes a saved session live where that message would, and is refused where it would be.
func TestImageUploadIsTakenWhereItsMessageIs(t *testing.T) {
	account := "user:ada@platform.test"
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return account }
	t.Cleanup(func() { currentPlatformSubject = previous })
	image := serverapi.ImageUploadRequest{Seq: 1, Mime: "image/png", Data: encodedPNG(t, 2, 2)}
	message := serverapi.MessageRequest{Text: "look"}

	for name, tc := range map[string]struct {
		remote, remoteControl bool
		mode                  string
		// keepLive leaves out the restart, and saved changes the session after it.
		keepLive bool
		saved    func(t *testing.T, id string)
		code     problem.Code
		live     bool
	}{
		"saved":                         {live: true},
		"saved, sent from the platform": {remote: true, remoteControl: true, live: true},
		"saved above the ceiling, from the platform": {remote: true, remoteControl: true, mode: "bypass-permissions", code: "above_remote_ceiling"},
		"live above the ceiling, from the platform":  {remote: true, remoteControl: true, mode: "bypass-permissions", keepLive: true, code: "above_remote_ceiling", live: true},
		"remote control off, from the platform":      {remote: true, code: "remote_control_off"},
		"archived": {code: "session_archived", saved: func(t *testing.T, id string) {
			require.NoError(t, archiveSessionView(id, archiveLocal))
		}},
		"live on another machine": {code: "live_elsewhere", saved: func(t *testing.T, id string) {
			writeLeaseFile(t, id, SessionLease{Host: "elsewhere", Machine: "elsewhere", Pid: 1, Proc: "other", HeartbeatAt: time.Now()})
		}},
		"another account's": {code: "owner_mismatch", live: true, saved: func(*testing.T, string) { account = "user:grace@platform.test" }},
	} {
		for route, body := range map[string]any{"images": image, "messages": message} {
			t.Run(name+"/"+route, func(t *testing.T) {
				account = "user:ada@platform.test"
				rig := newClientTestRig(t)
				detail, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{
					Workspace: rig.ws, Model: "o:p/m", PermissionMode: tc.mode, RemoteControl: &tc.remoteControl,
				})
				require.NoError(t, err)
				if !tc.keepLive {
					restartDaemon(t, rig)
				}
				if tc.saved != nil {
					tc.saved(t, detail.Id)
				}

				got := daemonPost(t, rig, "/v1/sessions/"+detail.Id+"/"+route, body, tc.remote)

				var p problem.Problem
				if tc.code == "" {
					require.Equal(t, http.StatusOK, got.Code, got.Body.String())
				} else {
					require.NoError(t, json.Unmarshal(got.Body.Bytes(), &p))
				}
				require.Equal(t, tc.code, p.Code, got.Body.String())
				require.Equal(t, tc.live, rig.server.get(detail.Id) != nil)
			})
		}
	}
}

func TestImageThatCannotBeSavedLeavesItsSessionAsItWas(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	restartDaemon(t, rig)
	for name, image := range map[string]serverapi.ImageUploadRequest{
		"no data":          {Seq: 1, Mime: "image/png"},
		"too large":        {Seq: 1, Mime: "image/png", Data: make([]byte, serverapi.MaxImageBytes+1)},
		"token is gone":    {Seq: 1, Mime: "image/png", Staged: "0123456789abcdef0123456789abcdef"},
		"data and a token": {Seq: 1, Mime: "image/png", Data: []byte("image"), Staged: "0123456789abcdef0123456789abcdef"},
	} {
		got := daemonPost(t, rig, "/v1/sessions/"+id+"/images", image, false)
		require.Equal(t, http.StatusUnprocessableEntity, got.Code, "%s: %s", name, got.Body)
		require.Nil(t, rig.server.get(id), name)
	}
}
