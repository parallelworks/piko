package code

import (
	"context"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

type preparedTurnPrompt struct {
	prompt string
	// typed is the request as the user typed it, after prompt hooks accepted or rewrote it.
	typed        string
	continuation bool
	message      parallelworks.ChatMessage
	activation   SessionSkillActivation
	skill        bool
}

func (a *Agent) rollbackTurnSkill(activation SessionSkillActivation) {
	a.skillRuntime.RollbackActivation(activation.Marker)
	a.engine.ResetSkillAllowedTools()
	a.clearSkillEffort()
}

func (a *Agent) prepareTurnPrompt(ctx context.Context, userPrompt string, pastes []pasteRecord, images []ImageAttachment, emit turnEmitter) (preparedTurnPrompt, error) {
	beforeHooks := userPrompt
	pending, hasPending := activationRecordForEnvelope(a.skillRuntime.ActiveRecords(), userPrompt)
	retained := false
	defer func() {
		if hasPending && !retained {
			a.rollbackTurnSkill(pending)
		}
	}()
	if pc, ok := a.takePendingCommand(); ok && a.hooks.HasHooks(hooks.UserPromptExpansion) {
		out := a.dispatchHook(ctx, hooks.UserPromptExpansion, hooks.UserPromptExpansionInput(pc.name, pc.args, userPrompt))
		emitHookNotices(out, emit.notice)
		if out.Block || !out.Continue {
			msg := "Command /" + pc.name + " blocked by UserPromptExpansion hook: " + blockReason(out, "no reason given")
			emit.notice("*" + msg + "*\n")
			return preparedTurnPrompt{}, promptBlockedError{msg}
		}
		if len(out.UpdatedInput) > 0 {
			if p, ok := updatedPrompt(out.UpdatedInput); ok {
				userPrompt = p
			}
		}
		a.queueHookContext(out.AdditionalContext...)
	}

	// A child's task prompt is model-authored, so it bypasses UserPromptSubmit.
	if a.parentRoot == nil && a.hooks.HasHooks(hooks.UserPromptSubmit) {
		out := a.dispatchHook(ctx, hooks.UserPromptSubmit, hooks.UserPromptSubmitInput(userPrompt))
		emitHookNotices(out, emit.notice)
		if out.Block || !out.Continue {
			msg := "Prompt blocked by UserPromptSubmit hook: " + blockReason(out, "no reason given")
			emit.notice("*" + msg + "*\n")
			return preparedTurnPrompt{}, promptBlockedError{msg}
		}
		if len(out.UpdatedInput) > 0 {
			if p, ok := updatedPrompt(out.UpdatedInput); ok {
				userPrompt = p
			}
		}
		a.queueHookContext(out.AdditionalContext...)
	}
	if forked, ok := a.runStagedFork(ctx, userPrompt); ok {
		userPrompt = forked
	}

	prepared := preparedTurnPrompt{prompt: userPrompt, continuation: userPrompt == "" && len(images) == 0}
	if prepared.continuation {
		return prepared, nil
	}
	if userPrompt != beforeHooks {
		pastes = nil
	}
	prepared.typed = displayText(userPrompt, pastes)
	prepared.activation, prepared.skill = activationRecordForEnvelope(a.skillRuntime.ActiveRecords(), userPrompt)
	retained = prepared.skill && hasPending && prepared.activation.Marker == pending.Marker
	expanded, refImages := a.resolveTurnFileRefs(userPrompt, prepared.typed, prepared.activation, prepared.skill)
	images = append(images, refImages...)
	var injected []string
	for _, c := range a.drainHookContext() {
		injected = append(injected, "<hook-context>"+c+"</hook-context>")
	}
	if notice := a.drainModeNotice(); notice != "" {
		injected = append(injected, systemReminder(notice))
	}
	prepared.message = parallelworks.ChatMessage{Role: "user", Content: multimodalContent(expanded, images, injected...)}
	if a.parentRoot == nil {
		markMessageId(&prepared.message)
	}
	if prepared.skill {
		markSkillActivationMessage(&prepared.message, prepared.activation.Marker)
		markSkillActivationName(&prepared.message, prepared.activation.Name)
		markSkillInvocationMessage(&prepared.message, prepared.activation.Invocation)
	}
	markPasteRecords(&prepared.message, pastes)
	return prepared, nil
}

// discardUnpreparedPrompt undoes what a slash invocation staged for a turn that ends before its prompt is prepared.
func (a *Agent) discardUnpreparedPrompt(prompt string) {
	a.takePendingCommand()
	if rec, ok := activationRecordForEnvelope(a.skillRuntime.ActiveRecords(), prompt); ok {
		a.skillRuntime.RollbackActivation(rec.Marker)
	}
}

func (a *Agent) acceptTurnPrompt(message parallelworks.ChatMessage) string {
	feedback := ""
	if marker := skillActivationMessageMarker(message); marker != "" {
		// The activation must precede its message so a crash cannot restore instructions without lifecycle state.
		if a.sessionId != "" {
			a.ensureSessionHeader()
		}
		feedback = a.skillRuntime.CommitActivation(marker)
	}
	a.persistUserMessage(message)
	a.noteUserWords(message)
	return feedback
}

func (a *Agent) deliverTurnNotices(emit turnEmitter) int {
	for _, notice := range a.drainHookNotices() {
		emit.notice("*" + notice + "*\n")
	}
	delivered := a.deliverPendingSubagentResults() + a.deliverPendingUserNotes(emit)
	if a.unsentShellRecord.Swap(false) {
		delivered++
	}
	return delivered
}

func (a *Agent) continueAfterStopHook(ctx context.Context, emit turnEmitter, lastMessage string) bool {
	reason, blocked := a.fireStopHook(ctx, emit, lastMessage)
	if !blocked {
		return false
	}
	var parts []string
	if reason != "" {
		parts = append(parts, systemReminder("Stop hook feedback:\n"+reason))
	}
	for _, c := range a.drainHookContext() {
		parts = append(parts, systemReminder(c))
	}
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: strings.Join(parts, "\n\n")})
	return true
}

func (a *Agent) messageDisplayed(content string) {
	if a.parentRoot == nil && content != "" && a.hooks.HasHooks(hooks.MessageDisplay) {
		a.hooks.DispatchAsync(hooks.MessageDisplay, hooks.MessageDisplayInput(content))
	}
}
