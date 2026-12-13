//go:build !windows

package code

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
)

// A session another daemon on the machine runs is paged and searched there, as it is read there.
func TestPagesAndSearchesOfHistoryGoWhereTheSessionRuns(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "mac-0123456789ab", "MacBook-Pro-2.local")
	id := NewSessionId()
	seedSession(t, id, "hello")
	old := os.Getppid()
	holdLeaseAs(t, id, SessionLease{Host: "MacBook-Pro-2.local", Pid: old})
	socket, err := peerSocketPathFor("MacBook-Pro-2.local", old)
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	serveUnix(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "the other daemon read "+r.URL.Path)
	}))

	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)
	for _, route := range []string{"", "/transcript?older=omit", "/history?before=1&prefix=x", "/search?q=hi&before=0&prefix=x"} {
		path, _, _ := strings.Cut("/v1/sessions/"+id+route, "?")
		assert.Equal(t, "the other daemon read "+path, getBody(t, srv.URL+"/v1/sessions/"+id+route, nil))
	}
}
