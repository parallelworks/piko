package piko

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/claudecode"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestRemoteClaudeAccountListsNameNoOtherOwnersSessions(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	_, err := claudecode.AccountConfig("work", true)
	require.NoError(t, err)
	const owner, other = "user:owner@platform.test", "user:other@platform.test"
	var subject atomic.Value
	subject.Store(owner)
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return subject.Load().(string) }
	t.Cleanup(func() { currentPlatformSubject = previous })
	// A held lookup hands the test a channel to close, so releasing never blocks on a lookup that already timed out.
	hold := func(asked chan chan struct{}, done <-chan struct{}) bool {
		answer := make(chan struct{})
		select {
		case asked <- answer:
		case <-done:
			return false
		}
		select {
		case <-answer:
			return true
		case <-done:
			return false
		}
	}
	reading := make(chan chan struct{})
	rig.server.claudeUsage = newClaudeUsageCache(t.Context(), func(ctx context.Context, name string) claudeUsageRead {
		if name == "work" {
			hold(reading, ctx.Done())
		}
		return claudeUsageRead{account: serverapi.ClaudeAccount{Name: name}}
	})
	checking := make(chan chan struct{})
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hold(checking, r.Context().Done()) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"settings":{"disableClaudeCode":false}}`)
		}
	}))
	t.Cleanup(platform.Close)
	start := func(request serverapi.CreateSessionRequest) *liveSession {
		t.Helper()
		request.Workspace, request.RemoteControl = rig.ws, new(true)
		ls, err := rig.server.createSession(NewSessionId(), request, false, false)
		require.NoError(t, err)
		return ls
	}
	above := serverapi.CreateSessionRequest{Model: "o:p/m", PermissionMode: "bypass-permissions"}
	claude := serverapi.CreateSessionRequest{Model: "claude-code/sonnet", ClaudeAccount: "work", PermissionMode: "accept-edits"}
	asked, theirsAbove := start(above), start(above)
	mine, theirs, unowned := start(claude), start(claude), start(claude)
	theirsAbove.agent.SetOwner(other)
	theirs.agent.SetOwner(other)
	unowned.agent.SetOwner("")
	ids := func(sessions ...*liveSession) []string {
		out := make([]string, len(sessions))
		for i, ls := range sessions {
			out[i] = ls.currentId()
		}
		slices.Sort(out)
		return out
	}
	get := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		request.Header.Set("X-PW-User", "owner")
		response := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(response, request)
		return response
	}
	listedOnWork := func(t *testing.T, path string) []string {
		t.Helper()
		listed := get(path + "?namesOnly=true")
		require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
		var accounts []serverapi.ClaudeAccount
		require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &accounts))
		work := slices.IndexFunc(accounts, func(a serverapi.ClaudeAccount) bool { return a.Name == "work" })
		require.GreaterOrEqual(t, work, 0, listed.Body.String())
		return accounts[work].Sessions
	}
	refusedAcrossASwitch := func(t *testing.T, path string, asked chan chan struct{}) {
		t.Helper()
		subject.Store(owner)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- get(path) }()
		var answer chan struct{}
		select {
		case answer = <-asked:
		case <-time.After(5 * time.Second):
			t.Fatal("the list did not reach the held lookup")
		}
		subject.Store(other)
		close(answer)
		var switched *httptest.ResponseRecorder
		select {
		case switched = <-answered:
		case <-time.After(5 * time.Second):
			t.Fatal("the list did not answer after the held lookup was released")
		}
		require.Equal(t, http.StatusForbidden, switched.Code, "answered across a sign-in switch: %s", switched.Body.String())
		require.Contains(t, switched.Body.String(), string(problems.OwnerMismatch.Code))
		require.NotContains(t, switched.Body.String(), theirs.currentId())
	}

	for _, list := range []struct{ name, path, theirs string }{
		{"machine", "/v1/claude-code/accounts", "/v1/claude-code/accounts"},
		{"session above the ceiling", "/v1/sessions/" + asked.id + "/claude-code/accounts", "/v1/sessions/" + theirsAbove.id + "/claude-code/accounts"},
	} {
		t.Run(list.name, func(t *testing.T) {
			subject.Store(owner)
			require.Equal(t, ids(mine, unowned), listedOnWork(t, list.path), "the signed-in owner's and unowned sessions are listed")
			subject.Store("")
			require.Equal(t, ids(unowned), listedOnWork(t, list.path), "a sign-in with no name lists only unowned sessions")

			refusedAcrossASwitch(t, list.path+"?refresh=true", reading)
			// A fresh policy asks the platform again rather than reusing the last answer.
			policy := rig.server.claudeUsagePolicy
			t.Cleanup(func() { rig.server.claudeUsagePolicy = policy })
			rig.server.claudeUsagePolicy = newClaudeUsagePolicy(func() *parallelworks.Client { return parallelworks.NewClient(platform.URL) })
			refusedAcrossASwitch(t, list.theirs+"?namesOnly=true", checking)
		})
	}
}
