package piko

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/backend"
	"github.com/parallelworks/piko/internal/bridgetool"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
)

const claudePlanTool = claudecode.ToolPrefix + "ExitPlanMode"
const claudeToolInstructions = "PW tools are exposed with the " + claudecode.ToolPrefix + " prefix. When PW instructions refer to a tool by its short name, call the corresponding " + claudecode.ToolPrefix + " tool using its advertised input schema."

func checkSessionBackend(requested, model string) error {
	actual := backends.ForModel(model).Name()
	if requested != "" && requested != actual {
		return fmt.Errorf("this session uses the %s backend, but --backend=%s was requested", actual, requested)
	}
	return nil
}

func backendModel(backend, model string) (string, error) {
	switch backend {
	case "", "native":
		if backend == "native" && serverapi.IsClaudeModel(model) {
			return "", errors.New("a Claude model requires the claude-code backend")
		}
		if backend == "native" && serverapi.IsAntigravityModel(model) {
			return "", errors.New("an Antigravity model requires the acp backend")
		}
		return model, nil
	case backendACP:
		// Without one, the daemon starts the session on the model agy starts on.
		if model == "" {
			return "", nil
		}
		if serverapi.IsAntigravityModel(model) {
			if antigravityModelID(model) == "" {
				return "", errors.New("an Antigravity model such as gemini-4-neon is required")
			}
			return model, nil
		}
		if strings.Contains(model, "/") {
			return "", errors.New("use an Antigravity model name such as gemini-4-neon with --backend acp")
		}
		return serverapi.AntigravityModelPrefix + model, nil
	case "claude-code":
		if runtime.GOOS == "windows" {
			return "", claudeUnsupported("Windows")
		}
		if model == "" {
			return "", nil
		}
		if serverapi.IsClaudeModel(model) {
			if strings.TrimPrefix(model, serverapi.ClaudeModelPrefix) == "" {
				return "", errors.New("a Claude model such as sonnet is required")
			}
			return model, nil
		}
		if strings.Contains(model, "/") {
			return "", errors.New("use a Claude model name such as sonnet with --backend claude-code")
		}
		return serverapi.ClaudeModelPrefix + model, nil
	default:
		return "", fmt.Errorf("unknown backend %q; expected native, claude-code or acp", backend)
	}
}

func claudeUnsupported(feature string) error {
	return invalid(problems.CommandUnavailable, "%s is not supported in Claude subscription sessions yet", feature)
}

func (e turnEmitter) chunk(s string) {
	if e.onChunk != nil {
		e.onChunk(s)
	}
}
func (e turnEmitter) reasoning(s string) {
	if e.onReasoning != nil {
		e.onReasoning(s)
	}
}
func (e turnEmitter) toolStart(name, args, id string) {
	if e.onToolStart != nil {
		e.onToolStart(name, args, id)
	}
}

// toolStartInReply shows a call starting while its reply still streams.
func (e turnEmitter) toolStartInReply(name, args, id string) {
	if e.onToolStartInReply != nil {
		e.onToolStartInReply(name, args, id)
		return
	}
	e.toolStart(name, args, id)
}

// toolEndInReply shows a call ending while its reply still streams.
func (e turnEmitter) toolEndInReply(name, args, id, result string, failed bool, images []modelimage.Attachment) {
	if e.onToolEndInReply == nil {
		e.toolEnd(name, args, id, result, failed, images)
		return
	}
	e.onToolEndInReply(name, args, id, shownToolResult(name, result), failed)
	if e.onToolImages != nil && len(images) > 0 {
		e.onToolImages(id, images)
	}
}
func (e turnEmitter) toolEnd(name, args, id, result string, failed bool, images []modelimage.Attachment) {
	if e.onToolEnd != nil {
		e.onToolEnd(name, args, id, shownToolResult(name, result), failed)
	}
	if e.onToolImages != nil && len(images) > 0 {
		e.onToolImages(id, images)
	}
}

func newClaudeHookCommand() *cobra.Command {
	return &cobra.Command{Use: "claude-hook", Hidden: true, Args: cobra.NoArgs, Annotations: map[string]string{"skipUpdateCheck": "true"}, Run: func(cmd *cobra.Command, _ []string) {
		if err := claudecode.ForwardHook(cmd.Context(), os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}}
}

func claudeToolName(name string) string {
	if native, bridged := strings.CutPrefix(name, claudecode.ToolPrefix); bridged {
		return native
	}
	switch name {
	case "Read":
		return "ReadFile"
	case "Write":
		return "WriteFile"
	case "Edit":
		return "EditFile"
	case "Glob":
		return "GlobSearch"
	case "Grep":
		return "GrepSearch"
	}
	return name
}

func claudeToolInput(name string, input json.RawMessage) json.RawMessage {
	if name != "Read" && name != "Write" && name != "Edit" {
		return input
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(input, &args) != nil {
		return input
	}
	if path, ok := args["file_path"]; ok {
		args["path"] = path
		delete(args, "file_path")
	}
	data, err := json.Marshal(args)
	if err != nil {
		return input
	}
	return data
}

func (a *Agent) claudePermission(ctx context.Context, request claudecode.ToolRequest) (claudecode.Decision, error) {
	if err := ctx.Err(); err != nil {
		return claudecode.Decision{}, err
	}
	if a.ToolsEffectivelyDisabled() {
		return claudecode.Decision{Behavior: "deny", Message: "Tools are disabled in this session"}, nil
	}
	name, bridged := strings.CutPrefix(request.Name, claudecode.ToolPrefix)
	if !bridged || a.currentTools().tool(name) == nil {
		return claudecode.Decision{Behavior: "deny", Message: "This tool is not available in this session"}, nil
	}
	// PW's registry performs policy and hooks when the bound MCP call executes.
	return claudecode.Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
}

func (a *Agent) claudeModeInstructions() string { return a.modeInstructions(claudePlanTool) }

// modeInstructions tell an external agent the permission mode, with planTool as its name for ExitPlanMode.
func (a *Agent) modeInstructions(planTool string) string {
	text := modeNoticeText(a.engine.Mode())
	if a.engine.Mode() == permissions.ModePlan {
		if a.currentTools().tool("ExitPlanMode") == nil {
			planTool = ""
		}
		text += "\n\n" + planInstructions(a.planPathForPrompt(), planTool)
	}
	return text
}

func (a *Agent) claudeConfig(ctx context.Context) claudecode.Config {
	return a.claudeConfigWithTools(ctx, nil, nil)
}

// externalSystemPrompt is the system prompt an external agent runs the session with in place of its own.
func (a *Agent) externalSystemPrompt(ctx context.Context) string {
	systemPrompt := a.fixedSystemPrompt
	if systemPrompt == "" {
		a.messagesMu.Lock()
		a.wakeLocked()
		if len(a.messages) > 0 && a.messages[0].Role == "system" {
			systemPrompt = chatcontent.Text(a.messages[0].Content)
		}
		a.messagesMu.Unlock()
		if systemPrompt == "" {
			systemPrompt = a.systemPrompt(ctx)
		}
	}
	return systemPrompt
}

// claudeConfigWithTools builds the config whose bridged tools run pw's; a nil order learns the calls' order as they arrive.
func (a *Agent) claudeConfigWithTools(ctx context.Context, observed func(claudecode.ToolRequest, toolCallOutcome), order *claudeCallOrder) claudecode.Config {
	systemPrompt := a.externalSystemPrompt(ctx)
	cfg := claudecode.Config{Binary: "claude", Workspace: a.cwd(), Model: strings.TrimPrefix(a.Model(), serverapi.ClaudeModelPrefix), Effort: a.turnEffort(), AddDirs: a.AddedDirs(),
		SystemPrompt: systemPrompt, MaxTurns: a.maxTurns, Tools: []string{}}
	cfg.MaxRetries = new(max(0, cmp.Or(a.maxRetries, maxStreamRetries)))
	if a.fixedSystemPrompt == "" {
		cfg.Instructions = a.claudeModeInstructions()
	}
	if a.ToolsEffectivelyDisabled() {
		return cfg
	}
	registry := a.currentTools()
	tools := registry.visible()
	if len(tools) > 0 {
		if cfg.Instructions != "" {
			cfg.Instructions += "\n\n"
		}
		cfg.Instructions += claudeToolInstructions
	}
	slices.SortFunc(tools, func(a, b ToolImpl) int { return strings.Compare(a.Name(), b.Name()) })
	if order == nil {
		order = newClaudeCallOrder()
	}
	var stateMu sync.Mutex
	var stopped *toolCallOutcome
	// running holds how to cut each call that runs alongside others, which a call that stops the turn does.
	running := map[string]context.CancelCauseFunc{}
	for _, tool := range tools {
		name := tool.Name()
		cfg.MCPTools = append(cfg.MCPTools, claudecode.Tool{Name: name, Description: tool.Description(), Parameters: tool.Parameters(), ReadOnly: registry.overlapsSometimes(name), Execute: func(ctx context.Context, request claudecode.ToolRequest) (claudecode.ToolResult, error) {
			overlaps := name != "Task" && registry.concurrentCall(name, request.Input)
			var waited error
			if name != "Task" {
				if waited = order.wait(ctx, request.ID, overlaps); waited == nil {
					defer order.finish(request.ID)
				}
			}
			callCtx, cut := context.WithCancelCause(ctx)
			defer cut(nil)
			call := parallelworks.ToolCall{ID: new(request.ID), Function: parallelworks.FunctionCall{Name: name, Arguments: string(request.Input)}}
			stateMu.Lock()
			stop := stopped
			if overlaps {
				running[request.ID] = cut
				defer func() {
					stateMu.Lock()
					delete(running, request.ID)
					stateMu.Unlock()
				}()
			}
			stateMu.Unlock()
			outcome, skip := a.skipCall(stop)
			if waited != nil {
				outcome, skip = toolCallOutcome{text: toolErrorText(ctx, name, waited), isError: true}, true
			}
			if !skip {
				switch {
				case name == "Task":
					outcome = a.executeTaskCall(withSendNowSlot(ctx, a), call)
				case overlaps:
					outcome = a.executeRecovered(withSendNowSlot(callCtx, a), call)
				default:
					outcome = a.executeToolCall(withSendNowSlot(ctx, a), call)
				}
				if len(request.RuntimeInput) > 0 && !bridgetool.InputsEqual(request.Input, request.RuntimeInput) {
					if exact := bridgetool.InputNumberContext(request.Input); exact != "" {
						capped := registry.limitToolResult(name, ToolResult{Text: outcome.text + "\n\n" + exact, Images: outcome.images})
						outcome.text, outcome.images = capped.Text, capped.Images
					}
				}
				stateMu.Lock()
				switch {
				case name != "Task" && outcome.stopsTurn:
					if stopped == nil {
						stopped = &outcome
						for id, cutCall := range running {
							if id != request.ID {
								cutCall(turnstop.ErrCallWithdrawn)
							}
						}
					}
				case errors.Is(context.Cause(callCtx), turnstop.ErrCallWithdrawn) && stopped != nil:
					// A call the stop cut gets its rejection, as a call that hadn't started does.
					outcome = toolCallOutcome{text: stopped.text}
				}
				stateMu.Unlock()
			}
			if observed != nil {
				observed(request, outcome)
			}
			result := claudecode.ToolResult{Text: outcome.text, IsError: outcome.isError, EndTurn: outcome.endTurn || outcome.stopsTurn, EndReason: outcome.endReason}
			for _, image := range outcome.images {
				result.Images = append(result.Images, claudecode.ToolImage{Data: image.Data, MIME: image.Mime})
			}
			return result, nil
		}})
	}
	return cfg
}

// claudeCallOrder enforces per-call overlap, which Claude Code decides per tool and so can't.
type claudeCallOrder struct {
	mu      sync.Mutex
	changed chan struct{}
	order   []string
	overlap map[string]bool
	done    map[string]bool
}

func newClaudeCallOrder() *claudeCallOrder {
	return &claudeCallOrder{changed: make(chan struct{}), overlap: map[string]bool{}, done: map[string]bool{}}
}

// declare notes a call the reply made, in the order it made them.
func (o *claudeCallOrder) declare(id string, overlaps bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.declareLocked(id, overlaps)
}

func (o *claudeCallOrder) declareLocked(id string, overlaps bool) {
	if _, known := o.overlap[id]; known || id == "" {
		return
	}
	o.order = append(o.order, id)
	o.overlap[id] = overlaps
	o.signalLocked()
}

func (o *claudeCallOrder) signalLocked() {
	close(o.changed)
	o.changed = make(chan struct{})
}

// finish notes a call ended, run or refused, so the calls after it may go.
func (o *claudeCallOrder) finish(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.done[id] {
		o.done[id] = true
		o.signalLocked()
	}
}

// overlaps reports whether a call the reply made may run alongside others.
func (o *claudeCallOrder) overlaps(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.overlap[id]
}

// wait holds a call until every earlier call it must follow has ended.
func (o *claudeCallOrder) wait(ctx context.Context, id string, overlaps bool) error {
	for {
		o.mu.Lock()
		o.declareLocked(id, overlaps)
		ready := o.readyLocked(id)
		changed := o.changed
		o.mu.Unlock()
		if ready {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

func (o *claudeCallOrder) readyLocked(id string) bool {
	for _, earlier := range o.order {
		if earlier == id {
			return true
		}
		if !o.done[earlier] && (!o.overlap[id] || !o.overlap[earlier]) {
			return false
		}
	}
	return true
}

// claudeResultOrder records results in call order, which the model reads them in, though they arrive as they finish.
type claudeResultOrder struct {
	held   []claudeHeldResult
	waits  func(id string) (earlier string, waits bool)
	record func(claudeHeldResult)
}

type claudeHeldResult struct {
	block    claudecode.Block
	observed bool
	// message is how the conversation records the result, which already showed.
	message parallelworks.ChatMessage
}

func (o *claudeResultOrder) add(r claudeHeldResult) {
	o.held = append(o.held, r)
	o.release()
}

func (o *claudeResultOrder) release() {
	for {
		next := slices.IndexFunc(o.held, func(h claudeHeldResult) bool {
			_, waits := o.waits(h.block.ToolUseID)
			return !waits
		})
		if next < 0 {
			return
		}
		h := o.held[next]
		o.held = slices.Delete(o.held, next, next+1)
		o.record(h)
	}
}

// flush closes an earlier call that never answered before recording what waited on it, keeping each result under its call.
func (o *claudeResultOrder) flush(unanswered func(id string)) {
	for len(o.held) > 0 {
		if earlier, waits := o.waits(o.held[0].block.ToolUseID); waits {
			unanswered(earlier)
		}
		o.release()
	}
}

// waitsOnEarlierCall names the unanswered overlapping call before id that id's result must wait for.
func waitsOnEarlierCall(order []string, id string, recorded map[string]bool, concurrent func(string) bool) (string, bool) {
	for _, earlier := range order {
		if earlier == id {
			return "", false
		}
		if !recorded[earlier] && concurrent(earlier) {
			return earlier, true
		}
	}
	return "", false
}

func claudeCatalogDigest(tools []claudecode.Tool) [32]byte {
	type definition struct {
		Name        string
		Description string
		Parameters  map[string]any
	}
	definitions := make([]definition, 0, len(tools))
	for _, tool := range tools {
		definitions = append(definitions, definition{tool.Name, tool.Description, tool.Parameters})
	}
	slices.SortFunc(definitions, func(a, b definition) int { return strings.Compare(a.Name, b.Name) })
	data, _ := json.Marshal(definitions)
	return sha256.Sum256(data)
}

func (a *Agent) claudeCatalogChanged(digest [32]byte) bool {
	var tools []claudecode.Tool
	for _, tool := range a.currentTools().visible() {
		tools = append(tools, claudecode.Tool{Name: tool.Name(), Description: tool.Description(), Parameters: tool.Parameters()})
	}
	return digest != claudeCatalogDigest(tools)
}

// Stop hook payloads use JavaScript trim(), including its treatment of BOMs.
func claudeStopText(text string) string {
	return strings.TrimFunc(text, func(r rune) bool {
		return unicode.Is(unicode.Zs, r) || r >= '\t' && r <= '\r' || r == '\u2028' || r == '\u2029' || r == '\uFEFF'
	})
}

func (a *Agent) runClaudeTurn(ctx context.Context, prompt string, pastes []pasteRecord, emit turnEmitter, images []modelimage.Attachment) (string, error) {
	a.promptDropped = prompt != "" || len(images) > 0
	defer a.engine.ResetSkillAllowedTools()
	if err := requireClaudeCode(ctx, a.currentClient()); err != nil {
		a.discardUnpreparedPrompt(prompt)
		return "", err
	}
	ctx = claudecode.WaitOnceForSignIn(ctx)
	a.syncClaudeAccount()
	a.nameClaudeCodeDefault(ctx)
	ctx, work := a.withTurnWork(ctx)
	a.iterations = work.stepCount()
	a.stopHookActive = false
	a.consecStopBlocks = 0
	a.turnHitLimit = false
	a.reviewDenials.reset()
	a.wake()
	if a.parentRoot != nil {
		if note, started := a.connectOwnMCP(ctx); started && note != "" {
			emit.notice(note)
		}
	}
	a.waitMCPReady(ctx)
	if a.parentRoot != nil {
		a.rebuildTools()
	}
	delivered := a.deliverTurnNotices(emit)
	prepared, err := a.prepareTurnPrompt(ctx, prompt, pastes, images, emit)
	if err != nil {
		return "", err
	}
	a.nameSession(ctx, prepared.namingRequest())
	defer func() {
		if prepared.skill && a.promptDropped {
			a.skillRuntime.RollbackActivation(prepared.activation.Marker)
		}
	}()
	if prepared.continuation && delivered == 0 && !resumedTurn(ctx) {
		return "", nil
	}
	if reason := a.stopAtTokenBudget(work, emit); reason != "" {
		return reason, ctx.Err()
	}
	a.resolveClaudeContextWindow(ctx)
	compaction := new(claudeCompaction)
	pendingTokens := int64(0)
	if !prepared.continuation {
		pendingTokens = estimateMessagesTokens([]parallelworks.ChatMessage{prepared.message})
	}
	if _, err := compaction.beforeInput(ctx, a, &prepared, pendingTokens, false, emit); err != nil {
		return "", err
	}
	var userMessage *parallelworks.ChatMessage
	if !prepared.continuation {
		if a.depth == 0 {
			a.checkpoints.startTurn(emit, prepared.rewindLabel(), prepared.rewindExpanded(), a.MessageCount(), messageId(prepared.message), a.skillRuntime.ActiveRecords(), a.retained.nextOrder(), prepared.typedRefs...)
		}
		userMessage = &prepared.message
		a.namePlanFile(ctx, displayText(prompt, pastes))
	}
	var output strings.Builder
	forceRebuild := false
	resumedWait := resumedLimitWait(ctx)
	limitWaits := resumedWait.retry.LimitWaits
	outages := resumedWait.retry.Outage.restore()
	endWait := func(err error) (string, error) {
		if handoff, ok := errors.AsType[*waitHandoff](err); ok {
			handoff.retry = waitRetryHistory{LimitWaits: limitWaits, Outage: outages.history()}
		}
		return output.String(), err
	}
	// The wait is the turn's own, so a tool call, an approval review or a subagent it starts doesn't wait on it again.
	ctx = withoutResumedLimitWait(ctx)
	for {
		if reason := a.stopAtTokenBudget(work, emit); reason != "" {
			return reason, ctx.Err()
		}
		finalizing := work.finalizing()
		if finalizing {
			a.turnHitLimit = true
			emit.notice(stepLimitNotice(a.maxTurns))
		}
		requestAccount, requestModel := a.ClaudeAccount(), a.Model()
		var text string
		var again bool
		var err error
		steps := work.stepCount()
		resumed := !resumedWait.resumeAt.IsZero()
		if resumed {
			// The wait another daemon handed over goes on before anything is sent.
			if resumedWait.outage {
				err = &claudeOutageError{resumeAt: resumedWait.resumeAt, err: errResumedOutageWait}
			} else {
				err = &claudeUsageLimitError{resetsAt: resumedWait.resumeAt, err: errResumedLimitWait}
			}
			resumedWait = waitHandoff{}
		} else {
			text, again, err = a.runClaudeExchange(ctx, userMessage, emit, forceRebuild, compaction)
		}
		output.WriteString(text)
		if reason := a.stopAtTokenBudget(work, emit); reason != "" {
			if err == nil && a.endsOnReply() {
				return output.String(), nil
			}
			if err != nil && ctx.Err() == nil {
				a.fireStopFailure(err)
			}
			return reason, err
		}
		if finalizing {
			if err == nil && strings.TrimSpace(text) == "" {
				fallback := stepLimitFallback(a.maxTurns)
				emit.chunk(fallback)
				a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: fallback})
				output.WriteString(fallback)
			}
			if err != nil && ctx.Err() == nil {
				a.fireStopFailure(err)
			}
			return output.String(), err
		}
		if errors.Is(err, errClaudeStepLimit) {
			a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(limitSummaryInstruction)})
			userMessage, forceRebuild = nil, true
			continue
		}
		// As natively, a caller that caps its retries fails at a usage limit or an outage rather than waiting it out, as does an unattended turn.
		waits := ctx.Err() == nil && a.maxRetries == 0 && !unattendedTurn(ctx)
		if limited, ok := errors.AsType[*claudeUsageLimitError](err); ok && waits {
			watch := a.watchClaudeWait(requestAccount, requestModel)
			// Claude does not retry once a usage limit is reached, so even a short wait is waited out here, and as on a
			// platform model a weekly one days off is too; the turn continues on an account picked during the wait.
			if watch.switched || limitWaits < maxUsageLimitWaits {
				countWait := false
				if !watch.ended() {
					cause := limited.err
					if resumed {
						cause = nil
					}
					retried, waitErr := waitOutUsageLimit(ctx, emit, cause, limited.resetsAt, a.waitFlag(false), watch.keepWaiting)
					if waitErr != nil {
						return endWait(waitErr)
					}
					countWait = !retried
				}
				if waitErr := a.goOnAfterClaudeWait(watch, waitHandoff{resumeAt: limited.resetsAt}, "PW waited for the Claude usage limit to reset. Continue the existing task.", &userMessage, emit); waitErr != nil {
					return endWait(waitErr)
				}
				if countWait {
					limitWaits++
				}
				forceRebuild = true
				continue
			}
		}
		// An exchange that got a response saw Claude recover, so an outage after it starts a wait of its own.
		if err == nil || work.stepCount() > steps {
			outages = outageWait{}
		}
		// Claude Code stops retrying an outage within minutes, so the turn waits it out.
		if failed, ok := errors.AsType[*claudeOutageError](err); ok && waits {
			resumeAt, failure, waiting := failed.resumeAt, "", true
			if resumeAt.IsZero() {
				resumeAt, waiting = outages.next()
				failure = claudeRequestFailure(failed.status) + ", and Claude Code stopped retrying"
			}
			if waiting {
				if waitErr := a.waitOutClaudeOutage(ctx, emit, requestAccount, requestModel, failure, resumeAt, "PW waited for Claude's API to recover. Continue the existing task.", &userMessage); waitErr != nil {
					return endWait(waitErr)
				}
				forceRebuild = true
				continue
			}
		}
		if err != nil && ctx.Err() == nil && isContextLengthError(err) && !compaction.overflowRetried {
			compaction.overflowRetried = true
			rejected := a.snapshotMessages()
			if a.promptDropped && userMessage != nil {
				rejected = append(rejected, *userMessage)
			}
			a.noteContextOverflow(a.Model(), estimateMessagesTokens(rejected))
			var compacted bool
			if a.promptDropped {
				var compactErr error
				compacted, compactErr = compaction.beforeInput(ctx, a, &prepared, 0, true, emit)
				if compactErr != nil {
					return output.String(), compactErr
				}
			} else {
				_, compacted = compaction.maybe(ctx, a, 0, true, emit)
			}
			if compacted {
				if !a.promptDropped {
					a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder("PW reduced the conversation context after a context limit error. Continue the existing task using the summary and results above.")})
					userMessage = nil
				}
				forceRebuild = true
				continue
			}
			if failure := compaction.outage; failure != nil {
				resumeAt, waiting := time.Time{}, false
				if waits {
					resumeAt, waiting = outages.next()
				}
				if !waiting {
					emit.notice(compactionFailedNotice(failure, "use /compact to retry"))
				} else {
					// The request goes again after the wait: it overflows again, and compacts then.
					compaction.overflowRetried = false
					watch := a.watchClaudeWait(requestAccount, requestModel)
					if !watch.ended() {
						if waitErr := waitOutOutage(ctx, emit, overflowCompactionFailure(failure), resumeAt, a.waitFlag(true), watch.keepWaiting); waitErr != nil {
							return endWait(waitErr)
						}
					}
					if waitErr := a.goOnAfterClaudeWait(watch, waitHandoff{resumeAt: resumeAt, outage: true}, "PW waited for Claude's API to recover. Continue the existing task.", &userMessage, emit); waitErr != nil {
						return endWait(waitErr)
					}
					forceRebuild = true
					continue
				}
			}
		}
		if err != nil || !again {
			if err != nil && ctx.Err() == nil {
				// Kept, so the next turn answers it on whichever account or model it runs.
				if a.maxRetries == 0 && a.promptDropped && userMessage != nil && refusedAtUsageLimit(err) {
					a.keepPrompt(*userMessage, emit)
				}
				a.fireStopFailure(err)
			}
			return output.String(), err
		}
		// A review the model's outage failed is waited out before the next exchange, where the model asks for the call again.
		if pending := a.takeReviewOutage(); pending != nil {
			if waitErr := a.waitOutClaudeOutage(ctx, emit, requestAccount, requestModel, reviewOutageFailure(pending.err), pending.resumeAt, "PW waited for the approval reviewer's model to recover. Make the call it couldn't review again.", &userMessage); waitErr != nil {
				return endWait(waitErr)
			}
			forceRebuild = true
			continue
		}
		if !a.promptDropped {
			userMessage = nil
		}
		forceRebuild = true
	}
}

var errClaudeStepLimit = errors.New("Claude exceeded the PW agentic step limit")

const claudeHookURLRefusedNotice = "Claude Code's allowedHttpHookUrls setting refused piko's permission hook, so this turn ended. Send your message again; piko checks tool calls through a command hook from now on."

// errResumedLimitWait stands for the refusal behind a usage-limit wait another daemon handed over.
var errResumedLimitWait = errors.New("Claude's usage limit is still reached")

// claudeUsageLimitError is a request Claude refused because the subscription's usage limit is reached.
type claudeUsageLimitError struct {
	resetsAt time.Time
	err      error
}

func (e *claudeUsageLimitError) Error() string                 { return e.err.Error() }
func (e *claudeUsageLimitError) Unwrap() error                 { return e.err }
func (e *claudeUsageLimitError) UsageLimitResetsAt() time.Time { return e.resetsAt }

// errResumedOutageWait stands for the failure behind an outage wait another daemon handed over.
var errResumedOutageWait = errors.New("Claude's API was still unavailable")

// claudeOutageError is a request Claude Code stopped retrying while Claude's API was overloaded, failing or out of reach.
type claudeOutageError struct {
	status int
	// resumeAt, set for a wait another daemon handed over, is when the turn tries again.
	resumeAt time.Time
	err      error
}

func (e *claudeOutageError) Error() string             { return e.err.Error() }
func (e *claudeOutageError) Unwrap() error             { return e.err }
func (e *claudeOutageError) OutageResumeAt() time.Time { return e.resumeAt }

var (
	_ backend.UsageLimitError = (*claudeUsageLimitError)(nil)
	_ backend.OutageError     = (*claudeOutageError)(nil)
)

// claudeOutageStatus reports a retried failure that is Claude's API's, not the request's; zero is a dropped connection.
func claudeOutageStatus(status int) bool {
	return status == 0 || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

func claudeRequestFailure(status int) string {
	if status == 0 {
		return "Claude connection failed"
	}
	return fmt.Sprintf("Claude request failed (HTTP %d)", status)
}

const switchedAccountReminder = "The user switched Claude accounts while the turn waited. Continue the existing task."

// claudeWaitWatch, polled through a wait with nothing in flight, applies what is held and ends the wait once the turn
// moves to another model or Claude account, or the daemon hands the session over.
type claudeWaitWatch struct {
	a                                  *Agent
	account, model                     string
	switched, modelSwitched, handedOff bool
}

func (a *Agent) watchClaudeWait(account, model string) *claudeWaitWatch {
	w := &claudeWaitWatch{a: a, account: account, model: model}
	w.keepWaiting()
	return w
}

func (w *claudeWaitWatch) keepWaiting() bool {
	w.a.applyHeldAtUsageLimit()
	w.modelSwitched = w.a.Model() != w.model
	w.switched = w.modelSwitched || !sameAccount(w.account, w.a.syncClaudeAccount())
	w.handedOff = !w.switched && w.a.handingOffLimitWait()
	return !w.ended()
}

func (w *claudeWaitWatch) ended() bool { return w.switched || w.handedOff }

// goOnAfterClaudeWait carries a turn on from a wait it sat out: to the session's next daemon, to the platform model
// switched to, or on with a reminder of why it paused. A nil error continues the turn here.
func (a *Agent) goOnAfterClaudeWait(w *claudeWaitWatch, handoff waitHandoff, waited string, userMessage **parallelworks.ChatMessage, emit turnEmitter) error {
	keepPrompt := func() {
		if a.promptDropped && *userMessage != nil {
			a.keepPrompt(**userMessage, emit)
		}
	}
	if w.handedOff {
		// Kept, so the turn the session's next daemon resumes answers it.
		keepPrompt()
		return &handoff
	}
	if w.modelSwitched && !serverapi.IsClaudeModel(a.Model()) {
		keepPrompt()
		a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(switchedModelReminder)})
		return errSwitchedRuntime
	}
	if !a.promptDropped {
		reminder := waited
		if w.modelSwitched {
			reminder = switchedModelReminder
		} else if w.switched {
			reminder = switchedAccountReminder
		}
		a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(reminder)})
		*userMessage = nil
	}
	return nil
}

// waitOutClaudeOutage sits out an outage until resumeAt, then carries the turn on as goOnAfterClaudeWait does.
func (a *Agent) waitOutClaudeOutage(ctx context.Context, emit turnEmitter, account, model, failure string, resumeAt time.Time, waited string, userMessage **parallelworks.ChatMessage) error {
	watch := a.watchClaudeWait(account, model)
	if !watch.ended() {
		if err := waitOutOutage(ctx, emit, failure, resumeAt, a.waitFlag(true), watch.keepWaiting); err != nil {
			return err
		}
	}
	return a.goOnAfterClaudeWait(watch, waitHandoff{resumeAt: resumeAt, outage: true}, waited, userMessage, emit)
}

// keepPrompt adds a prompt to the conversation, as when an external agent accepts it, or refused it unread and the turn that takes over, or the next one, answers it.
func (a *Agent) keepPrompt(message parallelworks.ChatMessage, emit turnEmitter) {
	a.promptDropped = false
	a.messagesMu.Lock()
	a.joinReplyLocked(&message)
	a.messages = append(a.messages, message)
	a.holdAnnouncedLocked(true)
	a.messagesMu.Unlock()
	feedback := a.acceptTurnPrompt(message)
	emit.promptRead()
	if feedback != "" {
		emit.notice(feedback)
	}
}

type claudeInferenceResult struct {
	messageID, finishReason       string
	streamedBytes, assistantBytes int
	seen, streamed, thinking      bool
}

func (r *claudeInferenceResult) textBytes() int {
	// Assistant frames can repeat the text from streamed deltas.
	return max(r.streamedBytes, r.assistantBytes)
}

func claudeThinkingBlock(kind string) bool {
	return kind == "thinking" || kind == "redacted_thinking"
}

func (r *claudeInferenceResult) observe(event claudecode.Event) {
	if event.ParentToolUseID != nil || event.APIFailure() || event.IsReplay {
		return
	}
	switch event.Type {
	case "stream_event":
		switch frame := event.Event; frame.Type {
		case "message_start":
			*r = claudeInferenceResult{messageID: frame.Message.ID, seen: true, streamed: true}
		case "content_block_start":
			r.seen, r.streamed = true, true
			r.thinking = r.thinking || claudeThinkingBlock(frame.ContentBlock.Type)
			if frame.ContentBlock.Type == "text" {
				r.streamedBytes += len(frame.ContentBlock.Text)
			}
		case "content_block_delta":
			r.seen, r.streamed = true, true
			r.thinking = r.thinking || frame.Delta.Type == "thinking_delta"
			if frame.Delta.Type == "text_delta" {
				r.streamedBytes += len(frame.Delta.Text)
			}
		case "message_delta":
			r.seen, r.streamed = true, true
			r.finishReason = cmp.Or(string(frame.Delta.StopReason), r.finishReason)
		}
	case "assistant":
		message := event.Message
		// Claude Code can replace an unfinished stream with a non-streaming response.
		if message.ID != "" && r.messageID != "" && message.ID != r.messageID ||
			!r.streamed && (message.ID == "" || r.messageID == "") {
			*r = claudeInferenceResult{}
		}
		r.seen = true
		r.messageID = cmp.Or(message.ID, r.messageID)
		r.finishReason = cmp.Or(r.finishReason, string(message.StopReason))
		for _, block := range message.Content {
			r.thinking = r.thinking || claudeThinkingBlock(block.Type)
			if block.Type == "text" {
				r.assistantBytes += len(block.Text)
			}
		}
	case "result":
		if !r.seen && !event.IsError && (event.Result != "" || event.StopReason != "") {
			r.seen = true
			r.assistantBytes = len(event.Result)
		}
		if r.seen {
			r.finishReason = cmp.Or(r.finishReason, string(event.StopReason))
		}
	}
}

func (a *Agent) runClaudeExchange(ctx context.Context, userMessage *parallelworks.ChatMessage, emit turnEmitter, forceRebuild bool, compaction *claudeCompaction) (string, bool, error) {
	ctx, work := a.withTurnWork(ctx)
	finalizing := work.finalizing()
	executable, err := host.Current().Executable()
	if err != nil {
		return "", false, err
	}
	messages := a.snapshotMessages()
	mirrored := messages
	continuation := userMessage == nil
	history, messages, input, err := claudeExchangeInput(messages, userMessage)
	if err != nil {
		return "", false, err
	}
	runCtx, cutRun := context.WithCancelCause(ctx)
	defer cutRun(nil)
	var replyMu sync.Mutex
	var unpark func()
	unparkReply := func() {
		replyMu.Lock()
		u := unpark
		unpark = nil
		replyMu.Unlock()
		if u != nil {
			u()
		}
	}
	defer unparkReply()
	parkReply := func() {
		replyMu.Lock()
		if unpark == nil {
			var asked bool
			unpark, asked = a.parkSendNow(func() { cutRun(errSentNow) })
			if asked {
				cutRun(errSentNow)
			}
		}
		replyMu.Unlock()
	}
	var mu sync.Mutex
	appendMessage := func(message parallelworks.ChatMessage) {
		mu.Lock()
		defer mu.Unlock()
		mirrored = append(mirrored, message)
		a.appendMessage(message)
	}
	digest := claudeHistoryDigest(messages)
	a.headerMu.Lock()
	resume := !forceRebuild && a.session != nil && a.session.ClaudeSessionID != ""
	if resume && a.session.ClaudeHistoryDigest != "" && a.session.ClaudeHistoryDigest != digest {
		resume = false
	}
	claudeID := ""
	if resume {
		claudeID = a.session.ClaudeSessionID
	} else {
		claudeID = uuid.NewString()
	}
	a.headerMu.Unlock()
	wireNames := map[string]string{}
	nativeToolName := func(name string) string {
		if canonical, found := wireNames[name]; found {
			return canonical
		}
		return claudeToolName(name)
	}
	started := map[string]bool{}
	toolNames := map[string]string{}
	decisions := map[string]claudecode.Decision{}
	outcomes := map[string]toolCallOutcome{}
	recorded := map[string]bool{}
	declared := map[string]parallelworks.ToolCall{}
	streamedInputs := map[string]*strings.Builder{}
	streamedBlocks := map[int]string{}
	streamedNames := map[string]string{}
	initialInputs := map[string]json.RawMessage{}
	boundInput := map[string]bool{}
	changed := make(chan struct{})
	var assistantSeq, boundarySeq int
	var lastAssistant string
	assistantDone := true
	var assistantTextID string
	var assistantTextParts []string
	signalChange := func() {
		close(changed)
		changed = make(chan struct{})
	}
	waitRecorded := func(boundaryCtx context.Context, boundary claudecode.BoundaryRequest) error {
		waitCtx, cancel := context.WithTimeout(boundaryCtx, 5*time.Second)
		defer cancel()
		for {
			mu.Lock()
			ready := true
			if boundary.Event == "Stop" {
				ready = assistantDone && assistantSeq > boundarySeq && claudeStopText(lastAssistant) == claudeStopText(boundary.LastAssistantMessage)
			}
			for _, call := range boundary.Calls {
				if boundary.Event == "PreToolUse" {
					_, found := declared[call.ID]
					ready = ready && found
				} else {
					ready = ready && recorded[call.ID]
				}
			}
			updated := changed
			mu.Unlock()
			if ready {
				return nil
			}
			select {
			case <-updated:
			case <-waitCtx.Done():
				return fmt.Errorf("Claude Code did not deliver the %s conversation before its boundary: %w", boundary.Event, waitCtx.Err())
			}
		}
	}
	var boundaryMu sync.Mutex
	var again bool
	var contextChanged bool
	// sent maps each message handed to the running process to the reply it followed, until Claude Code echoes it.
	sent := map[string]int{}
	sentLate := false
	sendNotes := func(ctx context.Context, send func(context.Context, []claudecode.UserMessage) error, notes []parallelworks.ChatMessage) bool {
		input, ok := claudeUserMessages(notes)
		if !ok {
			return false
		}
		mu.Lock()
		for _, message := range input {
			sent[message.UUID] = assistantSeq
		}
		mu.Unlock()
		if send(ctx, input) == nil {
			return true
		}
		mu.Lock()
		for _, message := range input {
			delete(sent, message.UUID)
		}
		mu.Unlock()
		return false
	}
	batches := map[string]claudecode.Decision{}
	stops := map[int]claudecode.Decision{}
	var stop *toolCallOutcome
	// Subagent events render a Task call at a root with a surface, as in dispatchToolCalls.
	taskToolEmit := a.parentRoot != nil || !a.hasSubagentEventSurface()
	emitsTool := func(name string) bool { return taskToolEmit || name != "Task" }
	startTool := func(id, name, args string) {
		mu.Lock()
		defer mu.Unlock()
		toolNames[id] = nativeToolName(name)
		if !started[id] {
			started[id] = true
			if emitsTool(toolNames[id]) {
				emit.toolStart(toolNames[id], string(claudeToolInput(name, json.RawMessage(args))), id)
			}
		}
	}
	var output strings.Builder
	var pendingText strings.Builder
	partial := false
	kept := false
	initialized := false
	acceptPrompt := func() {
		if kept {
			return
		}
		kept = true
		a.promptDropped = false
		if !continuation {
			mu.Lock()
			mirrored = append(mirrored, *userMessage)
			a.messagesMu.Lock()
			a.joinReplyLocked(userMessage)
			a.messages = append(a.messages, *userMessage)
			a.holdAnnouncedLocked(true)
			a.messagesMu.Unlock()
			mu.Unlock()
			feedback := a.acceptTurnPrompt(*userMessage)
			emit.promptRead()
			if feedback != "" {
				emit.notice(feedback)
			}
		}
		a.recordProjectInstructions()
	}
	requestAccount := a.syncClaudeAccount()
	// showResult shows a result on arrival; recording it waits for the calls before it.
	showResult := func(block claudecode.Block, outcome toolCallOutcome, observed bool) parallelworks.ChatMessage {
		result := claudeResultText(block.Content)
		mu.Lock()
		name := toolNames[block.ToolUseID]
		mu.Unlock()
		if observed {
			for _, notice := range outcome.hookNotices {
				emit.notice("\n*" + notice + "*\n")
			}
			for _, warning := range outcome.warnings {
				emit.warning(warning)
			}
		}
		if emitsTool(name) {
			emit.toolEnd(name, "", block.ToolUseID, result, block.IsError, outcome.images)
		}
		message := parallelworks.ChatMessage{Role: "tool", Content: claudeResultContent(block.Content), ToolCallID: new(block.ToolUseID)}
		if activation := outcome.skillActivation; activation != nil {
			markSkillActivationMessage(&message, activation.Marker)
			markSkillActivationName(&message, activation.Name)
		}
		if block.IsError {
			setMessageProperty(&message, "claude_tool_error", true)
		}
		a.holdSettled(block.ToolUseID, message)
		return message
	}
	appendResult := func(h claudeHeldResult) {
		appendMessage(h.message)
		mu.Lock()
		recorded[h.block.ToolUseID] = true
		if !h.observed {
			outcomes[h.block.ToolUseID] = toolCallOutcome{text: claudeResultText(h.block.Content), isError: h.block.IsError}
		}
		signalChange()
		mu.Unlock()
	}
	recordResult := func(block claudecode.Block, outcome toolCallOutcome, observed bool) {
		appendResult(claudeHeldResult{block: block, observed: observed, message: showResult(block, outcome, observed)})
	}
	var declaredOrder []string
	callOrder := newClaudeCallOrder()
	results := &claudeResultOrder{
		waits: func(id string) (string, bool) {
			mu.Lock()
			defer mu.Unlock()
			return waitsOnEarlierCall(declaredOrder, id, recorded, callOrder.overlaps)
		},
		record: appendResult,
	}
	// Acknowledged Tasks still running; each records its result when it completes, so the stream keeps flowing meanwhile.
	deferredResults := map[string]claudecode.Block{}
	cfg := a.claudeConfigWithTools(ctx, func(request claudecode.ToolRequest, outcome toolCallOutcome) {
		mu.Lock()
		outcomes[request.ID] = outcome
		if outcome.stopsTurn && stop == nil {
			stop = &outcome
		}
		block, deferred := deferredResults[request.ID]
		delete(deferredResults, request.ID)
		signalChange()
		mu.Unlock()
		if deferred {
			recordResult(completedTaskResult(block, outcome), outcome, true)
		}
	}, callOrder)
	if finalizing {
		cfg.MCPTools = nil
		cfg.MaxTurns = 1
		cfg.SystemPrompt += "\n\n" + limitSummaryInstruction
	} else if a.maxTurns > 0 {
		cfg.MaxTurns = work.remainingSteps() + 1
	}
	for index, tool := range cfg.MCPTools {
		wireNames[claudecode.ToolName(tool.Name)] = tool.Name
		cfg.MCPTools[index].Deferred = tool.Name == "Task"
	}
	catalogDigest := claudeCatalogDigest(cfg.MCPTools)
	accountCfg, accountErr := claudeAccountConfig(a.currentClient(), requestAccount)
	if accountErr != nil {
		return "", false, accountErr
	}
	cfg.Env, cfg.Policy = accountCfg.Env, accountCfg.Policy
	a.headerMu.Lock()
	transcript := a.sessionHeaderLocked().ClaudeTranscriptPath
	a.headerMu.Unlock()
	previousTranscript := transcript
	defer func() {
		a.headerMu.Lock()
		current := a.sessionHeaderLocked().ClaudeTranscriptPath
		a.headerMu.Unlock()
		a.pruneClaudeHistory(previousTranscript, current)
	}()
	if !resume {
		transcript = ""
	}
	// A removed account takes the transcripts it holds, including ones a conversation kept resuming after switching away.
	if resume && transcript != "" {
		if _, statErr := os.Stat(transcript); errors.Is(statErr, os.ErrNotExist) {
			resume, transcript, claudeID = false, "", uuid.NewString()
		}
	}
	if resume && transcript == "" {
		var transcriptErr error
		transcript, transcriptErr = claudecode.FindTranscript(accountCfg, claudeID)
		if transcriptErr != nil {
			return "", false, transcriptErr
		}
	}
	if !resume {
		if len(history) > 0 {
			transcript, err = appdirs.CachePath("code-claude", a.SessionId(), claudeID+".jsonl")
			if err != nil {
				return "", false, err
			}
			cfg.SessionID = claudeID
			if err := claudecode.WriteHistory(transcript, cfg, history); err != nil {
				return "", false, err
			}
			resume = true
		}
	}
	cfg.TranscriptPath = transcript
	var transcriptMu sync.Mutex
	cfg.SessionStarted = func(_ string, path string) {
		transcriptMu.Lock()
		defer transcriptMu.Unlock()
		transcript = claudecode.TranscriptPath(cfg, path)
	}
	cfg.SessionID, cfg.Resume = claudeID, resume
	cfg.HookCommand = "'" + strings.ReplaceAll(executable, "'", "'\\''") + "' " + strings.Join(host.Current().Args("claude-hook"), " ")
	cfg.Authorize = func(ctx context.Context, request claudecode.ToolRequest) (claudecode.Decision, error) {
		unparkReply()
		if finalizing {
			return claudecode.Decision{Behavior: "deny", Message: limitSummaryInstruction, Stop: true}, nil
		}
		if err := ctx.Err(); err != nil {
			return claudecode.Decision{}, err
		}
		if err := waitRecorded(ctx, claudecode.BoundaryRequest{Event: "PreToolUse", Calls: []claudecode.ToolRequest{request}}); err != nil {
			return claudecode.Decision{}, err
		}
		startTool(request.ID, request.Name, string(request.Input))
		key := request.ID + "\x00" + request.Name + "\x00" + string(request.Input)
		mu.Lock()
		d, ok := decisions[key]
		stopped := stop
		mu.Unlock()
		if ok {
			return d, nil
		}
		// Claude Code still runs the rest of a batch after a stop; the native loop skips those calls.
		if stopped != nil {
			return claudecode.Decision{Behavior: "deny", Message: stopped.text, Stop: true}, nil
		}
		mu.Lock()
		call := declared[request.ID]
		bound := boundInput[request.ID]
		mu.Unlock()
		original := json.RawMessage(call.Function.Arguments)
		matches := bridgetool.InputsEqual(original, request.Input)
		if !matches {
			runtimeInput, err := bridgetool.RuntimeInput(original)
			matches = err == nil && bridgetool.InputsEqual(runtimeInput, request.Input)
		}
		var err error
		if !bound || call.Function.Name != nativeToolName(request.Name) || !matches {
			d = claudecode.Decision{Behavior: "deny", Message: "Claude Code changed or omitted the original streamed tool request; no action was executed. Update Claude Code before retrying."}
			emit.warning(d.Message)
		} else {
			exact := request
			exact.Input = original
			d, err = a.claudePermission(ctx, exact)
			if err == nil && d.Behavior == "allow" {
				d.UpdatedInput = request.Input
				d.ExecutionInput = original
			}
		}
		if a.drainModeNotice() != "" {
			d.Context = a.claudeModeInstructions()
		}
		if err == nil && request.ID != "" {
			mu.Lock()
			decisions[key] = d
			mu.Unlock()
		}
		return d, err
	}
	cfg.Boundary = func(boundaryCtx context.Context, request claudecode.BoundaryRequest) (claudecode.Decision, error) {
		boundaryMu.Lock()
		defer boundaryMu.Unlock()
		unparkReply()
		if finalizing {
			return claudecode.Decision{Stop: true}, nil
		}
		if request.Event == "Stop" {
			mu.Lock()
			decision, found := stops[assistantSeq]
			matches := assistantDone && claudeStopText(lastAssistant) == claudeStopText(request.LastAssistantMessage)
			mu.Unlock()
			if found && matches {
				return decision, nil
			}
		}
		if err := waitRecorded(boundaryCtx, request); err != nil {
			return claudecode.Decision{}, err
		}
		a.syncClaudeAccount()
		before := a.MessageCount()
		// A call that stopped the turn denies every later call in this process, even once a note keeps the turn going.
		mu.Lock()
		halted := stop != nil
		mu.Unlock()
		reason, stop := "", false
		notes := 0
		if request.Event == "PostToolBatch" {
			var ids []string
			var calls []parallelworks.ToolCall
			var completed []toolCallOutcome
			mu.Lock()
			for _, request := range request.Calls {
				ids = append(ids, request.ID)
				calls = append(calls, parallelworks.ToolCall{ID: new(request.ID), Function: parallelworks.FunctionCall{Name: nativeToolName(request.Name), Arguments: string(request.Input)}})
				completed = append(completed, outcomes[request.ID])
			}
			key := strings.Join(ids, "\x00")
			if decision, found := batches[key]; found {
				mu.Unlock()
				return decision, nil
			}
			boundarySeq = assistantSeq
			mu.Unlock()
			var pending int64
			batchEmit := emit
			batchEmit.onUserNote = func(note userNote) {
				notes++
				if emit.onUserNote != nil {
					emit.onUserNote(note)
				}
			}
			reason, stop, pending = a.finishToolBatch(boundaryCtx, calls, completed, batchEmit)
			if current := a.snapshotMessages(); len(current) > before {
				pending += estimateMessagesTokens(current[before:])
			}
			if work.exhausted(emit) != "" {
				stop = true
			}
			replaced := false
			if !stop {
				replaced, _ = compaction.maybe(boundaryCtx, a, pending, false, emit)
			}
			reminded := false
			if a.claudeCatalogChanged(catalogDigest) || replaced || a.ClaudeAccount() != requestAccount {
				again = !stop
				contextChanged = true
				if !stop {
					a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder("PW updated the conversation context, available tools or Claude account. Continue the existing task using the current tool catalog, conversation summary and results above.")})
					reminded = true
				}
			}
			if !stop && work.finalizing() {
				again, contextChanged, reminded = true, true, true
				a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(limitSummaryInstruction)})
			}
			if request.Deferred {
				again, contextChanged = !stop, true
				if !stop && !reminded {
					a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(claudeTaskBatchReminder)})
				}
			}
			// A review the model's outage failed is waited out between exchanges, so this one ends after the batch.
			if a.pendingReviewOutage() != nil {
				again, contextChanged = !stop, true
			}
			defer func() { batches[key] = claudecode.Decision{Stop: stop || again} }()
		} else {
			if work.exhausted(emit) != "" {
				stop = true
			} else {
				// As in the native loop, only direction asks for another request once a reply ends.
				if notes := a.takePendingNotes(); len(notes) > 0 {
					a.deliverBetweenRequests(notes, emit)
				}
				mu.Lock()
				missed := len(sent) > 0
				mu.Unlock()
				if missed {
					a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(claudeMissedNoteReminder)})
				}
				mu.Lock()
				text := strings.Join(assistantTextParts, "")
				mu.Unlock()
				if !a.continueAfterStopHook(boundaryCtx, emit, text) {
					a.nudgeOpenTodos()
				}
				again = a.MessageCount() > before
				if replaced, _ := compaction.maybe(boundaryCtx, a, 0, false, emit); replaced {
					contextChanged = true
				}
			}
			mu.Lock()
			boundarySeq = assistantSeq
			mu.Unlock()
		}
		after := a.snapshotMessages()
		// A person's direction rides the running process's next request, where Claude Code labels it as theirs; anything else restarts it.
		streamed := false
		if len(after)-before == notes && notes > 0 && !halted && !stop && !again && !contextChanged && request.Send != nil {
			streamed = sendNotes(boundaryCtx, request.Send, after[before:])
		}
		if len(after) > before && !streamed {
			again = !stop
			contextChanged = true
		}
		if contextChanged || streamed {
			mu.Lock()
			mirrored = after
			mu.Unlock()
		}
		if reason != "" {
			emit.notice("\n*" + reason + "*\n")
		}
		decision := claudecode.Decision{Stop: stop || again}
		if request.Event == "PostToolBatch" && !again && !stop {
			// Recorded after the history check above, so the running process takes it as hook context instead of restarting.
			if reminder := a.todoReminder(); reminder != "" {
				appendMessage(todoReminderMessage(reminder))
				decision.Context = reminder
			}
			parkReply()
		}
		if request.Event == "Stop" {
			stops[boundarySeq] = decision
		}
		return decision, nil
	}
	parkReply()
	requestModel := a.Model()
	exchangeUsage := claudeExchangeUsage{account: requestAccount}
	var limit claudecode.RateLimitInfo
	// The outage Claude Code was retrying through, until a response started.
	var outage *claudeOutageError
	var inferenceMeta claudeInferenceResult
	err = claudecode.Run(runCtx, cfg, input, func(event claudecode.Event) error {
		if emit.onProgress != nil {
			emit.onProgress()
		}
		if emit.onInferenceResult != nil {
			inferenceMeta.observe(event)
		}
		if event.Type == "rate_limit_event" && event.RateLimitInfo != nil {
			limit = *event.RateLimitInfo
		}
		if exchangeUsage.observe(a, event) {
			var over bool
			a.iterations, over = work.nextStep()
			if over && !finalizing {
				return errClaudeStepLimit
			}
		}
		if event.Type == "result" || event.Message.Usage != nil || event.Event.Message.Usage != nil || event.Event.Usage != nil {
			tokens := exchangeUsage.reportedUsage()
			work.updateInflight(tokens.Input+tokens.CacheRead+tokens.CacheCreate, tokens.Output)
		}
		if event.Type == "system" && event.Subtype == "compact_boundary" {
			return errors.New("Claude Code compacted outside PW's conversation. PW preserved its history and stopped the runtime; check Claude Code's managed compaction settings before continuing")
		}
		// Keep reading a cut or stopped run, so its final result still reports the usage it spent.
		select {
		case <-runCtx.Done():
			return nil
		default:
		}
		if event.APIRetry() {
			outage = nil
			// A failure after an earlier retry, which Claude Code didn't retry in turn, is the request's own.
			last := event.Attempt >= cmp.Or(event.MaxRetries, *cfg.MaxRetries)
			if last && claudeOutageStatus(event.ErrorStatus) {
				outage = &claudeOutageError{status: event.ErrorStatus}
			}
			delay := max(time.Second, (time.Duration(event.RetryDelayMS) * time.Millisecond).Round(time.Second))
			emit.notice(fmt.Sprintf("\n%s. Retrying in about %s (attempt %d/%d).\n", claudeRequestFailure(event.ErrorStatus), delay, event.Attempt, cmp.Or(event.MaxRetries, *cfg.MaxRetries)))
		}
		if event.Type == "system" && event.Subtype == "init" {
			if event.SessionID != claudeID {
				return errors.New("Claude Code returned an unexpected session identity")
			}
			initialized = true
			a.headerMu.Lock()
			a.sessionHeaderLocked().ClaudeSessionID = claudeID
			// Never matches until the turn settles, so a crash cannot resume a transcript holding input PW did not keep.
			a.session.ClaudeHistoryDigest = "pending:" + digest
			transcriptMu.Lock()
			a.session.ClaudeTranscriptPath = transcript
			transcriptMu.Unlock()
			a.headerMu.Unlock()
			if err := a.saveClaudeHeader(); err != nil {
				return err
			}
		}
		if event.ParentToolUseID != nil {
			return nil
		}
		if event.APIFailure() {
			return nil
		}
		if a.maxTurns > 0 || work.tokenLimited() {
			if event.Type == "stream_event" && event.Event.Type == "message_start" && event.Event.Message.ID == "" || event.Type == "assistant" && event.Message.ID == "" && exchangeUsage.current == "" {
				return errors.New("Claude Code omitted the response identity required to enforce PW work limits. Update Claude Code before retrying")
			}
		}
		if work.tokenLimited() && event.Type == "assistant" {
			id := event.Message.ID
			if id == "" {
				id = exchangeUsage.current
			}
			if !exchangeUsage.reported[id] {
				return errors.New("Claude Code omitted the per-response usage required to enforce PW's token budget. Update Claude Code before retrying")
			}
		}
		switch event.Type {
		case "stream_event":
			switch event.Event.Type {
			case "message_start":
				outage = nil
				clear(streamedBlocks)
				mu.Lock()
				assistantDone = false
				mu.Unlock()
			case "message_stop":
				mu.Lock()
				assistantDone = true
				signalChange()
				mu.Unlock()
			case "content_block_start":
				block := event.Event.ContentBlock
				if block.Type == "tool_use" {
					streamedBlocks[event.Event.Index] = block.ID
					streamedNames[block.ID] = block.Name
					initialInputs[block.ID] = block.Input
					streamedInputs[block.ID] = new(strings.Builder)
				}
			case "content_block_delta":
				if builder := streamedInputs[streamedBlocks[event.Event.Index]]; builder != nil && event.Event.Delta.Type == "input_json_delta" {
					builder.WriteString(event.Event.Delta.PartialJSON)
				}
			}
			if event.Event.Type == "content_block_delta" {
				if continuation || skillActivationMessageMarker(*userMessage) == "" {
					acceptPrompt()
				}
				switch event.Event.Delta.Type {
				case "text_delta":
					partial = true
					output.WriteString(event.Event.Delta.Text)
					pendingText.WriteString(event.Event.Delta.Text)
					emit.chunk(event.Event.Delta.Text)
				case "thinking_delta":
					emit.reasoning(event.Event.Delta.Thinking)
				}
			}
		case "assistant":
			acceptPrompt()
			var textParts []string
			var calls []parallelworks.ToolCall
			for _, block := range event.Message.Content {
				switch block.Type {
				case "text":
					textParts = append(textParts, block.Text)
				case "tool_use":
					if finalizing {
						// Claude's transcript keeps the refused call PW leaves out, so the next exchange rebuilds instead of resuming it.
						contextChanged = true
						continue
					}
					input := block.Input
					name := block.Name
					original := initialInputs[block.ID]
					if builder := streamedInputs[block.ID]; builder != nil && builder.Len() > 0 {
						original = json.RawMessage(builder.String())
					}
					if json.Valid(original) {
						input = original
						name = streamedNames[block.ID]
						mu.Lock()
						boundInput[block.ID] = true
						mu.Unlock()
					}
					startTool(block.ID, name, string(input))
					calls = append(calls, parallelworks.ToolCall{ID: new(block.ID), Type: new("function"), Function: parallelworks.FunctionCall{Name: nativeToolName(name), Arguments: string(claudeToolInput(name, input))}})
				}
			}
			if len(calls) > 0 {
				unparkReply()
			}
			text := strings.Join(textParts, "")
			if !partial && text != "" {
				output.WriteString(text)
				emit.chunk(text)
			}
			partial = false
			pendingText.Reset()
			if text != "" || len(calls) > 0 {
				appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: text, ToolCalls: calls})
				a.messageDisplayed(text)
			}
			mu.Lock()
			for _, call := range calls {
				declared[toolUseID(call)] = call
				declaredOrder = append(declaredOrder, toolUseID(call))
				if call.Function.Name != "Task" {
					callOrder.declare(toolUseID(call), a.currentTools().concurrentCall(call.Function.Name, json.RawMessage(call.Function.Arguments)))
				}
			}
			assistantSeq++
			id := event.Message.ID
			if id == "" {
				id = exchangeUsage.current
			} else if exchangeUsage.current != "" && id != exchangeUsage.current {
				// Claude Code's non-streaming fallback delivers a response without the end event of the stream it replaced.
				assistantDone = true
			}
			if id == "" || id != assistantTextID {
				assistantTextParts = nil
			}
			assistantTextID = id
			assistantTextParts = append(assistantTextParts, textParts...)
			lastAssistant = strings.Join(textParts, "\n")
			signalChange()
			mu.Unlock()
		case "user":
			if event.IsReplay {
				mu.Lock()
				if reply, found := sent[event.UUID]; found {
					delete(sent, event.UUID)
					sentLate = sentLate || reply != assistantSeq
				}
				mu.Unlock()
				return nil
			}
			if finalizing {
				return nil
			}
			for _, block := range event.Message.Content {
				if block.Type != "tool_result" {
					continue
				}
				// A call Claude Code answered without running, refused at its hook, no longer holds the calls after it.
				callOrder.finish(block.ToolUseID)
				mu.Lock()
				outcome, observed := outcomes[block.ToolUseID]
				acknowledged := toolNames[block.ToolUseID] == "Task" && !block.IsError && claudeResultText(block.Content) == claudecode.DeferredToolResult
				if acknowledged && !observed {
					deferredResults[block.ToolUseID] = block
				}
				mu.Unlock()
				if acknowledged {
					if !observed {
						continue
					}
					block = completedTaskResult(block, outcome)
				}
				results.add(claudeHeldResult{block: block, observed: observed, message: showResult(block, outcome, observed)})
			}
			for _, n := range a.drainHookNotices() {
				emit.notice("\n*" + n + "*\n")
			}
		case "result":
			if !event.IsError {
				acceptPrompt()
			}
			if output.Len() == 0 && event.Result != "" && !event.IsError {
				output.WriteString(event.Result)
				emit.chunk(event.Result)
				appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: event.Result})
				a.messageDisplayed(event.Result)
			}
		}
		return nil
	})
	results.flush(func(id string) {
		mu.Lock()
		name := toolNames[id]
		mu.Unlock()
		content, _ := json.Marshal(toolErrorText(ctx, name, errors.New("Claude Code ended without passing on its result")))
		recordResult(claudecode.Block{Type: "tool_result", ToolUseID: id, Content: content, IsError: true}, toolCallOutcome{}, false)
	})
	// A stopped Claude Code passes on no results. A call that never ran gets its own here, as the stop records those still open as cut off while they ran.
	if ctx.Err() != nil {
		for _, id := range declaredOrder {
			mu.Lock()
			outcome, answered := outcomes[id], recorded[id]
			mu.Unlock()
			if outcome.notRun && !answered {
				recordResult(completedTaskResult(claudecode.Block{Type: "tool_result", ToolUseID: id}, outcome), outcome, true)
			}
		}
	}
	// Every result the exchange showed is in the conversation now.
	a.dropSettledCalls()
	work.mu.Lock()
	exchangeUsage.finish(ctx, a, requestModel, cfg)
	work.inflightIn, work.inflightOut = 0, 0
	work.mu.Unlock()
	if errors.Is(err, claudecode.ErrHookURLRefused) {
		if a.logCtx != nil {
			zerolog.Ctx(a.logCtx).Warn().Err(err).Msg("Claude Code refused piko's HTTP permission hook; later turns use command hooks")
		}
		emit.notice("\n*" + claudeHookURLRefusedNotice + "*\n")
	}
	if resultErr, ok := errors.AsType[*claudecode.ResultError](err); finalizing && ok && resultErr.Subtype == "error_max_turns" && ctx.Err() == nil {
		if err == resultErr { //nolint:errorlint // Preserve errors joined with a boundary failure.
			err = nil
		}
	}
	if err != nil && usageLimitReached(limit) {
		err = &claudeUsageLimitError{resetsAt: time.Unix(limit.ResetsAt, 0), err: err}
	} else if _, failed := errors.AsType[*claudecode.ResultError](err); failed && outage != nil && !isContextLengthError(err) {
		outage.err = err
		err = outage
	}
	unparkReply()
	sentNow := errors.Is(context.Cause(runCtx), errSentNow) && ctx.Err() == nil
	if err != nil && pendingText.Len() > 0 && !sentNow && kept {
		text := pendingText.String()
		if ctx.Err() == nil {
			text = interruptedAssistantContent(inference.Result{Content: text})
		}
		appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: text})
	}
	if sentNow {
		notes := a.takePendingNotes()
		if len(notes) > 0 {
			acceptPrompt()
			if pendingText.Len() > 0 {
				appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: pendingText.String()})
			}
			before := a.MessageCount()
			a.deliverBetweenRequests(notes, emit)
			after := a.snapshotMessages()
			mu.Lock()
			mirrored = append(mirrored, after[before:]...)
			mu.Unlock()
			again = true
		} else if pendingText.Len() > 0 {
			emit.retract(pendingText.String())
			previous := strings.TrimSuffix(output.String(), pendingText.String())
			output.Reset()
			output.WriteString(previous)
			again = true
		} else {
			again = !kept || len(mirrored) > 0 && mirrored[len(mirrored)-1].Role != "assistant"
		}
		err = nil
	}
	mu.Lock()
	// Direction Claude Code took after a later reply, or never took, leaves its transcript out of step with PW's history.
	if sentLate || len(sent) > 0 {
		contextChanged = true
	}
	mu.Unlock()
	if kept || initialized || again || sentNow || resume && err != nil {
		digest = claudeHistoryDigest(mirrored)
		a.headerMu.Lock()
		session := a.sessionHeaderLocked()
		if err != nil || again || sentNow || contextChanged {
			// An interrupted process may have written native messages PW never received.
			session.ClaudeSessionID = ""
			session.ClaudeTranscriptPath = ""
		}
		session.ClaudeHistoryDigest = digest
		a.headerMu.Unlock()
		err = errors.Join(err, a.saveClaudeHeader())
	}
	if emit.onInferenceResult != nil && inferenceMeta.seen {
		emit.onInferenceResult(inferenceResultMetadata{
			model: serverapi.ClaudeModelPrefix + cfg.Model, transport: "claude_code", requestedEffort: cfg.Effort,
			finishReason: inferenceMeta.finishReason, thinking: inferenceMeta.thinking, textBytes: inferenceMeta.textBytes(),
		})
	}
	return output.String(), again, err
}

// saveClaudeHeader persists the native session identity only for a saved session; a reviewer or hook verifier has none.
func (a *Agent) saveClaudeHeader() error {
	if a.sessionId == "" {
		return nil
	}
	return a.saveHeader()
}

func completedTaskResult(block claudecode.Block, outcome toolCallOutcome) claudecode.Block {
	block.Content, _ = json.Marshal(outcome.text)
	block.IsError = outcome.isError
	return block
}

func claudeResultText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []claudecode.Block
	if json.Unmarshal(content, &blocks) == nil {
		var out strings.Builder
		for _, b := range blocks {
			out.WriteString(b.Text)
		}
		return out.String()
	}
	return string(content)
}
