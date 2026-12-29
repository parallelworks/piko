package piko

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/statedirs"
)

// SessionView is how the agents list shows a session. It lives in its own
// file beside the transcript because a hosted agent rewrites its header every
// turn, which would clobber a flag stored there.
type SessionView struct {
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
	// ArchivedRemotely is set when the archive came through the platform, so a terminal still open on the session can say so.
	ArchivedRemotely bool `json:"archived_remotely,omitempty"`
	// ArchivedByAgent is set when the session's own agent archived it, which it does only when asked to.
	ArchivedByAgent bool       `json:"archived_by_agent,omitempty"`
	PinnedAt        *time.Time `json:"pinned_at,omitempty"`
	// Group is the id of the reader's group the session is in; the groups themselves are an account preference.
	Group        string   `json:"group,omitempty"`
	PullRequests []string `json:"pull_requests,omitempty"`
	// PullRequestStates is each pull request's state the last time gh or glab was asked, keyed by URL.
	PullRequestStates map[string]string `json:"pull_request_states,omitempty"`
}

func (v SessionView) empty() bool {
	return v.ArchivedAt == nil && v.PinnedAt == nil && v.Group == "" && len(v.PullRequests) == 0 && len(v.PullRequestStates) == 0
}

const sessionViewSuffix = ".view"

func sessionViewPath(id string) (string, error) {
	dir, err := statedirs.Sessions()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, id+sessionViewSuffix), nil
}

func readSessionViewFile(path string) (SessionView, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return SessionView{}, err
	}
	return decodeSessionView(data)
}

func decodeSessionView(data []byte) (SessionView, error) {
	var v SessionView
	if err := json.Unmarshal(data, &v); err != nil {
		return SessionView{}, fmt.Errorf("parse session view: %w", err)
	}
	return v, nil
}

// readSessionView is a session's view, empty when it has none or it cannot be read.
func readSessionView(id string) SessionView {
	path, err := sessionViewPath(id)
	if err != nil {
		return SessionView{}
	}
	v, _ := readSessionViewFile(path)
	return v
}

// sessionViewMu serializes view updates, which read, change and rewrite the file.
var sessionViewMu sync.Mutex

// updateSessionView applies change to a session's view and saves it,
// reporting whether it changed; a view left empty removes the file. A file
// that does not parse is replaced: every attach unarchives, so refusing over
// it would leave the session unopenable.
func updateSessionView(id string, change func(*SessionView)) (bool, error) {
	if err := checkSessionId(id); err != nil {
		return false, err
	}
	sessionViewMu.Lock()
	defer sessionViewMu.Unlock()
	path, err := sessionViewPath(id)
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	v, err := decodeSessionView(data)
	corrupt := len(data) > 0 && err != nil
	before := v
	before.PullRequests = slices.Clone(v.PullRequests)
	before.PullRequestStates = maps.Clone(v.PullRequestStates)
	change(&v)
	if v.ArchivedAt == before.ArchivedAt && v.ArchivedRemotely == before.ArchivedRemotely && v.ArchivedByAgent == before.ArchivedByAgent && v.PinnedAt == before.PinnedAt && v.Group == before.Group && slices.Equal(v.PullRequests, before.PullRequests) && maps.Equal(v.PullRequestStates, before.PullRequestStates) && !corrupt {
		return false, nil
	}
	if v.empty() {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		return true, nil
	}
	data, err = json.Marshal(v)
	if err != nil {
		return false, err
	}
	if err := appdirs.EnsureParent(path); err != nil {
		return false, err
	}
	return true, atomicfile.WriteFile(path, data, 0o600)
}

// archiveOrigin is who archived a session, which a window still open on it says. The zero value is no archive.
type archiveOrigin int

const (
	archiveLocal archiveOrigin = iota + 1
	archiveRemote
	archiveAgent
)

func archiveOriginOf(remote bool) archiveOrigin {
	if remote {
		return archiveRemote
	}
	return archiveLocal
}

func archiveSessionView(id string, origin archiveOrigin) error {
	now := time.Now()
	_, err := updateSessionView(id, func(v *SessionView) {
		v.ArchivedAt, v.ArchivedRemotely, v.ArchivedByAgent = &now, origin == archiveRemote, origin == archiveAgent
	})
	return err
}

// unarchiveSessionView brings a session back to the list, reporting whether it
// was archived; opening one does too.
func unarchiveSessionView(id string) (bool, error) {
	return updateSessionView(id, func(v *SessionView) { v.ArchivedAt, v.ArchivedRemotely, v.ArchivedByAgent = nil, false, false })
}

func pinSessionView(id string, pinned bool) error {
	now := time.Now()
	_, err := updateSessionView(id, func(v *SessionView) {
		v.PinnedAt = nil
		if pinned {
			v.PinnedAt = &now
		}
	})
	return err
}

// groupSessionView puts a session in a group; an empty group takes it out.
func groupSessionView(id, group string) error {
	_, err := updateSessionView(id, func(v *SessionView) { v.Group = group })
	return err
}

// viewsIn reads every view file in one session-dir scan, like leasesIn.
func viewsIn(dir string, entries []os.DirEntry) map[string]SessionView {
	out := make(map[string]SessionView)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), sessionViewSuffix) {
			continue
		}
		v, err := readSessionViewFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		out[strings.TrimSuffix(e.Name(), sessionViewSuffix)] = v
	}
	return out
}
