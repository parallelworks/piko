package code

import (
	"context"
	"fmt"
	"sync"
)

type turnWorkKey struct{}

type turnWork struct {
	agent       *Agent
	parent      *turnWork
	mu          sync.Mutex
	startTokens int64
	maxTokens   int64
	maxSteps    int
	steps       int
	inflightIn  int64
	inflightOut int64
	stopReason  string
}

type turnTokenLimitError struct{ reason string }

func (e *turnTokenLimitError) Error() string { return e.reason }

func (a *Agent) withTurnWork(ctx context.Context) (context.Context, *turnWork) {
	previous, _ := ctx.Value(turnWorkKey{}).(*turnWork)
	if previous != nil && previous.agent == a {
		return ctx, previous
	}
	input, output := a.usage.ownSnapshot()
	work := &turnWork{agent: a, startTokens: input + output, maxTokens: a.maxTurnTokens, maxSteps: a.maxTurns}
	if a.usageParent != nil {
		work.parent = previous
	}
	a.currentWork.Store(work)
	return context.WithValue(ctx, turnWorkKey{}, work), work
}

func (w *turnWork) nextStep() (int, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.steps++
	return w.steps, w.maxSteps > 0 && w.steps > w.maxSteps
}

func (w *turnWork) stepCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.steps
}

func (w *turnWork) remainingSteps() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.maxSteps <= 0 {
		return 0
	}
	return max(0, w.maxSteps-w.steps)
}

func (w *turnWork) finalizing() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.maxSteps > 0 && w.steps >= w.maxSteps
}

func (w *turnWork) tokenMessage() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopReason != "" {
		return w.stopReason
	}
	if w.maxTokens <= 0 {
		return ""
	}
	input, output := w.agent.usage.ownSnapshot()
	if input+output-w.startTokens+w.inflightIn+w.inflightOut > w.maxTokens {
		return fmt.Sprintf("Turn stopped: per-turn token budget of %d reached.", w.maxTokens)
	}
	return ""
}

func (w *turnWork) retryStep() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.steps = max(0, w.steps-1)
	return w.steps
}

func (w *turnWork) exhausted(emit turnEmitter) string {
	reason := w.budgetMessage()
	if reason == "" {
		return ""
	}
	w.mu.Lock()
	first := w.stopReason == ""
	w.stopReason = reason
	w.mu.Unlock()
	if first {
		emit.notice("\n*" + reason + "*\n")
	}
	return reason
}

func (a *Agent) stopAtTokenBudget(work *turnWork, emit turnEmitter) string {
	reason := work.exhausted(emit)
	if reason != "" {
		a.turnHitLimit = true
		if a.sessionId != "" {
			_ = a.saveHeader()
		}
	}
	return reason
}

func (a *Agent) endsOnReply() bool {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	n := len(a.messages)
	return n > 0 && a.messages[n-1].Role == "assistant" && len(a.messages[n-1].ToolCalls) == 0
}

func stepLimitNotice(limit int) string {
	return fmt.Sprintf("\n*Agentic step limit of %d reached; requesting a final summary.*\n", limit)
}

func stepLimitFallback(limit int) string {
	return fmt.Sprintf("Agentic step limit of %d reached before a final summary was produced.", limit)
}

func (w *turnWork) updateInflight(input, output int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inflightIn, w.inflightOut = input, output
}

func (a *Agent) goalUsageSnapshot() (input, output int64) {
	work := a.currentWork.Load()
	if work != nil {
		work.mu.Lock()
		defer work.mu.Unlock()
	}
	input, output, _ = a.usage.snapshot()
	if work != nil {
		input += work.inflightIn
		output += work.inflightOut
	}
	return
}

func (w *turnWork) budgetMessage() string {
	for current := w; current != nil; current = current.parent {
		if reason := current.tokenMessage(); reason != "" {
			return reason
		}
	}
	return ""
}

func (w *turnWork) tokenLimited() bool {
	for current := w; current != nil; current = current.parent {
		if current.maxTokens > 0 {
			return true
		}
	}
	return false
}

func checkTurnInference(ctx context.Context) error {
	work, _ := ctx.Value(turnWorkKey{}).(*turnWork)
	if reason := work.budgetMessage(); reason != "" {
		return &turnTokenLimitError{reason}
	}
	return nil
}
