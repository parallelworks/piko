package piko

import (
	"context"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog"
)

const displayKindProperty = "pw_display_kind"
const terminalTurnIdProperty = "pw_terminal_turn_id"

type terminalTurnContextKey struct{}

func withTerminalTurn(ctx context.Context, turnId string) context.Context {
	return context.WithValue(ctx, terminalTurnContextKey{}, turnId)
}

func terminalTurnId(ctx context.Context) string {
	id, _ := ctx.Value(terminalTurnContextKey{}).(string)
	return id
}

func messageTerminalTurnId(message parallelworks.ChatMessage) string {
	id, _ := message.AdditionalProperties[terminalTurnIdProperty].(string)
	return id
}

func markTerminalTurn(message *parallelworks.ChatMessage, turnId string) {
	if turnId != "" {
		setMessageProperty(message, terminalTurnIdProperty, turnId)
	}
}

// displayHistoryMessage follows After provider messages, without joining their context.
type displayHistoryMessage struct {
	After   int
	Message parallelworks.ChatMessage
}

func messageEntryType(message parallelworks.ChatMessage) string {
	if messageDisplayKind(message) != "" {
		return "display"
	}
	return "message"
}

func conversationEntries(entries []SessionMessage) []SessionMessage {
	return slices.DeleteFunc(slices.Clone(entries), func(entry SessionMessage) bool { return entry.DisplayKind != "" })
}

func messageDisplayKind(message parallelworks.ChatMessage) string {
	kind, _ := message.AdditionalProperties[displayKindProperty].(string)
	return kind
}

// noticeKind reports a display kind for a line about the session rather than in its conversation.
func noticeKind(kind string) bool {
	return kind == "notice" || kind == "warning"
}

func splitDisplayHistory(messages []parallelworks.ChatMessage) ([]parallelworks.ChatMessage, []displayHistoryMessage) {
	var display []displayHistoryMessage
	conversation := make([]parallelworks.ChatMessage, 0, len(messages))
	for _, message := range messages {
		if messageDisplayKind(message) != "" {
			display = append(display, displayHistoryMessage{After: len(dropLeadingSystem(conversation)), Message: message})
		} else {
			conversation = append(conversation, message)
		}
	}
	return conversation, display
}

func mergeDisplayHistory(messages []parallelworks.ChatMessage, display []displayHistoryMessage, skip int) []parallelworks.ChatMessage {
	messages = dropLeadingSystem(messages)
	var merged []parallelworks.ChatMessage
	d := 0
	for i := 0; i <= len(messages); i++ {
		for d < len(display) && display[d].After <= i {
			if i >= skip {
				merged = append(merged, display[d].Message)
			}
			d++
		}
		if i < len(messages) && i >= skip {
			merged = append(merged, messages[i])
		}
	}
	return merged
}

func (a *Agent) transcriptTailLocked() *parallelworks.ChatMessage {
	if n := len(a.displayHistory); n > 0 && a.displayHistory[n-1].After == len(dropLeadingSystem(a.messages)) {
		return &a.displayHistory[n-1].Message
	}
	if len(a.messages) > 0 {
		return &a.messages[len(a.messages)-1]
	}
	return nil
}

// announcedPrompt is a turn's prompt as its user_message showed it, which a reader resuming the feed past that event finds only in the history.
type announcedPrompt struct {
	item serverapi.HistoryItem
	held bool
}

func (a *Agent) announcePrompt(item serverapi.HistoryItem) {
	a.messagesMu.Lock()
	a.announced = &announcedPrompt{item: item}
	a.messagesMu.Unlock()
}

func (a *Agent) settleAnnouncedPrompt(turnId string) {
	a.messagesMu.Lock()
	if a.announced != nil && a.announced.item.TurnId == turnId {
		a.announced = nil
	}
	a.messagesMu.Unlock()
}

// holdAnnouncedLocked is called under messagesMu as the prompt enters or leaves the history, so a read sees it once.
func (a *Agent) holdAnnouncedLocked(held bool) {
	if a.announced != nil {
		a.announced.held = held
	}
}

func (a *Agent) appendDisplayMessage(message parallelworks.ChatMessage, kind string) string {
	setMessageProperty(&message, displayKindProperty, kind)
	a.messagesMu.Lock()
	a.joinReplyLocked(&message)
	a.displayHistory = append(a.displayHistory, displayHistoryMessage{After: len(dropLeadingSystem(a.messages)), Message: message})
	if kind == "user" {
		// Only a turn's dropped prompt is recorded this way.
		a.holdAnnouncedLocked(true)
	}
	a.messagesMu.Unlock()
	if a.sessionId != "" {
		a.ensureSessionHeader()
		_ = AppendMessageAs(a.sessionId, message, a.messageAuthor(message))
	}
	return messageReplyId(message)
}

// sessionNoticeMsg carries a line the session filed, for the daemon to send every window.
type sessionNoticeMsg struct {
	text    string
	warn    bool
	replyId string
}

// heldNotice waits for a turn's prompt to reach the file; a turn's own leaves with a prompt handed back.
type heldNotice struct {
	kind, text string
	turn       bool
}

// announce files and sends every window each line about a change to the main session; a subagent's come back to show in its own.
func (a *Agent) announce(lines ...string) string {
	if a.parentRoot != nil || a.uiSend == nil {
		return strings.Join(lines, "\n")
	}
	for _, line := range lines {
		a.announceAs("notice", line)
	}
	return ""
}

// announceAs files a notice or warning in the session's history and sends it to every window.
func (a *Agent) announceAs(kind, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	replyId := a.fileNotice(kind, text, false)
	if a.uiSend != nil {
		a.uiSend(sessionNoticeMsg{text: text, warn: kind == "warning", replyId: replyId})
	}
}

// announceOnLoad is announceAs for a line raised on every load, which a history already ending with it keeps once.
func (a *Agent) announceOnLoad(kind, text string) {
	if text = strings.TrimSpace(text); !a.endsWithNotice(kind, text) {
		a.announceAs(kind, text)
	}
}

// endsWithNotice reports the notices and warnings the history ends with include this one.
func (a *Agent) endsWithNotice(kind, text string) bool {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	end := len(dropLeadingSystem(a.messages))
	for i := len(a.displayHistory) - 1; i >= 0 && a.displayHistory[i].After == end; i-- {
		m := a.displayHistory[i].Message
		filed := messageDisplayKind(m)
		if !noticeKind(filed) {
			return false
		}
		if filed == kind && chatcontent.Text(m.Content) == text {
			return true
		}
	}
	return false
}

// turnNotice files a main session turn's notice where it showed; a compaction's is its compaction record.
func (a *Agent) turnNotice(kind, text string) AgentStreamEvent {
	ev := AgentStreamEvent{Type: kind, Content: text}
	trimmed := strings.TrimSpace(text)
	if a.parentRoot != nil || trimmed == "" {
		return ev
	}
	if text != autoCompactNotice {
		ev.ReplyID = a.fileNotice(kind, trimmed, true)
	} else {
		ev.ReplyID, ev.Before = a.compactedLine()
	}
	ev.Recorded = true
	return ev
}

// compactedLine is where a read draws the last automatic compaction's line: in the reply it cut, which comes before a
// prompt still on its way to the history, though the turn's frames name that prompt's reply.
func (a *Agent) compactedLine() (replyId, before string) {
	a.messagesMu.Lock()
	cut := a.compactedReply
	a.messagesMu.Unlock()
	if prompt := a.leadingPrompt(); cut != "" && prompt != cut {
		return cut, prompt
	}
	return cut, ""
}

// fileNotice files a notice, or holds it for a turn's prompt still on its way, and names the reply it is filed in.
func (a *Agent) fileNotice(kind, text string, turn bool) string {
	a.noticesMu.Lock()
	defer a.noticesMu.Unlock()
	if a.noticesHeld {
		a.heldNotices = append(a.heldNotices, heldNotice{kind: kind, text: text, turn: turn})
		return a.heldPrompt
	}
	return a.appendDisplayMessage(parallelworks.ChatMessage{Role: "assistant", Content: text}, kind)
}

func (a *Agent) holdNotices(prompt string) {
	a.noticesMu.Lock()
	a.noticesHeld, a.heldPrompt = true, prompt
	a.noticesMu.Unlock()
}

// releaseNotices files the held notices, all but the turn's own when its prompt was handed back.
func (a *Agent) releaseNotices(promptFiled bool) {
	a.noticesMu.Lock()
	defer a.noticesMu.Unlock()
	held, prompt := a.heldNotices, a.heldPrompt
	a.noticesHeld, a.heldNotices, a.heldPrompt = false, nil, ""
	for _, n := range held {
		if promptFiled || !n.turn {
			notice := parallelworks.ChatMessage{Role: "assistant", Content: n.text}
			if prompt != "" {
				setMessageProperty(&notice, replyIdProperty, prompt)
			}
			a.appendDisplayMessage(notice, n.kind)
		}
	}
}

// recordDroppedPrompt keeps a prompt the model never read in the transcript, out of the conversation, shown as the slash command it was expanded from.
func (a *Agent) recordDroppedPrompt(ctx context.Context, prompt, invocation string, pastes []pasteRecord, images []modelimage.Attachment) {
	if prompt == "" && len(images) == 0 {
		return
	}
	message := parallelworks.ChatMessage{Role: "user", Content: multimodalContent(prompt, images)}
	if id := promptMessageId(ctx); id != "" && a.parentRoot == nil {
		setMessageProperty(&message, messageIdProperty, id)
	}
	markSkillInvocationMessage(&message, invocation)
	opensReply(&message, messageId(message))
	markPasteRecords(&message, pastes)
	a.markScheduledPrompt(ctx, &message)
	a.appendDisplayMessage(message, "user")
}

// recordStoppedSchedule keeps a scheduled prompt stopped before the model read it, with the stop, out of the conversation: no window takes it back.
func (a *Agent) recordStoppedSchedule(ctx context.Context, prompt string, pastes []pasteRecord, images []modelimage.Attachment) {
	if a.scheduledPrompt(ctx).id == "" {
		return
	}
	a.recordDroppedPrompt(ctx, prompt, "", pastes, images)
	a.releaseNotices(true)
	stop := parallelworks.ChatMessage{Role: "assistant", Content: interruptionMarker(ctx)}
	markTerminalTurn(&stop, terminalTurnId(ctx))
	a.appendDisplayMessage(stop, "interrupted")
}

func (a *Agent) recordTurnError(ctx context.Context, prompt, invocation string, pastes []pasteRecord, images []modelimage.Attachment, err error) {
	if a.promptDropped {
		a.recordDroppedPrompt(ctx, prompt, invocation, pastes, images)
	}
	a.recordFailure(ctx, err)
}

// recordFailure keeps the error ctx's turn failed on in the transcript, out of the conversation.
func (a *Agent) recordFailure(ctx context.Context, err error) {
	if a.logCtx != nil {
		log := zerolog.Ctx(a.logCtx)
		log.Warn().Err(err).Msg("A piko turn failed")
	}
	a.releaseNotices(true)
	message := parallelworks.ChatMessage{Role: "assistant", Content: turnErrorText(err)}
	markTerminalTurn(&message, terminalTurnId(ctx))
	a.appendDisplayMessage(message, "error")
	if a.sessionId != "" {
		_ = a.saveHeader()
	}
}

func displayHistoryFromEntries(entries []SessionMessage) []displayHistoryMessage {
	_, display := splitDisplayHistory(entriesToTranscriptMessages(entries))
	return display
}

func (a *Agent) snapshotTranscript() []parallelworks.ChatMessage {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	return mergeDisplayHistory(slices.Clone(a.conversationLocked()), a.displayHistory, 0)
}
