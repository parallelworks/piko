package piko

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/tui"
)

// wireEvent adapts one stream event to the getter interface the TUI's event
// pump decodes turn traffic through.
type wireEvent struct{ ev serverapi.StreamEvent }

var _ tui.AgentEvent = wireEvent{}

func (e wireEvent) GetImages() []serverapi.ImageContent { return e.ev.Images }

func (e wireEvent) GetType() string                      { return e.ev.Type }
func (e wireEvent) GetContent() string                   { return e.ev.Content }
func (e wireEvent) GetName() string                      { return e.ev.Name }
func (e wireEvent) GetArgs() string                      { return e.ev.Args }
func (e wireEvent) GetResult() string                    { return e.ev.Result }
func (e wireEvent) GetIsError() bool                     { return e.ev.IsError }
func (e wireEvent) GetIters() int                        { return e.ev.Iters }
func (e wireEvent) GetID() string                        { return e.ev.Id }
func (e wireEvent) GetBackground() bool                  { return e.ev.Background }
func (e wireEvent) GetColor() string                     { return e.ev.Color }
func (e wireEvent) GetAgentType() string                 { return e.ev.AgentType }
func (e wireEvent) GetNoteID() string                    { return e.ev.NoteId }
func (e wireEvent) GetNotice() string                    { return e.ev.Notice }
func (e wireEvent) GetStartLine() int                    { return e.ev.StartLine }
func (e wireEvent) GetCallID() string                    { return e.ev.CallId }
func (e wireEvent) GetInterrupted() bool                 { return e.ev.Interrupted }
func (e wireEvent) GetDecision() *serverapi.ToolDecision { return e.ev.Decision }
func (e wireEvent) GetTurnEnd() *serverapi.TurnEnd       { return e.ev.TurnEnd }
func (e wireEvent) GetRecorded() bool                    { return e.ev.Recorded }

// boundTurn is one turn whose events this client routes to a consumer: a turn
// it submitted (root or subagent) or a foreign turn it adopted for live view.
type boundTurn struct {
	ch chan any
	// subId is the subagent the turn runs on; "" for root turns. The turn's
	// terminal done/error event carries the same id.
	subId string

	// ch is reached from several goroutines, none holding the pump lock, so the
	// turn owns it: a send racing the close would panic.
	mu       sync.Mutex
	closed   bool
	quit     chan struct{}
	quitOnce sync.Once
}

func newBoundTurn(ch chan any, subId string) *boundTurn {
	return &boundTurn{ch: ch, subId: subId, quit: make(chan struct{})}
}

// send blocks by design: the reader is a UI consuming one event per frame, the
// same backpressure an in-process turn has. A finished turn drops the value
// rather than panicking on a closed channel.
func (t *boundTurn) send(v any) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	select {
	case t.ch <- v:
		return true
	case <-t.quit:
		return false
	}
}

// abandon makes a send blocked on a consumer that stopped reading return.
func (t *boundTurn) abandon() { t.quitOnce.Do(func() { close(t.quit) }) }

// finish closes ch once. It abandons first, so a blocked send cannot hold mu for good.
func (t *boundTurn) finish() {
	t.abandon()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	close(t.ch)
}

// clientApproval tracks one outstanding approval envelope so a resolution by
// another client (or an interrupt) can dismiss the local prompt via Done.
type clientApproval struct {
	done     chan struct{}
	resolved bool
}

// eventPump owns one session's watcher feed: it reconnects with the ?after
// cursor, converts frames to TUI traffic, and routes turn events to whoever
// is consuming that turn.
type eventPump struct {
	runner *ClientRunner
	cancel context.CancelFunc
	donech chan struct{}
	// opened holds the feed until start, so a window can show the session before its traffic arrives.
	opened chan struct{}
	// wake cuts a failed dial's backoff short.
	wake chan struct{}

	mu sync.Mutex
	// id is the session the feed redials, which a /clear moves.
	id     string
	cursor int64
	turns  map[string]*boundTurn
	// pendingSubmits counts message POSTs whose turn id is not yet known;
	// while one is in flight, unroutable turn events park in parked instead of
	// being adopted as foreign.
	pendingSubmits int
	parked         []serverapi.StreamEvent
	approvals      map[string]*clientApproval
	// shellWatchers hear this window's running `!` commands, by the reply each named.
	shellWatchers map[string]func(serverapi.ShellProgress)
	closed        bool
	// archived: the session was shut down, so a turn whose POST it raced never streams its end here.
	archived bool
}

// newEventPump sets up a session's feed, which start opens.
func newEventPump(r *ClientRunner, id string, after int64) *eventPump {
	ctx, cancel := context.WithCancel(r.ctx)
	p := &eventPump{
		runner:    r,
		id:        id,
		cancel:    cancel,
		donech:    make(chan struct{}),
		opened:    make(chan struct{}),
		wake:      make(chan struct{}, 1),
		cursor:    after,
		turns:     map[string]*boundTurn{},
		approvals: map[string]*clientApproval{},
	}
	go p.run(ctx)
	return p
}

// start registers the running turn and waiting approvals before opening the feed, whose first events may end them.
func (p *eventPump) start(detail *serverapi.SessionDetail) {
	if detail.TurnId != "" {
		turn := newBoundTurn(make(chan any, 256), "")
		p.mu.Lock()
		p.turns[detail.TurnId] = turn
		p.mu.Unlock()
		msg := p.runner.watchedTurnStarted(detail.TurnId, turn.ch)
		msg.WaitingForUsageLimit = detail.WaitingForUsageLimit
		if detail.TurnStartedAt != nil {
			msg.StartedAt = *detail.TurnStartedAt
		}
		// A finished reply's text or calls follow its thought, so a thought ending the history is almost always streaming.
		msg.Thinking = len(detail.History) > 0 && detail.History[len(detail.History)-1].Kind == "thinking"
		p.runner.sendUI(msg)
	}
	for _, req := range detail.Approvals {
		p.handleApproval(req, detail.TurnId)
	}
	close(p.opened)
}

// stop ends the pump and closes every consumer it feeds.
func (p *eventPump) stop() {
	p.cancel()
	// A TUI that left with a turn still streaming stops reading, and the run
	// loop would block in send on that turn's full channel and never exit.
	p.mu.Lock()
	for _, t := range p.turns {
		t.abandon()
	}
	p.mu.Unlock()
	<-p.donech
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.releaseTurns()
}

// setArchived also drops what parked behind a submit, whose turns the archive ended.
func (p *eventPump) setArchived(archived bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.archived = archived
	if archived {
		p.parked = nil
	}
}

func (p *eventPump) feedId() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.id
}

// releaseTurns closes every turn and approval the pump feeds, whose end events will never come.
func (p *eventPump) releaseTurns() {
	p.mu.Lock()
	turns := p.turns
	p.turns = map[string]*boundTurn{}
	approvals := p.approvals
	p.approvals = map[string]*clientApproval{}
	p.mu.Unlock()
	for _, t := range turns {
		t.finish()
	}
	for _, a := range approvals {
		if !a.resolved {
			a.resolved = true
			close(a.done)
		}
	}
}

func (p *eventPump) run(ctx context.Context) {
	defer close(p.donech)
	select {
	case <-p.opened:
	case <-ctx.Done():
		return
	}
	backoff := 500 * time.Millisecond
	for ctx.Err() == nil {
		p.mu.Lock()
		id, cursor := p.id, p.cursor
		p.mu.Unlock()
		conn, err := p.runner.conn.dialEvents(ctx, id, cursor)
		if err != nil {
			// A deleted session (or one whose transcript is gone) will never
			// produce events again; anything else is worth retrying.
			if daemonErrStatus(err, 404) || ctx.Err() != nil {
				return
			}
			if daemonGone(err) && p.endStoppedDaemon(ctx) {
				// Its open turns end once it exits, which a backoff grown to seconds would hold back.
				backoff = 500 * time.Millisecond
			}
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 5*time.Second)
			continue
		}
		backoff = 500 * time.Millisecond
		closeOnCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
		for {
			var ev serverapi.StreamEvent
			if err := conn.ReadJSON(&ev); err != nil {
				break
			}
			p.dispatch(ev)
		}
		closeOnCancel()
		_ = conn.Close()
	}
}

// redial retries a feed waiting out its backoff now, as a daemon that just started can serve it.
func (p *eventPump) redial() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

const msgDaemonStopped = "the piko daemon stopped, so this turn ended; your next message starts it again"

// endStoppedDaemon ends the turns and approvals a stopped daemon left open: its teardown closes the feed before their end events go out.
// It reports a daemon still tearing down with some open, which ends them only once it exits.
func (p *eventPump) endStoppedDaemon(ctx context.Context) (tearingDown bool) {
	p.runner.mu.Lock()
	stopped := p.runner.daemonStopped
	p.runner.mu.Unlock()
	p.mu.Lock()
	turns, approvals := maps.Clone(p.turns), slices.Collect(maps.Keys(p.approvals))
	p.mu.Unlock()
	if stopped == nil || len(turns) == 0 && len(approvals) == 0 {
		return false
	}
	if !stopped(ctx) {
		return true
	}
	for id, turn := range turns {
		p.deliver(id, turn, serverapi.StreamEvent{Type: "error", Content: msgDaemonStopped, Id: turn.subId, TurnId: id})
	}
	for _, id := range approvals {
		p.resolveApproval(id)
	}
	return false
}

func (p *eventPump) dispatch(ev serverapi.StreamEvent) {
	r := p.runner
	// Out-of-band frames are classified by type before any cursor arithmetic:
	// a truncation marker echoes the client's own cursor, and the "live
	// elsewhere" notice rides Seq 0.
	switch {
	case ev.Type == serverapi.EventReplayTruncated:
		r.invalidateHistory()
		r.sendUI(tui.HistoryChangedMsg{Session: tui.RootSessionID})
		return
	case ev.Seq == 0:
		switch ev.Type {
		case "notice", "warning":
			r.sendUI(tui.AmbientNoticeMsg{Text: ev.Content, Warn: ev.Type == "warning"})
		case serverapi.EventDraft:
			// Another window's composer, live; this window's own echo is
			// suppressed by the client id it stamped on the way up.
			if ev.Client != r.clientId {
				r.sendUI(tui.PeerDraftMsg{Text: ev.Content, Pastes: ev.PasteRefs})
			}
		case serverapi.EventShellProgress:
			if ev.ShellProgress != nil {
				p.shellProgress(ev.TurnId, *ev.ShellProgress)
			}
		case serverapi.EventArchived:
			// The archive closed the feed ahead of the turn's own end, so that end never arrives.
			p.setArchived(true)
			p.releaseTurns()
			if ev.Archive != nil {
				r.sendUI(tui.SessionArchivedMsg{Session: p.feedId(), At: ev.Archive.At, Remote: ev.Archive.Remote, Agent: ev.Archive.Agent})
			}
		case serverapi.EventRestored:
			p.setArchived(false)
			if ev.Archive != nil {
				r.sendUI(tui.SessionRestoredMsg{Session: p.feedId(), Remote: ev.Archive.Remote})
			}
		}
		return
	}
	p.mu.Lock()
	stale := ev.Seq <= p.cursor
	if !stale {
		p.cursor = ev.Seq
	}
	p.mu.Unlock()
	if stale {
		return
	}

	switch ev.Type {
	case serverapi.EventState:
		if ev.State != nil {
			r.setState(*ev.State)
			// The cache is fresh but nothing else would repaint an idle
			// window's status line to show it.
			r.sendUI(tui.StateRefreshMsg{})
		}
		return
	case serverapi.EventCleared:
		// The live session moved to a fresh id; this feed continues unbroken,
		// but REST calls and its own redials must re-target and the transcript restarts.
		p.mu.Lock()
		from := p.id
		p.id = ev.NewId
		p.mu.Unlock()
		// A window that opened another session, or whose own /clear already moved it, has nothing to re-target.
		if !r.adoptCleared(from, ev.NewId) {
			return
		}
		// The asker reset its own panes; a peer would keep drawing a
		// conversation the daemon has thrown away.
		if ev.Client != r.clientId {
			r.sendUI(tui.SessionClearedMsg{Text: ev.Content})
		}
		return
	case serverapi.EventHistoryChanged:
		r.invalidateHistory()
		// A change this window asked for is already in its transcript; reseeding
		// over it would duplicate the block and drop the notices only this window
		// holds (the interrupt line a goal pause writes).
		if ev.Client != r.clientId {
			rewind := ev.Content == "rewind"
			r.sendUI(tui.HistoryChangedMsg{Session: tui.RootSessionID, Rewind: rewind, UntaggedRewind: rewind && ev.Client == ""})
		}
		return
	case serverapi.EventSkillsChanged:
		r.invalidatePalette()
		r.sendUI(tui.CommandsChangedMsg{})
		return
	case serverapi.EventMCPStatus:
		if ev.Mcp != nil {
			r.invalidatePalette()
			msg := tui.MCPStatusMsg{Server: ev.Mcp.Server, ToolCount: ev.Mcp.Tools, PromptCount: ev.Mcp.Prompts}
			if ev.Mcp.Err != "" {
				msg.Err = fmt.Errorf("%s", ev.Mcp.Err)
			}
			r.sendUI(msg)
		}
		return
	case serverapi.EventHookStatus:
		r.sendUI(tui.HookStatusMsg{Text: ev.Content})
		return
	case serverapi.EventRecap:
		// The recap rides on the conversation's last message, so a reseed must fetch it.
		r.invalidateHistory()
		r.sendUI(tui.RecapMsg{Text: ev.Content})
		return
	case "notice", "warning":
		if ev.Recorded {
			r.invalidateHistory()
			// A turn's own goes where the turn is; this window draws one from the session above the reply it streams.
			if ev.TurnId == "" {
				r.sendUI(tui.SessionNoticeMsg{Text: ev.Content, Warn: ev.Type == "warning"})
				return
			}
		}
	case serverapi.EventGoal:
		// A step of the loop the session drives; the TUI renders it from the facts.
		if g := ev.Goal; g != nil {
			r.sendUI(tui.GoalProgressFromWire(*g))
		}
		return
	case serverapi.EventApprovalRequest:
		if ev.Approval != nil {
			p.handleApproval(*ev.Approval, ev.TurnId)
		}
		return
	case serverapi.EventApprovalResolved:
		p.resolveApproval(ev.ApprovalId)
		return
	}

	p.routeTurnEvent(ev)
}

// routeTurnEvent delivers a turn's event to its consumer, adopting turns other
// clients started so they stream live.
func (p *eventPump) routeTurnEvent(ev serverapi.StreamEvent) {
	r := p.runner
	if ev.TurnId == "" {
		// Out-of-band traffic from detached children.
		switch ev.Type {
		case "subagent_start", "subagent_action", "subagent_end", "subagent_delivered", "subagent_user_note", "subagent_decision", serverapi.EventSubagentDismissed:
			// Session and Chain stay zero, so an out-of-band event applies whatever turn is open.
			r.sendUI(subagentEventFromWire(ev))
		case "notice", "warning":
			r.sendUI(tui.AmbientNoticeMsg{Text: ev.Content, Warn: ev.Type == "warning"})
		case "error":
			r.sendUI(tui.AmbientNoticeMsg{Text: ev.Content, Warn: true})
		}
		return
	}

	if ev.Type == serverapi.EventUserMessage {
		p.echoForeignMessage(ev)
		return
	}

	p.mu.Lock()
	turn := p.turns[ev.TurnId]
	if turn == nil {
		if p.pendingSubmits > 0 {
			// A submission of ours is in flight; this may be its first events
			// racing the POST response. Park them until the id binds.
			p.parked = append(p.parked, ev)
			p.mu.Unlock()
			return
		}
		// subagent_* events carry the child's id, but only the main session emits them.
		if ev.Id != "" && !strings.HasPrefix(ev.Type, "subagent_") {
			// Another client is driving one of the subagents. Its transcript is
			// reseeded from the child history route on switch-in; mirroring the
			// live stream needs per-child adoption the TUI does not have.
			p.mu.Unlock()
			return
		}
		if terminalTurnEvent(ev) {
			// The tail of a turn that already ended (replay overlap); adopting
			// it would flash an empty turn.
			p.mu.Unlock()
			return
		}
		turn = newBoundTurn(make(chan any, 256), "")
		p.turns[ev.TurnId] = turn
		p.mu.Unlock()
		turnId := ev.TurnId
		r.sendUI(r.watchedTurnStarted(turnId, turn.ch))
		p.deliver(turnId, turn, ev)
		return
	}
	p.mu.Unlock()
	p.deliver(ev.TurnId, turn, ev)
}

// echoForeignMessage shows a message another client submitted and adopts its
// turn on the spot, so the watcher's spinner starts with the message rather
// than seconds later at the first streamed token. A message this client sent
// is already in its own transcript, so only turns it does not own echo; while
// one of its own POSTs is in flight the turn id is not bound yet, so the event
// parks and is re-classified once it is.
func (p *eventPump) echoForeignMessage(ev serverapi.StreamEvent) {
	r := p.runner
	p.mu.Lock()
	if p.turns[ev.TurnId] != nil {
		p.mu.Unlock()
		return
	}
	if p.pendingSubmits > 0 {
		p.parked = append(p.parked, ev)
		p.mu.Unlock()
		return
	}
	turn := newBoundTurn(make(chan any, 256), "")
	p.turns[ev.TurnId] = turn
	p.mu.Unlock()
	// Message before TurnStartedMsg, so the user block lands above the
	// activity it started.
	r.sendUI(tui.ForeignMessageMsg{Session: tui.RootSessionID, Text: ev.Content, Images: ev.Images, Scheduled: ev.Scheduled})
	r.sendUI(r.watchedTurnStarted(ev.TurnId, turn.ch))
}

// watchedTurnStarted adopts a turn this window didn't send; its stop reaches the daemon once, as a take-back or not.
func (r *ClientRunner) watchedTurnStarted(turnId string, events <-chan any) tui.TurnStartedMsg {
	var once sync.Once
	stop := func(retract bool) {
		once.Do(func() { _ = r.conn.interrupt(r.ctx, r.currentSession(), turnId, retract) })
	}
	return tui.TurnStartedMsg{
		Session:  tui.RootSessionID,
		Events:   events,
		Cancel:   func() { stop(false) },
		TakeBack: func() { stop(true) },
	}
}

func (p *eventPump) deliver(turnId string, turn *boundTurn, ev serverapi.StreamEvent) {
	// It only opens the turn, which adopting it already did.
	if ev.Type == serverapi.EventTurnStart {
		return
	}
	terminal := terminalTurnEvent(ev) && ev.Id == turn.subId
	turn.send(wireEvent{ev})
	if terminal {
		p.mu.Lock()
		delete(p.turns, turnId)
		p.mu.Unlock()
		turn.finish()
	}
}

func terminalTurnEvent(ev serverapi.StreamEvent) bool {
	return ev.Type == "done" || ev.Type == "error"
}

// beginSubmit reserves routing for a message POST whose turn id is not yet
// known; bindTurn or abortSubmit must follow.
func (p *eventPump) beginSubmit() {
	p.mu.Lock()
	p.pendingSubmits++
	p.mu.Unlock()
}

// bindTurn attaches a consumer channel to a submitted turn id and flushes any
// events that raced the POST response.
func (p *eventPump) bindTurn(turnId, subId string, ch chan any) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		close(ch)
		return
	}
	p.pendingSubmits--
	if p.archived {
		p.mu.Unlock()
		close(ch)
		return
	}
	turn := newBoundTurn(ch, subId)
	p.turns[turnId] = turn
	parked := p.parked
	p.parked = nil
	p.mu.Unlock()
	for _, ev := range parked {
		if ev.TurnId == turnId && ev.Type != serverapi.EventUserMessage {
			p.deliver(turnId, turn, ev)
		} else {
			p.routeTurnEvent(ev)
		}
	}
}

// abortSubmit releases a reservation whose POST failed, re-routing anything
// parked behind it.
func (p *eventPump) abortSubmit() {
	p.mu.Lock()
	p.pendingSubmits--
	parked := p.parked
	p.parked = nil
	p.mu.Unlock()
	for _, ev := range parked {
		p.routeTurnEvent(ev)
	}
}

// expectTurn routes the events of a turn this window asked the daemon to start under turnId to ch, from its first.
func (p *eventPump) expectTurn(turnId string, ch chan any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.archived {
		close(ch)
		return
	}
	p.turns[turnId] = newBoundTurn(ch, "")
}

// forgetTurn drops a turn expectTurn awaited that never started.
func (p *eventPump) forgetTurn(turnId string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.turns, turnId)
}

// dropTurn ends a turn the daemon withdrew from its queue, which no event will ever end.
func (p *eventPump) dropTurn(turnId string) {
	p.mu.Lock()
	turn := p.turns[turnId]
	delete(p.turns, turnId)
	p.mu.Unlock()
	if turn != nil {
		turn.finish()
	}
}

// watchShell hands fn the progress of the `!` run that named replyId, until stop returns.
func (p *eventPump) watchShell(replyId string, fn func(serverapi.ShellProgress)) (stop func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.shellWatchers == nil {
		p.shellWatchers = map[string]func(serverapi.ShellProgress){}
	}
	p.shellWatchers[replyId] = fn
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.shellWatchers, replyId)
	}
}

// shellProgress calls its watcher under the lock, so one whose stop has returned never hears again.
func (p *eventPump) shellProgress(replyId string, progress serverapi.ShellProgress) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if fn := p.shellWatchers[replyId]; fn != nil {
		fn(progress)
	}
}

// handleApproval converts an approval envelope into the modal message the TUI
// already understands, posts the answer back over REST, and keeps the Done
// channel so a resolution elsewhere dismisses the local prompt.
func (p *eventPump) handleApproval(req serverapi.ApprovalRequest, turnId string) {
	r := p.runner
	ca := &clientApproval{done: make(chan struct{})}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.approvals[req.Id] = ca
	p.mu.Unlock()

	answer := func(body serverapi.ApprovalAnswer) {
		// A conflict means someone else answered first; the resolution event
		// dismisses the prompt, so there is nothing to surface.
		_ = r.conn.answerApproval(r.ctx, r.currentSession(), req.Id, body)
	}

	switch req.Kind {
	case serverapi.ApprovalKindConfirm:
		result := make(chan tui.ConfirmResult, 1)
		msg := tui.ConfirmRequestMsg{
			Tool:    req.Tool,
			Command: req.Command,
			Reason:  req.Reason,
			Result:  result,
			Session: req.SubagentId,
			Agent:   req.Agent,
			Mode:    req.Mode,
			Done:    ca.done,
			CallID:  req.CallId,
		}
		go func() {
			select {
			case res := <-result:
				answer(serverapi.ApprovalAnswer{Allowed: res.Allowed, AllowDir: res.AllowDir, AllowSite: res.AllowSite, AllowRules: res.AllowRules, DenyMessage: res.DenyMessage})
			case <-ca.done:
			}
		}()
		// A root confirm belongs to the running turn's channel so it stays
		// ordered after the tool_start that raised it; subagent confirms are
		// out-of-band, exactly as in-process.
		if req.SubagentId == "" && p.sendToRootTurn(turnId, msg) {
			return
		}
		r.sendUI(msg)
	case serverapi.ApprovalKindAsk:
		response := make(chan tui.AskAnswer, 1)
		go func() {
			select {
			case res := <-response:
				answer(serverapi.ApprovalAnswer{Answers: res.Answers, Chat: res.Chat})
			case <-ca.done:
			}
		}()
		r.sendUI(tui.AskUserRequestMsg{Questions: req.Questions, Response: response, Done: ca.done})
	case serverapi.ApprovalKindPlan:
		response := make(chan tui.PlanDecision, 1)
		go func() {
			select {
			case d := <-response:
				answer(serverapi.ApprovalAnswer{Allowed: d.Approved, Mode: r.approvalMode(d.Mode), Clear: d.Clear, Feedback: d.Feedback, Plan: d.Plan})
			case <-ca.done:
			}
		}()
		r.sendUI(tui.PlanRequestMsg{Plan: req.Plan, Path: req.PlanPath, Response: response, Done: ca.done})
	}
}

// sendToRootTurn puts a confirm on the root turn that asked, or any root turn when none is named.
func (p *eventPump) sendToRootTurn(turnId string, msg tui.ConfirmRequestMsg) bool {
	p.mu.Lock()
	var turn *boundTurn
	for id, t := range p.turns {
		if t.subId == "" && (turnId == "" || id == turnId) {
			turn = t
			break
		}
	}
	p.mu.Unlock()
	if turn == nil {
		return false
	}
	return turn.send(msg)
}

func (p *eventPump) resolveApproval(id string) {
	p.mu.Lock()
	ca := p.approvals[id]
	delete(p.approvals, id)
	p.mu.Unlock()
	if ca != nil && !ca.resolved {
		ca.resolved = true
		close(ca.done)
	}
}

func subagentEventFromWire(ev serverapi.StreamEvent) tui.SubagentEventMsg {
	return tui.SubagentEventMsg{
		Type:        ev.Type,
		ID:          ev.Id,
		Description: ev.Name,
		Action:      ev.Content,
		Summary:     ev.Result,
		IsError:     ev.IsError,
		Background:  ev.Background,
		Color:       ev.Color,
		AgentType:   ev.AgentType,
		Notice:      ev.Notice,
		NoteID:      ev.NoteId,
		Decision:    ev.Decision,
		Interrupted: ev.Interrupted,
	}
}
