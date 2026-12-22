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
	// opening is the last usage report of a turn that hasn't begun: begun marks one the model has written or called something in.
	opening *acp.SessionUsageUpdate
	begun   bool
}

func (r *replyUpdates) update(u acp.SessionUpdate) {
	if r.opens(u) {
		return
	}
	if _, failed := failedRequest(u); failed {
		r.pass(&u)
		return
	}
	if u.AgentMessageChunk != nil || u.AgentThoughtChunk != nil || u.ToolCall != nil || u.UsageUpdate != nil && u.UsageUpdate.Used > 0 {
		r.pass(nil)
	}
	r.next(u)
}

// opens holds back a usage report that comes before the model wrote or called anything, handing on only the window it names. Once an option is set on a conversation, agy reports again the context it already holds, a few milliseconds later, which can be as its next turn opens. What a request took comes after its text, or right before its calls when it wrote none.
func (r *replyUpdates) opens(u acp.SessionUpdate) bool {
	reports := u.UsageUpdate != nil && u.UsageUpdate.Used > 0
	if !reports && u.AgentMessageChunk == nil && u.AgentThoughtChunk == nil && u.ToolCall == nil {
		return false
	}
	r.mu.Lock()
	if r.begun {
		r.mu.Unlock()
		return false
	}
	opening := r.opening
	r.opening, r.begun = u.UsageUpdate, !reports
	r.mu.Unlock()
	if reports {
		window := *u.UsageUpdate
		window.Used = 0
		r.next(acp.SessionUpdate{UsageUpdate: &window})
	} else if opening != nil && u.ToolCall != nil {
		r.next(acp.SessionUpdate{UsageUpdate: opening})
	}
	return reports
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

// end is the failed request the turn ended on, or nil. A usage report nothing came after is what a request stopped before it wrote anything took.
func (r *replyUpdates) end() error {
	r.mu.Lock()
	opening := r.opening
	r.opening, r.begun = nil, true
	r.mu.Unlock()
	if opening != nil {
		r.next(acp.SessionUpdate{UsageUpdate: opening})
	}
	held := r.hold(nil)
	if held == nil {
		return nil
	}
	reason, _ := failedRequest(*held)
	return failedRequestError(reason)
}
