package code

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestDecodeDaemonError(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "masked handler error keeps the reason",
			body: `{"title":"Internal Server Error","status":500,"detail":"unexpected error occurred","errors":[{"message":"API error 401 Unauthorized: Unauthorized"}]}`,
			want: "unexpected error occurred: API error 401 Unauthorized: Unauthorized",
		},
		{
			name: "detail alone when no reasons are attached",
			body: `{"title":"Not Found","status":404,"detail":"session not found"}`,
			want: "session not found",
		},
		{
			name: "duplicate reason is not repeated",
			body: `{"detail":"session not found","errors":[{"message":"session not found"}]}`,
			want: "session not found",
		},
		{
			name: "problem field details are joined",
			body: `{"type":"/problems/validation","status":422,"detail":"validation failed","code":"validation","errors":[{"code":"required","detail":"name is required","pointer":"#/name"}]}`,
			want: "validation failed: name is required",
		},
		{
			name: "non-json body reaches the caller verbatim",
			body: "socket closed\n",
			want: "socket closed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{Status: "500 Internal Server Error", Body: io.NopCloser(strings.NewReader(tt.body))}
			if got := decodeDaemonError(resp); got != tt.want {
				t.Errorf("decodeDaemonError() = %q, want %q", got, tt.want)
			}
		})
	}
}
