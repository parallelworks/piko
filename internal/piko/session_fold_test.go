package piko

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// listsAsReadWhole fails unless the session lists, read from where the last read of its
// transcript ended, as it does read whole.
func listsAsReadWhole(t *testing.T, id, after string) {
	t.Helper()
	want, wantHidden, wantErr := summarizeSession(id)
	got, gotHidden, gotErr := foldedSummary(id)
	if (gotErr == nil) != (wantErr == nil) || gotHidden != wantHidden || !reflect.DeepEqual(got, want) {
		t.Fatalf("after %s the session lists as\n%+v (hidden %v, err %v)\nand read whole as\n%+v (hidden %v, err %v)", after, got, gotHidden, gotErr, want, wantHidden, wantErr)
	}
}

func TestATranscriptReadAsItGrowsListsAsOneReadWhole(t *testing.T) {
	setTestHome(t)
	id := "20240101-000000-aaaa"
	path, err := sessionFilePath(id)
	if err != nil {
		t.Fatal(err)
	}
	header := Session{Id: id, Model: "m", Workspace: "/w", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	line := func(entry SessionMessage) func() error {
		return func() error { return appendJSONL(path, entry) }
	}
	said := func(role, content string) func() error {
		return func() error { return AppendMessageAs(id, parallelworks.ChatMessage{Role: role, Content: content}, "") }
	}
	usage := func(request, session string) func() error {
		return line(SessionMessage{Type: "usage", Usage: &SessionUsage{
			RequestID: request, SessionID: session, Usage: parallelworks.Usage{PromptTokens: 120, CompletionTokens: 30},
		}})
	}
	for _, step := range []struct {
		name  string
		write func() error
	}{
		{"a warning written before its header", line(SessionMessage{Type: "display", DisplayKind: "warning", Message: &parallelworks.ChatMessage{Role: "user", Content: "a hook failed"}})},
		{"a command run before its header", said("user", "<command-input>/status</command-input>")},
		{"its header", func() error { return SaveSession(&header) }},
		{"a prompt of only whitespace", said("user", " \n ")},
		{"a prompt over several lines", said("user", "Why is shard 12 failing?\n  It times out on the sign-in form.")},
		{"a reply", said("assistant", "Looking at it.")},
		{"a request's usage", usage("req-1", id)},
		{"the same request's usage again", usage("req-1", id)},
		{"another session's usage", usage("req-2", "20240101-000000-bbbb")},
		{"a usage with no request", usage("", id)},
		{"a second prompt", said("user", "and shard 13?")},
		{"a line that is not JSON", func() error { return appendRaw(path, "not json\n") }},
		{"a blank line", func() error { return appendRaw(path, "\n") }},
		{"a turn's end", func() error { return appendTurnEnd(id, serverapi.TurnEnd{}) }},
		{"a recap", func() error { return appendRecap(id, "Fixed shard 12.") }},
		{"a rename", func() error {
			renamed := header
			renamed.Name = "shards"
			return SaveSession(&renamed)
		}},
		{"a compaction", func() error {
			PersistCompaction(id, []parallelworks.ChatMessage{
				{Role: "user", Content: compactSummaryMarker + "The user asked about two shards."},
				{Role: "user", Content: "and shard 13?"},
			}, SessionCompaction{Summary: "The user asked about two shards.", OriginalCount: 4}, nil)
			return nil
		}},
		{"a prompt after the compaction", said("user", "open a PR")},
		{"a skill run as a prompt", func() error {
			return appendSkillMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "the skill's whole body"}, "marker", "/review the branch", "")
		}},
		{"a session line that holds no session", line(SessionMessage{Type: "session"})},
		{"a header again", func() error { return SaveSession(&header) }},
	} {
		if err := step.write(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		listsAsReadWhole(t, id, step.name)
	}
	if summary, _, _ := foldedSummary(id); summary.Messages != 3 || summary.InputTokens != 120 {
		t.Fatalf("the session lists %d messages and %d input tokens, want the 3 its compaction kept or that came after, and one request's 120", summary.Messages, summary.InputTokens)
	}
}

func appendRaw(path, text string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(text)
	return err
}

func TestALineStillBeingWrittenIsReadOnceItIsWhole(t *testing.T) {
	setTestHome(t)
	id := "20240101-000000-aaaa"
	seedSession(t, id, "first prompt")
	path, _ := sessionFilePath(id)
	listsAsReadWhole(t, id, "its first prompt")

	whole, err := json.Marshal(SessionMessage{Type: "message", Message: &parallelworks.ChatMessage{Role: "user", Content: "second prompt"}})
	if err != nil {
		t.Fatal(err)
	}
	half := len(whole) / 2
	for _, write := range []struct{ name, text string }{
		{"half a line", string(whole[:half])},
		{"the rest of the line, without its newline", string(whole[half:])},
		{"its newline and another line", "\n" + string(whole) + "\n"},
	} {
		if err := appendRaw(path, write.text); err != nil {
			t.Fatal(err)
		}
		listsAsReadWhole(t, id, write.name)
	}
	if summary, _, _ := foldedSummary(id); summary.Messages != 3 {
		t.Fatalf("the session lists %d messages, want 3", summary.Messages)
	}
}

func TestAReplacedTranscriptIsReadWhole(t *testing.T) {
	setTestHome(t)
	id := "20240101-000000-aaaa"
	seedSession(t, id, "first prompt")
	for range 3 {
		if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "another prompt"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	path, _ := sessionFilePath(id)
	listsAsReadWhole(t, id, "four prompts")
	was, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	lines := strings.SplitAfter(string(was), "\n")
	shorter := strings.Join(lines[:2], "")
	longer := strings.Replace(string(was), "first prompt", "a different first prompt, in a file that is longer than the one it replaced", 1)
	for _, replaced := range []struct{ name, content string }{
		{"a shorter file took its place", shorter},
		{"a longer file took its place", longer + lines[len(lines)-2]},
	} {
		if err := os.WriteFile(path, []byte(replaced.content), 0o600); err != nil {
			t.Fatal(err)
		}
		listsAsReadWhole(t, id, replaced.name)
	}
}

func TestATranscriptReplacedByOneEndingTheSameIsReadWhole(t *testing.T) {
	setTestHome(t)
	id := "20240101-000000-aaaa"
	header := Session{Id: id, Name: "shard 12", Model: "m", Workspace: "/w", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := SaveSession(&header); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "Why is shard 12 failing?"}, ""); err != nil {
		t.Fatal(err)
	}
	listsAsReadWhole(t, id, "its first prompt")

	path, _ := sessionFilePath(id)
	was, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	renamed := strings.Replace(string(was), `"name":"shard 12"`, `"name":"shard 13"`, 1)
	if err := atomicfile.WriteFile(path, []byte(renamed), 0o600); err != nil {
		t.Fatal(err)
	}
	listsAsReadWhole(t, id, "a file of the same length and end, renamed over it")
	if summary, _, _ := foldedSummary(id); summary.Name != "shard 13" {
		t.Fatalf("the session lists as %q, want the name its transcript now holds", summary.Name)
	}
}

// A session at work is read from where the last read of its transcript ended, so what an earlier
// part of it now says goes unseen. Once it is no longer at work the transcript is read whole, and
// that is what goes into the index on disk.
func TestOnlyASessionAtWorkIsReadFromWhereTheLastReadEnded(t *testing.T) {
	setTestHome(t)
	id := "20240101-000000-aaaa"
	seedSession(t, id, "first prompt")
	// The end of what was read is read again, to tell a file written over from one that grew, so the
	// prompt changed below has to lie before it.
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: strings.Repeat("Looking at it. ", 2*foldTailBytes)}, ""); err != nil {
		t.Fatal(err)
	}
	list := func(atWork bool) SessionSummary {
		t.Helper()
		dir, entries, err := readSessionDir()
		if err != nil {
			t.Fatal(err)
		}
		summaries, err := summarize(dir, entries, map[string]bool{id: atWork})
		if err != nil || len(summaries) != 1 {
			t.Fatalf("listed %d sessions, want the one: %v", len(summaries), err)
		}
		return summaries[0]
	}
	list(true)

	path, _ := sessionFilePath(id)
	was, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(was), "first prompt", "FIRST PROMPT", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "second prompt"}, ""); err != nil {
		t.Fatal(err)
	}
	if got := list(true); got.Preview != "first prompt" || got.Messages != 2 {
		t.Fatalf("at work the session lists as %q with %d messages, want the first prompt as first read and both messages", got.Preview, got.Messages)
	}
	if got := list(false); got.Preview != "FIRST PROMPT" || got.Messages != 2 {
		t.Fatalf("no longer at work the session lists as %q with %d messages, want its transcript as it now reads", got.Preview, got.Messages)
	}
	dir, _ := SessionDir()
	if indexed := loadSessionIndex(dir).Entries[id].Summary.Preview; indexed != "FIRST PROMPT" {
		t.Fatalf("the index on disk holds %q, want the transcript as it now reads", indexed)
	}
}

func TestSessionsAtWorkListWhatTheyJustWrote(t *testing.T) {
	s, _ := newTestServer(t)
	ls := s.get(workedSession(t, s, 2))
	listed := func() SessionSummary {
		t.Helper()
		summaries, _, err := ListSessionsAndLeases()
		if err != nil {
			t.Fatal(err)
		}
		for _, summary := range summaries {
			if summary.Id == ls.id {
				return summary
			}
		}
		t.Fatalf("the session is not listed among %d", len(summaries))
		return SessionSummary{}
	}
	if got := listed().Messages; got != 1 {
		t.Fatalf("the session lists %d messages, want 1", got)
	}
	ls.agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "and how is one deleted?"})
	if got := listed().Messages; got != 2 {
		t.Fatalf("the session lists %d messages after a second, want 2", got)
	}
	listsAsReadWhole(t, ls.id, "a second prompt")
}

// What listing the sessions costs while eight of them work: each has written to its transcript
// since the list was last read, as it has between two of the web's reads of it.
func BenchmarkListWhileSessionsWork(b *testing.B) {
	s, _ := newTestServer(b)
	working := make([]*liveSession, 8)
	for i := range working {
		working[i] = s.get(workedSession(b, s, 400))
	}
	transcript, _ := statSessionFile(working[0].id)
	if _, _, err := ListSessionsAndLeases(); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		b.StopTimer()
		for _, ls := range working {
			ls.agent.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "Reading the next file."})
		}
		b.StartTimer()
		if _, _, err := ListSessionsAndLeases(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(transcript.size)/(1<<20), "MiB/transcript")
}
