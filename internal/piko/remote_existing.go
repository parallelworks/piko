package piko

import (
	"context"

	"github.com/parallelworks/piko/serverapi"
)

// enableExistingRemoteControl opens the sessions in this listing once, not a
// standing rule for sessions created or resumed later.
func (s *appServer) enableExistingRemoteControl(ctx context.Context) (serverapi.EnableExistingResult, error) {
	var result serverapi.EnableExistingResult
	sessions, _, err := ListSessionsAndLeases()
	if err != nil {
		return result, err
	}
	subject := currentPlatformSubject()
	var changed []string
	for _, session := range sessions {
		if ctx.Err() != nil {
			break
		}
		if session.RemoteControl {
			continue
		}
		enabled, err := s.enableSavedRemoteControl(session.Id, subject)
		if err != nil {
			result.Skipped++
		} else if enabled {
			changed = append(changed, session.Id)
		}
	}
	result.Enabled = len(changed)
	if result.Enabled > 0 {
		s.lists.notify(changed...)
		s.tunnel.nudge(true)
	}
	return result, ctx.Err()
}

func (s *appServer) enableSavedRemoteControl(id, subject string) (bool, error) {
	if err := checkSessionId(id); err != nil {
		return false, err
	}
	// As for rename, don't race an adoption that has already read the header.
	release := s.beginCreate(id)
	defer release()
	if err := requireNotLiveElsewhere(id); err != nil {
		return false, err
	}
	if ls := s.get(id); ls != nil {
		if err := ls.beginHeaderChange(); err != nil {
			return false, err
		}
		defer ls.endFork()
		enabled, err := ls.agent.enableSavedRemoteControl(id, subject)
		if enabled {
			ls.maybeEmitState()
		}
		return enabled, err
	}

	header, err := lastSessionHeader(id)
	if err != nil {
		return false, err
	}
	if header == nil || header.Id != id {
		return false, errSessionNotFound
	}
	if header.RemoteControl {
		return false, nil
	}
	if header.Owner != "" && header.Owner != subject {
		return false, errOwnerMismatch
	}
	header.RemoteControl = true
	if err := SaveSession(header); err != nil {
		return false, err
	}
	// The unload record outranks the header on resume because this save
	// deliberately leaves UpdatedAt alone.
	s.mu.Lock()
	if prev, ok := s.unloaded[id]; ok {
		prev.remoteControl = true
		s.unloaded[id] = prev
	}
	s.mu.Unlock()
	return true, nil
}

// Publish the live grant only after the write succeeds. Like the on-disk
// path, change only the flag, leaving the session's recency intact.
func (a *Agent) enableSavedRemoteControl(id, subject string) (bool, error) {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	if a.RemoteControl() {
		return false, nil
	}
	if a.session == nil || a.session.Id != id {
		return false, errSessionNotFound
	}
	if owner := a.Owner(); owner != "" && owner != subject {
		return false, errOwnerMismatch
	}
	header := *a.session
	header.RemoteControl = true
	if err := SaveSession(&header); err != nil {
		return false, err
	}
	a.session.RemoteControl = true
	a.remoteControl.Store(true)
	return true, nil
}
