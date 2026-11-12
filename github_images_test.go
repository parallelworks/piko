package code

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/stretchr/testify/require"
)

const (
	shownAsset   = "aaaabbbb-cccc-4ddd-8eee-ffff00001111"
	otherAsset   = "bbbbcccc-dddd-4eee-8fff-000011112222"
	missingAsset = "ccccdddd-eeee-4fff-8000-111122223333"
	signedShown  = "https://private-user-images.githubusercontent.com/1234567/123456789-" + shownAsset + ".png?jwt=a.b.c&exp=1"
)

// renderedBody is a description as GitHub renders it for a private repository.
const renderedBody = `<p dir="auto">Waiting:</p>
<p dir="auto"><a target="_blank" rel="noopener noreferrer" href="https://private-user-images.githubusercontent.com/1234567/123456789-` + shownAsset + `.png?jwt=a.b.c&amp;exp=1"><img src="https://private-user-images.githubusercontent.com/1234567/123456789-` + shownAsset + `.png?jwt=a.b.c&amp;exp=1" alt="Waiting" style="max-width: 100%;"></a></p>
<p dir="auto"><img src="http://private-user-images.githubusercontent.com/1/2-` + otherAsset + `.png?jwt=x" alt="plain http"></p>
<p dir="auto"><img src="https://example.com/1/2-` + otherAsset + `.png" alt="elsewhere"></p>`

func TestAttachmentSourceFindsTheSignedURL(t *testing.T) {
	require.Equal(t, signedShown, attachmentSource(renderedBody, shownAsset))
	require.Empty(t, attachmentSource(renderedBody, otherAsset), "only https on GitHub's attachment host")
	require.Empty(t, attachmentSource(renderedBody, missingAsset))
	require.Empty(t, attachmentSource(renderedBody, shownAsset[1:]), "an id must match whole")
}

type fakeGitHub struct {
	mu      sync.Mutex
	bodies  map[string]string
	asked   map[string]int
	fetched []string
	serve   []byte
}

func (f *fakeGitHub) lookup(_ context.Context, prURL string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked[prURL]++
	body, ok := f.bodies[prURL]
	if !ok {
		return "", errors.New("gh: not found")
	}
	return body, nil
}

func (f *fakeGitHub) fetch(_ context.Context, src string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetched = append(f.fetched, src)
	return f.serve, nil
}

func TestGitHubImageServesAnAttachmentFromTheSessionsPullRequest(t *testing.T) {
	app, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	original := encodedPNG(t, 8, 8)
	gh := &fakeGitHub{bodies: map[string]string{openPR: renderedBody}, asked: map[string]int{}, serve: original}
	app.githubImages = newGitHubImages(gh.lookup, gh.fetch)

	openId, closedId, strangerId := "20240101-000000-1a1a", "20240101-000000-2b2b", "20240101-000000-3c3c"
	seedImageSession(t, openId, true, "opened a PR")
	seedImageSession(t, closedId, false, "opened a PR")
	seedImageSession(t, strangerId, true, "opened nothing")
	(&Agent{sessionId: openId}).recordPullRequest(mergedPR)
	(&Agent{sessionId: openId}).recordPullRequest(openPR)
	(&Agent{sessionId: closedId}).recordPullRequest(openPR)
	url := func(base, id, asset string) string { return base + "/v1/sessions/" + id + "/github-images/" + asset }

	for name, base := range map[string]string{"local": local.URL, "remote": remote.URL} {
		reply := getImageAt(t, url(base, openId, shownAsset))
		require.Equal(t, http.StatusOK, reply.status, "%s: %s", name, reply.body)
		require.Equal(t, original, reply.body, name)
		require.Equal(t, "image/png", reply.header.Get("Content-Type"), name)
		require.Equal(t, "nosniff", reply.header.Get("X-Content-Type-Options"), name)
		require.Equal(t, "private, max-age=31536000, immutable", reply.header.Get("Cache-Control"), name)
	}
	require.Equal(t, []string{signedShown, signedShown}, gh.fetched)
	require.Equal(t, 1, gh.asked[openPR], "the description is read once while its signed URLs last")

	reply := getImageAt(t, url(remote.URL, closedId, shownAsset))
	require.Equal(t, http.StatusForbidden, reply.status, "%s", reply.body)
	require.Contains(t, string(reply.body), string(problems.RemoteControlOff.Code))

	require.Equal(t, http.StatusNotFound, getImageAt(t, url(local.URL, strangerId, shownAsset)).status, "only the session's own pull requests")
	require.Equal(t, http.StatusNotFound, getImageAt(t, url(local.URL, openId, missingAsset)).status)
	require.Equal(t, http.StatusNotFound, getImageAt(t, url(local.URL, openId, otherAsset)).status)
	for _, bad := range []string{"abc", shownAsset + "x", "AAAABBBB-CCCC-4DDD-8EEE-FFFF00001111"} {
		require.Equal(t, http.StatusBadRequest, getImageAt(t, url(local.URL, openId, bad)).status, bad)
	}

	gh.serve = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	require.Equal(t, http.StatusNotFound, getImageAt(t, url(local.URL, openId, shownAsset)).status, "only raster images are served")
}

func TestGitHubImagesShareOneLookupPerPullRequest(t *testing.T) {
	var calls atomic.Int32
	png := encodedPNG(t, 2, 2)
	images := newGitHubImages(func(context.Context, string) (string, error) {
		calls.Add(1)
		return renderedBody, nil
	}, func(context.Context, string) ([]byte, error) { return png, nil })

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, mime, err := images.image(t.Context(), []string{openPR}, shownAsset)
			require.NoError(t, err)
			require.Equal(t, "image/png", mime)
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, calls.Load())
}

func TestGitHubImagesDoNotKeepAFailedLookup(t *testing.T) {
	var calls atomic.Int32
	images := newGitHubImages(func(context.Context, string) (string, error) {
		calls.Add(1)
		return "", errors.New("gh is not logged in")
	}, func(context.Context, string) ([]byte, error) { return nil, errors.New("unreachable") })
	for range 2 {
		_, _, err := images.image(t.Context(), []string{openPR}, shownAsset)
		require.Error(t, err)
	}
	require.EqualValues(t, 2, calls.Load())
}
