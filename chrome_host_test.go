package piko

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/host"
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
	assert.Equal(t, `{"type":"helper","version":"`+host.Current().Version().Release+`"}`, frameBody(t, out.Bytes()),
		"the helper wrote something other than its messages to stdout")
}

// frameBody is the one native messaging frame in out, which must hold nothing else.
func frameBody(t *testing.T, out []byte) string {
	t.Helper()
	require.GreaterOrEqual(t, len(out), 4)
	size := binary.NativeEndian.Uint32(out)
	require.Len(t, out, 4+int(size))
	return string(out[4:])
}
