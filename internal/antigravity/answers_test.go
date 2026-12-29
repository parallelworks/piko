package antigravity

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOutputAnnouncesEachAnswerAheadOfIt(t *testing.T) {
	const request = `{"jsonrpc":"2.0","id":1,"method":"session/request_permission","params":{}}`
	const result = `{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn"}}`
	const refusal = `{"jsonrpc":"2.0","id":2,"error":{"code":-32602,"message":"refused"}}`
	// Longer than the connection reads at once.
	update := agySays(strings.Repeat("x", 3<<20))
	out, err := io.ReadAll(newOutput(strings.NewReader(strings.Join([]string{update, result, request, "", "not JSON", refusal}, "\n"))))
	require.NoError(t, err)
	require.Equal(t, []string{
		update,
		`{"jsonrpc":"2.0","method":"_piko/answered","params":{"id":1}}`, result,
		request, "", "not JSON",
		`{"jsonrpc":"2.0","method":"_piko/answered","params":{"id":2,"error":{"code":-32602,"message":"refused"}}}`, refusal, "",
	}, strings.Split(string(out), "\n"))
}

func TestOutputStopsAtAMessageTooLongToRead(t *testing.T) {
	_, err := io.ReadAll(newOutput(strings.NewReader(strings.Repeat("x", messageLimit+1))))
	require.Error(t, err)
}
