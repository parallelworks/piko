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
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const timelinePrefix = "timeline-"

type savedTimeline struct {
	Prefix      []SessionMessage          `json:"prefix,omitempty"`
	Transcript  []SessionMessage          `json:"transcript"`
	Activations []SessionSkillActivation  `json:"activations,omitempty"`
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
		cp.Prompt = truncateRunes(t.Checkpoints[n-1].Prompt, 240)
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

func (a *Agent) captureTimeline(messages []parallelworks.ChatMessage, display []displayHistoryMessage) (*savedTimeline, error) {
	t := &savedTimeline{Activations: a.skillRuntime.ActiveRecords(), Retained: a.retained.records()}
	var entries []SessionMessage
	log := compactionLog{keepContext: true}
	if a.sessionId != "" {
		var err error
		_, entries, _, _, err = readSessionEntries(a.sessionId, &log)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	for i, msg := range mergeDisplayHistory(messages, display, 0) {
		t.Transcript = append(t.Transcript, transcriptEntry(msg, entries, i))
	}
	if !slices.ContainsFunc(messages, isCompactSummaryMessage) {
		return t, nil
	}
	for i, span := range log.spans {
		for j := range span.activations {
			t.Prefix = append(t.Prefix, SessionMessage{Type: "skill_activation", SkillActivation: &span.activations[j]})
		}
		t.Prefix = append(t.Prefix, span.lead...)
		t.Prefix = append(t.Prefix, span.messages...)
		// A rewind may have shortened the kept tail before the next compaction.
		lead := entries[:log.skip]
		if i+1 < len(log.spans) {
			lead = log.spans[i+1].lead
		}
		kept := max(0, len(conversationEntries(lead))-1)
		marker := span.marker
		marker.Kept = &kept
		t.Prefix = append(t.Prefix, SessionMessage{Type: "compaction", Compaction: &marker})
	}
	return t, nil
}

func (a *Agent) preserveRewind(ctx context.Context, remote bool, outgoing *savedTimeline, undoID *string) checkpointRestore {
	return func(dir string, current []sessionCheckpoint, targets map[string]checkpointFile) (int, error) {
		preserve := func(files map[string]checkpointFile) error {
			outgoing.Checkpoints, outgoing.Files = current, files
			id, err := outgoing.save(dir)
			*undoID = id
			return err
		}
		if targets != nil && remote {
			return a.restoreRemoteCheckpointFiles(ctx, dir, targets, preserve)
		}
		before := make(map[string]checkpointFile, len(targets))
		for path := range targets {
			state, ok, err := snapshotFile(dir, path)
			if err != nil {
				return 0, err
			}
			if !ok {
				return 0, fmt.Errorf("cannot save %s before rewind: not a regular file", path)
			}
			before[path] = state
		}
		if err := preserve(before); err != nil {
			return 0, err
		}
		return restoreCheckpointFiles(dir, targets)
	}
}

func (s *checkpointStore) switchTimeline(id string, mode serverapi.RewindMode, restore checkpointRestore) (*savedTimeline, int, error) {
	if s == nil || filepath.Base(id) != id || !filepath.IsLocal(id) {
		return nil, 0, errors.New("invalid timeline")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, err := s.dir()
	if err != nil {
		return nil, 0, err
	}
	src := filepath.Join(dir, "timelines", id)
	data, err := os.ReadFile(filepath.Join(src, "state.json"))
	if err != nil {
		return nil, 0, errors.New("saved timeline is no longer available")
	}
	var t savedTimeline
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, 0, err
	}
	for _, entry := range t.Transcript {
		if entry.Message == nil {
			return nil, 0, errors.New("invalid saved conversation")
		}
	}
	if mode == serverapi.RewindCode || (len(t.Files) > 0) != (mode == serverapi.RewindCodeAndConversation) {
		return nil, 0, errors.New("restore the saved timeline with its original files")
	}
	current, err := s.load()
	if err != nil {
		return nil, 0, err
	}
	if err := t.pinBlobs(src, dir); err != nil {
		return nil, 0, err
	}
	restored, err := restore(dir, current, t.Files)
	if err != nil {
		return nil, 0, err
	}
	if err := saveCheckpointsIn(dir, t.Checkpoints); err != nil {
		return nil, 0, err
	}
	return &t, restored, nil
}
