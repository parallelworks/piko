package code

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// forkSavedSession copies a session's surviving history into a fresh session
// so the fork can diverge without touching the original transcript.
func forkSavedSession(id string) (string, error) {
	if err := checkSessionId(id); err != nil {
		return "", err
	}
	if exists, err := sessionFileExists(id); err != nil {
		return "", err
	} else if !exists {
		return "", errSessionNotFound
	}
	session, messages, activations, err := LoadSession(id)
	if err != nil {
		// A transcript that vanished since the existence check is a gone
		// session, not a store failure answering 500.
		if errors.Is(err, os.ErrNotExist) {
			return "", errSessionNotFound
		}
		return "", err
	}

	forkId := NewSessionId()
	now := time.Now()
	// Suffix whichever label the fork will be listed under.
	name, autoName := session.Name, session.AutoName
	switch {
	case name != "":
		name += " (fork)"
	case autoName != "":
		autoName += " (fork)"
	}
	// PermissionMode, Effort, and Allocation carry over: without them the fork
	// of a read-only session adopts at the user's default (silently wider), an
	// org-model fork loses its allocation and fails every turn, and a remote
	// origin refused on the parent could drive the fork instead.
	if err := SaveSession(&Session{
		UsageVersion: 1,
		Id:           forkId, Name: name, AutoName: autoName, Model: session.Model, Workspace: session.Workspace,
		PermissionMode: session.PermissionMode, Effort: session.Effort, Allocation: session.Allocation,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		return "", err
	}
	if err := AppendMessagesBulk(forkId, messages); err != nil {
		discardForkedSession(forkId)
		return "", err
	}
	// The copied history names the parent's task ids, and a child's transcript
	// lives under its parent's directory. Without them the fork revives no
	// children, so a later spawn re-mints an id the conversation already refers
	// to and a task_id follow-up resolves to an unrelated child.
	if err := copySubagentTranscripts(id, forkId); err != nil {
		discardForkedSession(forkId)
		return "", err
	}
	for _, act := range activations {
		appendSkillActivation(forkId, act)
	}
	// Without them a resumed fork rebuilds from what compaction left and loses what the user said before it.
	if records, found, err := LoadRetained(id); err == nil && found {
		if err := AppendRetained(forkId, append([]SessionRetained{{Reset: true}}, records...)...); err != nil {
			discardForkedSession(forkId)
			return "", err
		}
	}
	return forkId, nil
}

// copySubagentTranscripts duplicates a session's subagent transcript tree onto
// a fork; a session that spawned nothing has no tree and is not an error.
func copySubagentTranscripts(from, to string) error {
	dir, err := SessionDir()
	if err != nil {
		return err
	}
	src := filepath.Join(dir, from)
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	dst := filepath.Join(dir, to)
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		return err
	}
	for _, taskID := range ListSubagentSessionIds(to) {
		id := SubagentSessionId(to, taskID)
		header, _, _, err := LoadSession(id)
		if err != nil {
			return err
		}
		header.Id = id
		header.UsageVersion = 1
		if err := SaveSession(header); err != nil {
			return err
		}
	}
	// CopyFS creates 0666/0777 before umask, so the copies land group- and
	// world-readable while every other writer in the store keeps transcripts
	// 0600 under 0700 directories. A chmod that a network home rejects outright
	// is not worth losing the fork over, as in appendJSONL.
	_ = filepath.WalkDir(dst, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			//nolint:nilerr // A directory that cannot be walked keeps its mode; the copy still stands.
			return nil
		}
		if e.IsDir() {
			_ = os.Chmod(path, 0o700)
		} else {
			_ = os.Chmod(path, 0o600)
		}
		return nil
	})
	return nil
}

// discardForkedSession removes a half-built fork, whose id the caller never
// learns: left behind it is a session nothing can reach and nothing deletes.
func discardForkedSession(id string) {
	if dir, err := SessionDir(); err == nil {
		_ = removeSessionFiles(dir, id)
	}
}

func deleteSession(id string) error {
	if err := checkSessionId(id); err != nil {
		return err
	}
	// A delete that removed nothing is a caller error, not a success: answering
	// 200 leaves a client unable to tell a deleted session from a mistyped id.
	if exists, err := sessionFileExists(id); err != nil {
		return err
	} else if !exists {
		// Still reap a leftover subagent tree and lease: the transcript write is
		// lazy and best-effort, so a live session's children can exist without
		// one, and nothing else reclaims them while retention is off.
		if dir, dirErr := SessionDir(); dirErr == nil {
			_ = removeSessionFiles(dir, id)
		}
		return errSessionNotFound
	}
	dir, err := SessionDir()
	if err != nil {
		return err
	}
	return removeSessionFiles(dir, id)
}

// requireNotLiveElsewhere refuses a destructive write to a session another live
// process owns, so the lease guards the store and not just adoption. A lease
// that cannot be read fails closed: "cannot determine the holder" must not
// license destroying a session another host may be running.
func requireNotLiveElsewhere(id string) error {
	path, err := leaseFilePath(id)
	if err != nil {
		return err
	}
	lease, err := readLeaseFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read session lease: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		host = ""
	}
	if lease.staleFor(host) || lease.sameProcess() {
		return nil
	}
	return leaseHeld("held by %s (pid %d)", lease.Host, lease.Pid)
}

// recordedSessionMode reads the permission mode a session's header records,
// with the header's UpdatedAt so callers can rank it against an unload record;
// a missing transcript or an unrecorded header reports none. The cached
// summary carries the header's mode, so an unchanged transcript costs a stat
// instead of a full parse.
func recordedSessionMode(id string) (permissions.Mode, time.Time, bool) {
	summary, err := cachedSummary(id)
	if err != nil || summary.PermissionMode == "" {
		return 0, time.Time{}, false
	}
	mode, ok := permissions.ParseMode(summary.PermissionMode)
	return mode, summary.UpdatedAt, ok
}
