package piko

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/piko/serverapi"
)

// promptRun is a `piko -p` process following a session. Its feed is open for exactly as long as it runs, however it
// ends, so the background commands started meanwhile are stopped once the feed closes.
type promptRun struct{ ls *liveSession }

// followPromptRun is the prompt run r opens id's feed for, or nil for any other feed. It has to be called before the
// feed is answered, since the run sends its prompt as soon as it is.
func (s *appServer) followPromptRun(id string, r *http.Request) *promptRun {
	if r.URL.Query().Get("run") != serverapi.FeedOfPromptRun || r.Header.Get(serverapi.UserHeader) != "" {
		return nil
	}
	ls := s.get(id)
	if ls == nil {
		return nil
	}
	ls.agent.shellTasks.promptRuns.Add(1)
	return &promptRun{ls: ls}
}

// leave stops counting the run, which another may still be following the session beside.
func (r *promptRun) leave() (last bool) { return r.ls.agent.shellTasks.promptRuns.Add(-1) == 0 }

// end stops the run's commands and tells the run on conn which. A run killed in the middle of its turn leaves the turn
// going, which may be using them, so they last until it ends.
func (r *promptRun) end(conn *websocket.Conn, exited bool) {
	if !exited {
		// A run whose feed was dropped while it lives, as when it stopped reading, has to learn that now.
		_ = conn.Close()
		r.ls.awaitAbandonedTurn()
	}
	var stopped []string
	if r.leave() {
		stopped = r.ls.agent.stopPromptRunCommands()
	}
	ended := serverapi.StreamEvent{Type: serverapi.EventRunEnded}
	if len(stopped) > 0 {
		ended.Content = "Stopped background commands still running at the end of this run: " + strings.Join(stopped, ", ")
	}
	if conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout)) == nil {
		_ = conn.WriteJSON(ended)
	}
}

// awaitAbandonedTurn waits for the turn running now to end, and for the run's own, whose prompt may still be queued
// behind it. An approval nobody is there to give, which the run would have refused, ends the wait too, unless that
// prompt has yet to start. Any other turn is someone else's.
func (ls *liveSession) awaitAbandonedTurn() {
	started, _ := ls.turnStarted()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		ls.mu.Lock()
		queued := slices.ContainsFunc(ls.queued, func(p turnPrompt) bool { return p.unattended })
		running := ls.turnActive && (ls.turnUnattended || ls.turnStartedAt.Equal(started))
		stuck := len(ls.watchers) == 0 && ls.awaitingAnswerLocked(time.Time{})
		ls.mu.Unlock()
		if !queued && (!running || stuck) {
			return
		}
		select {
		case <-poll.C:
		case <-ls.ctx.Done():
			return
		}
	}
}

// stopPromptRunCommands stops the background commands prompt runs started, waiting for them to be gone, and names them.
func (a *Agent) stopPromptRunCommands() []string {
	var names []string
	var stopping []*shellTask
	for _, t := range a.shellTasks.List() {
		if t.ofPromptRun && a.stopShell(t, "because the run that started it ended") {
			names = append(names, fmt.Sprintf("%s (%s)", t.id, t.label()))
			stopping = append(stopping, t)
		}
	}
	deadline := time.After(shellExitWait)
	for _, t := range stopping {
		select {
		case <-t.done:
		case <-deadline:
			return names
		}
	}
	return names
}

// promptRunNote replaces the promise that the model will hear of t later, which a run that is over by then can't keep.
func (t *shellTask) promptRunNote() string {
	return fmt.Sprintf("This run sends one prompt and exits, and stops %s when it does. Unless a goal is set, that is as soon as you end your turn, so if you need its result, wait for it first, such as with sleep in a foreground command: you are told when it ends.", t.id)
}
