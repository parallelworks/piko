package antigravity

import (
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// failedRequestMark opens the text agy sends as the model's when a request to it failed, such as "\n⚠ RESOURCE_EXHAUSTED (code 429): …\n", before ending the turn as it ends a finished one.
const failedRequestMark = "\n⚠ "

// failedRequest is why a request to the model failed, for an update that reads as agy saying one did.
func failedRequest(u acp.SessionUpdate) (string, bool) {
	if u.AgentMessageChunk == nil || u.AgentMessageChunk.Content.Text == nil {
		return "", false
	}
	reason, marked := strings.CutPrefix(u.AgentMessageChunk.Content.Text.Text, failedRequestMark)
	reason, ended := strings.CutSuffix(reason, "\n")
	return reason, marked && ended && reason != ""
}

// unansweredWait is how long a steered turn has to end after a failed request. agy ends a turn at once then, but never answers a steer it took while that request was under way.
const unansweredWait = 3 * time.Second

// replyUpdates hands a turn's updates on to next, holding back one that reads as a failed request until agy sends more of the turn, which shows the model wrote it: agy reports what a request took after the text the model wrote, and nothing after a failure's.
type replyUpdates struct {
	next func(acp.SessionUpdate)
	// unanswered runs once a failed request has been the turn's last update for unansweredWait.
	unanswered func()
	mu         sync.Mutex
	held       *acp.SessionUpdate
	timer      *time.Timer
}

func (r *replyUpdates) update(u acp.SessionUpdate) {
	u = requestUsage(u)
	if _, failed := failedRequest(u); failed {
		r.pass(&u)
		return
	}
	if u.AgentMessageChunk != nil || u.AgentThoughtChunk != nil || u.ToolCall != nil || u.UsageUpdate != nil && u.UsageUpdate.Used > 0 {
		r.pass(nil)
	}
	r.next(u)
}

// requestUsage is u, keeping only the window of a usage report that isn't of a request the turn made. Once an option is set on a conversation, agy reports again the context it already holds, a few milliseconds later, which can be as its next turn opens.
func requestUsage(u acp.SessionUpdate) acp.SessionUpdate {
	if u.UsageUpdate == nil || reportsRequest(u.UsageUpdate.Meta) {
		return u
	}
	window := *u.UsageUpdate
	window.Used = 0
	return acp.SessionUpdate{UsageUpdate: &window}
}

// pass hands on the update held so far and holds the next in its place.
func (r *replyUpdates) pass(next *acp.SessionUpdate) {
	if held := r.hold(next); held != nil {
		r.next(*held)
	}
}

// drop lets go of a failed request whose prompt agy answered before going on to a steer it queued, as a turn of its own.
func (r *replyUpdates) drop() { r.hold(nil) }

// hold replaces the held update and returns the one before it.
func (r *replyUpdates) hold(next *acp.SessionUpdate) *acp.SessionUpdate {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.held
	r.held = next
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	if next != nil {
		r.timer = time.AfterFunc(unansweredWait, func() {
			r.mu.Lock()
			last := r.held == next
			r.mu.Unlock()
			if last {
				r.unanswered()
			}
		})
	}
	return held
}

// end is the failed request the turn ended on, or nil.
func (r *replyUpdates) end() error {
	held := r.hold(nil)
	if held == nil {
		return nil
	}
	reason, _ := failedRequest(*held)
	return failedRequestError(reason)
}
