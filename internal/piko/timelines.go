package piko

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const timelinePrefix = "timeline-"

type savedTimeline struct {
	Prefix      []SessionMessage          `json:"prefix,omitempty"`
	Transcript  []SessionMessage          `json:"transcript"`
	Activations []skilldef.Activation     `json:"activations,omitempty"`
	Retained    []SessionRetained         `json:"retained,omitempty"`
	Checkpoints []sessionCheckpoint       `json:"checkpoints"`
	Files       map[string]checkpointFile `json:"files,omitempty"`
}

func (s *checkpointStore) timelines() []serverapi.RewindCheckpoint {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, err := s.dirPath()
	if err != nil {
		return nil
	}
	root := filepath.Join(dir, "timelines")
	entries, _ := os.ReadDir(root)
	var out []serverapi.RewindCheckpoint
	for _, e := range slices.Backward(entries) {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), timelinePrefix) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, e.Name(), "summary.json"))
		var cp serverapi.RewindCheckpoint
		if err == nil && json.Unmarshal(data, &cp) == nil && cp.ID == e.Name() && cp.Timeline {
			out = append(out, cp)
		}
	}
	return out
}

// Blobs are immutable. Give each timeline its own links so pruning the live index cannot break undo.
func (t *savedTimeline) pinBlobs(from, to string) error {
	blobs := checkpointBlobs(t.Checkpoints)
	for _, state := range t.Files {
		if state.Exists {
			blobs[state.Blob] = true
		}
	}
	for blob := range blobs {
		if hash, err := hex.DecodeString(blob); err != nil || len(hash) != sha256.Size {
			return errors.New("invalid timeline blob")
		}
		src, dst := filepath.Join(from, "blobs", blob), filepath.Join(to, "blobs", blob)
		if info, err := os.Lstat(src); err != nil || !info.Mode().IsRegular() {
			return errors.New("a timeline file is missing")
		}
		if err := os.Link(src, dst); err == nil {
			continue
		} else if errors.Is(err, os.ErrExist) {
			if info, err := os.Lstat(dst); err != nil || !info.Mode().IsRegular() {
				return errors.New("invalid timeline file")
			}
			continue
		}
		// Some network homes do not support hard links.
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := writeNewFile(dst, data); err != nil {
			return err
		}
	}
	return nil
}

func (t *savedTimeline) save(dir string) (string, error) {
	root := filepath.Join(dir, "timelines")
	if err := appdirs.EnsureDirOnce(root); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(root, ".saving-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := os.Mkdir(filepath.Join(tmp, "blobs"), 0o700); err != nil {
		return "", err
	}
	if err := t.pinBlobs(dir, tmp); err != nil {
		return "", err
	}
	now := time.Now()
	id := fmt.Sprintf("%s%d-%s", timelinePrefix, now.UnixNano(), rand.Text())
	cp := serverapi.RewindCheckpoint{ID: id, Timeline: true, CreatedAt: now, HasChanges: len(t.Files) > 0}
	if n := len(t.Checkpoints); n > 0 {
		cp.Prompt = textutil.Ellipsize(t.Checkpoints[n-1].Prompt, 240)
	}
	for name, value := range map[string]any{"summary.json": cp, "state.json": t} {
		data, err := json.Marshal(value)
		if err != nil {
			return "", err
		}
		if err := writeNewFile(filepath.Join(tmp, name), data); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp, filepath.Join(root, id)); err != nil {
		return "", err
	}
	return id, nil
}

type fullTranscript struct {
	entries []SessionMessage
	log     compactionLog
}

func readFullTranscript(sessionID string) (fullTranscript, error) {
	t := fullTranscript{log: compactionLog{keepContext: true}}
	if sessionID == "" {
		return t, nil
	}
	_, entries, _, _, err := readSessionEntries(sessionID, &t.log)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return t, err
	}
	t.entries = entries
	return t, nil
}

func (t fullTranscript) spansBefore(end int, lead []SessionMessage) []SessionMessage {
	var prefix []SessionMessage
	spans := t.log.spans[:end]
	for i, span := range spans {
		for j := range span.activations {
			prefix = append(prefix, SessionMessage{Type: "skill_activation", SkillActivation: &span.activations[j]})
		}
		prefix = append(prefix, span.lead...)
		prefix = append(prefix, span.messages...)
		// A rewind may have shortened the kept tail before the next compaction.
		next := lead
		if i+1 < len(spans) {
			next = spans[i+1].lead
		}
		kept := max(0, len(conversationEntries(next))-1)
		marker := span.marker
		marker.Kept = &kept
		prefix = append(prefix, SessionMessage{Type: "compaction", Compaction: &marker})
	}
	return prefix
}

func (t fullTranscript) compactedMessages() []parallelworks.ChatMessage {
	var messages []parallelworks.ChatMessage
	for _, span := range t.log.spans {
		messages = append(messages, entriesToMessages(slices.Concat(span.lead, span.messages))...)
	}
	return messages
}

func (t fullTranscript) compactedTimelineThrough(id string) *savedTimeline {
	if id == "" {
		return nil
	}
	for i, span := range t.log.spans {
		conversation := slices.Concat(span.lead, span.messages)
		at := slices.IndexFunc(conversation, func(entry SessionMessage) bool {
			return entry.DisplayKind == "" && messageId(*entry.Message) == id
		})
		if at >= 0 {
			return &savedTimeline{Prefix: t.spansBefore(i, conversation[:min(at, len(span.lead))]), Transcript: conversation[:at+1]}
		}
	}
	return nil
}

func (t *savedTimeline) conversationAfterSystem(live []parallelworks.ChatMessage) ([]parallelworks.ChatMessage, []displayHistoryMessage) {
	messages, display := splitDisplayHistory(entriesToTranscriptMessages(t.Transcript))
	if len(live) > 0 && live[0].Role == "system" {
		messages = append([]parallelworks.ChatMessage{live[0]}, messages...)
	}
	return messages, display
}

func (a *Agent) captureTimeline(transcript fullTranscript, messages []parallelworks.ChatMessage, display []displayHistoryMessage) *savedTimeline {
	t := &savedTimeline{Activations: a.skillRuntime.ActiveRecords(), Retained: a.retained.set()}
	for i, msg := range mergeDisplayHistory(messages, display, 0) {
		t.Transcript = append(t.Transcript, transcriptEntry(msg, transcript.entries, i))
	}
	if slices.ContainsFunc(messages, isCompactSummaryMessage) {
		t.Prefix = transcript.spansBefore(len(transcript.log.spans), transcript.entries[:transcript.log.skip])
	}
	return t
}

func (a *Agent) rewindableMessages() []parallelworks.ChatMessage {
	messages := a.snapshotMessages()
	if !slices.ContainsFunc(messages, isCompactSummaryMessage) {
		return messages
	}
	transcript, err := readFullTranscript(a.SessionId())
	if err != nil {
		return messages
	}
	return append(transcript.compactedMessages(), messages...)
}

func (a *Agent) preserveRewind(ctx context.Context, request serverapi.RewindRequest, remoteRules bool, outgoing *savedTimeline, result *serverapi.RewindResponse) checkpointRestore {
	return func(dir string, current []sessionCheckpoint, targets map[string]checkpointFile) (restoredFiles, error) {
		preserve := func(files map[string]checkpointFile) error {
			outgoing.Checkpoints, outgoing.Files = current, files
			id, err := outgoing.save(dir)
			result.UndoID, result.UndoMode = id, serverapi.RewindConversation
			if len(files) > 0 {
				result.UndoMode = serverapi.RewindCodeAndConversation
			}
			return err
		}
		if targets != nil && remoteRules {
			return a.restoreRemoteCheckpointFiles(ctx, dir, request, targets, preserve)
		}
		before := make(map[string]checkpointFile, len(targets))
		for path := range targets {
			state, ok, err := snapshotFile(dir, path)
			if err != nil {
				return restoredFiles{}, err
			}
			if !ok {
				return restoredFiles{}, fmt.Errorf("cannot save %s before rewind: not a regular file", path)
			}
			before[path] = state
		}
		if err := preserve(before); err != nil {
			return restoredFiles{}, err
		}
		count, err := restoreCheckpointFiles(dir, targets)
		return restoredFiles{count: count}, err
	}
}

// readTimeline reads the timeline saved as id under a store's dir, and names its folder.
func readTimeline(dir, id string) (*savedTimeline, string, error) {
	if filepath.Base(id) != id || !filepath.IsLocal(id) {
		return nil, "", errors.New("invalid timeline")
	}
	src := filepath.Join(dir, "timelines", id)
	data, err := os.ReadFile(filepath.Join(src, "state.json"))
	if err != nil {
		return nil, "", errors.New("saved timeline is no longer available")
	}
	var t savedTimeline
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, "", err
	}
	for _, entry := range t.Transcript {
		if entry.Message == nil {
			return nil, "", errors.New("invalid saved conversation")
		}
	}
	return &t, src, nil
}

func (s *checkpointStore) switchTimeline(id string, mode serverapi.RewindMode, restore checkpointRestore) (*savedTimeline, restoredFiles, error) {
	if s == nil {
		return nil, restoredFiles{}, errors.New("invalid timeline")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, err := s.dir()
	if err != nil {
		return nil, restoredFiles{}, err
	}
	t, src, err := readTimeline(dir, id)
	if err != nil {
		return nil, restoredFiles{}, err
	}
	if mode == serverapi.RewindCode || (len(t.Files) > 0) != (mode == serverapi.RewindCodeAndConversation) {
		return nil, restoredFiles{}, errors.New("restore the saved timeline with its original files")
	}
	current, err := s.load()
	if err != nil {
		return nil, restoredFiles{}, err
	}
	if err := t.pinBlobs(src, dir); err != nil {
		return nil, restoredFiles{}, err
	}
	restored, err := restore(dir, current, t.Files)
	if err != nil {
		return nil, restoredFiles{}, err
	}
	if err := saveCheckpointsIn(dir, t.Checkpoints); err != nil {
		return nil, restoredFiles{}, err
	}
	return t, restored, nil
}
