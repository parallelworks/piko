package piko

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/stretchr/testify/require"
)

const uploadedText = "sent as the session was cleared"

// uploads are what a window puts into a session ahead of the message that names it, and the folder each is stored in.
var uploads = map[string]struct {
	cache, route, kind string
	body               []byte
}{
	"image": {"code-images", "images", "application/json", fmt.Appendf(nil, `{"seq":1,"mime":"image/png","data":%q}`, base64.StdEncoding.EncodeToString([]byte(uploadedText)))},
	"text":  {"code-pastes", "texts", "application/json", fmt.Appendf(nil, `{"data":%q}`, base64.StdEncoding.EncodeToString([]byte(uploadedText)))},
	"file":  {"code-files", "attachments?name=notes.txt", "application/octet-stream", []byte(uploadedText)},
}

func storedUploads(t *testing.T, cache, session string) (stored []string) {
	t.Helper()
	dir, err := appdirs.CachePath(cache, session)
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	if !os.IsNotExist(err) {
		require.NoError(t, err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		stored = append(stored, string(data))
	}
	return stored
}

// clearedAsItSends are the moments a request that names a session can meet its /clear at.
var clearedAsItSends = map[string]func(t *testing.T, s *recordSession, send func() error) error{
	// The daemon found the session, and all of /clear runs before the request goes on.
	"found before": func(t *testing.T, s *recordSession, send func() error) error {
		previous := currentPlatformSubject
		var held atomic.Bool
		found, goOn := make(chan struct{}), make(chan struct{})
		currentPlatformSubject = func() string {
			if held.CompareAndSwap(false, true) {
				close(found)
				<-goOn
			}
			return ""
		}
		sent := make(chan error, 1)
		go func() { sent <- send() }()
		<-found
		_, _, err := s.rig.server.clearSession(t.Context(), s.ls.currentId(), false, "")
		close(goOn)
		sendErr := <-sent
		currentPlatformSubject = previous
		require.NoError(t, err)
		return sendErr
	},
	// /clear gave the agent its new id, and the daemon still finds the session by the old one.
	"found during": func(t *testing.T, s *recordSession, send func() error) error {
		left := s.ls.currentId()
		s.ls.agent.planMu.Lock()
		cleared := make(chan error, 1)
		go func() {
			_, _, err := s.rig.server.clearSession(t.Context(), left, false, "")
			cleared <- err
		}()
		awaitLockWait(t, "resetPlanFile")
		sendErr := send()
		s.ls.agent.planMu.Unlock()
		require.NoError(t, <-cleared)
		return sendErr
	},
}

// An upload is for the session its request names, wherever /clear has got to.
func TestAnUploadStaysInItsSessionAcrossAClear(t *testing.T) {
	for when, clearing := range clearedAsItSends {
		for kind, up := range uploads {
			t.Run(when+"/"+kind, func(t *testing.T) {
				s := newRecordSession(t)
				left := s.ls.currentId()
				var answer string
				require.NoError(t, clearing(t, s, func() (err error) {
					answer, err = s.send(t.Context(), left, up.route, up.kind, up.body)
					return err
				}))
				next := s.ls.currentId()
				require.NotEqual(t, left, next)
				require.Equal(t, []string{uploadedText}, storedUploads(t, up.cache, left))
				require.Empty(t, storedUploads(t, up.cache, next), "the next session got the upload")
				require.Contains(t, answer, left)
				require.NotContains(t, answer, next, "a window would name the next session's file")
			})
		}
	}
}

// The output of a command a window ran itself is for the session its request names, too.
func TestCommandOutputSentAsTheSessionIsClearedStaysInIt(t *testing.T) {
	s := newRecordSession(t)
	left := s.ls.currentId()
	require.NoError(t, clearedAsItSends["found during"](t, s, func() error {
		_, err := s.send(t.Context(), left, "command-output", "application/json", fmt.Appendf(nil, `{"name":"fork","output":%q}`, uploadedText))
		return err
	}))
	require.Len(t, placesOf(savedMessages(t, left), uploadedText), 1)
	require.Empty(t, placesOf(textsOf(s.ls.agent.snapshotTranscript()), uploadedText), "the next conversation got the output")
	require.NotContains(t, sessionFileText(t, s.ls.currentId()), uploadedText, "the next session's file got the output")
}
