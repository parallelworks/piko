package code

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/foundation/problem"
	"golang.org/x/sync/singleflight"
)

// pullRequestBodyTTL stays well inside the five minutes GitHub signs an attachment's URL for.
const pullRequestBodyTTL = time.Minute

// signedAttachmentHost serves a repository's attachments to whoever holds a URL GitHub signed.
const signedAttachmentHost = "private-user-images.githubusercontent.com"

var htmlImageSource = regexp.MustCompile(`<img\s[^>]*?\bsrc="([^"]+)"`)

// ghPullRequestBody asks gh for the description as GitHub renders it, the only
// form in which a private repository's attachments carry a URL that loads.
func ghPullRequestBody(ctx context.Context, prURL string) (string, error) {
	ref, ok := serverapi.ParsePullRequestURL(prURL)
	if !ok || ref.Forge != serverapi.ForgeGitHub {
		return "", fmt.Errorf("not a GitHub pull request URL: %q", prURL)
	}
	// Requests share this lookup, so it must outlive the one that started it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pullRequestLookupTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "api", "-H", "Accept: application/vnd.github.html+json", "repos/"+ref.Repo+"/pulls/"+ref.Number, "--jq", ".body_html").Output()
	return string(out), err
}

// With the gh lookup, this stays inside the platform's 30 seconds for a request to the machine.
var attachmentClient = &http.Client{
	Timeout:       15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func fetchSignedAttachment(ctx context.Context, src string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return nil, err
	}
	resp, err := attachmentClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub answered %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, serverapi.MaxOriginalImageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > serverapi.MaxOriginalImageBytes {
		return nil, errors.New("attachment is too large")
	}
	return data, nil
}

// attachmentSource is the signed URL a rendered description shows the asset at, or "".
func attachmentSource(bodyHTML, asset string) string {
	for _, m := range htmlImageSource.FindAllStringSubmatch(bodyHTML, -1) {
		u, err := url.Parse(html.UnescapeString(m[1]))
		if err != nil || u.Scheme != "https" || u.Host != signedAttachmentHost {
			continue
		}
		name := path.Base(u.Path)
		if strings.HasSuffix(strings.TrimSuffix(name, path.Ext(name)), "-"+asset) {
			return u.String()
		}
	}
	return ""
}

type pullRequestBody struct {
	html    string
	fetched time.Time
}

// githubImages serves attachments from pull request descriptions, read with
// this machine's gh login; a message's images share one gh call per pull request.
type githubImages struct {
	lookup func(ctx context.Context, prURL string) (string, error)
	fetch  func(ctx context.Context, src string) ([]byte, error)
	group  singleflight.Group
	mu     sync.Mutex
	bodies map[string]pullRequestBody
}

func newGitHubImages(lookup func(ctx context.Context, prURL string) (string, error), fetch func(ctx context.Context, src string) ([]byte, error)) *githubImages {
	return &githubImages{lookup: lookup, fetch: fetch, bodies: map[string]pullRequestBody{}}
}

func (g *githubImages) cached(prURL string) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	entry, ok := g.bodies[prURL]
	return entry.html, ok && time.Since(entry.fetched) < pullRequestBodyTTL
}

func (g *githubImages) body(ctx context.Context, prURL string) string {
	if body, ok := g.cached(prURL); ok {
		return body
	}
	body, err, _ := g.group.Do(prURL, func() (any, error) {
		// A lookup that finished since the check above has filled the cache.
		if body, ok := g.cached(prURL); ok {
			return body, nil
		}
		body, err := g.lookup(ctx, prURL)
		if err != nil {
			return nil, err
		}
		now := time.Now()
		g.mu.Lock()
		for key, entry := range g.bodies {
			if now.Sub(entry.fetched) >= pullRequestBodyTTL {
				delete(g.bodies, key)
			}
		}
		g.bodies[prURL] = pullRequestBody{html: body, fetched: now}
		g.mu.Unlock()
		return body, nil
	})
	if err != nil {
		return ""
	}
	return body.(string)
}

// image is the attachment asset as the first of pullRequests to show it serves it.
func (g *githubImages) image(ctx context.Context, pullRequests []string, asset string) ([]byte, string, error) {
	for _, pr := range pullRequests {
		src := attachmentSource(g.body(ctx, pr), asset)
		if src == "" {
			continue
		}
		data, err := g.fetch(ctx, src)
		if err != nil {
			return nil, "", problem.Status(http.StatusBadGateway, "GitHub did not serve the image")
		}
		mime, ok := serverapi.ServedImageType(data)
		if !ok {
			return nil, "", problem.Status(http.StatusNotFound, "the attachment is not an image")
		}
		return data, mime, nil
	}
	return nil, "", problem.Status(http.StatusNotFound, "no pull request the session opened shows that image")
}

// githubImage serves an attachment shown in a pull request the session opened.
func (s *appServer) githubImage(ctx context.Context, id, asset string) ([]byte, string, error) {
	if err := checkSessionId(id); err != nil {
		return nil, "", mapSessionErr(err)
	}
	if !serverapi.GitHubAssetPattern.MatchString(asset) {
		return nil, "", problem.Status(http.StatusBadRequest, "invalid GitHub attachment id")
	}
	return s.githubImages.image(ctx, readSessionView(id).PullRequests, asset)
}
