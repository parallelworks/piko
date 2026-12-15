package piko

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readCompactedNow is what s answers of what compaction took out of a hosted session, beside what a
// parse of the session's whole file answers.
func readCompactedNow(t *testing.T, s *appServer, id string) (got, whole compactedRead) {
	t.Helper()
	got, err := s.readCompacted(id)
	require.NoError(t, err)
	whole, err = compactedFromWholeFile(id)
	require.NoError(t, err)
	return got, whole
}

// A compacted hosted session's file a running turn appends to reads, after each write and each part
// of a line written, as a parse of the whole file reads it: through messages, approvals, turn ends,
// recaps, notices, headers, compactions this daemon and an older one wrote, and rewinds.
func TestWhatCompactionTookOutReadsAsTheWholeFileWhileItGrows(t *testing.T) {
	for seed := range uint64(3) {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			s, local := newTestServer(t)
			remote := newTestRemoteBridge(t, local)
			const id = "20240101-000000-aaaa"
			workspace, _ := hostCompactedSession(t, s, id)
			path, err := sessionFilePath(id)
			require.NoError(t, err)
			rng := rand.New(rand.NewPCG(seed, 7))
			n, compactions := 100, 0
			var segment []parallelworks.ChatMessage
			appendMessage := func(msg parallelworks.ChatMessage) {
				t.Helper()
				require.NoError(t, AppendMessageAs(id, msg, ""))
				if messageDisplayKind(msg) == "" {
					segment = append(segment, msg)
				}
			}
			kept := func() []parallelworks.ChatMessage {
				k := rng.IntN(min(len(segment), 3) + 1)
				out := slices.Clone(segment[len(segment)-k:])
				for i := range out {
					if rng.IntN(2) == 0 {
						markTurnEnd(&out[i], serverapi.TurnEnd{DurationMs: int64(n), EndedAt: decidedAt})
					}
				}
				return out
			}
			var torn []byte
			ops := []struct {
				name string
				do   func()
			}{
				{"a turn", func() {
					call := "call_" + strconv.Itoa(n)
					appendMessage(parallelworks.ChatMessage{Role: "user", Content: "prompt " + strconv.Itoa(n)})
					appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "looking " + strconv.Itoa(n), ToolCalls: []parallelworks.ToolCall{{ID: new(call), Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":"a.go"}`}}}})
					appendMessage(parallelworks.ChatMessage{Role: "tool", ToolCallID: new(call), Content: "result " + strconv.Itoa(n)})
					appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "answer " + strconv.Itoa(n)})
					n++
				}},
				{"an approval", func() {
					require.NoError(t, AppendDecision(id, serverapi.ToolDecision{CallId: "call_" + strconv.Itoa(rng.IntN(n)), By: serverapi.DecisionByUser, Status: serverapi.DecisionApproved, At: decidedAt}))
				}},
				{"a turn end", func() {
					require.NoError(t, appendTurnEnd(id, serverapi.TurnEnd{DurationMs: int64(rng.IntN(1000)), EndedAt: decidedAt}))
				}},
				{"a recap", func() { require.NoError(t, appendRecap(id, "recap "+strconv.Itoa(rng.IntN(1000)))) }},
				{"a notice", func() {
					msg := parallelworks.ChatMessage{Role: "assistant", Content: "notice " + strconv.Itoa(n)}
					setMessageProperty(&msg, displayKindProperty, "notice")
					appendMessage(msg)
				}},
				{"a header", func() { require.NoError(t, RenameSession(id, "name "+strconv.Itoa(rng.IntN(1000)))) }},
				{"what the reviewer keeps", func() {
					require.NoError(t, AppendRetained(id, SessionRetained{Order: n, Text: "said " + strconv.Itoa(n)}))
				}},
				{"a compaction", func() {
					compactions++
					summary := "summary " + strconv.Itoa(compactions)
					kept := kept()
					PersistCompaction(id, append([]parallelworks.ChatMessage{
						{Role: "system", Content: "sys"},
						{Role: "user", Content: compactSummaryMarker + "\n\n" + summary},
					}, kept...), SessionCompaction{Summary: summary, OriginalCount: n}, nil)
					segment = kept
				}},
				{"an older daemon's compaction", func() {
					compactions++
					summary := "older summary " + strconv.Itoa(compactions)
					kept := kept()
					require.NoError(t, AppendCompaction(id, SessionCompaction{Summary: summary, OriginalCount: n}))
					require.NoError(t, appendMessageEntry(id, parallelworks.ChatMessage{Role: "user", Content: compactSummaryMarker + "\n\n" + summary}, true, "", "", "", ""))
					for _, msg := range kept {
						require.NoError(t, appendMessageEntry(id, msg, false, "", "", "", ""))
					}
					segment = kept
				}},
				{"a rewind", func() {
					back := slices.Clone(segment[:rng.IntN(len(segment)+1)])
					PersistCompaction(id, back, SessionCompaction{Summary: rewindCompaction, OriginalCount: n}, nil)
					segment = back
				}},
				{"part of a line", func() {
					entry := []SessionMessage{
						{Type: "message", Message: &parallelworks.ChatMessage{Role: "assistant", Content: "torn " + strconv.Itoa(n)}},
						{Type: "compaction", Compaction: &SessionCompaction{Summary: "torn summary " + strconv.Itoa(n), OriginalCount: n, Kept: new(0)}},
						{Type: "turn", TurnEnd: &serverapi.TurnEnd{DurationMs: int64(n), EndedAt: decidedAt}},
					}[rng.IntN(3)]
					entry.Timestamp = time.Now()
					line, err := json.Marshal(entry)
					require.NoError(t, err)
					line = append(line, '\n')
					cut := 1 + rng.IntN(len(line))
					if rng.IntN(3) == 0 {
						cut = len(line) - 1
					}
					require.NoError(t, appendRaw(path, string(line[:cut])))
					torn = line[cut:]
				}},
			}
			for step := range 120 {
				name := "the rest of a line"
				if torn != nil && rng.IntN(2) == 0 {
					require.NoError(t, appendRaw(path, string(torn)))
					torn = nil
				} else {
					// A line left part written runs into the next one, as one a writer killed partway leaves it.
					op := ops[rng.IntN(len(ops))]
					name, torn = op.name, nil
					op.do()
				}
				got, whole := readCompactedNow(t, s, id)
				require.Equal(t, whole, got, "step %d: %s", step, name)
				if step%30 == 29 {
					requireReadAsUncached(t, s, remote.URL, id, workspace, "step "+strconv.Itoa(step))
				}
			}
		})
	}
}

// After a compacted hosted session's file was read, what a running turn appends to it is all that
// is parsed of it again.
func TestOnlyWhatWasAppendedToACompactedSessionsFileIsParsed(t *testing.T) {
	s, _ := newTestServer(t)
	const id = "20240101-000000-aaaa"
	hostCompactedSession(t, s, id)
	messages := make([]parallelworks.ChatMessage, 400)
	for i := range messages {
		messages[i] = parallelworks.ChatMessage{Role: "assistant", Content: strings.Repeat("a line of what a tool printed "+strconv.Itoa(i)+"\n", 170)}
	}
	require.NoError(t, AppendMessagesBulk(id, messages))
	PersistCompaction(id, []parallelworks.ChatMessage{{Role: "user", Content: compactSummaryMarker + "\n\nthird summary"}}, SessionCompaction{Summary: "third summary", OriginalCount: 500}, nil)
	require.NoError(t, AppendMessagesBulk(id, []parallelworks.ChatMessage{{Role: "user", Content: "a prompt"}, {Role: "assistant", Content: "an answer"}}))
	PersistCompaction(id, []parallelworks.ChatMessage{{Role: "user", Content: compactSummaryMarker + "\n\nfourth summary"}}, SessionCompaction{Summary: "fourth summary", OriginalCount: 3}, nil)
	require.NoError(t, AppendMessagesBulk(id, messages[:100]))
	path, err := sessionFilePath(id)
	require.NoError(t, err)

	allocated := func() uint64 {
		t.Helper()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got, err := s.readCompacted(id)
		runtime.ReadMemStats(&after)
		require.NoError(t, err)
		require.Contains(t, slices.Collect(func(yield func(string) bool) {
			for _, item := range got.history {
				if !yield(item.Text) {
					return
				}
			}
		}), "third summary")
		return after.TotalAlloc - before.TotalAlloc
	}
	first := allocated()
	for i := range 3 {
		require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "streamed " + strconv.Itoa(i)}, ""))
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Greater(t, info.Size(), int64(2<<20))
		appended := allocated()
		assert.Less(t, appended, uint64(info.Size()/2), "the file's %d bytes were parsed again after an append; its first read took %d", info.Size(), first)
		got, whole := readCompactedNow(t, s, id)
		require.Equal(t, whole, got)
	}
}

// A compacted hosted session's file written other than by appending to it is read whole again:
// renamed over, cut back and written again in place, rewritten to the size it had, and edited in
// place where nothing near its end shows it.
func TestACompactedSessionsFileWrittenOverIsReadWholeAgain(t *testing.T) {
	s, _ := newTestServer(t)
	const id = "20240101-000000-aaaa"
	hostCompactedSession(t, s, id)
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	texts := func() []string {
		t.Helper()
		got, whole := readCompactedNow(t, s, id)
		require.Equal(t, whole, got)
		var texts []string
		for _, item := range got.history {
			texts = append(texts, item.Text)
		}
		return texts
	}
	grown := func(old, replacement string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Contains(t, string(data), old)
		line, err := json.Marshal(SessionMessage{Type: "message", Message: &parallelworks.ChatMessage{Role: "assistant", Content: "appended"}, Timestamp: time.Now()})
		require.NoError(t, err)
		return append(bytes.Replace(data, []byte(old), []byte(replacement), 1), append(line, '\n')...)
	}
	require.Contains(t, texts(), "prompt 3")

	require.NoError(t, atomicfile.WriteFile(path, grown(`"prompt 3"`, `"prompt three"`), 0o600))
	assert.Contains(t, texts(), "prompt three", "a file renamed over it")

	require.NoError(t, os.WriteFile(path, grown(`"prompt three"`, `"prompt 3!"`), 0o600))
	assert.Contains(t, texts(), "prompt 3!", "a file cut back and written again in place")

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, atomicfile.WriteFile(path, bytes.Replace(data, []byte(`"prompt 3!"`), []byte(`"prompt 3?"`), 1), 0o600))
	assert.Contains(t, texts(), "prompt 3?", "a file rewritten to the size it had")

	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	require.NoError(t, err)
	at := bytes.Index(data, []byte(`"prompt 3!"`))
	require.Positive(t, at)
	_, err = f.WriteAt([]byte(`"prompt 3."`), int64(at))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "after an edit"}, ""))
	assert.Contains(t, texts(), "prompt 3.", "a file edited in place, then appended to")

	head, err := os.ReadFile(path)
	require.NoError(t, err)
	cut := bytes.Index(head, []byte(`"type":"compaction"`))
	require.Positive(t, cut)
	head = head[:bytes.LastIndexByte(head[:cut], '\n')+1]
	require.NoError(t, os.WriteFile(path, head, 0o600))
	assert.NotContains(t, texts(), "first summary", "a file cut back before its compactions")
}

// Readers of a compacted hosted session are each given the whole of what compaction took out of it,
// and a copy of their own, while a running turn appends to its file a line and a part of a line at a time.
func TestACompactedHostedSessionIsReadByManyWhileItsFileGrows(t *testing.T) {
	s, _ := newTestServer(t)
	const id = "20240101-000000-aaaa"
	hostCompactedSession(t, s, id)
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	want, err := compactedFromWholeFile(id)
	require.NoError(t, err)
	done := make(chan struct{})
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				got, err := s.readCompacted(id)
				if err != nil {
					t.Error(err)
					return
				}
				if got.skip != want.skip || len(got.history) != len(want.history) {
					t.Errorf("read %d items skipping %d, want %d skipping %d", len(got.history), got.skip, len(want.history), want.skip)
					return
				}
				for i := range got.history {
					if got.history[i].Text != want.history[i].Text || got.history[i].Decision != nil {
						t.Errorf("item %d reads %+v, want %+v", i, got.history[i], want.history[i])
						return
					}
				}
				withDecisions(got.history, map[string]serverapi.ToolDecision{"call_0": {CallId: "call_0"}})
				s.leavePreviewsToRefs(id, got.history)
			}
		})
	}
	for i := range 200 {
		line, err := json.Marshal(SessionMessage{Type: "message", Message: &parallelworks.ChatMessage{Role: "assistant", Content: "streamed " + strconv.Itoa(i)}, Timestamp: time.Now()})
		require.NoError(t, err)
		line = append(line, '\n')
		switch i % 3 {
		case 0:
			require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "streamed " + strconv.Itoa(i)}, ""))
		case 1:
			require.NoError(t, appendRaw(path, string(line[:len(line)/2])))
			require.NoError(t, appendRaw(path, string(line[len(line)/2:])))
		default:
			require.NoError(t, appendRaw(path, string(line[:len(line)-1])))
			require.NoError(t, appendRaw(path, "\n"))
		}
	}
	close(done)
	readers.Wait()
}

// What is kept of a compacted hosted session is counted at the size its file grew to: once it no
// longer fits beside another, the one read longest ago is let go, and once larger than the bound, it is.
func TestWhatIsKeptOfACompactedSessionIsCountedAtTheSizeItGrewTo(t *testing.T) {
	s, _ := newTestServer(t)
	a, b := "20240101-000000-aaaa", "20240101-000000-bbbb"
	read := func(id string) {
		t.Helper()
		got, whole := readCompactedNow(t, s, id)
		require.Equal(t, whole, got)
	}
	hostCompactedSession(t, s, a)
	hostCompactedSession(t, s, b)
	padSessionFile(t, a, maxKeptReadBytes/2)
	padSessionFile(t, b, maxKeptReadBytes/4)
	read(b)
	read(a)
	require.True(t, keptCompacted(t, s, a))
	require.True(t, keptCompacted(t, s, b))

	padSessionFile(t, a, maxKeptReadBytes*7/8)
	read(a)
	assert.True(t, keptCompacted(t, s, a))
	assert.False(t, keptCompacted(t, s, b), "the one read longest ago is let go once the other grew past room beside it")

	padSessionFile(t, a, maxKeptReadBytes+1)
	read(a)
	assert.False(t, keptCompacted(t, s, a), "one that grew larger than the bound")
	read(b)
	assert.True(t, keptCompacted(t, s, b))
}
