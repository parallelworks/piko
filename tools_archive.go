package code

import (
	"context"
	"encoding/json"
	"errors"
)

const archiveSessionToolName = "ArchiveSession"

// sessionArchiver is the daemon's hosted session, which archives itself once its running turn ends.
type sessionArchiver interface {
	deferArchive(origin archiveOrigin) bool
}

// archiveHost is the session an ArchiveSession call archives.
type archiveHost interface {
	archiveSessionAfterTurn() error
}

// archiveTools is nil off a session's root: a subagent's turn is not the session's to end.
func (a *Agent) archiveTools() archiveHost {
	if !a.sessionRoot() {
		return nil
	}
	return a
}

func (a *Agent) archiveSessionAfterTurn() error {
	if a.archiver == nil || !a.archiver.deferArchive(archiveAgent) {
		return errors.New("this session can't be archived from here: only a session pw code's daemon is running a turn in can archive itself; ask the user to run /archive")
	}
	return nil
}

type ArchiveSessionTool struct{ host archiveHost }

func (t *ArchiveSessionTool) Name() string { return archiveSessionToolName }

func (t *ArchiveSessionTool) Description() string {
	return `Archive this session once your current turn ends. Use it only when the user asks you to archive the session, for example "clean up, then archive yourself"; never call it on your own initiative.

Call it as your last step, once the work and any cleanup succeeded, then end your turn with a short summary, which the transcript keeps. When the turn ends the session shuts down: anything still running in it stops, background commands and subagents included, and it takes no messages until the user restores it. Its transcript is kept.

Don't call it if the work or cleanup failed, or if you need an answer from the user. A message the user sends, the user stopping the turn, or the turn ending in an error cancels the archive.`
}

func (t *ArchiveSessionTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *ArchiveSessionTool) Execute(context.Context, json.RawMessage) (string, error) {
	if err := t.host.archiveSessionAfterTurn(); err != nil {
		return "", err
	}
	return "This session will be archived when this turn ends. End your turn now with a short summary of what you did; don't start more work.", nil
}
