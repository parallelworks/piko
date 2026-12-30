package piko

import (
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func (ls *liveSession) beginBranch(id string) error {
	ls.mu.Lock()
	if ls.closed || ls.id != id {
		ls.mu.Unlock()
		return errSessionClosed
	}
	if ls.workingLocked() || ls.recapCancel != nil {
		ls.mu.Unlock()
		return problems.SessionBusy.New("wait for the session to finish before branching")
	}
	ls.forking = true
	ls.mu.Unlock()
	if ls.agent.busy() {
		ls.endFork()
		return problems.SessionBusy.New("wait for the session to finish before branching")
	}
	return nil
}

func (s *appServer) branchSession(id string, request serverapi.BranchRequest, remote bool) (*serverapi.ForkResponse, error) {
	fork, images, err := s.copyBranch(id, &request, remote)
	if err != nil {
		return nil, err
	}
	return &serverapi.ForkResponse{Id: fork.Id, DraftImages: images}, nil
}

// A nil request copies the active timeline through the latest turn for /branch.
func (s *appServer) copyBranch(id string, request *serverapi.BranchRequest, remote bool) (*Session, []serverapi.BranchImage, error) {
	ls, release, err := s.claimCopy(id, true)
	if err != nil {
		return nil, nil, err
	}
	defer release()

	log := compactionLog{keepContext: true}
	session, entries, acts, _, err := readSessionEntries(id, &log)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, errSessionNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if ls != nil {
		// Live settings can be newer than the header. Don't write the parent to capture them.
		a := ls.agent
		if a.engine != nil {
			session.PermissionMode = a.PermissionModeString()
		}
		session.Model, session.ClaudeAccount, session.AntigravityAccount = a.Model(), a.ClaudeAccount(), a.AntigravityAccount()
		session.RemoteControl, session.Effort, session.Allocation = a.RemoteControl(), a.Effort(), a.Allocation()
		session.Workspace, session.Worktree = a.workspace, a.worktreeRecord()
		if owner := a.Owner(); owner != "" {
			session.Owner = owner
		}
	} else if prev, ok := s.peekUnload(id); ok && !session.UpdatedAt.After(prev.at) {
		session.PermissionMode, session.RemoteControl = prev.mode.String(), prev.remoteControl
		session.Effort, session.Allocation = prev.effort, prev.allocation
	}
	if remote && !session.RemoteControl {
		return nil, nil, errRemoteControlOff
	}
	transcript, err := branchTranscript(request, log, entries, acts)
	if err != nil {
		return nil, nil, err
	}
	fork := forkHeader(session, "")
	if fork.Name == "" && fork.AutoName == "" && !slices.ContainsFunc(transcript.segments[0].messages, func(m parallelworks.ChatMessage) bool { return !noticeKind(messageDisplayKind(m)) }) {
		// Header-only sessions and ones with only notices are hidden without a label.
		fork.AutoName = "Fork"
	}
	releaseCopy := s.beginCreate(fork.Id)
	defer releaseCopy()
	if _, err := persistFork(id, session, fork, transcript); err != nil {
		return nil, nil, err
	}
	images, err := saveBranchImages(fork.Id, transcript.draftImages)
	if err != nil {
		discardForkedSession(fork.Id)
		return nil, nil, err
	}
	return fork, images, nil
}

// The prompt isn't in the copy, so its images cannot be read back by transcript ref.
func saveBranchImages(id string, images []modelimage.Attachment) ([]serverapi.BranchImage, error) {
	var saved []serverapi.BranchImage
	for _, image := range images {
		mime, ok := serverapi.ServedImageType(image.Data)
		previews := imagePreviews([]modelimage.Attachment{image})
		if !ok || len(previews) == 0 {
			continue
		}
		path, err := appdirs.CacheFile("code-images", id, "branch-"+serverapi.ImageDigest(image.Data)+"."+imageExt(mime))
		if err != nil {
			return nil, err
		}
		if err := writeNewFile(path, image.Data); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		saved = append(saved, serverapi.BranchImage{Placeholder: image.Placeholder, Mime: mime, Path: path, Preview: previews[0].Data, PreviewMime: previews[0].Mime})
	}
	return saved, nil
}

// An item can be one part of a provider message, a display-only line or the marker between two conversations.
func branchTranscript(req *serverapi.BranchRequest, log compactionLog, entries []SessionMessage, acts []skilldef.Activation) (forkTranscript, error) {
	if req != nil && (req.HistoryIndex < 0 || req.HistoryIndex >= req.ExpectedTotal || (req.Kind != "user" && req.Kind != "assistant")) {
		return forkTranscript{}, problems.ArgumentsInvalid.New("invalid branch boundary")
	}
	spans := append(log.spans, compactedSpan{lead: entries[:log.skip], messages: entries[log.skip:], activations: acts})
	out := forkTranscript{branch: true, asOf: time.Time{}.Add(time.Nanosecond)}
	var history []serverapi.HistoryItem
	var selected serverapi.HistoryItem
	for i, span := range spans {
		messages, times := timedTranscript(span.messages)
		lead, leadTimes := timedTranscript(span.lead)
		if i > 0 && len(out.segments) == i && out.segments[i-1].marker != nil {
			// Rewind can have shortened the kept tail since this marker was written.
			kept := max(0, len(conversationEntries(span.lead))-1)
			out.segments[i-1].marker.Kept = &kept
		}
		// A nested branch must cut its children at the original reply, not the copy time.
		segment := forkSegment{messages: lead, timestamps: leadTimes, activations: span.activations}
		if req == nil {
			segment.messages = append(segment.messages, messages...)
			segment.timestamps = append(segment.timestamps, times...)
			if i < len(log.spans) {
				segment.marker = &span.marker
			}
			out.segments = append(out.segments, segment)
			continue
		}
		index := len(history)
		toolNames := map[string]string{}
		keep := index <= req.HistoryIndex || (index == req.HistoryIndex+1 && selected.Kind == "compaction" && req.Kind == "assistant")
		if keep && len(leadTimes) > 0 {
			out.asOf = leadTimes[len(leadTimes)-1].Add(time.Nanosecond)
		}
		for j, message := range messages {
			history = appendMessageHistory(history, message, nil, toolNames)
			items := history[index:]
			if index <= req.HistoryIndex {
				if offset := req.HistoryIndex - index; offset < len(items) {
					selected = items[offset]
					if req.Kind == "assistant" {
						message = throughHistoryItem(message, items[offset+1:])
					} else {
						out.draftPastes = selected.Pastes
					}
					if req.Kind == "user" && len(selected.Images) > 0 {
						// Uploads come before images resolved from file references, which the draft keeps as text.
						images := contentImages(message.Content)
						for i, placeholder := range serverapi.ImagePlaceholderPattern.FindAllString(selected.Text, len(images)) {
							images[i].Placeholder = placeholder
							out.draftImages = append(out.draftImages, images[i])
						}
					}
				}
				if index+len(items) <= req.HistoryIndex || req.Kind == "assistant" {
					segment.messages = append(segment.messages, message)
					segment.timestamps = append(segment.timestamps, times[j])
					out.asOf = times[j].Add(time.Nanosecond)
				}
			}
			index += len(items)
		}
		if i < len(log.spans) {
			history = append(history, serverapi.HistoryItem{Kind: "compaction", Text: span.marker.Summary, ToolName: span.marker.Command})
			if index == req.HistoryIndex {
				selected = history[index]
			}
			if index < req.HistoryIndex || (index == req.HistoryIndex && req.Kind == "assistant") {
				segment.marker = &span.marker
			}
		}
		if keep {
			out.segments = append(out.segments, segment)
		}
	}
	if req == nil {
		out.asOf = time.Now()
	} else {
		if len(history) != req.ExpectedTotal || branchUserItem(selected) != (req.Kind == "user") || serverapi.HistoryPrefix(history) != req.HistoryRevision {
			return forkTranscript{}, problems.HistoryChanged.New("refresh the conversation before branching")
		}
		if req.Kind == "user" {
			out.draftText = branchDraftText(selected)
		}
		if req.Kind == "assistant" && selected.Kind != "turn_end" && selected.Kind != "recap" {
			out.partialTurn = branchCutsTurn(history[req.HistoryIndex+1:])
		}
	}
	for i := range out.segments {
		segment := &out.segments[i]
		segment.messages, segment.timestamps = repairToolCallPairingAt(segment.messages, segment.timestamps)
		acts := slices.DeleteFunc(segment.activations, func(act skilldef.Activation) bool {
			return act.Marker == "" || !slices.ContainsFunc(segment.messages, func(m parallelworks.ChatMessage) bool { return messageHasSkillActivation(m, act) })
		})
		segment.activations = latestActivationsPerName(acts)
	}
	return out, nil
}

// branchDraftText is the prompt a client hands back for item: a command's record hands back the command as typed.
func branchDraftText(item serverapi.HistoryItem) string {
	if item.Kind == "user" {
		return item.Text
	}
	return item.ToolName
}

func branchCutsTurn(rest []serverapi.HistoryItem) bool {
	for _, item := range rest {
		switch item.Kind {
		case "user", "turn_end", "recap":
			return false
		case "thinking", "assistant", "tool_call", "tool_result":
			return true
		}
	}
	return false
}

func branchUserItem(item serverapi.HistoryItem) bool {
	switch item.Kind {
	case "user":
		text := strings.TrimSpace(item.Text)
		shell := strings.HasPrefix(text, "<shell-input>") && strings.Contains(text, "</shell-input>") && strings.Contains(text, "<shell-stdout>") && strings.HasSuffix(text, "</shell-stdout>")
		return item.Scheduled == nil && !shell
	case "plan_view", "goal_view", "compaction":
		return item.ToolName != ""
	}
	return false
}

func throughHistoryItem(m parallelworks.ChatMessage, later []serverapi.HistoryItem) parallelworks.ChatMessage {
	m.AdditionalProperties = maps.Clone(m.AdditionalProperties)
	for _, item := range later {
		switch item.Kind {
		case "turn_end":
			delete(m.AdditionalProperties, turnEndProperty)
		case "recap":
			delete(m.AdditionalProperties, recapProperty)
		case "assistant":
			m.Content, m.ResponsesOutput = nil, nil
		case "tool_call":
			m.ResponsesOutput = nil
			m.ToolCalls = m.ToolCalls[:len(m.ToolCalls)-1]
		}
	}
	return m
}

func (t forkTranscript) keepBranchState(id string, session *Session) error {
	var conversation []parallelworks.ChatMessage
	calls := map[string]bool{}
	for _, segment := range t.segments {
		for _, m := range segment.messages {
			if messageDisplayKind(m) == "" {
				conversation = append(conversation, m)
			}
			for _, call := range m.ToolCalls {
				calls[toolUseID(call)] = true
			}
		}
	}
	store := newCheckpointStore(id, "")
	checkpoints, err := store.load()
	if err != nil {
		return err
	}
	kept := slices.DeleteFunc(checkpoints, func(cp sessionCheckpoint) bool {
		start := cp.turnStart(conversation)
		return start < 0 || start >= len(conversation)
	})
	if t.partialTurn && len(kept) > 0 {
		// File snapshots cover a whole turn, including writes after this boundary.
		last := &kept[len(kept)-1]
		last.Files, last.After = nil, nil
	}
	set, err := t.branchRetained(session, conversation, calls, kept)
	if err != nil {
		return err
	}
	maps.DeleteFunc(session.decisions, func(call string, _ serverapi.ToolDecision) bool { return !calls[call] })
	if len(checkpoints) > 0 {
		// A wordless turn after a rewind can start beyond the next order a resume will assign.
		next := set[0].Order
		for _, rec := range set[1:] {
			next = max(next, rec.Order+1)
		}
		for i, cp := range kept {
			if cp.RetainedOrder != nil && *cp.RetainedOrder > next {
				kept[i].RetainedOrder = new(next)
			}
		}
		if err := store.save(kept); err != nil {
			return err
		}
	}
	return AppendRetained(id, set...)
}

// Rewinds and forks can write all records at once. Keep their original orders, which the checkpoints still name.
func (t forkTranscript) branchRetained(session *Session, conversation []parallelworks.ChatMessage, calls map[string]bool, checkpoints []sessionCheckpoint) ([]SessionRetained, error) {
	if len(conversation) == 0 {
		return []SessionRetained{{Reset: true}}, nil
	}
	set, found, err := loadRetainedSet(session.Id, time.Time{})
	if err != nil {
		return nil, err
	}
	if !found {
		var retained retainedContext
		starts := make([]int, len(conversation))
		for i, m := range conversation {
			starts[i] = retained.nextOrder()
			if m.Role == "user" && !isCompactSummaryMessage(m) {
				retained.recordInstruction(userWords(m), messageId(m))
			}
		}
		for i, cp := range checkpoints {
			checkpoints[i].RetainedOrder = &starts[cp.turnStart(conversation)]
		}
		return retained.set(), nil
	}
	opening, records := set[0], set[1:]

	sources := map[string]bool{}
	legacy := map[string]int{}
	for _, m := range conversation {
		if m.Role != "user" || isCompactSummaryMessage(m) {
			continue
		}
		if source := messageId(m); source != "" {
			sources[source] = true
		} else if words := userWords(m); words != "" {
			legacy[words]++
		}
	}
	last, cut := -1, -1
	records = slices.DeleteFunc(records, func(rec SessionRetained) bool {
		if rec.Answer {
			return false
		}
		keep := sources[rec.Source]
		if rec.Source == "" && legacy[rec.Text] > 0 {
			legacy[rec.Text]--
			keep = true
		}
		if keep {
			last = max(last, rec.Order)
		} else if cut < 0 || rec.Order < cut {
			cut = rec.Order
		}
		return !keep
	})

	answers := branchAnswerCounts(session.decisions, calls)
	var before map[SessionRetained]bool
	kept := records[:0]
	for _, rec := range records {
		if !rec.Answer {
			kept = append(kept, rec)
			continue
		}
		// A note can be recorded before the copied prompt but delivered after it.
		if cut > last && rec.Order >= cut {
			continue
		}
		key := [2]string{rec.Question, rec.Reply}
		if n, ok := answers[key]; ok {
			if n > 0 {
				answers[key]--
				kept = append(kept, rec)
			}
			continue
		}
		// A child's decision lives in its own file. Bound unlinked answers by order and, at the edge, time.
		if cut >= 0 && rec.Order >= cut {
			continue
		}
		if rec.Order > last && before == nil {
			prior, _, err := loadRetainedAsOf(session.Id, t.asOf)
			if err != nil {
				return nil, err
			}
			before = map[SessionRetained]bool{}
			for _, r := range prior {
				before[r] = true
			}
		}
		if rec.Order <= last || before[rec] {
			kept = append(kept, rec)
		}
	}
	return append([]SessionRetained{opening}, kept...), nil
}

// Answers have no message ID. Count surviving decisions, including zero for a question answered only later.
func branchAnswerCounts(decisions map[string]serverapi.ToolDecision, calls map[string]bool) map[[2]string]int {
	answers := map[[2]string]int{}
	for id, dec := range decisions {
		if dec.Status != serverapi.DecisionApproved || len(dec.Answers) == 0 {
			continue
		}
		q, a := retainedAsk(dec.Answers)
		if len(q)+len(a) > retainedRecordBytes {
			q, a = "", ""
		}
		key := [2]string{q, a}
		n := answers[key]
		if calls[id] {
			n++
		}
		answers[key] = n
	}
	return answers
}
