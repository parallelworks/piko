package chrome

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRealBrowserStartsTheHelper runs the path that the extension takes: the browser finds the manifest that Register
// wrote, starts the launcher from a folder whose name isn't ASCII, and the real piko helper relays a daemon's calls to
// the built extension. It needs a browser, the built extension and node, so it runs where CI names them.
func TestRealBrowserStartsTheHelper(t *testing.T) {
	chromePath, extension := os.Getenv("PIKO_TEST_CHROME"), os.Getenv("PIKO_TEST_EXTENSION")
	if chromePath == "" || extension == "" {
		t.Skip("PIKO_TEST_CHROME and PIKO_TEST_EXTENSION name the browser and the built extension")
	}
	// The socket in dir must fit in 103 bytes, so the name is short.
	dir, err := os.MkdirTemp("", "田中 ")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bin := filepath.Join(dir, "piko")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "github.com/parallelworks/piko/cmd/piko").CombinedOutput()
	require.NoError(t, err, string(out))
	// Chrome on macOS loads no page under a moved home folder, so the browser keeps the environment from before.
	env := os.Environ()
	profile := browserProfile(t)
	require.NoError(t, Register(dir, []string{bin, "chrome-host", "--dir", dir}))

	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "<!doctype html><title>piko end to end</title>")
	}))
	t.Cleanup(web.Close)

	var stderr bytes.Buffer
	browser := exec.CommandContext(t.Context(), "node", filepath.Join("..", "..", "packages", "chrome-extension", "test", "launch-chrome.mjs"), chromePath, profile, extension)
	browser.Env = env
	browser.Stderr = &stderr
	stdin, err := browser.StdinPipe()
	require.NoError(t, err)
	stdout, err := browser.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, browser.Start())
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = browser.Wait()
	})
	ready, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err, stderr.String())
	require.Equal(t, "ready\n", ready)

	c := NewClient([]string{dir}, hostkey.Resolve("", os.Hostname), nil)
	session := Session{ID: "e2e", Name: "end to end", State: StateWorking}
	var tabs Result
	testwait.Within(t, time.Minute, "the browser to start the helper", func() bool {
		tabs, err = c.Call(t.Context(), session, ToolCall{Tool: "BrowserTabs", Input: json.RawMessage(`{}`)})
		return !errors.Is(err, ErrNotConnected)
	})
	require.NoError(t, err)
	assert.JSONEq(t, `[]`, string(tabs.Value))

	opened, err := c.Call(t.Context(), session, ToolCall{Tool: "BrowserOpen", Input: json.RawMessage(`{"url":"` + web.URL + `/"}`), Site: "127.0.0.1"})
	require.NoError(t, err)
	require.NotNil(t, opened.Tab)
	assert.Equal(t, web.URL+"/", opened.Tab.URL)
}
