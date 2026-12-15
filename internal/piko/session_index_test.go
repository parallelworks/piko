package piko

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func seedSession(t *testing.T, id, prompt string) {
	t.Helper()
	if err := SaveSession(&Session{Id: id, Model: "m", Workspace: "/w", CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: prompt}, ""); err != nil {
		t.Fatal(err)
	}
}

func TestListSessionsUsesIndexCache(t *testing.T) {
	setTestHome(t)
	seedSession(t, "20240101-000000-aaaa", "first prompt")

	summaries, _, err := ListSessionsAndLeases()
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 || summaries[0].Preview != "first prompt" {
		t.Fatalf("unexpected summaries: %+v", summaries)
	}

	// Poison the cached preview; an unchanged transcript must serve the cached
	// value (proving no re-parse), and an updated transcript must re-parse.
	dir, err := SessionDir()
	if err != nil {
		t.Fatal(err)
	}
	idx := loadSessionIndex(dir)
	entry := idx.Entries["20240101-000000-aaaa"]
	entry.Summary.Preview = "poisoned"
	idx.Entries["20240101-000000-aaaa"] = entry
	saveSessionIndex(dir, idx)

	summaries, _, err = ListSessionsAndLeases()
	if err != nil {
		t.Fatal(err)
	}
	if summaries[0].Preview != "poisoned" {
		t.Fatalf("unchanged transcript should hit the cache, got preview %q", summaries[0].Preview)
	}

	// Grow the file so size differs; the stamp mismatch must force a re-parse.
	if err := AppendMessageAs("20240101-000000-aaaa", parallelworks.ChatMessage{Role: "user", Content: "second"}, ""); err != nil {
		t.Fatal(err)
	}
	summaries, _, err = ListSessionsAndLeases()
	if err != nil {
		t.Fatal(err)
	}
	if summaries[0].Preview != "first prompt" {
		t.Fatalf("changed transcript should re-parse, got preview %q", summaries[0].Preview)
	}
	if summaries[0].Messages != 2 {
		t.Fatalf("re-parse should count both messages, got %d", summaries[0].Messages)
	}
}

func TestListSessionsPrunesDeletedFromIndex(t *testing.T) {
	setTestHome(t)
	seedSession(t, "20240101-000000-bbbb", "keep")
	seedSession(t, "20240101-000000-cccc", "remove")

	if _, _, err := ListSessionsAndLeases(); err != nil {
		t.Fatal(err)
	}

	dir, err := SessionDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "20240101-000000-cccc.jsonl")); err != nil {
		t.Fatal(err)
	}

	summaries, _, err := ListSessionsAndLeases()
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 || summaries[0].Id != "20240101-000000-bbbb" {
		t.Fatalf("unexpected summaries after delete: %+v", summaries)
	}
	idx := loadSessionIndex(dir)
	if _, ok := idx.Entries["20240101-000000-cccc"]; ok {
		t.Error("deleted session should be pruned from the index")
	}
}

// Corrupt index files are derived state and must be ignored, not fatal.
func TestListSessionsSurvivesCorruptIndex(t *testing.T) {
	setTestHome(t)
	seedSession(t, "20240101-000000-dddd", "hello")

	dir, err := SessionDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sessionIndexFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	summaries, _, err := ListSessionsAndLeases()
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 || summaries[0].Preview != "hello" {
		t.Fatalf("unexpected summaries: %+v", summaries)
	}
	// The rebuild must leave a valid index behind.
	data, err := os.ReadFile(filepath.Join(dir, sessionIndexFile))
	if err != nil {
		t.Fatal(err)
	}
	var idx sessionIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("rebuilt index is not valid JSON: %v", err)
	}
}

// Header-only unnamed sessions stay hidden, and the hidden verdict is cached.
func TestListSessionsCachesHiddenSessions(t *testing.T) {
	setTestHome(t)
	if err := SaveSession(&Session{Id: "20240101-000000-eeee", Model: "m", Workspace: "/w"}); err != nil {
		t.Fatal(err)
	}

	summaries, _, err := ListSessionsAndLeases()
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 0 {
		t.Fatalf("header-only session should be hidden, got %+v", summaries)
	}

	dir, err := SessionDir()
	if err != nil {
		t.Fatal(err)
	}
	idx := loadSessionIndex(dir)
	entry, ok := idx.Entries["20240101-000000-eeee"]
	if !ok || !entry.Hidden {
		t.Fatalf("hidden session should be cached as hidden, got %+v", entry)
	}
}
