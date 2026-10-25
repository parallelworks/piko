package code

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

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
	store.begin("change config", len(messages), nil, 0)
	if err := store.beforeWrite(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("after"), 0o640); err != nil {
		t.Fatal(err)
	}
	store.end()
	messages = append(messages, parallelworks.ChatMessage{Role: "assistant", Content: "done"})

	checkpoints := store.list()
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
	store.begin("create file", 1, nil, 0)
	if err := store.beforeWrite(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	store.end()

	checkpoint := store.list()[0]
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
	store.begin("edit", 1, nil, 0)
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
	checkpoint := store.list()[0]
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
	store.begin("edit", 1, nil, 0)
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
	store.begin("edit again", 2, nil, 0)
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

	store.begin("edit", 1, nil, 0)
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
