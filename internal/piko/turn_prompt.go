package piko

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/skilldef"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

type preparedTurnPrompt struct {
	prompt string
	// typed is the request as the user typed it, after prompt hooks accepted or rewrote it.
	typed string
	// invocation is the slash command the user typed for a skill or command turn.
	invocation string
	// label names a turn whose prompt was expanded before it ran but not typed by the user, such as a scheduled skill.
	label        string
	continuation bool
	message      parallelworks.ChatMessage
	activation   skilldef.Activation
	skill        bool
	// rewritten is set when a prompt hook changed the prompt, so nobody typed it as it is.
	rewritten bool
	// typedRefs is the checkpoint's TypedRefs.
	typedRefs []string
}

type promptMessageIdKey struct{}

// withPromptMessageId names the message the turn's prompt is recorded under, as its user_message named it.
func withPromptMessageId(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, promptMessageIdKey{}, id)
}

func promptMessageId(ctx context.Context) string {
	id, _ := ctx.Value(promptMessageIdKey{}).(string)
	return id
}

type refTextKey struct{}

type promptRefText struct{ prompt, refText string }

// withRefText has the turn that runs prompt read its @file references from refText, which shows a paste as its label.
func withRefText(ctx context.Context, prompt, refText string) context.Context {
	return context.WithValue(ctx, refTextKey{}, promptRefText{prompt, refText})
}

func (a *Agent) rollbackTurnSkill(activation skilldef.Activation) {
	a.skillRuntime.RollbackActivation(activation.Marker)
	a.engine.ResetSkillAllowedTools()
	a.clearSkillEffort()
}

func (a *Agent) prepareTurnPrompt(ctx context.Context, userPrompt string, pastes []pasteRecord, images []modelimage.Attachment, emit turnEmitter) (preparedTurnPrompt, error) {
	if err := a.awaitHeldStartHooks(ctx, emit); err != nil {
		a.discardUnpreparedPrompt(userPrompt)
		return preparedTurnPrompt{}, err
	}
	beforeHooks := userPrompt
	pending, hasPending := activationRecordForEnvelope(a.skillRuntime.ActiveRecords(), userPrompt)
	retained := false
	defer func() {
		if hasPending && !retained {
			a.rollbackTurnSkill(pending)
		}
	}()
	pc, command := a.takePendingCommand()
	staged := a.stagedFork.Swap(nil)
	scheduled := a.scheduledRefs.Swap(nil)
	var hookContext []string
	if command && a.hooks.HasHooks(hooks.UserPromptExpansion) {
		out := a.dispatchHook(ctx, hooks.UserPromptExpansion, hooks.UserPromptExpansionInput(pc.name, pc.args, userPrompt))
		emitHookNotices(out, emit.notice)
		if out.Block || !out.Continue {
			msg := "Command /" + pc.name + " blocked by UserPromptExpansion hook: " + hooks.Reason(out, "no reason given")
			emit.notice("*" + msg + "*\n")
			return preparedTurnPrompt{}, promptBlockedError{msg}
		}
		if len(out.UpdatedInput) > 0 {
			if p, ok := updatedPrompt(out.UpdatedInput); ok {
				userPrompt = p
			}
		}
		hookContext = append(hookContext, out.AdditionalContext...)
	}

	// A child's task prompt is model-authored, so it bypasses UserPromptSubmit.
	if a.parentRoot == nil && a.hooks.HasHooks(hooks.UserPromptSubmit) {
		out := a.dispatchHook(ctx, hooks.UserPromptSubmit, hooks.UserPromptSubmitInput(userPrompt))
		emitHookNotices(out, emit.notice)
		if out.Block || !out.Continue {
			msg := "Prompt blocked by UserPromptSubmit hook: " + hooks.Reason(out, "no reason given")
			emit.notice("*" + msg + "*\n")
			return preparedTurnPrompt{}, promptBlockedError{msg}
		}
		if len(out.UpdatedInput) > 0 {
			if p, ok := updatedPrompt(out.UpdatedInput); ok {
				userPrompt = p
			}
		}
		hookContext = append(hookContext, out.AdditionalContext...)
	}
	// A hook the turn's end cut off could have refused the prompt, so nothing sees it, and the context the next prompt is owed stays for that one.
	if err := ctx.Err(); err != nil {
		return preparedTurnPrompt{}, err
	}
	notInText := pasteNotInText
	if userPrompt != beforeHooks {
		notInText = pasteRewritten
	}
	notice, forkArgs, forked, err := a.runStagedFork(ctx, staged, userPrompt)
	if errors.Is(err, errTurnEnded) {
		return preparedTurnPrompt{}, ctx.Err()
	}
	a.queueHookContext(hookContext...)
	if forked {
		userPrompt = notice
	}

	prepared := preparedTurnPrompt{prompt: userPrompt, continuation: userPrompt == "" && len(images) == 0}
	if prepared.continuation {
		return prepared, nil
	}
	prepared.rewritten = userPrompt != beforeHooks
	refs := fileRefs(displayText(userPrompt, pastes))
	// A schedule sent a skill or command by name, which a rewind can hand back as a paste.
	byName := a.scheduledPrompt(ctx).sent != ""
	sent, _ := ctx.Value(refTextKey{}).(promptRefText)
	if scheduled != nil && scheduled.prompt == beforeHooks {
		sent = *scheduled
	}
	if sent.prompt == userPrompt {
		refs = fileRefs(sent.refText)
	} else if sent.prompt != "" && sent.prompt == beforeHooks {
		// A hook that changes a scheduled prompt leaves what only a placeholder in it names unattached.
		read, all := fileRefs(sent.refText), fileRefs(sent.prompt)
		refs = slices.DeleteFunc(refs, func(ref string) bool { return slices.Contains(all, ref) && !slices.Contains(read, ref) })
	} else if forked {
		// The notice also holds the subagent's report, which nobody typed.
		refs = keptFileRefs(forkArgs, userPrompt)
		if byName {
			prepared.typedRefs = staged.fileRefs(forkArgs)
		}
	} else if prepared.rewritten && len(pastes) > 0 {
		// Nothing tells a file the hook named from one in a paste it changed.
		typed := displayText(beforeHooks, pastes)
		if hasPending {
			typed = pending.Invocation
		}
		refs = keptFileRefs(typed, relabelPastes(userPrompt, beforeHooks, pastes))
		prepared.typedRefs = append([]string{}, refs...)
	}
	if prepared.rewritten {
		pastes = pastesNotInText(pastes, notInText)
	}
	prepared.typed = displayText(userPrompt, pastes)
	if prepared.typedRefs == nil && (byName || opensCommand(prepared.typed)) {
		// If nobody typed it, a rewind hands it back as a paste, which attaches none of them.
		prepared.typedRefs = append([]string{}, refs...)
	}
	prepared.activation, prepared.skill = activationRecordForEnvelope(a.skillRuntime.ActiveRecords(), userPrompt)
	retained = prepared.skill && hasPending && prepared.activation.Marker == pending.Marker
	expanded, refImages := a.resolveTurnFileRefs(ctx, userPrompt, refs, prepared.activation, prepared.skill, emit.notice)
	images = append(images, refImages...)
	var injected []string
	for _, c := range a.drainHookContext() {
		injected = append(injected, "<hook-context>"+c+"</hook-context>")
	}
	if notice := a.drainModeNotice(); notice != "" {
		injected = append(injected, systemReminder(notice))
	}
	if notice := a.drainDirNotice(); notice != "" {
		injected = append(injected, systemReminder(notice))
	}
	prepared.message = parallelworks.ChatMessage{Role: "user", Content: multimodalContent(expanded, images, injected...)}
	if a.parentRoot == nil {
		setMessageProperty(&prepared.message, messageIdProperty, cmp.Or(promptMessageId(ctx), newMessageId()))
	}
	opensReply(&prepared.message, messageId(prepared.message))
	a.markScheduledPrompt(ctx, &prepared.message)
	if command {
		prepared.invocation = slashInvocationText(pc.name, pc.args)
	}
	if prepared.skill {
		markSkillActivationMessage(&prepared.message, prepared.activation.Marker)
		markSkillActivationName(&prepared.message, prepared.activation.Name)
		prepared.invocation = cmp.Or(prepared.activation.Invocation, prepared.invocation)
	}
	// A skill's subagent prepares its own prompt first, and leaves the label for this turn.
	if a.parentRoot == nil {
		if l := takeTurnLabel(ctx); l != nil && prepared.invocation == "" {
			if l.typed {
				prepared.invocation = l.text
			} else {
				prepared.label = l.text
			}
		}
	}
	markSkillInvocationMessage(&prepared.message, prepared.invocation)
	// A rewritten prompt with no command to show is what was typed.
	if !prepared.rewritten || prepared.invocation != "" {
		markPasteRecords(&prepared.message, pastes)
	}
	return prepared, nil
}

// discardUnpreparedPrompt undoes what a slash invocation staged for a turn that ends before its prompt is prepared.
func (a *Agent) discardUnpreparedPrompt(prompt string) {
	a.takePendingCommand()
	a.stagedFork.Store(nil)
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
	a.releaseNotices(true)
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

// namingRequest is what the turn asks, for naming the session: a slash command's arguments, not its expanded prompt.
func (p preparedTurnPrompt) namingRequest() string {
	if p.invocation == "" {
		return p.typed
	}
	return commandArgs(p.invocation)
}

// rewindLabel is how the turn's checkpoint reads in /rewind and what rewinding hands back to the composer.
func (p preparedTurnPrompt) rewindLabel() string {
	if p.invocation == "" {
		return cmp.Or(p.label, p.prompt)
	}
	// Pastes go back expanded, as a plain prompt's do: the composer the label returns to may not hold their placeholders.
	text := promptText(p.message)
	var pastes []string
	for _, r := range messagePasteRecords(p.message) {
		if r.within(text) {
			pastes = append(pastes, r.Placeholder, text[r.Offset:r.Offset+r.Length])
		}
	}
	return strings.NewReplacer(pastes...).Replace(p.invocation)
}

// rewindExpanded is the prompt a rewind hands back in place of a label whose command no longer resolves, or one the user didn't type, as a prompt hook or a schedule wrote it.
func (p preparedTurnPrompt) rewindExpanded() string {
	if p.rewindLabel() == p.prompt && !p.rewritten && messageScheduledRun(p.message) == nil {
		return ""
	}
	return p.prompt
}

// turnLabel names a queued turn whose prompt was expanded before the turn ran;
// typed marks the slash command the user typed, which the reviewer credits.
type turnLabel struct {
	text  string
	typed bool
}

type turnLabelKey struct{}

// withTurnLabel hands label to the turn's own prompt, which takes it once; a
// subagent started under the same context leaves it.
func withTurnLabel(ctx context.Context, label turnLabel) context.Context {
	if label.text == "" {
		return ctx
	}
	slot := &atomic.Pointer[turnLabel]{}
	slot.Store(&label)
	return context.WithValue(ctx, turnLabelKey{}, slot)
}

func takeTurnLabel(ctx context.Context) *turnLabel {
	slot, _ := ctx.Value(turnLabelKey{}).(*atomic.Pointer[turnLabel])
	if slot == nil {
		return nil
	}
	return slot.Swap(nil)
}

// typedTurnLabel is the slash command the user typed for ctx's turn, if its label holds one, leaving it for the turn to take.
func typedTurnLabel(ctx context.Context) string {
	slot, _ := ctx.Value(turnLabelKey{}).(*atomic.Pointer[turnLabel])
	if slot == nil {
		return ""
	}
	if l := slot.Load(); l != nil && l.typed {
		return l.text
	}
	return ""
}
