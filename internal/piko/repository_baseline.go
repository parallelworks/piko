package piko

import (
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/permissions"
)

// ownGitRefused is why piko doesn't run its own git in dir that could run a program the repository names, such as a filter git status refreshes the index through; "" when unaccepted is nil or names nothing.
func ownGitRefused(unaccepted func(dir string) string, dir string) string {
	if unaccepted == nil {
		return ""
	}
	return unaccepted(dir)
}

// recordedRepositoryChange checks dir against the saved baseline; only a local caller may proceed without a record.
func recordedRepositoryChange(s *Session, dir string, remote bool) string {
	if s.repositoryBaseline == nil {
		if remote {
			return "runs where the session has no record of what it accepted for git to run"
		}
		return ""
	}
	if mode, ok := permissions.ParseMode(s.PermissionMode); ok && mode == permissions.ModeBypass && !remote {
		return ""
	}
	var b gitguard.Baseline
	b.Restore(s.repositoryBaseline.Programs, true)
	reason, _ := b.Check(dir)
	return reason
}

// savedRepositoryChange checks a session that isn't loaded against the baseline its file recorded, as recordedRepositoryChange does, read once git would run; one that can't be read refuses.
func savedRepositoryChange(id string, remote bool) func(dir string) string {
	return func(dir string) string {
		s, _, _, err := LoadSession(id)
		if err != nil {
			return "runs where piko couldn't read what the session accepted for git to run: " + err.Error()
		}
		return recordedRepositoryChange(s, dir, remote)
	}
}
