package bridgetool

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInputNumbersCompareExactly(t *testing.T) {
	for _, test := range []struct {
		left, right string
		equal       bool
	}{
		{`{"id":9007199254740993}`, `{"id":9007199254740992}`, false},
		{`{"id":1.0}`, `{"id":1}`, true},
		{`{"id":1.23e2}`, `{"id":123}`, true},
		{`{"id":-0.0}`, `{"id":0}`, true},
		{`{"id":0.10000000000000000001}`, `{"id":0.1}`, false},
		{`{"id":1}`, `{"id":"1e0"}`, false},
		{`{"id":[0.0012300,100.0]}`, `{"id":[123e-5,1e2]}`, true},
	} {
		require.Equal(t, test.equal, InputsEqual(json.RawMessage(test.left), json.RawMessage(test.right)), "%s %s", test.left, test.right)
	}
}
