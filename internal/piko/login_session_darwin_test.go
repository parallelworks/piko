package piko

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOwnUserUnknownAgreesWithID(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "id", "-un").Output()
	require.NoError(t, err)
	unresolved := strings.TrimSpace(string(out)) == strconv.Itoa(os.Getuid())
	require.Equal(t, unresolved, ownUserUnknown())
}
