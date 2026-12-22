package antigravity

import (
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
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
