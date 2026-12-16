package chrome

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testSession = Session{ID: "s1", Name: "fix login", State: StateWorking, BlockedSites: []string{"bank.example"}}

func helloFrom(protocol int) map[string]any {
	return map[string]any{"type": "hello", "protocol": protocol, "extension": "0.1.0", "browser": "Chrome", "os": "mac"}
}

// startBrowser starts a real helper whose extension has said hello, and a client for its folder.
func startBrowser(t *testing.T) (*browser, *Client) {
	t.Helper()
	b := startHelper(t)
	b.send(helloFrom(ProtocolVersion))
	c := NewClient([]string{filepath.Dir(b.socket)}, testHostKey, nil)
	return b, c
}

type callResult struct {
	result Result
	err    error
}

func (b *browser) call(c *Client, s Session, call ToolCall) <-chan callResult {
	return b.callContext(b.t.Context(), c, s, call)
}

func (b *browser) callContext(ctx context.Context, c *Client, s Session, call ToolCall) <-chan callResult {
	done := make(chan callResult, 1)
	go func() {
		r, err := c.Call(ctx, s, call)
		done <- callResult{r, err}
	}()
	return done
}

func (b *browser) reply(to map[string]any, fields map[string]any) {
	b.t.Helper()
	msg := map[string]any{"type": "tool_result", "client": to["client"], "id": to["id"]}
	maps.Copy(msg, fields)
	b.send(msg)
}

func tabsCall() ToolCall { return ToolCall{Tool: "BrowserTabs", Input: json.RawMessage(`{}`)} }

func TestCallDescribesTheSessionOnceBeforeItsCalls(t *testing.T) {
	b, c := startBrowser(t)

	done := b.call(c, testSession, ToolCall{Tool: "BrowserOpen", Input: json.RawMessage(`{"url":"https://example.com/<a>&b"}`), TabID: 7, Site: "example.com"})
	assert.Equal(t, map[string]any{"type": "session", "client": 1.0, "session": "s1", "name": "fix login", "state": "working", "blockedSites": []any{"bank.example"}}, b.next())
	use := b.next()
	assert.Equal(t, map[string]any{"type": "tool_use", "client": 1.0, "id": use["id"], "session": "s1", "tool": "BrowserOpen", "input": map[string]any{"url": "https://example.com/<a>&b"}, "tabId": 7.0, "site": "example.com"}, use)
	b.reply(use, map[string]any{"result": "opened", "tab": map[string]any{"tabId": 7, "url": "https://example.com/", "title": "Example"}})
	got := <-done
	require.NoError(t, got.err)
	assert.JSONEq(t, `"opened"`, string(got.result.Value))
	assert.Equal(t, &Tab{ID: 7, URL: "https://example.com/", Title: "Example"}, got.result.Tab)

	done = b.call(c, testSession, tabsCall())
	use = b.next()
	assert.Equal(t, "tool_use", use["type"], "the extension already has this description")
	b.reply(use, map[string]any{"result": []any{}})
	require.NoError(t, (<-done).err)
	assert.Equal(t, "Chrome", c.Browser())
}

func TestUpdateSendsOnlyAChangedDescriptionOfAKnownSession(t *testing.T) {
	b, c := startBrowser(t)
	require.NoError(t, c.Update(Session{ID: "unknown", Name: "x", State: StateDone}), "no connection yet")

	done := b.call(c, testSession, tabsCall())
	b.next()
	b.reply(b.next(), map[string]any{"result": []any{}})
	require.NoError(t, (<-done).err)

	require.NoError(t, c.Update(testSession))
	require.NoError(t, c.Update(Session{ID: "other", Name: "y", State: StateDone}))
	stopped := testSession
	stopped.State = StateStopped
	require.NoError(t, c.Update(stopped))
	assert.Equal(t, "stopped", b.next()["state"], "only the change reaches the extension")

	require.NoError(t, c.End("other", EndClear))
	require.NoError(t, c.End("s1", EndClear))
	assert.Equal(t, map[string]any{"type": "session_end", "client": 1.0, "session": "s1", "reason": "clear"}, b.next())
}

func TestRepliesReachTheirOwnCalls(t *testing.T) {
	b, c := startBrowser(t)
	first := b.call(c, testSession, ToolCall{Tool: "BrowserTabs", Input: json.RawMessage(`{"n":1}`)})
	b.next()
	firstUse := b.next()
	second := b.call(c, testSession, ToolCall{Tool: "BrowserTabs", Input: json.RawMessage(`{"n":2}`)})
	secondUse := b.next()

	b.reply(secondUse, map[string]any{"result": 2})
	b.reply(firstUse, map[string]any{"result": 1})
	assert.JSONEq(t, "1", string((<-first).result.Value))
	assert.JSONEq(t, "2", string((<-second).result.Value))
}

func TestFilesReachTheExtensionInPartsBeforeTheirCall(t *testing.T) {
	b, c := startBrowser(t)
	big := []byte(strings.Repeat("a", blobPart+5))
	done := b.call(c, testSession, ToolCall{Tool: "BrowserUpload", Input: json.RawMessage(`{}`), Files: [][]byte{big, []byte("b")}})
	b.next()
	joined := map[float64]string{}
	var parts int
	for {
		m := b.next()
		if m["type"] == "tool_use" {
			b.reply(m, map[string]any{"result": "Uploaded."})
			break
		}
		require.Equal(t, "blob", m["type"])
		joined[m["file"].(float64)] += m["data"].(string)
		parts++
	}
	require.NoError(t, (<-done).err)
	assert.Equal(t, 3, parts, "each part stays under the browser's limit, which the fake browser reads with")
	var first, second []byte
	require.NoError(t, json.Unmarshal([]byte(`"`+joined[0]+`"`), &first))
	require.NoError(t, json.Unmarshal([]byte(`"`+joined[1]+`"`), &second))
	assert.Equal(t, big, first, "the parts' base64 joins into the file's")
	assert.Equal(t, []byte("b"), second)
}

func TestToolErrorNamesOnlyTheNewSite(t *testing.T) {
	b, c := startBrowser(t)
	done := b.call(c, testSession, tabsCall())
	b.next()
	b.reply(b.next(), map[string]any{"error": "The tab is on another site now.", "code": CodeSiteChanged, "tabId": 7, "host": "mail.example"})
	var toolErr *ToolError
	require.ErrorAs(t, (<-done).err, &toolErr)
	assert.Equal(t, ToolError{Message: "The tab is on another site now.", Code: CodeSiteChanged, TabID: 7, Host: "mail.example"}, *toolErr)
}

func TestCallRefusesAnInputTheBrowserWouldRefuseAndKeepsTheConnection(t *testing.T) {
	b, c := startBrowser(t)
	big, err := json.Marshal(map[string]string{"text": strings.Repeat("<", maxToExtension)})
	require.NoError(t, err)
	_, err = c.Call(t.Context(), testSession, ToolCall{Tool: "BrowserType", Input: big})
	require.ErrorIs(t, err, ErrTooLarge)
	b.next() // the description went before the size check

	done := b.call(c, testSession, tabsCall())
	b.reply(b.next(), map[string]any{"result": "still connected"})
	require.NoError(t, (<-done).err)
}

func TestCanceledCallTellsTheExtension(t *testing.T) {
	b, c := startBrowser(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := b.callContext(ctx, c, testSession, ToolCall{Tool: "BrowserWait", Input: json.RawMessage(`{}`)})
	b.next()
	use := b.next()
	cancel()
	require.ErrorIs(t, (<-done).err, context.Canceled)
	assert.Equal(t, map[string]any{"type": "cancel", "client": use["client"], "id": use["id"]}, b.next())
}

func TestStopFromTheBrowserReachesTheDaemon(t *testing.T) {
	b := startHelper(t)
	b.send(helloFrom(ProtocolVersion))
	stopped := make(chan string, 1)
	c := NewClient([]string{filepath.Dir(b.socket)}, testHostKey, func(s string) { stopped <- s })
	done := b.call(c, testSession, tabsCall())
	described := b.next()
	b.reply(b.next(), map[string]any{"result": []any{}})
	require.NoError(t, (<-done).err)

	b.send(map[string]any{"type": "stop", "client": described["client"], "session": "s1"})
	assert.Equal(t, "s1", <-stopped)
}

func TestClosedConnectionFailsTheCallAndTheNextCallDescribesAgain(t *testing.T) {
	dir := shortDir(t)
	b := startHelperIn(t, dir)
	b.send(helloFrom(ProtocolVersion))
	c := NewClient([]string{dir}, testHostKey, nil)
	done := b.call(c, testSession, tabsCall())
	b.next()
	b.next()
	// The browser quits, which ends its helper.
	require.NoError(t, b.in.Close())
	require.ErrorIs(t, (<-done).err, ErrClosed)

	restarted := startHelperIn(t, dir)
	restarted.send(helloFrom(ProtocolVersion))
	done = restarted.call(c, testSession, tabsCall())
	assert.Equal(t, "session", restarted.next()["type"], "a new connection describes the session again")
	restarted.reply(restarted.next(), map[string]any{"result": []any{}})
	require.NoError(t, (<-done).err)
}

func TestCallRefusesAnExtensionOfAnotherProtocol(t *testing.T) {
	for protocol, want := range map[int]string{ProtocolVersion - 1: "update the extension", ProtocolVersion + 1: "update piko"} {
		b := startHelper(t)
		b.send(helloFrom(protocol))
		c := NewClient([]string{filepath.Dir(b.socket)}, testHostKey, nil)
		_, err := c.Call(t.Context(), testSession, tabsCall())
		require.Error(t, err)
		assert.Contains(t, err.Error(), want)
	}
}

func TestCallWithoutAHelperIsNotConnected(t *testing.T) {
	dir := shortDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, testHostKey+"-1.sock"), nil, 0o600), "a dead helper's socket")
	c := NewClient([]string{dir, filepath.Join(dir, "missing")}, testHostKey, nil)
	_, err := c.Call(t.Context(), testSession, tabsCall())
	assert.ErrorIs(t, err, ErrNotConnected)
}

func TestCallUsesOnlyThisComputersHelpers(t *testing.T) {
	b := startHelper(t)
	b.send(helloFrom(ProtocolVersion))
	c := NewClient([]string{filepath.Dir(b.socket)}, "other-computer", nil)
	_, err := c.Call(t.Context(), testSession, tabsCall())
	assert.ErrorIs(t, err, ErrNotConnected)
}
