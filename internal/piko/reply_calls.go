package piko

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/internal/turnstop"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// errReplyDropped cuts what a reply started when the turn leaves it without recording its calls.
var errReplyDropped = errors.New("the reply this call came from was dropped")

// replyCalls runs a reply's tool calls as each finishes streaming, and records every one that started.
type replyCalls struct {
	a    *Agent
	ctx  context.Context
	emit turnEmitter
	wake chan struct{}
	// onStart runs as the first call starts: past it the prompt can't be handed back.
	onStart func()
	// replyID ties the records the reply is written in while it streams.
	replyID string

	mu    sync.Mutex
	text  strings.Builder
	told  []parallelworks.ToolCall
	queue []*replyCall
	byKey map[string]*replyCall
	// finished are the calls that ended and whose ends haven't shown, in the order they ended.
	finished []*replyCall
	// held stops starts before the reply ends once a call can't start early, so none after it overtakes it.
	held    bool
	stopper *replyCall
	started bool
	joined  bool
	dropped bool
	// writtenText and written are what of the reply its records in the file hold.
	writtenText int
	written     map[string]bool
}

type replyCall struct {
	call     parallelworks.ToolCall
	overlaps bool
	// task is a delegated task, which holds up no call after it.
	task    bool
	running bool
	shown   bool
	cut     context.CancelCauseFunc
	settled chan struct{}
	outcome toolCallOutcome
	// message is the call's result as the conversation records it, once its end showed.
	message parallelworks.ChatMessage
	// written is whether the session file got message as the call finished.
	written bool
}

func (c *replyCall) done() bool {
	select {
	case <-c.settled:
		return true
	default:
		return false
	}
}

// callKey names a call in its reply: its id, or, from a provider that gives none, its place in the reply.
func callKey(tc parallelworks.ToolCall) string {
	if id := toolUseID(tc); id != "" {
		return id
	}
	if tc.Index != nil {
		return "#" + strconv.FormatInt(*tc.Index, 10)
	}
	return ""
}

func (a *Agent) newReplyCalls(ctx context.Context, emit turnEmitter) *replyCalls {
	return &replyCalls{
		a: a, ctx: ctx, emit: emit, wake: make(chan struct{}, 1),
		replyID: textutil.RandomHex(8), byKey: map[string]*replyCall{}, written: map[string]bool{},
	}
}

// noteText takes the reply's text as it streams.
func (r *replyCalls) noteText(chunk string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.text.WriteString(chunk)
	r.mu.Unlock()
}

// ready takes a call whose arguments finished streaming and starts what may start.
func (r *replyCalls) ready(tc parallelworks.ToolCall) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.told = append(r.told, tc)
	// A call with no id or place can't be matched to its final form, so it and those after it wait for the reply.
	if callKey(tc) == "" {
		r.held = true
	}
	held := r.held
	r.mu.Unlock()
	if !held {
		r.add(tc)
	}
	r.pump()
}

// add queues a call, or returns the one queued under its key, which the final reply's version replaces unless it started.
func (r *replyCalls) add(tc parallelworks.ToolCall) *replyCall {
	task := tc.Function.Name == "Task"
	// A task overlaps whatever follows it.
	overlaps := task || r.a.currentTools().concurrentCall(tc.Function.Name, json.RawMessage(tc.Function.Arguments))
	r.mu.Lock()
	defer r.mu.Unlock()
	key := callKey(tc)
	if c := r.byKey[key]; key != "" && c != nil {
		if !c.running && !c.done() {
			c.call, c.overlaps, c.task = tc, overlaps, task
		}
		return c
	}
	c := &replyCall{call: tc, overlaps: overlaps, task: task, settled: make(chan struct{})}
	r.queue = append(r.queue, c)
	if key != "" {
		r.byKey[key] = c
	}
	return c
}

// pump shows finished ends, then starts what may start; only the turn's goroutine calls it, as it alone sends events.
func (r *replyCalls) pump() {
	if r == nil {
		return
	}
	var starts []*replyCall
	first := false
	for {
		r.showEnds()
		r.mu.Lock()
		// A call that finished since frees the start decided below, so its end shows first.
		if len(r.finished) == 0 {
			break
		}
		r.mu.Unlock()
	}
	for _, c := range r.queue {
		if c.running || c.done() {
			continue
		}
		if skipped, skip := r.skipLocked(c.call); skip {
			r.settleLocked(c, skipped)
			continue
		}
		if !r.mayStartLocked(c) {
			if !c.overlaps {
				break
			}
			continue
		}
		c.running = true
		first = first || !r.started
		r.started = true
		starts = append(starts, c)
	}
	joined := r.joined
	r.mu.Unlock()
	if len(starts) == 0 {
		r.showEnds()
		return
	}
	if first && r.onStart != nil {
		r.onStart()
	}
	if !joined {
		r.writePart(starts)
	}
	for _, c := range starts {
		r.showStart(c, joined)
		r.run(c)
	}
	r.showEnds()
}

// showStart shows a call starting, unless it is a task the session shows by other means.
func (r *replyCalls) showStart(c *replyCall, joined bool) {
	r.mu.Lock()
	shown := c.shown
	c.shown = true
	r.mu.Unlock()
	if shown || c.task && !r.a.showsTaskCalls() {
		return
	}
	name, args, id := c.call.Function.Name, c.call.Function.Arguments, toolUseID(c.call)
	if joined {
		r.emit.toolStart(name, args, id)
	} else {
		r.emit.toolStartInReply(name, args, id)
	}
}

// showEnds shows the ends of the calls that finished, in the order they did, each after its start.
func (r *replyCalls) showEnds() {
	for {
		r.mu.Lock()
		if len(r.finished) == 0 {
			r.mu.Unlock()
			return
		}
		c := r.finished[0]
		r.finished = r.finished[1:]
		joined := r.joined
		// A call skipped before it started is in no record yet, so its result waits for the reply's.
		inFile := joined || r.written[callKey(c.call)]
		r.mu.Unlock()
		// A call settled before starting, as a stop's later calls are, still shows its start first.
		r.showStart(c, joined)
		c.message = r.a.settleCall(c.call, c.outcome)
		c.written = inFile && r.a.writeResult(&c.message)
		if c.task && !r.a.showsTaskCalls() {
			continue
		}
		name, args, id := c.call.Function.Name, c.call.Function.Arguments, toolUseID(c.call)
		if joined {
			r.emit.toolEnd(name, args, id, c.outcome.text, c.outcome.isError, c.outcome.images)
		} else {
			r.emit.toolEndInReply(name, args, id, c.outcome.text, c.outcome.isError, c.outcome.images)
		}
	}
}

// skipLocked is the outcome a call that hasn't started gets after a stop, send now or interruption.
func (r *replyCalls) skipLocked(tc parallelworks.ToolCall) (toolCallOutcome, bool) {
	switch {
	case r.stopper != nil:
		return toolCallOutcome{text: r.stopper.outcome.text}, true
	case r.ctx.Err() != nil || r.dropped:
		return toolCallOutcome{text: toolErrorText(r.ctx, tc.Function.Name, context.Canceled)}, true
	}
	return r.a.skipCall(nil)
}

// mayStartLocked reports whether c may start beside what runs; a running task holds up nothing.
func (r *replyCalls) mayStartLocked(c *replyCall) bool {
	for _, o := range r.queue {
		if o.running && !o.task && (!c.overlaps || !o.overlaps) {
			return false
		}
	}
	return true
}

func (r *replyCalls) settleLocked(c *replyCall, outcome toolCallOutcome) {
	c.outcome = outcome
	close(c.settled)
	r.finished = append(r.finished, c)
}

// run runs a call off the turn's goroutine; a call that stops the turn cuts the ones running beside it.
func (r *replyCalls) run(c *replyCall) {
	ctx, cut := context.WithCancelCause(r.ctx)
	r.mu.Lock()
	c.cut = cut
	// A stop that landed after pump marked this call running, but before it could be cut, still cuts it.
	if r.stopper != nil {
		cut(turnstop.ErrCallWithdrawn)
	}
	r.mu.Unlock()
	go func() {
		defer cut(nil)
		var outcome toolCallOutcome
		switch {
		case ctx.Err() != nil:
			outcome = toolCallOutcome{text: toolErrorText(ctx, c.call.Function.Name, context.Canceled)}
		case c.task:
			outcome = r.a.executeTaskCall(withSendNowSlot(ctx, r.a), c.call)
		default:
			outcome = r.a.executeRecovered(withSendNowSlot(ctx, r.a), c.call)
		}
		r.mu.Lock()
		c.running = false
		switch {
		case !c.task && outcome.stopsTurn && r.stopper == nil:
			r.stopper = c
			c.outcome = outcome
			for _, o := range r.queue {
				if o.running && o.cut != nil {
					o.cut(turnstop.ErrCallWithdrawn)
				}
			}
		case r.stopper != nil && errors.Is(context.Cause(ctx), turnstop.ErrCallWithdrawn):
			// A call the stop cut gets its rejection, as a call that hadn't started does.
			outcome = toolCallOutcome{text: r.stopper.outcome.text}
		}
		r.settleLocked(c, outcome)
		r.mu.Unlock()
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}()
}

// await holds the turn until c settles, starting what may start and showing what ends meanwhile.
func (r *replyCalls) await(c *replyCall) {
	for !c.done() {
		r.pump()
		select {
		case <-c.settled:
		case <-r.wake:
		}
	}
	r.pump()
}

// streamHooks start the reply's calls while it streams; wake signals one ending, which may let a queued one start.
func (r *replyCalls) streamHooks() inference.CallHooks {
	if r == nil {
		return inference.CallHooks{}
	}
	return inference.CallHooks{Ready: r.ready, Wake: r.wake, Pump: r.pump}
}

// startedAny reports whether a call of the reply started, which keeps the reply whatever ends it.
func (r *replyCalls) startedAny() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started
}

// reset forgets an attempt whose calls never started, for the request starting again.
func (r *replyCalls) reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return
	}
	r.text.Reset()
	r.told, r.queue, r.byKey, r.finished, r.held = nil, nil, map[string]*replyCall{}, nil, false
}

// whole is the calls whose arguments finished streaming, in the reply's order.
func (r *replyCalls) whole() []parallelworks.ToolCall {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]parallelworks.ToolCall(nil), r.told...)
}

// wholeOf keeps the calls whose arguments finished streaming, and reports whether any was cut off mid-way.
func (r *replyCalls) wholeOf(calls []parallelworks.ToolCall) ([]parallelworks.ToolCall, bool) {
	if r == nil {
		return nil, len(calls) > 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	whole := map[string]bool{}
	for _, tc := range r.told {
		if key := callKey(tc); key != "" {
			whole[key] = true
		}
	}
	var kept []parallelworks.ToolCall
	for _, tc := range calls {
		if whole[callKey(tc)] {
			kept = append(kept, tc)
		}
	}
	return kept, len(kept) < len(calls)
}

// reconcile keeps started calls as they ran, appending any the final reply dropped, since what ran must be recorded.
func (r *replyCalls) reconcile(calls []parallelworks.ToolCall) []parallelworks.ToolCall {
	if r == nil {
		return calls
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]parallelworks.ToolCall, 0, len(calls))
	seen := map[string]bool{}
	for _, tc := range calls {
		key := callKey(tc)
		if c := r.byKey[key]; key != "" && c != nil && (c.running || c.done()) {
			tc = c.call
		}
		seen[key] = true
		out = append(out, tc)
	}
	for _, c := range r.queue {
		if key := callKey(c.call); !seen[key] && (c.running || c.done()) {
			out = append(out, c.call)
		}
	}
	return out
}

// join marks the reply saved: starts and ends from now on show as a batch's.
func (r *replyCalls) join() {
	r.mu.Lock()
	r.joined = true
	r.mu.Unlock()
}

// abandon cuts what the reply started when the turn leaves it unrecorded, and starts nothing more.
func (r *replyCalls) abandon() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropped = true
	for _, c := range r.queue {
		if c.running && c.cut != nil {
			c.cut(errReplyDropped)
		}
	}
}

// soFar is the reply up to before, with the results of its finished calls; nil once the reply is saved.
func (r *replyCalls) soFar(before string) []parallelworks.ChatMessage {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var calls []parallelworks.ToolCall
	for _, tc := range r.told {
		if before != "" && callKey(tc) == before {
			break
		}
		calls = append(calls, tc)
	}
	text := r.text.String()
	if text == "" && len(calls) == 0 {
		return nil
	}
	reply := []parallelworks.ChatMessage{{Role: "assistant", Content: text, ToolCalls: calls}}
	for _, tc := range calls {
		if c := r.byKey[callKey(tc)]; c != nil && c.done() {
			reply = append(reply, toolResultMessage(c.call, c.outcome))
		}
	}
	return reply
}

// writePart writes the reply so far before calls start mid-reply, so a hook reading the file finds what they follow.
func (r *replyCalls) writePart(starts []*replyCall) {
	if r.a.sessionId == "" {
		return
	}
	r.mu.Lock()
	text := r.text.String()
	part := parallelworks.ChatMessage{Role: "assistant", Content: text[min(r.writtenText, len(text)):]}
	r.writtenText = len(text)
	for _, c := range starts {
		if key := callKey(c.call); !r.written[key] {
			r.written[key] = true
			part.ToolCalls = append(part.ToolCalls, c.call)
		}
	}
	r.mu.Unlock()
	if part.Content == "" && len(part.ToolCalls) == 0 {
		return
	}
	setMessageProperty(&part, replyIdProperty, r.a.currentReply())
	r.a.ensureSessionHeader()
	_ = appendReplyRecord(r.a.sessionId, part, r.replyID, true, nil)
}

// closing is the record ending a reply already partly written, and the order of all its calls.
func (r *replyCalls) closing(msg parallelworks.ChatMessage) (parallelworks.ChatMessage, []string, bool) {
	if r == nil {
		return msg, nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.writtenText == 0 && len(r.written) == 0 {
		return msg, nil, false
	}
	rest := msg
	text := chatcontent.Text(msg.Content)
	if prefix := r.text.String()[:min(r.writtenText, r.text.Len())]; strings.HasPrefix(text, prefix) {
		rest.Content = text[len(prefix):]
	}
	rest.ToolCalls = nil
	order := make([]string, 0, len(msg.ToolCalls))
	for _, tc := range msg.ToolCalls {
		key := callKey(tc)
		order = append(order, key)
		if !r.written[key] {
			rest.ToolCalls = append(rest.ToolCalls, tc)
		}
	}
	return rest, order, true
}
