package code

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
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
	assert.Equal(t, http.StatusUnprocessableEntity, gone.Code, gone.Body.String())
	assert.Contains(t, gone.Body.String(), "image_invalid")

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

func TestStagedImagesExpireAndTheOldestMakesRoom(t *testing.T) {
	setTestHome(t)
	stage := func(size int) string {
		t.Helper()
		token, err := stageImage(bytes.Repeat([]byte{1}, size))
		require.NoError(t, err)
		return token
	}
	age := func(token string, by time.Duration) {
		t.Helper()
		path, err := appdirs.CachePath("code-images", stagedImagesDir, token)
		require.NoError(t, err)
		at := time.Now().Add(-by)
		require.NoError(t, os.Chtimes(path, at, at))
	}
	kept := func(token string) bool {
		_, err := stagedImage(token)
		return err == nil
	}

	expired := stage(1 << 20)
	age(expired, stagedImageTTL+time.Minute)
	oldest := stage(30 << 20)
	age(oldest, 2*time.Minute)
	newer := stage(30 << 20)
	age(newer, time.Minute)
	assert.False(t, kept(expired), "an image staged over an hour ago is gone")
	assert.True(t, kept(oldest))

	latest := stage(6 << 20)
	assert.False(t, kept(oldest), "the oldest went to make room")
	assert.True(t, kept(newer))
	assert.True(t, kept(latest))

	left := stage(1)
	age(left, stagedImageTTL+time.Minute)
	assert.False(t, kept(left), "a token past its hour is refused though no later staging swept it")
	reclaimStagedImages()
	leftPath, err := appdirs.CachePath("code-images", stagedImagesDir, left)
	require.NoError(t, err)
	assert.NoFileExists(t, leftPath, "the daemon's housekeeping removes it though nothing was staged after")

	_, err = stagedImage("../../code-pastes/whatever")
	assert.Error(t, err, "a token is never a path")
}

// A screenshot pasted and then abandoned leaves the machine when its hour is up, not at the next six-hourly sweep.
func TestAStagedImageLeavesWhenItsHourIsUp(t *testing.T) {
	setTestHome(t)
	var sweeps []func()
	previous := afterStagedImageTTL
	afterStagedImageTTL = func(sweep func()) { sweeps = append(sweeps, sweep) }
	t.Cleanup(func() { afterStagedImageTTL = previous })

	token, err := stageImage([]byte{1, 2, 3})
	require.NoError(t, err)
	require.Len(t, sweeps, 1, "staging schedules its own removal")
	path, err := appdirs.CachePath("code-images", stagedImagesDir, token)
	require.NoError(t, err)

	hourAgo := time.Now().Add(-stagedImageTTL - time.Second)
	require.NoError(t, os.Chtimes(path, hourAgo, hourAgo))
	sweeps[0]()
	assert.NoFileExists(t, path)
}
