package code

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func TestCheckpointRewindsFilesAndConversation(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	path := filepath.Join(workspace, "config.txt")
	if err := os.WriteFile(path, []byte("before"), 0o640); err != nil {
		t.Fatal(err)
	}
	store := newCheckpointStore("20240101-000000-rewind", workspace)
	messages := []parallelworks.ChatMessage{{Role: "system", Content: "system"}, {Role: "user", Content: "first"}}
	if err := store.begin("change config", "", len(messages), "", nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.beforeWrite(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("after"), 0o640); err != nil {
		t.Fatal(err)
	}
	store.end()
	messages = append(messages, parallelworks.ChatMessage{Role: "assistant", Content: "done"})

	checkpoints := store.list(messages)
	if len(checkpoints) != 1 || !checkpoints[0].HasChanges {
		t.Fatalf("checkpoints = %+v", checkpoints)
	}
	rewound, _, prompt, restored, err := store.rewind(checkpoints[0].ID, serverapi.RewindCodeAndConversation, messages)
	if err != nil {
		t.Fatal(err)
	}
	if len(rewound) != 2 || prompt != "change config" || restored != 1 {
		t.Fatalf("rewind = messages:%d prompt:%q restored:%d", len(rewound), prompt, restored)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "before" {
		t.Fatalf("restored file = %q, %v", data, err)
	}
}

func TestCheckpointRemovesCreatedFile(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	path := filepath.Join(workspace, "new.txt")
	store := newCheckpointStore("20240101-000000-created", workspace)
	if err := store.begin("create file", "", 1, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.beforeWrite(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	store.end()

	checkpoint := store.list(checkpointTestHistory)[0]
	_, _, _, restored, err := store.rewind(checkpoint.ID, serverapi.RewindCode, []parallelworks.ChatMessage{{Role: "system"}})
	if err != nil {
		t.Fatal(err)
	}
	if restored != 1 {
		t.Fatalf("restored = %d", restored)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("created file still exists: %v", err)
	}
}

func TestCheckpointPrunesUnreferencedBlobs(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	path := filepath.Join(workspace, "config.txt")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newCheckpointStore("20240101-000000-prune", workspace)
	if err := store.begin("edit", "", 1, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.beforeWrite(path); err != nil {
		t.Fatal(err)
	}
	store.end()

	dir, err := store.dir()
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := os.ReadDir(filepath.Join(dir, "blobs"))
	if err != nil || len(blobs) != 1 {
		t.Fatalf("blobs before rewind = %d, %v", len(blobs), err)
	}
	checkpoint := store.list(checkpointTestHistory)[0]
	if _, _, _, _, err := store.rewind(checkpoint.ID, serverapi.RewindCode, []parallelworks.ChatMessage{{Role: "system"}}); err != nil {
		t.Fatal(err)
	}
	blobs, err = os.ReadDir(filepath.Join(dir, "blobs"))
	if err != nil || len(blobs) != 0 {
		t.Fatalf("blobs after rewind = %d, %v", len(blobs), err)
	}
}

// A store whose directory was deleted under it makes it again, owner-only.
func TestCheckpointDirIsMadeAgainOnceDeleted(t *testing.T) {
	setTestHome(t)
	store := newCheckpointStore(NewSessionId(), t.TempDir())
	dir, err := store.dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.dir(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "blobs")); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("a deleted store dir was not made again owner-only: %v", err)
	}
}

// A store whose directory was loosened is tightened back to owner-only.
func TestCheckpointDirIsTightenedOnceLoosened(t *testing.T) {
	setTestHome(t)
	store := newCheckpointStore(NewSessionId(), t.TempDir())
	dir, err := store.dir()
	if err != nil {
		t.Fatal(err)
	}
	blobs := filepath.Join(dir, "blobs")
	if err := os.Chmod(blobs, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := store.dir(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(blobs); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("a loosened store dir was left loose: %v", err)
	}
}

// A store whose session directory was left loose is tightened to owner-only, though the store itself already is.
func TestCheckpointDirTightensItsLooseParents(t *testing.T) {
	setTestHome(t)
	store := newCheckpointStore(NewSessionId(), t.TempDir())
	path, err := store.dirPath()
	if err != nil {
		t.Fatal(err)
	}
	session := filepath.Dir(path)
	if err := os.MkdirAll(filepath.Join(path, "blobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(session, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := store.dir(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{session, path, filepath.Join(path, "blobs")} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s is not owner-only after the store was made (%v)", dir, err)
		}
	}
}

// A checkpoint's copies of the user's files are owner-only themselves, so a store directory whose mode a filesystem keeps loose exposes nothing.
func TestCheckpointFilesAreOwnerOnly(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	path := filepath.Join(workspace, "secret.txt")
	if err := os.WriteFile(path, []byte("token"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := newCheckpointStore(NewSessionId(), workspace)
	if err := store.begin("edit", "", 1, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.beforeWrite(path); err != nil {
		t.Fatal(err)
	}
	store.end()

	dir, err := store.dirPath()
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := os.ReadDir(filepath.Join(dir, "blobs"))
	if err != nil || len(blobs) != 1 {
		t.Fatalf("blobs = %v, %v; want one", blobs, err)
	}
	for _, file := range []string{filepath.Join(dir, "blobs", blobs[0].Name()), filepath.Join(dir, "index.json")} {
		if info, err := os.Stat(file); err != nil {
			t.Error(err)
		} else if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, want 0600", file, info.Mode().Perm())
		}
	}

	// A blob an older pw left 0644 is tightened when the same content is checkpointed again.
	blob := filepath.Join(dir, "blobs", blobs[0].Name())
	if err := os.Chmod(blob, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.begin("edit again", "", 2, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.beforeWrite(path); err != nil {
		t.Fatal(err)
	}
	store.end()
	if info, err := os.Stat(blob); err != nil {
		t.Error(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Errorf("reused blob mode = %v, want 0600", info.Mode().Perm())
	}
}

// A symlink where a blob belongs is replaced by the file's own copy, and what it points at is left alone.
func TestCheckpointReplacesASymlinkedBlob(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	path := filepath.Join(workspace, "notes.txt")
	content := []byte("notes")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	store := newCheckpointStore(NewSessionId(), workspace)
	dir, err := store.dir()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	blob := filepath.Join(dir, "blobs", hex.EncodeToString(sum[:]))
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, blob); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if err := store.begin("edit", "", 1, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.beforeWrite(path); err != nil {
		t.Fatal(err)
	}
	store.end()
	if info, err := os.Lstat(blob); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("blob = %v (%v), want a regular file", info, err)
	}
	if data, _ := os.ReadFile(blob); string(data) != string(content) {
		t.Errorf("blob holds %q, want %q", data, content)
	}
	if info, err := os.Stat(victim); err != nil {
		t.Error(err)
	} else if info.Mode().Perm() != 0o644 {
		t.Errorf("the symlink's target mode = %v, want it left at 0644", info.Mode().Perm())
	}
}

// Blobs and an index an older pw left 0644 are tightened the first time the store is used, and the tree is walked once.
func TestCheckpointStoreTightensLooseFilesOnce(t *testing.T) {
	setTestHome(t)
	store := newCheckpointStore(NewSessionId(), t.TempDir())
	path, err := store.dirPath()
	if err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(path, "blobs", "old")
	index := filepath.Join(path, "index.json")
	if err := os.MkdirAll(filepath.Dir(blob), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{blob, index} {
		if err := os.WriteFile(file, []byte("[]"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.dir(); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{blob, index} {
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s = %v (%v), want 0600", file, info.Mode().Perm(), err)
		}
	}

	if err := os.Chmod(blob, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.dir(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(blob); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("a second use of the store walked its files again: %v (%v)", info.Mode().Perm(), err)
	}
}

// A directory where a blob belongs is replaced by the file's own copy, so the edit still checkpoints.
func TestCheckpointReplacesADirectoryAtABlob(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	path := filepath.Join(workspace, "notes.txt")
	content := []byte("notes")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	store := newCheckpointStore(NewSessionId(), workspace)
	dir, err := store.dir()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	blob := filepath.Join(dir, "blobs", hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(filepath.Join(blob, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := store.begin("edit", "", 1, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.beforeWrite(path); err != nil {
		t.Fatalf("beforeWrite over a directory at the blob = %v", err)
	}
	store.end()
	if info, err := os.Lstat(blob); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("blob = %v (%v), want a regular file", info, err)
	}
	if data, _ := os.ReadFile(blob); string(data) != string(content) {
		t.Errorf("blob holds %q, want %q", data, content)
	}
}

// A rewind checks the tree before acting on its index, even in a process that never wrote to it.
func TestCheckpointRewindChecksTheTreeFirst(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	path := filepath.Join(workspace, "notes.txt")
	if err := os.WriteFile(path, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newCheckpointStore(NewSessionId(), workspace)
	dir, err := store.dirPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	index := `[{"id":"1","files":{` + strconv.Quote(path) + `:{"exists":false}}}]`
	if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte(index), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blobs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, _, _, err := store.rewind("1", serverapi.RewindCode, nil); err == nil {
		t.Fatal("rewind over a tree pw cannot ensure = nil, want an error")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("rewind acted on the index before checking the tree: %v", err)
	}
}

// A directory where the index belongs is replaced, so checkpoints still record.
func TestCheckpointReplacesADirectoryAtTheIndex(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	path := filepath.Join(workspace, "notes.txt")
	if err := os.WriteFile(path, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newCheckpointStore(NewSessionId(), workspace)
	dir, err := store.dir()
	if err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(dir, "index.json")
	if err := os.MkdirAll(filepath.Join(index, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := store.begin("edit", "", 1, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.beforeWrite(path); err != nil {
		t.Fatalf("beforeWrite over a directory at the index = %v", err)
	}
	store.end()
	if info, err := os.Lstat(index); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("index = %v (%v), want a regular file", info, err)
	}
	if got := store.list(checkpointTestHistory); len(got) != 1 || !got[0].HasChanges {
		t.Errorf("checkpoints = %+v, want the one edit recorded", got)
	}
}

// A store pw cannot use tells the user once per session that checkpoints are off, through the turn's warnings.
func TestCheckpointsOffIsReportedOnce(t *testing.T) {
	setTestHome(t)
	store := newCheckpointStore(NewSessionId(), t.TempDir())
	dir, err := store.dirPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blobs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var warnings []string
	emit := turnEmitter{onWarning: func(s string) { warnings = append(warnings, s) }}
	for range 2 {
		store.startTurn(emit, "edit", "", 1, "", nil, 0)
		store.end()
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "Checkpoints are off") {
		t.Errorf("warnings = %q, want one saying checkpoints are off", warnings)
	}
}

// /clear starts a new session, so checkpoints, /rewind and the once-per-session warning follow it.
func TestCheckpointsFollowTheSessionAfterClear(t *testing.T) {
	setTestHome(t)
	a := &Agent{model: "test-model", workspace: t.TempDir(), sessionId: NewSessionId(), usage: &UsageTracker{},
		engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil)}
	a.checkpoints = newCheckpointStore(a.sessionId, a.workspace)
	if err := a.checkpoints.begin("old", "", 1, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	a.checkpoints.end()
	a.checkpoints.warnedOff = true
	store := a.checkpoints

	if _, err := handleClear(t.Context(), a, ""); err != nil {
		t.Fatalf("handleClear: %v", err)
	}
	assertCheckpointsFollow(t, a, store)
}

// A resumed session's checkpoints are its own, even for an agent built without a session.
func TestCheckpointsFollowTheSessionAfterResume(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Model: "test-model", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	store := a.checkpoints
	if got := store.list(checkpointTestHistory); got != nil {
		t.Fatalf("checkpoints before any session = %+v, want none", got)
	}
	if err := store.begin("no session", "", 1, "", nil, 0); err != nil {
		t.Fatalf("begin without a session = %v, want checkpoints quietly off", err)
	}

	loaded := &Session{Id: NewSessionId(), Model: "test-model", CreatedAt: time.Now()}
	a.ResumeLoadedSession(t.Context(), loaded, []parallelworks.ChatMessage{{Role: "user", Content: "hi"}}, nil)
	assertCheckpointsFollow(t, a, store)
}

func assertCheckpointsFollow(t *testing.T, a *Agent, store *checkpointStore) {
	t.Helper()
	if a.checkpoints != store {
		t.Fatal("the store was replaced, so the tools still hold the old one")
	}
	if a.skillRuntime != nil && a.skillRuntime.sessionID != a.sessionId {
		t.Errorf("skill activations record to %q, not the session %q", a.skillRuntime.sessionID, a.sessionId)
	}
	if got := a.checkpoints.list(checkpointTestHistory); len(got) != 0 {
		t.Errorf("checkpoints after the switch = %+v, want none from the earlier session", got)
	}
	if a.checkpoints.warnedOff {
		t.Error("the checkpoints-off warning was not reset for the new session")
	}
	if err := a.checkpoints.begin("new", "", 1, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	a.checkpoints.end()
	dir, err := a.checkpoints.dirPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dir, a.sessionId) {
		t.Errorf("checkpoints dir = %s, want it under session %s", dir, a.sessionId)
	}
	if got := a.checkpoints.list(checkpointTestHistory); len(got) != 1 || got[0].Prompt != "new" {
		t.Errorf("checkpoints = %+v, want only the new session's", got)
	}
}

// Reading checkpoints creates and changes nothing; only a writer, a rewind included, ensures the tree.
func TestCheckpointReadsLeaveTheTreeAlone(t *testing.T) {
	setTestHome(t)
	store := newCheckpointStore(NewSessionId(), t.TempDir())
	dir, err := store.dirPath()
	if err != nil {
		t.Fatal(err)
	}
	if got := store.list(checkpointTestHistory); len(got) != 0 {
		t.Errorf("list of a new store = %v", got)
	}
	if got := store.retainedOrder("1"); got != nil {
		t.Errorf("retainedOrder of a new store = %v", *got)
	}
	if _, err := os.Stat(filepath.Dir(dir)); !os.IsNotExist(err) {
		t.Fatalf("reading a new store made its session dir (stat: %v)", err)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte(`[{"id":"1","retainedOrder":3}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := store.retainedOrder("1"); got == nil || *got != 3 {
		t.Errorf("retainedOrder = %v, want 3", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "blobs")); !os.IsNotExist(err) {
		t.Errorf("retainedOrder made the blobs dir (stat: %v)", err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("retainedOrder changed the store dir: %v, %v", info, err)
	}

	if _, _, _, _, err := store.rewind("1", serverapi.RewindCode, nil); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("rewind left the store dir at %v, %v; want it owner-only", info, err)
	}
}

func TestCheckpointFindsItsTurnByMessage(t *testing.T) {
	setTestHome(t)
	store := newCheckpointStore("20240101-000000-anchor", t.TempDir())
	messages := []parallelworks.ChatMessage{{Role: "system", Content: "system"}, {Role: "user", Content: "first"}, {Role: "assistant", Content: "calling"}, {Role: "tool", Content: "result"}, {Role: "user", Content: "second"}, {Role: "assistant", Content: "done"}}
	markMessageId(&messages[1])
	markMessageId(&messages[4])
	if err := store.begin("second", "", 4, messageId(messages[4]), nil, 0); err != nil {
		t.Fatal(err)
	}
	store.end()
	repaired := slices.Delete(slices.Clone(messages), 3, 4)
	rewound, _, _, _, err := store.rewind(store.list(repaired)[0].ID, serverapi.RewindConversation, repaired)
	if err != nil {
		t.Fatal(err)
	}
	if len(rewound) != 3 || rewound[len(rewound)-1].Content != "calling" {
		t.Fatalf("a history that lost a message before the turn rewinds to %+v", rewound)
	}
}

func TestCheckpointWithoutAMessageIdRefusesACompactedConversation(t *testing.T) {
	setTestHome(t)
	store := newCheckpointStore("20240101-000000-legacy", t.TempDir())
	if err := store.begin("old", "", 1, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	store.end()
	compacted := []parallelworks.ChatMessage{{Role: "system", Content: "system"}, {Role: "user", Content: compactSummaryMarker + " summary"}, {Role: "user", Content: "later"}}
	if !isCompactSummaryMessage(compacted[1]) {
		t.Fatal("the fixture's summary is not recognized as one")
	}
	if got := store.list(compacted); len(got) != 0 {
		t.Fatalf("a legacy checkpoint with no code was offered after a compaction: %+v", got)
	}
	id := store.list(checkpointTestHistory)[0].ID
	if _, _, _, _, err := store.rewind(id, serverapi.RewindConversation, compacted); err == nil {
		t.Fatal("a legacy index rewound a compacted conversation it can't place")
	}
}

var checkpointTestHistory = []parallelworks.ChatMessage{{Role: "system", Content: "system"}, {Role: "user", Content: "first"}, {Role: "assistant", Content: "done"}}
