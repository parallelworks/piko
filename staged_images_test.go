package piko

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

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
