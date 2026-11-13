package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

const (
	autoCompactNotice = "\n✻ Conversation compacted\n"

	// DefaultCompactThreshold is the fallback trigger for models with an unknown context window; preserves the historical ~100K behavior.
	DefaultCompactThreshold = defaultContextWindow - defaultContextWindow/5
	// DefaultPreserveMessages is how many recent messages to keep after compaction.
	DefaultPreserveMessages = 4
	// defaultContextWindow is assumed for models with an unknown context window (custom/session providers).
	defaultContextWindow = int64(128_000)
	// maxCompactReserve caps the reserved headroom: the response and next turn's
	// growth don't grow with the window, so a plain 20% reserve would idle 200K
	// usable tokens on a 1M-window model.
	maxCompactReserve = int64(100_000)
	// compactSummaryMarker prefixes the synthetic summary message; lets sessions written before IsCompactSummary still be excluded from user counts.
	compactSummaryMarker = "[Conversation summary from automatic compaction]"
	// imagePartTokens is a flat per-image cost. Providers bill an image as vision
	// tokens, not as the length of its base64 data URL, so measuring the payload
	// would overstate one screenshot by three orders of magnitude.
	imagePartTokens = int64(1_500)
	// summaryResponseReserve leaves room for the summary the model writes back.
	summaryResponseReserve = int64(8_000)
	// minCompactInputTokens is the smallest input worth sending; below it the window cannot hold a summarization request at all.
	minCompactInputTokens = int64(1_000)
	// minSummaryEntryTokens is the smallest slice of budget worth spending on one more message.
	minSummaryEntryTokens = int64(50)
	// summaryEntryOverheadTokens covers a rendered message's role prefix and separator.
	summaryEntryOverheadTokens = int64(4)
	// maxSummaryMessageBytes caps one message even when the whole budget is free.
	maxSummaryMessageBytes = 2_000
	// maxPreserveTokens caps the conversation tail carried through a compaction.
	maxPreserveTokens = int64(20_000)
	// minLearnableWindow is the smallest window worth inferring from a rejected
	// request: below it, adopting the bound makes compaction impossible rather
	// than earlier.
	minLearnableWindow = maxPreserveTokens + summaryResponseReserve
	// maxPruneProtectTokens caps the newest tool output that pruning always leaves alone.
	maxPruneProtectTokens = int64(40_000)
	// maxPruneMinimumTokens caps the saving a live prune must reach to be worth invalidating the provider's prompt cache.
	maxPruneMinimumTokens = int64(20_000)
	// maxPrunedToolOutputEdgeBytes is the most of a pruned tool result's head and tail that survives in the live history.
	maxPrunedToolOutputEdgeBytes = 2_000
	// summaryPrunedEdgeBytes is the edge kept in the summarization input, where hundreds
	// of pruned results share one budget and fitSummaryText re-truncates the rest away.
	summaryPrunedEdgeBytes = 200
	summaryTruncationNote  = "... [truncated]"
)

func windowShare(limit, contextWindow, divisor int64) int64 {
	return min(limit, ContextWindowFor(contextWindow)/divisor)
}

// livePruneEdgeBytes scales the surviving preview to the window so a small one
// does not spend a tenth of itself on each pruned result.
func livePruneEdgeBytes(contextWindow int64) int {
	return int(windowShare(maxPrunedToolOutputEdgeBytes, contextWindow, 16))
}

// livePruneProtectTokens is how much of the newest tool output is never pruned:
// the results the model has most recently read and is still reasoning about.
func livePruneProtectTokens(contextWindow int64) int64 {
	return windowShare(maxPruneProtectTokens, contextWindow, 4)
}

// livePruneMinimumTokens is the smallest saving worth applying: a prune rewrites
// a prefix message and invalidates the provider's prompt cache from there.
func livePruneMinimumTokens(contextWindow int64) int64 {
	return windowShare(maxPruneMinimumTokens, contextWindow, 8)
}

// pruneLiveToolOutput trims older tool output out of the live history in place,
// protecting at least minProtect tokens of the newest output. It reports the
// tokens freed, leaving messages untouched and reporting 0 when the saving is
// too small to be worth the cache invalidation.
func pruneLiveToolOutput(messages []parallelworks.ChatMessage, contextWindow, minProtect int64) int64 {
	candidate := slices.Clone(messages)
	freed := pruneOldToolOutput(candidate,
		max(livePruneProtectTokens(contextWindow), minProtect),
		livePruneEdgeBytes(contextWindow))
	if freed < livePruneMinimumTokens(contextWindow) {
		return 0
	}
	copy(messages, candidate)
	return freed
}

// compactTailBudget is the token ceiling for the conversation tail preserved
// through a compaction. The half-history clamp keeps compacting a short session
// worthwhile: without it the tail could swallow most of what there was to summarize.
func compactTailBudget(contextWindow int64, messages []parallelworks.ChatMessage) int64 {
	return min(windowShare(maxPreserveTokens, contextWindow, 8), estimateMessagesTokens(messages)/2)
}

// CompactOptions carries the per-session inputs of a compaction pass.
type CompactOptions struct {
	OnResult      func(StreamResult, []parallelworks.ChatMessage)
	Complete      func(context.Context, []parallelworks.ChatMessage) StreamResult
	Allocation    string
	UseResponses  bool
	ActiveSkills  []SessionSkillActivation
	Focus         string
	ContextWindow int64
}

// ContextWindowFor returns the window to size against: the platform-reported
// value when known, else a conservative default. The platform resolves a
// model's family window server-side (see the ingress context-window catalog),
// so the CLI keeps no model table of its own.
func ContextWindowFor(apiContextWindow int64) int64 {
	if apiContextWindow > 0 {
		return apiContextWindow
	}
	return defaultContextWindow
}

// effectiveContextWindow is the window auto-compaction sizes against: the
// user's autoCompactWindow cap when it is below the platform-reported window,
// else the platform window itself (0 = unknown). A cap never raises the window.
func effectiveContextWindow(autoCompactWindow, apiContextWindow int64) int64 {
	if autoCompactWindow > 0 && autoCompactWindow < ContextWindowFor(apiContextWindow) {
		return autoCompactWindow
	}
	return apiContextWindow
}

// clampAutoCompactWindow floors a cap at the smallest window a compaction can
// still fit its preserved tail and summary into; zero or negative means auto.
func clampAutoCompactWindow(n int64) int64 {
	if n <= 0 {
		return 0
	}
	return max(n, minLearnableWindow)
}

// parseAutoCompactWindow reads a /autocompact argument: auto, reset, unset, or
// default clear the cap; otherwise a token count such as 500k, 1m, or 200000,
// where a bare 100 to 1,000 is shorthand for thousands (200 = 200K).
func parseAutoCompactWindow(arg string) (int64, bool) {
	s := strings.ToLower(strings.TrimSpace(arg))
	switch s {
	case "auto", "reset", "unset", "default":
		return 0, true
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "k"):
		mult, s = 1_000, strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "m"):
		mult, s = 1_000_000, strings.TrimSuffix(s, "m")
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	if mult == 1 && n >= 100 && n <= 1_000 {
		mult = 1_000
	}
	if n > math.MaxInt64/mult {
		return 0, false
	}
	return n * mult, true
}

// CompactThreshold returns the token count at which auto-compaction fires for
// the given context window (platform-reported, or the user's cap when lower; 0
// = unknown). An explicit compactAt override wins over the sized window but is
// clamped to it when the window is known: an over-window threshold can never
// fire and would silently disable proactive compaction. With an unknown window
// the override is trusted as-is, since the user may know the real window better
// than the default guess.
func CompactThreshold(compactAt, contextWindow int64) int64 {
	window := ContextWindowFor(contextWindow)
	sized := window - min(window/5, maxCompactReserve)
	if compactAt > 0 {
		if contextWindow > 0 {
			return min(compactAt, sized)
		}
		return compactAt
	}
	return sized
}

// shouldCompactWithPending checks the live context window (not the cumulative
// total) plus tokens the last response could not have counted, against the
// threshold; 0 uses DefaultCompactThreshold.
func shouldCompactWithPending(usage *UsageTracker, threshold, pendingTokens int64) bool {
	if threshold <= 0 {
		threshold = DefaultCompactThreshold
	}
	return usage.LiveContextTokens()+pendingTokens > threshold
}

// compactInputBudget is the token ceiling for the summarization request: the
// window less room for the summary itself and a margin for the gap between our
// estimate and the provider's tokenizer. The request carries no system prompt
// and no tool definitions, so nothing else needs reserving.
func compactInputBudget(contextWindow int64) int64 {
	window := ContextWindowFor(contextWindow)
	budget := window - min(summaryResponseReserve, window/4)
	return budget - budget/10
}

func estimateTextTokens(text string) int64 {
	var ascii, nonASCII int64
	for _, r := range text {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			nonASCII++
		}
	}
	return (ascii+3)/4 + nonASCII
}

// CompactMessages asks the LLM to summarize old messages, keeping recent ones.
// An optional focus (e.g. /compact args or a PreCompact hook's instructions)
// steers what the summary emphasizes. Returns the compacted message list, the
// summary text, the names of active skills whose prompts no longer fit the
// compacted context (callers must deactivate those so the Skill tool can
// re-inject them on demand), and provider usage.
func CompactMessages(ctx context.Context, client *parallelworks.Client, model string, messages []parallelworks.ChatMessage, opts CompactOptions) ([]parallelworks.ChatMessage, string, []string, *parallelworks.Usage, error) {
	if tooShortToCompact(messages) {
		return messages, "", nil, nil, nil
	}

	budget := compactInputBudget(opts.ContextWindow)
	if budget < minCompactInputTokens {
		return messages, "", nil, nil, fmt.Errorf("compaction failed: a %d-token context window is too small to summarize a conversation", ContextWindowFor(opts.ContextWindow))
	}
	// Roughly a quarter of the input budget in bytes, so a small window is not
	// handed a 64KB skill blob it can never fit. Read before the retry loop
	// shrinks the budget: this block rides in the compacted conversation, not
	// in the summarization request.
	skillContextBytes := min(maxActiveSkillsCompactionLen, int(budget))

	// Find the system message (if any) to preserve.
	var systemMsg *parallelworks.ChatMessage
	msgStart := 0
	if len(messages) > 0 && messages[0].Role == "system" {
		systemMsg = &messages[0]
		msgStart = 1
	}

	recentStart := compactRecentStart(messages, msgStart, compactTailBudget(opts.ContextWindow, messages[msgStart:]))
	oldMessages := messages[msgStart:recentStart]
	recentMessages := preservedRecentMessages(messages, recentStart)
	// Backtracking to keep an assistant tool call with all of its results only
	// ever grows the tail, so one block can overshoot the budget on its own.
	if protect := livePruneProtectTokens(opts.ContextWindow); estimateMessagesTokens(recentMessages) > protect {
		pruneOldToolOutput(recentMessages, protect, livePruneEdgeBytes(opts.ContextWindow))
	}
	missingSkills := skillsMissingFromMessages(opts.ActiveSkills, recentMessages)

	// Skill bodies are separately preserved below through authenticated,
	// budgeted activation envelopes; feeding them to the summarizer could
	// paraphrase their instructions into unscrubbable state.
	// When the summarization request itself overflows the context window,
	// retry over a smaller, most-recent slice of the old history instead of
	// failing the whole compaction.
	summarize := skillSafeSummaryMessages(oldMessages, opts.ActiveSkills)
	pruneOldToolOutput(summarize, budget/4, summaryPrunedEdgeBytes)
	dropped := 0
	var result StreamResult
	for attempt := 0; ; attempt++ {
		summaryPrompt, overBudget := buildSummaryPrompt(summarize, opts.Focus, budget)
		summaryMessages := []parallelworks.ChatMessage{
			{Role: "user", Content: summaryPrompt},
		}
		// Summarization runs at the provider's default effort regardless of the
		// session setting; a compaction pass never needs deep reasoning.
		if opts.Complete != nil {
			result = opts.Complete(ctx, summaryMessages)
		} else {
			ch := startTurnStream(ctx, client, model, summaryMessages, nil, opts.Allocation, "", turnTransport{responses: opts.UseResponses}, parallelworks.WithStreamRetry())
			result = collectStream(ch, nil, nil, nil)
		}
		if opts.OnResult != nil {
			opts.OnResult(result, summaryMessages)
		}
		if result.Err == nil {
			dropped += overBudget
			break
		}
		if attempt >= 3 || len(summarize) < 4 || !isContextLengthError(result.Err) {
			break
		}
		// The provider's tokenizer disagreed with the estimate. Halving only the
		// slice would rebuild the same budget-filling prompt from the messages
		// that survived, so halve the budget with it.
		half := len(summarize) / 2
		dropped += half
		summarize = summarize[half:]
		budget = max(budget/2, minCompactInputTokens)
	}
	if result.Err != nil {
		if msg := ApiErrorMessage(result.Err); msg != "" {
			return messages, "", nil, result.Usage, fmt.Errorf("compaction failed: %s", msg)
		}
		return messages, "", nil, result.Usage, fmt.Errorf("compaction stream error: %w", result.Err)
	}

	summary := strings.TrimSpace(result.Content)
	if summary == "" {
		return messages, "", nil, result.Usage, errors.New("compaction failed: the model returned an empty summary")
	}
	// A summary longer than the messages it replaces means compaction made
	// things worse; keep the original instead. Small histories are exempt so
	// the fixed wrapper text doesn't dominate the comparison.
	if replaced := estimateMessagesTokens(oldMessages); replaced > 2_000 && estimateTextTokens(summary) >= replaced {
		return messages, "", nil, result.Usage, errors.New("compaction failed: the summary did not reduce the conversation size")
	}
	if dropped > 0 {
		summary += fmt.Sprintf("\n\n[Note: the %d earliest messages did not fit the summarization request and are not reflected in this summary.]", dropped)
	}
	skillContext, omittedSkills := activeSkillsCompactionContext(missingSkills, skillContextBytes)

	// Build the new message list: system + summary + recent.
	var compacted []parallelworks.ChatMessage
	if systemMsg != nil {
		compacted = append(compacted, *systemMsg)
	}
	summaryMessage := parallelworks.ChatMessage{
		Role: "user",
		Content: fmt.Sprintf("%s\n\n%s%s\n\n[End of summary. The conversation continues below with the most recent messages.]",
			compactSummaryMarker, summary, skillContext),
	}
	markSkillActivationRecords(&summaryMessage, skillRecordsInContext(missingSkills, skillContext))
	compacted = append(compacted, summaryMessage)
	compacted = append(compacted, recentMessages...)

	return compacted, summary, omittedSkills, result.Usage, nil
}

func estimateMessagesTokens(messages []parallelworks.ChatMessage) int64 {
	var total int64
	for _, msg := range messages {
		if len(msg.ResponsesOutput) > 0 {
			if encoded, err := json.Marshal(msg.ResponsesOutput); err == nil {
				total += estimateTextTokens(string(encoded))
				if !onlyThinking(msg.ResponsesOutput) {
					continue
				}
			}
		}
		total += estimateTextTokens(contentText(msg.Content))
		if msg.ReasoningContent != nil {
			total += estimateTextTokens(*msg.ReasoningContent)
		}
		total += imagePartTokens * countImageParts(msg.Content)
		for _, call := range msg.ToolCalls {
			total += estimateTextTokens(call.Function.Name)
			total += estimateTextTokens(call.Function.Arguments)
		}
	}
	return total
}

// preservedRecentMessages returns the tail compaction keeps, with the image
// payloads of every message before the latest user turn replaced by a text
// placeholder. Without this the summary reclaims only the text it replaced and
// the images ride along into every later request.
func preservedRecentMessages(messages []parallelworks.ChatMessage, recentStart int) []parallelworks.ChatMessage {
	recent := slices.Clone(messages[recentStart:])
	strip := min(max(latestUserTurnStart(messages)-recentStart, 0), len(recent))
	for i := range recent[:strip] {
		recent[i].Content = withoutImagePayloads(recent[i].Role, recent[i].Content)
	}
	return recent
}

// latestUserTurnStart is the index of the message opening the most recent user
// turn, or len(messages) when the history holds no user message at all.
func latestUserTurnStart(messages []parallelworks.ChatMessage) int {
	for i, msg := range slices.Backward(messages) {
		if msg.Role == "user" {
			return i
		}
	}
	return len(messages)
}

// withoutImagePayloads rewrites multimodal content so each image becomes a text
// part naming where it came from. Text parts and their order are untouched, and
// the result stays a parts array so tool results keep their multimodal shape.
func withoutImagePayloads(role string, content any) any {
	if !hasImagePart(content) {
		return content
	}
	var parts []contentPart
	forEachChatContentPart(content,
		func(text string) {
			if text != "" {
				parts = append(parts, contentPart{Type: "text", Text: text})
			}
		},
		func(url string) {
			parts = append(parts, contentPart{Type: "text", Text: omittedImageNote(role, url)})
		},
	)
	// Content the walker could make nothing of stays as it is: an empty parts
	// array would be a message the provider rejects.
	if len(parts) == 0 {
		return content
	}
	return parts
}

func omittedImageNote(role, url string) string {
	source := "Image"
	switch role {
	case "user":
		source = "User-supplied image"
	case "tool":
		source = "Tool result image"
	}
	if data, ok := strings.CutPrefix(url, "data:"); ok {
		if mime, _, found := strings.Cut(data, ";"); found && mime != "" {
			source += " (" + mime + ")"
		}
	}
	return "[" + source + " omitted from the compacted context.]"
}

func countImageParts(content any) int64 {
	var count int64
	forEachChatContentPart(content, func(string) {}, func(string) { count++ })
	return count
}

func skillSafeSummaryMessages(messages []parallelworks.ChatMessage, records []SessionSkillActivation) []parallelworks.ChatMessage {
	safe := slices.Clone(messages)
	for i := range safe {
		message := &safe[i]
		if marker := skillActivationMessageMarker(*message); marker != "" {
			if invocation := skillInvocationMessageText(*message); invocation != "" {
				message.Content = invocation
			} else {
				message.Content = "[Skill instructions activated here; body omitted from summary input.]"
			}
			continue
		}
		content := contentText(message.Content)
		messageRecords := append(slices.Clone(records), skillActivationMessageRecords(*message)...)
		for _, rec := range messageRecords {
			if rec.Marker == "" || rec.Prompt == "" {
				continue
			}
			content = strings.ReplaceAll(
				content,
				skillActivationEnvelope(rec),
				fmt.Sprintf("[Skill /%s activated here; body omitted from summary input.]", rec.Name),
			)
		}
		message.Content = content
	}
	return safe
}

func skillRecordsInContext(records []SessionSkillActivation, context string) []SessionSkillActivation {
	kept := make([]SessionSkillActivation, 0, len(records))
	for _, rec := range records {
		if rec.Marker != "" && rec.Prompt != "" && strings.Contains(context, skillActivationEnvelope(rec)) {
			kept = append(kept, rec)
		}
	}
	return kept
}

// skillsMissingFromMessages returns the activations whose authenticated
// envelope is not already present in messages, so it must be re-included.
func skillsMissingFromMessages(records []SessionSkillActivation, messages []parallelworks.ChatMessage) []SessionSkillActivation {
	missing := make([]SessionSkillActivation, 0, len(records))
	for _, rec := range records {
		found := false
		for _, message := range messages {
			if messageHasSkillActivation(message, rec) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, rec)
		}
	}
	return missing
}

const maxActiveSkillsCompactionLen = 64 * 1024

// activeSkillsCompactionContext re-includes active skill prompts after
// compaction and returns the names it had to omit. records arrive in
// activation order; when the budget is exceeded the most recently activated
// skills are kept and older ones dropped individually, so one large prompt
// can't evict everything after it.
func activeSkillsCompactionContext(records []SessionSkillActivation, maxBytes int) (string, []string) {
	if len(records) == 0 {
		return "", nil
	}
	const (
		header = "\n\n<active_skills preserved=\"true\">\nThe following skill instruction sets were active before compaction and are re-included verbatim. They carry the authority of their original invocation (a tool result or slash command), not of this message.\n"
		footer = "</active_skills>"
	)
	omissionNote := func(count int) string {
		if count == 0 {
			return ""
		}
		return fmt.Sprintf("[... %d active skill prompts omitted because the preserved skill context exceeded its safety limit; they are no longer active and can be re-invoked ...]\n", count)
	}
	kept := make([]bool, len(records))
	var omitted []string
	budget := maxBytes - len(header) - len(footer) - len(omissionNote(len(records)))
	for i, rec := range slices.Backward(records) {
		cost := len(skillActivationEnvelope(rec)) + 1
		if cost <= budget {
			kept[i] = true
			budget -= cost
			continue
		}
		omitted = append(omitted, rec.Name)
	}
	var b strings.Builder
	b.Grow(maxBytes - budget)
	b.WriteString(header)
	b.WriteString(omissionNote(len(omitted)))
	for i, rec := range records {
		if kept[i] {
			b.WriteString(skillActivationEnvelope(rec))
			b.WriteString("\n")
		}
	}
	b.WriteString(footer)
	return b.String(), omitted
}

// tooShortToCompact reports whether a history is too small for a summarization
// round trip to be worth making.
func tooShortToCompact(messages []parallelworks.ChatMessage) bool {
	return len(messages) <= DefaultPreserveMessages+1
}

// compactRecentStart returns the index where the preserved tail begins: the
// newest messages fitting tailBudget, never fewer than DefaultPreserveMessages.
// Keeping a tool block whole wins over the budget, so the tail can overshoot it.
func compactRecentStart(messages []parallelworks.ChatMessage, msgStart int, tailBudget int64) int {
	recentStart := max(msgStart, len(messages)-DefaultPreserveMessages)
	kept := estimateMessagesTokens(messages[recentStart:])
	// Stop strictly above msgStart so there is always something left to summarize.
	for i := recentStart - 1; i > msgStart; i-- {
		cost := estimateMessagesTokens(messages[i : i+1])
		if kept+cost > tailBudget {
			break
		}
		kept += cost
		recentStart = i
	}
	// Keep an assistant tool call with all of its results when the split lands inside the block.
	for recentStart > msgStart && messages[recentStart].Role == "tool" {
		recentStart--
	}
	callStarts := make(map[string]int)
	for i := msgStart; i < recentStart; i++ {
		if messages[i].Role != "assistant" {
			continue
		}
		for _, call := range messages[i].ToolCalls {
			if call.ID != nil && *call.ID != "" {
				callStarts[*call.ID] = i
			}
		}
	}
	// Claude can split parallel calls across assistant messages and interleave their results.
	for i := len(messages) - 1; i >= recentStart; i-- {
		if msg := messages[i]; msg.Role == "tool" && msg.ToolCallID != nil {
			if start, ok := callStarts[*msg.ToolCallID]; ok {
				recentStart = min(recentStart, start)
			}
		}
	}
	// A tail that swallows everything would have the summarizer describe an empty
	// history, and compaction would "succeed" while growing the conversation.
	return max(recentStart, msgStart+1)
}

// isCompactSummaryMessage reports whether a message is the synthetic compaction summary, inferred from content for the flattened ChatMessage and pre-flag sessions.
func isCompactSummaryMessage(msg parallelworks.ChatMessage) bool {
	if msg.Role != "user" {
		return false
	}
	s, ok := msg.Content.(string)
	return ok && strings.HasPrefix(s, compactSummaryMarker)
}

// pruneOldToolOutput replaces the body of older tool results with a short
// placeholder, keeping the newest protect tokens of tool output intact and
// edgeBytes of each pruned result's head and tail. The tool messages themselves
// stay in place so assistant tool calls remain paired with their results.
// Callers must pass a slice they own; elements are rewritten.
func pruneOldToolOutput(messages []parallelworks.ChatMessage, protect int64, edgeBytes int) int64 {
	var seen, freed int64
	for i := range slices.Backward(messages) {
		message := &messages[i]
		if message.Role != "tool" || skillActivationMessageMarker(*message) != "" {
			continue
		}
		// Image-bearing results carry their pixels in non-text parts that
		// rewriting to a string would silently discard.
		text, ok := message.Content.(string)
		if !ok || text == "" {
			continue
		}
		size := estimateTextTokens(text)
		if seen += size; seen <= protect {
			continue
		}
		pruned := prunedToolOutput(text, edgeBytes)
		freed += size - estimateTextTokens(pruned)
		message.Content = pruned
	}
	return freed
}

// prunedToolOutput keeps a tool result's head and tail. The tail matters: it
// carries whatever closing notice the result had, such as the path
// limitToolResult writes for output it already truncated.
func prunedToolOutput(text string, edgeBytes int) string {
	if len(text) <= 2*edgeBytes {
		return text
	}
	head := textutil.TruncateUTF8([]byte(text), edgeBytes)
	tail := truncateUTF8Suffix([]byte(text), edgeBytes)
	pruned := fmt.Sprintf("%s\n[... tool output pruned: %d bytes ...]\n%s", head, len(text)-len(head)-len(tail), tail)
	// Just over twice the edge, the marker costs more than the middle it replaces.
	if len(pruned) >= len(text) {
		return text
	}
	return pruned
}

// summaryMessageText renders a message for the summarization input, or "" when
// it carries nothing worth summarizing.
func summaryMessageText(msg parallelworks.ChatMessage) string {
	var content strings.Builder
	content.WriteString(contentText(msg.Content))
	for _, call := range msg.ToolCalls {
		if content.Len() > 0 {
			content.WriteByte('\n')
		}
		fmt.Fprintf(&content, "Tool call %s: %s", call.Function.Name, call.Function.Arguments)
	}
	return content.String()
}

func summaryRolePrefix(role string) (string, bool) {
	switch role {
	case "user":
		return "User: ", true
	case "assistant":
		return "Assistant: ", true
	case "tool":
		return "Tool result: ", true
	}
	return "", false
}

// fitSummaryText caps one message against the per-message limit and, when the
// remaining budget is tighter than that, against the budget. A byte cap equal to
// the remaining tokens can never overrun it: the estimate charges at least one
// token per four ASCII bytes and one per multibyte rune.
func fitSummaryText(text string, remaining int64) string {
	limit := maxSummaryMessageBytes
	if remaining < int64(limit) {
		limit = int(remaining)
	}
	if len(text) <= limit {
		return text
	}
	return string(textutil.TruncateUTF8([]byte(text), max(0, limit-len(summaryTruncationNote)))) + summaryTruncationNote
}

// selectSummaryMessages fills the budget newest-first so recent user intent and
// the most recent tool activity always reach the summarizer, and reports how
// many older messages did not fit. Entries are returned in conversation order.
func selectSummaryMessages(messages []parallelworks.ChatMessage, budget int64) ([]string, int) {
	entries := make([]string, 0, len(messages))
	dropped := 0
	remaining := budget
	for i := range slices.Backward(messages) {
		prefix, ok := summaryRolePrefix(messages[i].Role)
		if !ok {
			continue
		}
		text := summaryMessageText(messages[i])
		if text == "" {
			continue
		}
		if remaining < minSummaryEntryTokens && len(entries) > 0 {
			dropped++
			continue
		}
		text = fitSummaryText(text, remaining)
		remaining -= estimateTextTokens(text) + summaryEntryOverheadTokens
		entries = append(entries, prefix+text)
	}
	slices.Reverse(entries)
	return entries, dropped
}

// buildSummaryPrompt renders the summarization request within budget and reports
// how many older messages it had to leave out.
func buildSummaryPrompt(messages []parallelworks.ChatMessage, focus string, budget int64) (string, int) {
	var b strings.Builder
	b.WriteString("Summarize the following conversation concisely. Focus on:\n")
	b.WriteString("- Key decisions and conclusions reached\n")
	b.WriteString("- Files that were read, created, or modified\n")
	b.WriteString("- Important context the assistant will need to continue helping\n")
	b.WriteString("- Any pending tasks or unresolved issues\n\n")
	if focus != "" {
		b.WriteString("The user asked that this summary especially preserve: ")
		b.WriteString(focus)
		b.WriteString("\n\n")
	}
	b.WriteString("Do NOT include pleasantries or meta-commentary. Be direct and factual.\n\n")
	b.WriteString("--- Conversation to summarize ---\n\n")

	entries, dropped := selectSummaryMessages(messages, budget-estimateTextTokens(b.String()))
	if dropped > 0 {
		fmt.Fprintf(&b, "[... %d earliest messages omitted from this summary input ...]\n\n", dropped)
	}
	for _, entry := range entries {
		b.WriteString(entry)
		b.WriteString("\n\n")
	}

	return b.String(), dropped
}
