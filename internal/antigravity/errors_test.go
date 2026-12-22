package antigravity

import (
	"errors"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/parallelworks/piko/internal/backend"
)

func TestClassifyPutsAFailureInAgysWords(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"a refusal":            {acp.NewRequestError(-32602, "Unknown model ID: x", nil), "Antigravity: Unknown model ID: x"},
		"a failure inside agy": {acp.NewInternalError(map[string]string{"error": "model unavailable"}), "Antigravity: model unavailable"},
	} {
		t.Run(name, func(t *testing.T) { require.EqualError(t, classify(tc.err), tc.want) })
	}
}

func TestFailedRequestErrorSaysHowToActOnIt(t *testing.T) {
	for name, tc := range map[string]struct {
		reason                  string
		signIn, outage, refused bool
	}{
		"signed out":     {reason: "UNAUTHENTICATED (code 401): Request had invalid authentication credentials.", signIn: true},
		"out of quota":   {reason: "RESOURCE_EXHAUSTED (code 429): You have exhausted your quota.", outage: true},
		"overloaded":     {reason: "UNAVAILABLE (code 503): The model is overloaded.", outage: true},
		"out of reach":   {reason: "There was a network issue connecting to the server, please try again.", outage: true},
		"refused image":  {reason: "INVALID_ARGUMENT (code 400): Unable to process input image.", refused: true},
		"content filter": {reason: "agent executor error: the response was blocked", refused: true},
		"forbidden":      {reason: "PERMISSION_DENIED (code 403): The caller does not have permission."},
	} {
		t.Run(name, func(t *testing.T) {
			err := failedRequestError(tc.reason)
			require.ErrorContains(t, err, tc.reason)
			require.Equal(t, tc.signIn, errors.Is(err, ErrSignInRequired))
			require.Equal(t, tc.signIn, backend.IsSignInRequired(err))
			require.Equal(t, tc.outage, backend.IsOutage(err))
			_, refused := errors.AsType[*RefusedError](err)
			require.Equal(t, tc.refused, refused)
		})
	}
}
