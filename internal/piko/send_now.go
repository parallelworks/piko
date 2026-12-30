package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/serverapi"
)

// errSentNow is why a reply was cut: the user sent a message past it.
var errSentNow = errors.New("the user sent a message")

// errNotRun is a call's own report that send now came before it ran.
var errNotRun = errors.New("not run: the user sent a message first")

const notRunNote = "Not run: the user sent a message before this call started. The message follows; make the call again if it is still needed."

// detachedCallCeiling stops a call send now detached once it has run this long past the detach.
const detachedCallCeiling = 5 * time.Minute

// detacher is a tool whose running call send now leaves running, its result following once it ends.
type detacher interface{ detachesOnSendNow() bool }

// detachFunc hands a detached call's eventual result to the model.
type detachFunc func(useID, tool string) (deliver func(text string))

func stillRunningNote(tool string) string {
	return "[Still running. The user sent a message while this call ran, and that message follows so you can answer it now. The " + tool + " call keeps going: its result comes to you by itself in a later message that names this call's id. Don't run the call again, and don't wait, sleep or poll for its result.]"
}

// backgroundMover is a tool whose running call send now moves to the background; send now waits for every other call.
type backgroundMover interface{ canMoveToBackground() bool }

// sendNowSlot is where a wait parks how send now cuts it.
type sendNowSlot interface {
	parkSendNow(cut func()) (unpark func(), asked bool)
	sendingNow() bool
}

type sendNowSlotKey struct{}

// withSendNowSlot marks a call send now may move.
func withSendNowSlot(ctx context.Context, slot sendNowSlot) context.Context {
	return context.WithValue(ctx, sendNowSlotKey{}, slot)
}

// movesToBackground reports whether send now moves or detaches t's running call rather than waiting for it.
func (r *ToolRegistry) movesToBackground(t ToolImpl) bool {
	if m, ok := t.(backgroundMover); ok && m.canMoveToBackground() {
		return true
	}
	return r.detaches(t)
}

// movableCall lets a call that can move to the background hear send now; asked means the call mustn't start.
func movableCall(ctx context.Context, movable bool) (callCtx context.Context, done func(), asked bool) {
	slot, _ := ctx.Value(sendNowSlotKey{}).(sendNowSlot)
	if slot == nil {
		return ctx, func() {}, false
	}
	if !movable {
		return ctx, func() {}, slot.sendingNow()
	}
	moved := make(chan struct{})
	unpark, asked := slot.parkSendNow(sync.OnceFunc(func() { close(moved) }))
	if asked {
		return ctx, nil, true
	}
	return withMoveSignal(ctx, moved), unpark, false
}

// parkSendNow parks how send now cuts a wait about to start, unless send now already waits and the wait mustn't start.
func (a *Agent) parkSendNow(cut func()) (unpark func(), asked bool) {
	a.notesMu.Lock()
	defer a.notesMu.Unlock()
	if a.sendNowAsked {
		return nil, true
	}
	if a.sendNowCuts == nil {
		a.sendNowCuts = map[int]func(){}
	}
	a.sendNowSeq++
	id := a.sendNowSeq
	a.sendNowCuts[id] = cut
	return func() {
		a.notesMu.Lock()
		delete(a.sendNowCuts, id)
		a.notesMu.Unlock()
	}, false
}

// SendNow cuts the reply or moves the calls the turn waits on, and later calls don't start until the model has the messages.
func (a *Agent) SendNow() {
	a.notesMu.Lock()
	defer a.notesMu.Unlock()
	if len(a.pendingNotes) == 0 {
		return
	}
	a.sendNowAsked = true
	// Under notesMu, so a withdraw can't take the messages back between the check and the cut.
	for _, cut := range a.sendNowCuts {
		cut()
	}
}

// sendingNow reports whether send now was asked for and its direction still waits for the model.
func (a *Agent) sendingNow() bool {
	a.notesMu.Lock()
	defer a.notesMu.Unlock()
	return a.sendNowAsked
}

// detaches reports whether send now leaves t's call running: the main session's, with no hook waiting on its result.
func (r *ToolRegistry) detaches(t ToolImpl) bool {
	d, ok := t.(detacher)
	if !ok || !d.detachesOnSendNow() || r.detach == nil {
		return false
	}
	return !r.hooks.HasHooks(hooks.PostToolUse) && !r.hooks.HasHooks(hooks.PostToolUseFailure) && !r.hooks.HasHooks(hooks.PostToolBatch)
}

// runDetachable runs a call that send now leaves running; its result reaches the model when it ends, capped at detachedCallCeiling.
func (r *ToolRegistry) runDetachable(ctx context.Context, t ToolImpl, name, useID string, args json.RawMessage) (result ToolResult, detached bool, err error) {
	type outcome struct {
		result ToolResult
		err    error
	}
	run := startLetGo(ctx, func(callCtx context.Context) outcome {
		result, err := executeTool(callCtx, t, args)
		return outcome{result, err}
	}, func(p any) outcome { return outcome{err: fmt.Errorf("%s panicked: %v", name, p)} })
	o, letGo := run.wait(moveSignal(ctx))
	if !letGo {
		return o.result, false, o.err
	}
	deliver := r.detach(useID, name)
	ceiling := time.AfterFunc(detachedCallCeiling, func() { run.cancel(errDetachedCeiling) })
	run.finish(func(o outcome) {
		ceiling.Stop()
		switch {
		case errors.Is(context.Cause(run.ctx), errDetachedCeiling):
			deliver(fmt.Sprintf("The call did not finish within %d minutes and was stopped.", int(detachedCallCeiling/time.Minute)))
		case o.err != nil:
			deliver(toolErrorText(context.WithoutCancel(ctx), name, o.err))
		default:
			deliver(r.limitToolResult(name, o.result).Text)
		}
	})
	return TextResult(stillRunningNote(name)), true, nil
}

var errDetachedCeiling = errors.New("detached call ceiling")

// executeTool runs t, preferring its richer result.
func executeTool(ctx context.Context, t ToolImpl, args json.RawMessage) (ToolResult, error) {
	if rt, ok := t.(resultTool); ok {
		return rt.ExecuteResult(ctx, args)
	}
	if it, ok := t.(interface {
		ExecuteContent(context.Context, json.RawMessage) (string, []serverapi.ImageContent, error)
	}); ok {
		text, content, err := it.ExecuteContent(ctx, args)
		result := TextResult(text)
		for _, img := range content {
			addToolImage(&result, img.Data)
		}
		return result, err
	}
	text, err := t.Execute(ctx, args)
	return TextResult(text), err
}

// addToolImage fits a tool's image to the per-image budget sent to the model, noting in the text one it cannot send.
func addToolImage(result *ToolResult, data []byte) {
	if len(data) > modelimage.MaxReadBytes {
		result.Text += "\nTool image exceeds the 25MiB image limit."
		return
	}
	fitted, err := modelimage.Fit(data)
	if err != nil {
		result.Text += "\nCould not read tool image: " + err.Error()
		return
	}
	result.Images = append(result.Images, modelimage.Attachment{Data: fitted, Mime: http.DetectContentType(fitted)})
}

// detachFunc is the main session's: a child's calls have no later turn of their own to read a result in.
// The call counts as running until it ends, a /clear included, and is let go only once its result has queued.
func (a *Agent) detachFunc() detachFunc {
	if a.depth > 0 {
		return nil
	}
	return func(useID, tool string) func(string) {
		epoch := a.currentSubagentEpoch()
		remote := a.engine.RemoteTurn()
		a.subagentsMu.Lock()
		if a.detachedCalls == nil {
			a.detachedCalls = map[string]string{}
		}
		a.detachedCalls[useID] = tool
		a.subagentsMu.Unlock()
		return func(text string) {
			a.queueSubagentOutcome(subagentOutcome{id: useID, description: tool, content: text, detached: true, remote: remote}, epoch)
			a.subagentsMu.Lock()
			delete(a.detachedCalls, useID)
			a.subagentsMu.Unlock()
		}
	}
}

// mainShellTasks is a child's way to the main session's background shells.
func (a *Agent) mainShellTasks() *shellTaskRegistry {
	if a.parentRoot == nil {
		return nil
	}
	return a.parentRoot.shellTasks
}

// letGoRun is work started for the turn that send now can let outlive it.
type letGoRun[T any] struct {
	ctx        context.Context
	cancel     context.CancelCauseFunc
	unlinkTurn func() bool
	done       chan T
}

// startLetGo runs work on a context that follows the turn's until it is let go. Once let go no turn's recover
// sits above it, so a panic becomes panicked's result instead of ending the daemon.
func startLetGo[T any](turn context.Context, work func(context.Context) T, panicked func(any) T) *letGoRun[T] {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(turn))
	run := &letGoRun[T]{ctx: ctx, cancel: cancel, done: make(chan T, 1)}
	run.unlinkTurn = context.AfterFunc(turn, func() { cancel(context.Cause(turn)) })
	go func() {
		defer func() {
			if p := recover(); p != nil {
				run.done <- panicked(p)
			}
		}()
		run.done <- work(ctx)
	}()
	return run
}

// wait returns the work's result, or letGo when send now came while the turn still ran; the work then runs on.
func (r *letGoRun[T]) wait(moved <-chan struct{}) (result T, letGo bool) {
	select {
	case result = <-r.done:
		r.unlinkTurn()
		r.cancel(nil)
		return result, false
	case <-moved:
	}
	if !r.unlinkTurn() {
		result = <-r.done
		r.cancel(nil)
		return result, false
	}
	return result, true
}

// finish hands a let-go run's result to deliver once the work ends.
func (r *letGoRun[T]) finish(deliver func(T)) {
	go func() {
		deliver(<-r.done)
		r.cancel(nil)
	}()
}
