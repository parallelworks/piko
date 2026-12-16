package inference

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// An empty pipe reads as no token rather than falling back to a prompt nobody is at.
func TestPipedTokenReadsItsFirstLineTrimmed(t *testing.T) {
	for input, want := range map[string]string{
		"tok_abc.def\n":                "tok_abc.def",
		"tok_abc.def\r\nsecond line\n": "tok_abc.def",
		"":                             "",
	} {
		token, err := pipedToken(strings.NewReader(input))
		require.NoError(t, err)
		require.Equal(t, want, token, "input %q", input)
	}
}
