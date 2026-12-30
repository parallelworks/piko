package piko

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/foundation/fsutil"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const maxCheckpoints = 100

type rewindCheckpoint struct {
	ID         string
	Prompt     string
	CreatedAt  time.Time
	HasChanges bool
	Summarized bool
}

type checkpointFile struct {
	Exists bool        `json:"exists"`
	Mode   fs.FileMode `json:"mode,omitempty"`
	Blob   string      `json:"blob,omitempty"`
}

type sessionCheckpoint struct {
	ID     string `json:"id"`
	Prompt string `json:"prompt"`
	// Expanded is what the turn sent when Prompt is the slash command that produced it. It equals Prompt when a prompt hook or a schedule wrote that.
	Expanded string `json:"expanded,omitempty"`
	// TypedRefs are the files that go with the turn's text when a rewind hands it back as a paste, which attaches none itself: those it names outside its pastes, whoever wrote them. They are recorded when it opens a command, when a schedule sent it by a skill's or command's name, and when a prompt hook changed a message with pastes. Nothing then tells what the hook named from what the pastes did, so they are only those named outside the pastes before it. For a scheduled skill they are those its text names, also when only a subagent gets that; a rewind that hands back the schedule's own line keeps the ones the line holds. Nil is any other turn, or one that didn't record them.
	TypedRefs    []string  `json:"typedRefs,omitzero"`
	CreatedAt    time.Time `json:"createdAt"`
	MessageCount int       `json:"messageCount"`
	// MessageID is the turn's user message, which a rewind finds wherever compaction or repair left it.
	MessageID   string                    `json:"messageId,omitempty"`
	Activations []skilldef.Activation     `json:"activations,omitempty"`
	Files       map[string]checkpointFile `json:"files,omitempty"`
	// After is how the turn left each of its Files, so its diff stays its own once the file changes again.
	After map[string]checkpointFile `json:"after,omitempty"`
	// Earlier and Dropped sit on the oldest checkpoint once older ones are trimmed: how the files those turns wrote were before them, and how many turns they were.
	Earlier map[string]checkpointFile `json:"earlier,omitempty"`
	Dropped int                       `json:"dropped,omitempty"`
	// RetainedOrder is the order the next retained record had when the turn began; a rewind rolls the records back to it.
	RetainedOrder *int `json:"retainedOrder,omitempty"`
}

type checkpointStore struct {
	mu        sync.Mutex
	sessionID string
	workspace string
	activeID  string
	warnedOff bool
}

// newCheckpointStore is off until it has a session; the tools hold this one store across /clear and resume.
func newCheckpointStore(sessionID, workspace string) *checkpointStore {
	return &checkpointStore{sessionID: sessionID, workspace: workspace}
}

// setSession moves the store to sessionID, so checkpoints, /rewind and the checkpoints-off warning follow the conversation.
func (s *checkpointStore) setSession(sessionID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessionID = sessionID
	s.activeID = ""
	s.warnedOff = false
}

// dir returns the store's directory, creating it for a writer.
func (s *checkpointStore) dir() (string, error) {
	path, err := s.dirPath()
	if err != nil {
		return "", err
	}
	// Every Write and Edit lands here, and walking the tree each time is slow on a network home.
	if err := appdirs.EnsureDirOnce(filepath.Join(path, "blobs")); err != nil {
		return "", err
	}
	if _, walked := tightenedCheckpointTrees.LoadOrStore(path, true); !walked {
		tightenLooseCheckpointFiles(path)
	}
	return path, nil
}

var tightenedCheckpointTrees sync.Map

// A rename cannot replace a directory; anything but a regular file at a name inside pw's own checkpoint tree is pw's to remove.
func removeNonRegular(path string) error {
	if info, err := os.Lstat(path); err != nil || info.Mode().IsRegular() {
		return nil //nolint:nilerr // a missing entry needs no removal, and the write reports any other failure
	}
	return os.RemoveAll(path)
}

// An older pw wrote blobs and the index 0644, and older checkpoints still reference those blobs.
func tightenLooseCheckpointFiles(dir string) {
	_ = fsutil.TightenFile(filepath.Join(dir, "index.json"), 0o600)
	entries, _ := os.ReadDir(filepath.Join(dir, "blobs"))
	for _, entry := range entries {
		// A stat is cheaper than the open a tightening takes, on a network home most of all.
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&^0o600 != 0 {
			_ = fsutil.TightenFile(filepath.Join(dir, "blobs", entry.Name()), 0o600)
		}
	}
}

func (s *checkpointStore) dirPath() (string, error) {
	if s.sessionID == "" {
		return "", errors.New("this session has no checkpoints")
	}
	dir, err := statedirs.Sessions()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, s.sessionID, "checkpoints"), nil
}

func (s *checkpointStore) load() ([]sessionCheckpoint, error) {
	dir, err := s.dirPath()
	if err != nil {
		return nil, err
	}
	index := filepath.Join(dir, "index.json")
	// save replaces anything but a regular file at the index.
	if info, err := os.Lstat(index); err == nil && !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := os.ReadFile(index)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var checkpoints []sessionCheckpoint
	if err := json.Unmarshal(data, &checkpoints); err != nil {
		return nil, err
	}
	return checkpoints, nil
}

func (s *checkpointStore) save(checkpoints []sessionCheckpoint) error {
	dir, err := s.dir()
	if err != nil {
		return err
	}
	return saveCheckpointsIn(dir, checkpoints)
}

// saveCheckpointsIn writes the index into dir, a tree dir() already ensured.
func saveCheckpointsIn(dir string, checkpoints []sessionCheckpoint) error {
	data, err := json.Marshal(checkpoints)
	if err != nil {
		return err
	}
	index := filepath.Join(dir, "index.json")
	if err := removeNonRegular(index); err != nil {
		return err
	}
	if err := atomicfile.ReplaceMode(index, data, 0o600); err != nil {
		return err
	}
	return pruneCheckpointBlobs(filepath.Join(dir, "blobs"), checkpoints)
}

func checkpointBlobs(checkpoints []sessionCheckpoint) map[string]bool {
	referenced := map[string]bool{}
	for _, checkpoint := range checkpoints {
		for _, files := range []map[string]checkpointFile{checkpoint.Files, checkpoint.After, checkpoint.Earlier} {
			for _, file := range files {
				if file.Blob != "" {
					referenced[file.Blob] = true
				}
			}
		}
	}
	return referenced
}

func pruneCheckpointBlobs(dir string, checkpoints []sessionCheckpoint) error {
	referenced := checkpointBlobs(checkpoints)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && !referenced[entry.Name()] {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// startTurn begins a checkpoint, and the first time one cannot be made tells the user that /rewind will not restore files.
func (s *checkpointStore) startTurn(emit turnEmitter, prompt, expanded string, messageCount int, messageID string, activations []skilldef.Activation, retainedOrder int, typedRefs ...string) {
	err := s.begin(prompt, expanded, messageCount, messageID, activations, retainedOrder, typedRefs...)
	if err == nil {
		return
	}
	s.mu.Lock()
	warned := s.warnedOff
	s.warnedOff = true
	s.mu.Unlock()
	if !warned {
		emit.warning(fmt.Sprintf("Checkpoints are off for this session, so /rewind cannot restore files: %v\n", err))
	}
}

func (s *checkpointStore) begin(prompt, expanded string, messageCount int, messageID string, activations []skilldef.Activation, retainedOrder int, typedRefs ...string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessionID == "" {
		return nil
	}
	checkpoints, err := s.load()
	if err != nil {
		return err
	}
	id := strconv.FormatInt(time.Now().UnixNano(), 10)
	checkpoints = append(checkpoints, sessionCheckpoint{
		ID: id, Prompt: prompt, Expanded: expanded, TypedRefs: typedRefs, CreatedAt: time.Now(), MessageCount: messageCount, MessageID: messageID, RetainedOrder: &retainedOrder,
		Activations: append([]skilldef.Activation(nil), activations...), Files: map[string]checkpointFile{},
	})
	if over := len(checkpoints) - maxCheckpoints; over > 0 {
		checkpoints = dropOldest(checkpoints, over)
	}
	if err := s.save(checkpoints); err != nil {
		return err
	}
	s.activeID = id
	return nil
}

// dropOldest trims the n oldest checkpoints, keeping on the new oldest what /diff's Session tab and turn numbers still need of them.
func dropOldest(checkpoints []sessionCheckpoint, n int) []sessionCheckpoint {
	earlier := map[string]checkpointFile{}
	for _, cp := range checkpoints[:n] {
		for _, files := range []map[string]checkpointFile{cp.Earlier, cp.Files} {
			for path, state := range files {
				if _, ok := earlier[path]; !ok {
					earlier[path] = state
				}
			}
		}
	}
	kept := checkpoints[n:]
	kept[0].Earlier, kept[0].Dropped = earlier, checkpoints[0].Dropped+n
	return kept
}

// end records how the turn left the files it wrote. A turn whose record fails diffs against what came after it instead.
func (s *checkpointStore) end() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.activeID
	s.activeID = ""
	if id != "" {
		_ = s.recordAfter(id)
	}
}

func (s *checkpointStore) recordAfter(id string) error {
	checkpoints, idx, err := s.selected(id)
	if err != nil || len(checkpoints[idx].Files) == 0 {
		return err
	}
	dir, err := s.dir()
	if err != nil {
		return err
	}
	after := make(map[string]checkpointFile, len(checkpoints[idx].Files))
	for path := range checkpoints[idx].Files {
		state, ok, err := snapshotFile(dir, path)
		if err != nil {
			return err
		}
		if ok {
			after[path] = state
		}
	}
	checkpoints[idx].After = after
	return saveCheckpointsIn(dir, checkpoints)
}

// history is the session's checkpoints, oldest first, and the folder holding their blobs.
func (s *checkpointStore) history() ([]sessionCheckpoint, string, error) {
	if s == nil {
		return nil, "", nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessionID == "" {
		return nil, "", nil
	}
	dir, err := s.dirPath()
	if err != nil {
		return nil, "", err
	}
	checkpoints, err := s.load()
	return checkpoints, filepath.Join(dir, "blobs"), err
}

func (s *checkpointStore) beforeWrite(path string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeID == "" {
		return nil
	}
	checkpoints, err := s.load()
	if err != nil {
		return err
	}
	idx := -1
	for i := range checkpoints {
		if checkpoints[i].ID == s.activeID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	if checkpoints[idx].Files == nil {
		checkpoints[idx].Files = map[string]checkpointFile{}
	}
	if _, ok := checkpoints[idx].Files[path]; ok {
		return nil
	}
	dir, err := s.dir()
	if err != nil {
		return err
	}
	state, ok, err := snapshotFile(dir, path)
	if err != nil || !ok {
		return err
	}
	checkpoints[idx].Files[path] = state
	return saveCheckpointsIn(dir, checkpoints)
}

// snapshotFile stores path's content as a blob in dir, a tree dir() ensured; ok is false for a link or anything else that isn't a regular file, which no checkpoint holds.
func snapshotFile(dir, path string) (state checkpointFile, ok bool, err error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return checkpointFile{}, true, nil
	}
	if err != nil {
		return checkpointFile{}, false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return checkpointFile{}, false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return checkpointFile{}, false, err
	}
	return storeSnapshot(dir, data, info.Mode())
}

func storeSnapshot(dir string, data []byte, mode fs.FileMode) (state checkpointFile, ok bool, err error) {
	hash := sha256.Sum256(data)
	blob := hex.EncodeToString(hash[:])
	blobPath := filepath.Join(dir, "blobs", blob)
	switch blobInfo, err := os.Lstat(blobPath); {
	case errors.Is(err, os.ErrNotExist):
		if err := atomicfile.ReplaceMode(blobPath, data, 0o600); err != nil {
			return checkpointFile{}, false, err
		}
	case err != nil:
		return checkpointFile{}, false, err
	case !blobInfo.Mode().IsRegular():
		if err := os.RemoveAll(blobPath); err != nil {
			return checkpointFile{}, false, err
		}
		if err := atomicfile.ReplaceMode(blobPath, data, 0o600); err != nil {
			return checkpointFile{}, false, err
		}
	case blobInfo.Mode().Perm()&^0o600 != 0:
		// One another user owns, or swapped for a symlink, cannot be narrowed in place.
		if fsutil.TightenFile(blobPath, 0o600) != nil {
			if err := atomicfile.ReplaceMode(blobPath, data, 0o600); err != nil {
				return checkpointFile{}, false, err
			}
		}
	}
	return checkpointFile{Exists: true, Mode: mode.Perm(), Blob: blob}, true, nil
}

// turnStart is where the checkpoint's turn began in messages, or -1 once they no longer hold it.
func (cp sessionCheckpoint) turnStart(messages []parallelworks.ChatMessage) int {
	if cp.MessageID != "" {
		return slices.IndexFunc(messages, func(m parallelworks.ChatMessage) bool { return messageId(m) == cp.MessageID })
	}
	// An index from before message ids may predate a compaction, which shifted it.
	if cp.MessageCount < 0 || cp.MessageCount > len(messages) || slices.ContainsFunc(messages, isCompactSummaryMessage) {
		return -1
	}
	return cp.MessageCount
}

func (s *checkpointStore) list(messages []parallelworks.ChatMessage) []rewindCheckpoint {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	checkpoints, err := s.load()
	if err != nil {
		return nil
	}
	out := make([]rewindCheckpoint, 0, len(checkpoints))
	for i, cp := range slices.Backward(checkpoints) {
		hasChanges := false
		for j := i; j < len(checkpoints) && !hasChanges; j++ {
			hasChanges = len(checkpoints[j].Files) > 0
		}
		summarized := cp.turnStart(messages) < 0
		if summarized && !hasChanges {
			continue
		}
		out = append(out, rewindCheckpoint{ID: cp.ID, Prompt: cp.Prompt, CreatedAt: cp.CreatedAt, HasChanges: hasChanges, Summarized: summarized})
	}
	return out
}

func (s *checkpointStore) selected(id string) ([]sessionCheckpoint, int, error) {
	checkpoints, err := s.load()
	if err != nil {
		return nil, 0, err
	}
	for i := range checkpoints {
		if checkpoints[i].ID == id {
			return checkpoints, i, nil
		}
	}
	return nil, 0, errors.New("checkpoint no longer exists")
}

func checkpointStates(checkpoints []sessionCheckpoint, start int) map[string]checkpointFile {
	states := map[string]checkpointFile{}
	for i := start; i < len(checkpoints); i++ {
		for path, state := range checkpoints[i].Files {
			if _, ok := states[path]; !ok {
				states[path] = state
			}
		}
	}
	return states
}

// restoredFiles is what a restore did; the files it skipped stay as they are.
type restoredFiles struct {
	count   int
	skipped map[string]bool
}

type checkpointRestore func(dir string, current []sessionCheckpoint, states map[string]checkpointFile) (restoredFiles, error)

func restoreCheckpointFiles(dir string, states map[string]checkpointFile) (int, error) {
	restored := 0
	for _, path := range slices.Sorted(maps.Keys(states)) {
		state := states[path]
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if !state.Exists {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return restored, err
			}
			restored++
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "blobs", state.Blob))
		if err != nil {
			return restored, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return restored, err
		}
		if err := atomicfile.Replace(path, data); err != nil {
			return restored, err
		}
		if state.Mode != 0 {
			_ = os.Chmod(path, state.Mode)
		}
		restored++
	}
	return restored, nil
}

func (s *checkpointStore) find(id string) sessionCheckpoint {
	if s == nil {
		return sessionCheckpoint{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	checkpoints, idx, err := s.selected(id)
	if err != nil {
		return sessionCheckpoint{}
	}
	return checkpoints[idx]
}

func (s *checkpointStore) lastRetainedOrder() int {
	checkpoints, _, _ := s.history()
	last := 0
	for _, cp := range checkpoints {
		if cp.RetainedOrder != nil {
			last = max(last, *cp.RetainedOrder)
		}
	}
	return last
}

func (s *checkpointStore) rewind(id string, mode serverapi.RewindMode, messages []parallelworks.ChatMessage) ([]parallelworks.ChatMessage, []skilldef.Activation, string, int, error) {
	messages, activations, prompt, restored, err := s.rewindWith(id, mode, messages, func(dir string, _ []sessionCheckpoint, states map[string]checkpointFile) (restoredFiles, error) {
		count, err := restoreCheckpointFiles(dir, states)
		return restoredFiles{count: count}, err
	})
	return messages, activations, prompt, restored.count, err
}

func (s *checkpointStore) rewindWith(id string, mode serverapi.RewindMode, messages []parallelworks.ChatMessage, restore checkpointRestore) ([]parallelworks.ChatMessage, []skilldef.Activation, string, restoredFiles, error) {
	if s == nil {
		return nil, nil, "", restoredFiles{}, errors.New("this session has no checkpoints")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A rewind acts on the index and blobs, so only in a tree a writer would accept.
	dir, err := s.dir()
	if err != nil {
		return nil, nil, "", restoredFiles{}, err
	}
	checkpoints, idx, err := s.selected(id)
	if err != nil {
		return nil, nil, "", restoredFiles{}, err
	}
	cp := checkpoints[idx]
	conversation := mode == serverapi.RewindConversation || mode == serverapi.RewindCodeAndConversation
	start := cp.turnStart(messages)
	if conversation && start < 0 {
		return nil, nil, "", restoredFiles{}, errors.New("checkpoint conversation is no longer available")
	}
	var targets map[string]checkpointFile
	if mode == serverapi.RewindCode || mode == serverapi.RewindCodeAndConversation {
		targets = checkpointStates(checkpoints, idx)
	}
	restored, err := restore(dir, checkpoints, targets)
	if err != nil {
		return nil, nil, "", restored, err
	}
	if conversation {
		messages = append([]parallelworks.ChatMessage(nil), messages[:start]...)
		checkpoints = checkpoints[:idx]
	} else {
		for i := idx; i < len(checkpoints); i++ {
			checkpoints[i].Files = onlySkipped(checkpoints[i].Files, restored.skipped)
			checkpoints[i].After = onlySkipped(checkpoints[i].After, restored.skipped)
		}
	}
	if err := saveCheckpointsIn(dir, checkpoints); err != nil {
		return nil, nil, "", restored, err
	}
	return messages, append([]skilldef.Activation(nil), cp.Activations...), cp.Prompt, restored, nil
}

// onlySkipped keeps the record of the files a restore left alone, which can still be restored from it.
func onlySkipped(files map[string]checkpointFile, skipped map[string]bool) map[string]checkpointFile {
	kept := map[string]checkpointFile{}
	for path, state := range files {
		if skipped[path] {
			kept[path] = state
		}
	}
	return kept
}

// restoreStates is how each file a rewind to id would restore was, and the folder holding their blobs.
func (s *checkpointStore) restoreStates(id string) (map[string]checkpointFile, string, error) {
	if s == nil {
		return nil, "", errors.New("this session has no checkpoints")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, err := s.dirPath()
	if err != nil {
		return nil, "", err
	}
	if strings.HasPrefix(id, timelinePrefix) {
		t, src, err := readTimeline(dir, id)
		if err != nil {
			return nil, "", err
		}
		return t.Files, filepath.Join(src, "blobs"), nil
	}
	checkpoints, idx, err := s.selected(id)
	if err != nil {
		return nil, "", err
	}
	return checkpointStates(checkpoints, idx), filepath.Join(dir, "blobs"), nil
}

// keepCheckpointsBefore drops a session's checkpoints of turns begun at or after asOf, for a copy that ends before them.
func keepCheckpointsBefore(sessionID string, asOf time.Time) error {
	s := newCheckpointStore(sessionID, "")
	checkpoints, err := s.load()
	if err != nil {
		return err
	}
	kept := slices.DeleteFunc(slices.Clone(checkpoints), func(cp sessionCheckpoint) bool { return !cp.CreatedAt.Before(asOf) })
	if len(kept) == len(checkpoints) {
		return nil
	}
	return s.save(kept)
}
