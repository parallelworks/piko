package piko

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChromeHostAcceptsTheBrowsersArguments(t *testing.T) {
	setShortStateDir(t)
	cmd := newChromeHostCommand()
	cmd.SetArgs([]string{
		"--dir", filepath.Join(os.Getenv("XDG_STATE_HOME"), "chrome"),
		"chrome-extension://afgojbiopafdclcbddngejidjipcdnko/", "--parent-window=0",
	})
	cmd.SetIn(strings.NewReader(""))
	var out bytes.Buffer
	cmd.SetOut(&out)

	require.NoError(t, cmd.ExecuteContext(t.Context()))
	assert.Empty(t, out.String(), "the helper wrote to stdout, which only carries messages")
}
