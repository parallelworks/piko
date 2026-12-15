package piko

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/foundation/fsutil"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/jsonkeep"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// Session represents a persistent agent session stored as JSONL.
type Session struct {
	UsageVersion int            `json:"usage_version,omitempty"`
	usageRecords []SessionUsage `json:"-"`
	// decisions and instructions are what the file's decision and instructions lines recorded.
	decisions    map[string]serverapi.ToolDecision
	instructions map[string]string
	// repositoryBaseline is what its last repository_baseline line recorded, when it has one.
	repositoryBaseline *SessionRepositoryBaseline
	displayHistory     []displayHistoryMessage

	Id       string `json:"id"`
	Name     string `json:"name,omitempty"`      // user-assigned label via /rename
	AutoName string `json:"auto_name,omitempty"` // harness-generated; Name outranks it

	CreatedAt            time.Time                  `json:"created_at"`
	UpdatedAt            time.Time                  `json:"updated_at"`
	TaskHandoff          string                     `json:"task_handoff,omitempty"`
	Model                string                     `json:"model"`
	ClaudeAccount        string                     `json:"claude_account,omitempty"`
	ClaudeTranscriptPath string                     `json:"claude_transcript_path,omitempty"`
	ClaudeSessionID      string                     `json:"claude_session_id,omitempty"`
	ClaudeHistoryDigest  string                     `json:"claude_history_digest,omitempty"`
	Workspace            string                     `json:"workspace"`
	NoTools              bool                       `json:"no_tools,omitempty"`
	Notebook             *serverapi.NotebookPairing `json:"notebook,omitempty"`
	MainAgent            string                     `json:"main_agent,omitempty"`
	AgentsJSON           string                     `json:"agents_json,omitempty"`
	// Worktree is where the session works after EnterWorktree moved it, which a resume returns to; Workspace stays where it launched.
	Worktree *SessionWorktree `json:"worktree,omitempty"`
	// PermissionMode, Effort, and Allocation record what the session was
	// running with; none of them is recoverable from the messages, and without
	// them a daemon restart re-adopts a read-only session at the user's saved
	// default. A set PermissionMode marks a header that records all three —
	// Effort and Allocation legitimately persist as empty.
	PermissionMode string `json:"permission_mode,omitempty"`
	Effort         string `json:"effort,omitempty"`
	Allocation     string `json:"allocation,omitempty"`
	// RemoteControl records that /rc opened the session to remote drive, so
	// a daemon restart does not silently close it again.
	RemoteControl bool `json:"remote_control,omitempty"`
	// PlanPath is this session's plan file. It rides the header so a resumed
	// session reuses the file it was planning into instead of minting a second.
	PlanPath string `json:"plan_path,omitempty"`
	// Owner is the platform identity (user:<name>@<server>) the session was
	// created under. A session never changes accounts silently: turns are
	// refused while the machine is signed in as someone else, and only an
	// explicit /auth run inside the session re-stamps it.
	Owner string `json:"owner,omitempty"`
	// Set only on subagent transcripts (stored under the parent session's
	// directory): the task label and the agent type that spawned the child.
	Description string `json:"description,omitempty"`
	AgentType   string `json:"agent_type,omitempty"`
	// Depth is the child's nesting level (1 = spawned directly by the session).
	// Children persist flat under the root, so a revived depth>1 child has no way
	// to recover its intermediate parent's narrower scope and is failed safe.
	Depth int `json:"depth,omitempty"`
	// HookIsolation marks a child isolated in a worktree a WorktreeCreate hook made, which revives there as its own.
	HookIsolation bool `json:"hook_isolation,omitempty"`
	// Dismissed marks a child taken off the session's list of subagents; it revives off the list until it runs again.
	Dismissed bool `json:"dismissed,omitempty"`
	// Goal is the session's standing /goal condition. Resume restores it only
	// while it is active or paused; an achieved or cleared one is history.
	Goal  *SessionGoal  `json:"goal,omitempty"`
	Crons []SessionCron `json:"crons,omitempty"`
	// unknown is what the header holds that this binary has no field for, such as another backend's; every save keeps it.
	unknown map[string]json.RawMessage
}

// sessionFields is Session without its JSON methods.
type sessionFields Session

func (s *Session) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, (*sessionFields)(s)); err != nil {
		return err
	}
	unknown, err := jsonkeep.Unknown(data, reflect.TypeFor[sessionFields]())
	s.unknown = unknown
	return err
}

func (s Session) MarshalJSON() ([]byte, error) {
	return jsonkeep.Marshal(sessionFields(s), s.unknown)
}

// SessionGoal preserves a goal's condition, state and permission origin across runs.
type SessionGoal struct {
	Condition string `json:"condition"`
	State     string `json:"state"`
	Remote    *bool  `json:"remote,omitempty"`
}

// SessionMessage is a single message entry in the session JSONL file.
type SessionMessage struct {
	Usage           *SessionUsage              `json:"usage,omitempty"`
	Type            string                     `json:"type"` // "session", "message", "compaction", "skill_activation", "retained_context", "decision", "instructions", "repository_baseline", "usage", "turn", "recap"
	Session         *Session                   `json:"session,omitempty"`
	Message         *parallelworks.ChatMessage `json:"message,omitempty"`
	Compaction      *SessionCompaction         `json:"compaction,omitempty"`
	SkillActivation *SessionSkillActivation    `json:"skillActivation,omitempty"`
	Retained        *SessionRetained           `json:"retained,omitempty"`
	Decision        *serverapi.ToolDecision    `json:"decision,omitempty"`
	Instructions    *SessionInstructions       `json:"instructions,omitempty"`
	// RepositoryBaseline is what the workspace's repository names for git to run, as the session last accepted it.
	RepositoryBaseline *SessionRepositoryBaseline `json:"repositoryBaseline,omitempty"`
	// TurnEnd is the line of the turn this message ended.
	TurnEnd *serverapi.TurnEnd `json:"turnEnd,omitempty"`
	// Recap is the session recap written after this message.
	Recap string `json:"recap,omitempty"`
	// ReasoningMs is how long the message's reasoning took.
	ReasoningMs int64     `json:"reasoningMs,omitempty"`
	Timestamp   time.Time `json:"timestamp"`
	// IsCompactSummary marks a synthetic summary injected by compaction; it has Role "user" but is not a message the user sent.
	IsCompactSummary bool `json:"isCompactSummary,omitempty"`
	// SkillActivationMarker authenticates a slash-expanded user message against
	// its structured activation record; ordinary user messages leave it empty.
	SkillActivationMarker string `json:"skillActivationMarker,omitempty"`
	// SkillActivationName lets lifecycle scrubbing identify tool-result
	// activations even after the SDK message's local metadata is serialized.
	SkillActivationName string `json:"skillActivationName,omitempty"`
	// SkillActivations identifies activation envelopes preserved inside a
	// compacted summary so later lifecycle changes can remove exact bodies.
	SkillActivations []SessionSkillActivation `json:"skillActivations,omitempty"`
	// SkillInvocation is the original slash text shown in history and previews;
	// Message still contains the expanded prompt sent to the model.
	SkillInvocation string `json:"skillInvocation,omitempty"`
	// Author is the platform username that typed a user-role message; empty for
	// harness- or model-authored ones, so future multi-user sessions can tell
	// people apart.
	Author string `json:"author,omitempty"`
	// Pastes locate the saved pastes expanded into a user message, so it can be
	// shown as typed; Message still holds what the model got.
	Pastes      []pasteRecord `json:"pastes,omitempty"`
	DisplayKind string        `json:"displayKind,omitempty"`
	TurnId      string        `json:"turnId,omitempty"`
	// ReplyID ties a reply's records written as its calls started; ReplyPart marks one a later record continues.
	ReplyID    string   `json:"replyId,omitempty"`
	ReplyPart  bool     `json:"replyPart,omitempty"`
	ReplyOrder []string `json:"replyOrder,omitempty"`
}

// SessionRetained is one thing the user said or answered, kept for the automatic reviewer past compaction; Reset starts the set over, as after a rewind.
type SessionRetained struct {
	Reset    bool   `json:"reset,omitempty"`
	Answer   bool   `json:"answer,omitempty"`
	Order    int    `json:"order"`
	Source   string `json:"source,omitempty"`
	Text     string `json:"text,omitempty"`
	Question string `json:"question,omitempty"`
	Reply    string `json:"reply,omitempty"`
	Complete bool   `json:"complete,omitempty"`
}

// AppendRetained records what the reviewer keeps of what the user said.
func AppendRetained(sessionId string, records ...SessionRetained) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	return appendJSONL(path, retainedEntries(records)...)
}

func retainedEntries(records []SessionRetained) []any {
	now := time.Now()
	entries := make([]any, len(records))
	for i := range records {
		entries[i] = SessionMessage{Type: "retained_context", Retained: &records[i], Timestamp: now}
	}
	return entries
}

// AppendDecision records who answered a tool call's approval.
func AppendDecision(sessionId string, d serverapi.ToolDecision) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	return appendJSONL(path, SessionMessage{Type: "decision", Decision: &d, Timestamp: d.At})
}

func appendTurnEnd(sessionId string, te serverapi.TurnEnd) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	return appendJSONL(path, SessionMessage{Type: "turn", TurnEnd: &te, Timestamp: te.EndedAt})
}

func appendRecap(sessionId, text string) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	return appendJSONL(path, SessionMessage{Type: "recap", Recap: text, Timestamp: time.Now()})
}

// SessionInstructions is a workspace's AGENTS.md files as the session first read them.
type SessionInstructions struct {
	Workspace string `json:"workspace"`
	Text      string `json:"text"`
}

// SessionRepositoryBaseline is what the workspace's repository named for git to run when the session started, with what it accepted since.
type SessionRepositoryBaseline struct {
	Programs []repositoryProgram `json:"programs"`
}

// AppendRepositoryBaseline records the whole baseline; the last line wins.
func AppendRepositoryBaseline(sessionId string, programs []repositoryProgram) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	return appendJSONL(path, SessionMessage{Type: "repository_baseline", RepositoryBaseline: &SessionRepositoryBaseline{Programs: programs}, Timestamp: time.Now()})
}

// AppendInstructions records the AGENTS.md files a session read, so a resume keeps that copy.
func AppendInstructions(sessionId string, snapshots ...SessionInstructions) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	now := time.Now()
	entries := make([]any, len(snapshots))
	for i := range snapshots {
		entries[i] = SessionMessage{Type: "instructions", Instructions: &snapshots[i], Timestamp: now}
	}
	return appendJSONL(path, entries...)
}

// LoadRetained replays a session's retained records since its last reset; found is false for a transcript that never wrote one.
func LoadRetained(sessionId string) (records []SessionRetained, found bool, err error) {
	return loadRetainedAsOf(sessionId, time.Time{})
}

// loadRetainedAsOf is LoadRetained for the session as it stood at asOf, when set.
func loadRetainedAsOf(sessionId string, asOf time.Time) (records []SessionRetained, found bool, err error) {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return nil, false, err
	}
	data, err := readSessionFile(path, asOf)
	if err != nil {
		return nil, false, err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if !strings.Contains(line, `"retained_context"`) {
			continue
		}
		var entry SessionMessage
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Type != "retained_context" || entry.Retained == nil {
			continue
		}
		found = true
		if entry.Retained.Reset {
			records = nil
			continue
		}
		records = append(records, *entry.Retained)
	}
	return records, found, nil
}

// SessionCompaction records when a compaction occurred.
type SessionCompaction struct {
	// On a timeline switch even the compacted prefix belongs to the incoming conversation.
	ResetHistory  bool   `json:"resetHistory,omitempty"`
	Summary       string `json:"summary"`
	OriginalCount int    `json:"original_count"`
	// Kept counts the messages after the summary that were already in the
	// transcript before this marker; nil in transcripts that predate it.
	Kept *int `json:"kept,omitempty"`
	// Command is the /compact invocation that asked for it; empty for an automatic compaction.
	Command string `json:"command,omitempty"`
}

// rewindCompaction is the summary of the marker a rewind writes: its messages
// replace the live conversation outright, keeping none of it.
const rewindCompaction = "rewind"

// SessionSkillActivation is a structured record of a skill activation, so
// resume restores active-skill state from these entries instead of scanning
// conversation text that any tool result could forge.
type SessionSkillActivation struct {
	Name        string      `json:"name"`
	Prompt      string      `json:"prompt"`
	Marker      string      `json:"marker,omitempty"`
	Invocation  string      `json:"invocation,omitempty"`
	Dir         string      `json:"dir,omitempty"`
	ContentHash string      `json:"contentHash,omitempty"`
	Source      SkillSource `json:"source,omitempty"`
	Feedback    string      `json:"-"`
}

// SessionSummary is a compact representation for listing sessions.
type SessionSummary struct {
	Id             string    `json:"id"`
	Name           string    `json:"name,omitempty"`
	AutoName       string    `json:"auto_name,omitempty"`
	Model          string    `json:"model"`
	Workspace      string    `json:"workspace"`
	Worktree       string    `json:"worktree,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	Messages       int       `json:"messages"`
	Preview        string    `json:"preview"`
	PermissionMode string    `json:"permission_mode,omitempty"`
	Effort         string    `json:"effort,omitempty"`
	Allocation     string    `json:"allocation,omitempty"`
	RemoteControl  bool      `json:"remote_control,omitempty"`
	InputTokens    int64     `json:"input_tokens,omitempty"`
	OutputTokens   int64     `json:"output_tokens,omitempty"`
	// View is read fresh from its own file on every listing, never cached in
	// the index: changing it does not touch the transcript the index keys on.
	View SessionView `json:"-"`
}

// SessionDir returns the sessions directory, creating it for a writer.
func SessionDir() (string, error) {
	dir, err := sessionDirPath()
	if err != nil {
		return "", fmt.Errorf("get state dir: %w", err)
	}
	if err := appdirs.EnsureDir(dir); err != nil {
		return "", fmt.Errorf("create session dir: %w", err)
	}
	return dir, nil
}

const sessionDirName = "code-sessions"

// sessionDirPath resolves the sessions directory without creating it, for readers and removals.
func sessionDirPath() (string, error) {
	return appdirs.StatePath(sessionDirName)
}

// sessionFilePath resolves a transcript without creating its directory, which appendJSONL makes on the first write.
func sessionFilePath(sessionId string) (string, error) {
	dir, err := sessionDirPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, sessionId+".jsonl"), nil
}

// SubagentSessionId is the compound id storing a child's transcript under its
// parent session's directory. The subdirectory keeps children out of
// ListSessionsAndLeases (which reads only top-level .jsonl files) and ties their
// lifetime to the parent session.
func SubagentSessionId(parentId, taskId string) string {
	return filepath.Join(parentId, "subagents", "agent-"+taskId)
}

// ListSubagentSessionIds returns the task ids with persisted transcripts under
// a parent session, in spawn order.
func ListSubagentSessionIds(parentId string) []string {
	if parentId == "" {
		return nil
	}
	dir, err := sessionDirPath()
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(dir, parentId, "subagents"))
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "agent-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".jsonl"))
	}
	slices.SortFunc(ids, compareTaskIds)
	return ids
}

// sessionFileExists reports whether the session's JSONL file is on disk. A
// non-ErrNotExist stat error is returned so callers can tell "absent" apart
// from "couldn't tell".
func sessionFileExists(sessionId string) (bool, error) {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// randomHex returns n hex-encoded random bytes. Callers rely on uniqueness for
// identity — a lease token collision would let a released holder delete a live
// lease — so it comes from crypto/rand, which fills b entirely and crashes the
// program rather than returning a weaker value.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewSessionId generates a session ID; crypto/rand suffix prevents same-second collisions that would merge JSONL files.
func NewSessionId() string {
	return time.Now().Format("20060102-150405") + "-" + randomHex(4)
}

// CleanupOldSessions deletes session transcripts (and their subagent
// transcripts) untouched within the retention window. Zero or negative keeps
// everything forever — the default; the sweep is opt-in via /settings. keepId
// — the session being resumed — is never swept.
func CleanupOldSessions(retentionDays int, keepId string) {
	dir, entries, err := readSessionDir()
	if err != nil {
		return
	}
	// A session hosted by the daemon can sit past the retention window with an
	// old mtime while it is still live; deleting its transcript from another
	// process would pull the store out from under a running agent. The leases
	// come from the listing already in hand: a second scan would both re-walk
	// the store and, if it failed, read as "no leases" and reclaim live ones.
	leases := leasesIn(dir, entries)
	// Every run leases its session before writing anything, so one killed
	// outright strands a lease with no transcript. That is not a session under
	// any retention policy, just a file every listing has to read, so it goes
	// even when retention is off.
	reclaimOrphanLeases(dir, entries, leases)
	reclaimWriteTemps(dir, entries)
	reclaimUnsavedAttachments()
	if retentionDays <= 0 {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".jsonl")
		// filepath.Join cleans "", "." and ".." so the RemoveAll below would
		// target the store itself (Join(dir, "") == Join(dir, ".") == dir) or its
		// parent (Join(dir, "..")); a stray dot-named transcript must never be able
		// to wipe the whole store.
		if id == keepId || slices.Contains([]string{"", ".", ".."}, id) {
			continue
		}
		if lease, held := leases[id]; held && !lease.stale() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		// Re-read, not just the snapshot above: a session adopted after the scan
		// has a lease but an mtime the adoption has not touched yet, and trusting
		// the stale snapshot would delete the transcript under its running agent.
		if leaseHeldNow(dir, id) {
			continue
		}
		_ = removeSessionFiles(dir, id)
	}
	// A dir without its transcript is unreachable by the pass above (a sweep
	// killed between deletes); reclaim it once it ages out. The lease guard
	// matters here too: a live session's transcript write is lazy and
	// best-effort, so its subagent tree can exist with no top-level file while
	// its detached children are still writing under it.
	for _, e := range entries {
		if !e.IsDir() || e.Name() == keepId {
			continue
		}
		if lease, held := leases[e.Name()]; held && !lease.stale() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name()+".jsonl")); err == nil {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		// Re-read like the transcript pass: a session adopted after the scan can
		// hold a fresh lease while its lazy transcript write has not landed, and
		// its detached children are writing under this very dir.
		if leaseHeldNow(dir, e.Name()) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}

// writeTempStaleAfter is how long a writeFileAtomic temp file has to sit before
// it is treated as abandoned rather than as a publish still in flight.
const writeTempStaleAfter = time.Hour

// reclaimWriteTemps removes writeFileAtomic scratch files a killed process left
// between create and rename. Nothing else ever matches them — a
// ".<id>.lease.pw-tmp-1234" is not a ".lease" — so with a lease heartbeat
// publishing one every 20 seconds per live session they would accumulate for
// good, and every listing scans past them.
func reclaimWriteTemps(dir string, entries []os.DirEntry) {
	cutoff := time.Now().Add(-writeTempStaleAfter)
	for _, e := range entries {
		if e.IsDir() || !isWriteTempName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
}

// sweptTempDirs remembers directories this process already swept for abandoned
// scratch files. The leak source is an earlier killed process (this one removes
// its own temps on every error path), so once per directory is enough — a
// per-write sweep would put a full ReadDir on every Write/Edit tool call.
var sweptTempDirs sync.Map

// reclaimStaleSiblingTemps removes abandoned writeFileAtomic scratch files
// around one target path, for writes into directories no store sweep ever
// visits (the user's workspace). The age guard keeps a concurrent writer's
// in-flight temp safe.
func reclaimStaleSiblingTemps(path string) {
	dir := filepath.Dir(path)
	if _, swept := sweptTempDirs.LoadOrStore(dir, struct{}{}); swept {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	reclaimWriteTemps(dir, entries)
}

// writeTempMarker brands writeFileAtomic's scratch files so the reclaim sweeps
// can recognize them. A bare ".<name>-<digits>" shape would also match files
// this code has no claim on — a user's ".config-2" next to a "config" target.
const writeTempMarker = ".pw-tmp-"

// isWriteTempName matches writeFileAtomic's scratch shape — os.CreateTemp
// appends a random decimal run to ".<basename>.pw-tmp-".
func isWriteTempName(name string) bool {
	_, random, ok := strings.CutLast(name, writeTempMarker)
	if !strings.HasPrefix(name, ".") || !ok {
		return false
	}
	return random != "" && strings.IndexFunc(random, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

// reclaimOrphanLeases removes lease files whose transcript is gone and whose
// holder is no longer live.
func reclaimOrphanLeases(dir string, entries []os.DirEntry, leases map[string]*SessionLease) {
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".lease") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".lease")
		if lease, held := leases[id]; held && !lease.stale() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, id+".jsonl")); err == nil {
			continue
		}
		// Re-read like the retention passes: an adoption landing after the scan
		// holds a fresh lease while its transcript write is still lazy, and
		// trusting the snapshot would delete the live lease out from under it.
		if leaseHeldNow(dir, id) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
}

// sweepStateDirTemps reclaims writeFileAtomic scratch files in the state dir
// root (hook-trust records land there), which no session-store sweep visits.
func sweepStateDirTemps() {
	dir, err := appdirs.StatePath()
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	reclaimWriteTemps(dir, entries)
}

// leaseHeldNow re-reads a session's lease at decision time and reports whether
// it must be treated as held: fresh, unreadable — "cannot determine the
// holder" never licenses deleting files an adoption may be writing — or this
// process's own. The heartbeat deliberately survives lease-write failures, so
// on a flapping store a lease the daemon itself holds can age past the stale
// window while its session is still running; freshness alone would let the
// daemon's own sweep delete that transcript out from under its agent.
func leaseHeldNow(dir, id string) bool {
	lease, err := readLeaseFile(filepath.Join(dir, id+".lease"))
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	return !lease.stale() || lease.sameProcess()
}

// sessionAttachmentCaches holds per-session cache directories reclaimed with the transcript.
var sessionAttachmentCaches = []string{"code-images", "code-pastes", "code-claude"}

// unsavedAttachmentsStaleAfter is how long pastes made before a session had an
// id are kept; nothing resumable refers to them.
const unsavedAttachmentsStaleAfter = 24 * time.Hour

func removeSessionAttachments(id string) error {
	// Join cleans "", "." and "..", which would target the cache root or above.
	if slices.Contains([]string{"", ".", ".."}, id) || strings.ContainsRune(id, filepath.Separator) {
		return nil
	}
	for _, cache := range sessionAttachmentCaches {
		dir, err := appdirs.CachePath(cache, id)
		if err != nil {
			return err
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}

func reclaimUnsavedAttachments() {
	for _, cache := range sessionAttachmentCaches {
		dir, err := appdirs.CachePath(cache, "unsaved")
		if err != nil {
			continue
		}
		if info, err := os.Stat(dir); err == nil && time.Since(info.ModTime()) > unsavedAttachmentsStaleAfter {
			_ = os.RemoveAll(dir)
		}
	}
}

// removeSessionFiles deletes one session's subagent transcripts, attachments,
// transcript, lease, and view. The transcript goes last: the retention sweep is
// keyed on it, so dying between deletes must leave it for a retry, not an
// unreachable orphaned dir.
func removeSessionFiles(dir, id string) error {
	if err := os.RemoveAll(filepath.Join(dir, id)); err != nil {
		return err
	}
	if err := removeSessionAttachments(id); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, id+".jsonl")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Remove(filepath.Join(dir, id+".lease")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Remove(filepath.Join(dir, id+sessionViewSuffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

var chmodTemp = (*os.File).Chmod

// writeFileAtomic publishes data through a temp file in the same directory, so
// a reader (possibly on another host over a shared filesystem) never sees a
// torn record.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := fsutil.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+writeTempMarker, perm)
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return cleanup(err)
	}
	// Only a mode the umask narrowed needs a chmod; where it is refused, as GPFS and some FUSE mounts do, that narrower mode stands.
	if info, err := tmp.Stat(); err != nil || info.Mode().Perm() != perm {
		if err := chmodTemp(tmp, perm); err != nil && (info == nil || info.Mode().Perm()&^perm != 0) {
			return cleanup(err)
		}
	}
	// Rename is ordered against the data only after a flush; without this a
	// crash can publish an empty lease, which reads as "no lease" and lets
	// another host adopt a session that is still running.
	if err := tmp.Sync(); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// fileStamp identifies a session file's on-disk version for cache validation.
type fileStamp struct {
	size  int64
	mtime time.Time
}

func statSessionFile(sessionId string) (fileStamp, bool) {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return fileStamp{}, false
	}
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, false
	}
	return fileStamp{size: info.Size(), mtime: info.ModTime()}, true
}

// TouchSession refreshes a session file's mtime so adopting an old session
// (resume) restarts its retention clock; children ride the parent's file.
func TouchSession(sessionId string) {
	if path, err := sessionFilePath(sessionId); err == nil {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
	}
}

// RenameSession relabels a saved session by id. Headers are append-only and
// last-write-wins on load, so this appends a fresh header; UpdatedAt is left
// untouched so a rename doesn't reorder the list.
func RenameSession(id, name string) error {
	session, _, _, _, err := loadSessionEntries(id)
	if err != nil {
		return err
	}
	session.Name = name
	return SaveSession(session)
}

// SaveSession writes/updates the session header.
func SaveSession(session *Session) error {
	path, err := sessionFilePath(session.Id)
	if err != nil {
		return err
	}

	entry := SessionMessage{
		Type:      "session",
		Session:   session,
		Timestamp: time.Now(),
	}

	return appendJSONL(path, entry)
}

// AppendMessagesBulk writes many messages in one file open, for seeding a
// fork's inherited history without per-message open/close cycles.
func AppendMessagesBulk(sessionId string, msgs []parallelworks.ChatMessage) error {
	return appendMessagesAt(sessionId, msgs, nil)
}

func appendMessagesAt(sessionId string, msgs []parallelworks.ChatMessage, timestamps []time.Time) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	entries := make([]any, len(msgs))
	now := time.Now()
	for i := range msgs {
		at := now
		if i < len(timestamps) {
			at = timestamps[i]
		}
		entries[i] = SessionMessage{
			Type:                  messageEntryType(msgs[i]),
			DisplayKind:           messageDisplayKind(msgs[i]),
			TurnId:                messageTerminalTurnId(msgs[i]),
			Message:               &msgs[i],
			Timestamp:             at,
			SkillActivationMarker: skillActivationMessageMarker(msgs[i]),
			SkillActivationName:   skillActivationMessageName(msgs[i]),
			SkillActivations:      skillActivationMessageRecords(msgs[i]),
			SkillInvocation:       skillInvocationMessageText(msgs[i]),
			TurnEnd:               messageTurnEnd(msgs[i]),
			Recap:                 messageRecap(msgs[i]),
			ReasoningMs:           messageReasoningMs(msgs[i]),
			Pastes:                messagePasteRecords(msgs[i]),
		}
	}
	return appendJSONL(path, entries...)
}

// AppendMessageAs appends a message stamped with the human author's username.
func AppendMessageAs(sessionId string, msg parallelworks.ChatMessage, author string) error {
	return appendMessageEntry(
		sessionId, msg, false,
		skillActivationMessageMarker(msg), skillActivationMessageName(msg), skillInvocationMessageText(msg), author,
	)
}

func appendSkillMessageAs(sessionId string, msg parallelworks.ChatMessage, marker, invocation, author string) error {
	return appendMessageEntry(sessionId, msg, false, marker, skillActivationMessageName(msg), invocation, author)
}

func appendMessageEntry(sessionId string, msg parallelworks.ChatMessage, isCompactSummary bool, skillActivationMarker, skillActivationName, skillInvocation, author string) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	return appendJSONL(path, messageEntry(msg, isCompactSummary, skillActivationMarker, skillActivationName, skillInvocation, author))
}

func messageEntry(msg parallelworks.ChatMessage, isCompactSummary bool, skillActivationMarker, skillActivationName, skillInvocation, author string) SessionMessage {
	return SessionMessage{
		Type:                  messageEntryType(msg),
		DisplayKind:           messageDisplayKind(msg),
		TurnId:                messageTerminalTurnId(msg),
		Message:               &msg,
		Timestamp:             time.Now(),
		IsCompactSummary:      isCompactSummary,
		SkillActivationMarker: skillActivationMarker,
		SkillActivationName:   skillActivationName,
		SkillActivations:      skillActivationMessageRecords(msg),
		SkillInvocation:       skillInvocation,
		Author:                author,
		TurnEnd:               messageTurnEnd(msg),
		Recap:                 messageRecap(msg),
		ReasoningMs:           messageReasoningMs(msg),
		Pastes:                messagePasteRecords(msg),
	}
}

// appendReplyRecord writes a part of a streaming reply, or with part false its closing record.
func appendReplyRecord(sessionId string, msg parallelworks.ChatMessage, replyID string, part bool, order []string) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	entry := messageEntry(msg, false, "", "", "", "")
	entry.ReplyID, entry.ReplyPart, entry.ReplyOrder = replyID, part, order
	return appendJSONL(path, entry)
}

// PersistCompaction writes the compaction marker, then the live activation
// records before the surviving history. Both must follow the marker, and the
// record-first order makes a partial write fail closed: resume ignores an
// activation whose authenticated envelope never landed.
func PersistCompaction(sessionId string, compacted []parallelworks.ChatMessage, marker SessionCompaction, activations []SessionSkillActivation) {
	_ = persistHistory(sessionId, compacted, marker, activations, nil, nil)
}

func transcriptEntry(msg parallelworks.ChatMessage, originals []SessionMessage, i int) SessionMessage {
	entry := messageEntry(msg, isCompactSummaryMessage(msg), skillActivationMessageMarker(msg), skillActivationMessageName(msg), skillInvocationMessageText(msg), "")
	// A branch cuts child transcripts at the original message, not when the parent was restored.
	if i < len(originals) && entry.DisplayKind == originals[i].DisplayKind && sameKeptMessage(entry, originals[i]) {
		entry.Timestamp = originals[i].Timestamp
	}
	return entry
}

func persistHistory(sessionId string, compacted []parallelworks.ChatMessage, marker SessionCompaction, activations []SessionSkillActivation, original *savedTimeline, retained []SessionRetained) error {
	if sessionId == "" {
		return nil
	}
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}
	kept := 0
	for _, msg := range compacted {
		if msg.Role != "system" && !isCompactSummaryMessage(msg) && messageDisplayKind(msg) == "" {
			kept++
		}
	}
	marker.Kept = &kept
	// A failed append must not leave a new retained set attached to the old history.
	entries := append(retainedEntries(retained), SessionMessage{Type: "compaction", Compaction: &marker, Timestamp: time.Now()})
	var originals []SessionMessage
	if original != nil {
		originals = original.Transcript
		if marker.ResetHistory {
			for _, entry := range original.Prefix {
				entries = append(entries, entry)
			}
		}
	}
	for i := range activations {
		entries = append(entries, SessionMessage{Type: "skill_activation", SkillActivation: &activations[i], Timestamp: time.Now()})
	}
	for i, msg := range dropLeadingSystem(compacted) {
		if msg.Role != "system" {
			entries = append(entries, transcriptEntry(msg, originals, i))
		}
	}
	return appendJSONL(path, entries...)
}

// appendSkillActivation records a skill activation as a structured entry;
// a later record for the same name supersedes earlier ones on load.
func appendSkillActivation(sessionId string, activation SessionSkillActivation) {
	if sessionId == "" {
		return
	}
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return
	}
	_ = appendJSONL(path, SessionMessage{
		Type:            "skill_activation",
		SkillActivation: &activation,
		Timestamp:       time.Now(),
	})
}

// AppendCompaction records a compaction event.
func AppendCompaction(sessionId string, compaction SessionCompaction) error {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return err
	}

	entry := SessionMessage{
		Type:       "compaction",
		Compaction: &compaction,
		Timestamp:  time.Now(),
	}

	return appendJSONL(path, entry)
}

// errNoSessionHeader marks a transcript with neither a header nor a parseable
// message — a torn first write. The session cannot be adopted, only deleted,
// and the daemon maps it to a client error rather than a store failure.
var errNoSessionHeader = errors.New("session file has no header")

// loadSessionEntries reads the session header and the surviving message entries
// (those after the last compaction), preserving each entry's flags. hasContent
// reports whether the file ever held a message or compaction line — surviving
// entries alone can't distinguish an untouched stub from a file whose tail is a
// compaction marker.
func loadSessionEntries(sessionId string) (*Session, []SessionMessage, []SessionSkillActivation, bool, error) {
	return readSessionEntries(sessionId, nil)
}

// lastSessionHeader is the header the session's file ends with, read without decoding its
// messages, which are nearly all of a long session's file. Nil for a file that holds none,
// where loadSessionEntries makes one up or refuses the file.
func lastSessionHeader(sessionId string) (*Session, error) {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read session file: %w", err)
	}
	var header *Session
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		// A header's type is the JSON string "session", so a line without it is none.
		if !bytes.Contains(line, []byte(`"session"`)) {
			continue
		}
		var entry SessionMessage
		if json.Unmarshal(line, &entry) == nil && entry.Type == "session" {
			header = entry.Session
		}
	}
	return header, nil
}

// compactionLog keeps what each compaction took out of the live conversation, so a transcript still reads from the start.
type compactionLog struct {
	spans []compactedSpan
	// A branch can resume inside an earlier span; ordinary readers only need its visible messages.
	keepContext bool
	reset       bool
	// skip counts the opening summary and kept copies, which the last span already shows.
	skip int
}

type compactedSpan struct {
	messages    []SessionMessage
	marker      SessionCompaction
	lead        []SessionMessage
	activations []SessionSkillActivation
}

// readSessionEntries is loadSessionEntries that, given compacted, also fills it in.
func readSessionEntries(sessionId string, compacted *compactionLog) (*Session, []SessionMessage, []SessionSkillActivation, bool, error) {
	return readSessionEntriesAsOf(sessionId, compacted, time.Time{})
}

// readSessionEntriesAsOf is readSessionEntries for the session as it stood at asOf, when set.
func readSessionEntriesAsOf(sessionId string, compacted *compactionLog, asOf time.Time) (*Session, []SessionMessage, []SessionSkillActivation, bool, error) {
	path, err := sessionFilePath(sessionId)
	if err != nil {
		return nil, nil, nil, false, err
	}

	data, err := readSessionFile(path, asOf)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("read session file: %w", err)
	}

	p := newSessionParse(sessionId, compacted)
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		p.add(line)
	}
	p.flushReply()
	if compacted != nil {
		compacted.skip = p.settle(p.messages)
	}
	activations := p.activations
	if compacted == nil || !compacted.keepContext {
		activations = latestActivationsPerName(activations)
	}

	session := p.session
	if session == nil {
		if !p.hasContent {
			return nil, nil, nil, false, errNoSessionHeader
		}
		// A failed or interrupted header write must not strand the transcript;
		// synthesize a header so the session stays loadable and listed. The file
		// mtime is the best available stand-in for both timestamps.
		session = &Session{Id: sessionId}
		if info, err := os.Stat(path); err == nil {
			session.CreatedAt = info.ModTime()
			session.UpdatedAt = info.ModTime()
		}
	}

	session.usageRecords = p.usageRecords
	session.decisions, session.instructions, session.repositoryBaseline = p.decisions, p.instructions, p.repositoryBaseline
	session.displayHistory = displayHistoryFromEntries(p.messages)
	return session, p.messages, activations, p.hasContent, nil
}

// sessionParse is readSessionEntries' reading of a session file, a line at a time, so a reader that
// keeps one can read on from where it stopped once the file has grown.
type sessionParse struct {
	sessionId          string
	compacted          *compactionLog
	session            *Session
	usageRecords       []SessionUsage
	seenUsage          map[string]bool
	messages           []SessionMessage
	activations        []SessionSkillActivation
	decisions          map[string]serverapi.ToolDecision
	instructions       map[string]string
	repositoryBaseline *SessionRepositoryBaseline
	hasContent         bool
	// A segment opens with its compaction's summary and copies of what it kept, which the span before shows.
	// A marker older than Kept leaves the count to infer.
	kept     int
	keptFrom []SessionMessage
	// reply holds parts until their closing record; a file cut short keeps them as the reply.
	reply *SessionMessage
	// replyResults are results written as their calls finished, before the reply they answer closed.
	replyResults []SessionMessage
}

func newSessionParse(sessionId string, compacted *compactionLog) *sessionParse {
	return &sessionParse{sessionId: sessionId, compacted: compacted, seenUsage: map[string]bool{}}
}

func (p *sessionParse) lead(segment []SessionMessage) int {
	if len(segment) == 0 || !isCompactSummaryMessage(*segment[0].Message) {
		return 0
	}
	n := p.kept
	if p.keptFrom != nil {
		n = keptByContent(p.keptFrom, segment)
	}
	for i := 1; i < len(segment) && n > 0; i++ {
		if segment[i].DisplayKind == "" {
			n--
		}
		if n == 0 {
			return i + 1
		}
	}
	if n > 0 {
		return len(segment)
	}
	return 1
}

// settle moves a turn line or recap that lands on a skipped kept copy to the original, in the last span.
func (p *sessionParse) settle(segment []SessionMessage) int {
	var shown []SessionMessage
	if spans := p.compacted.spans; len(spans) > 0 {
		shown = spans[len(spans)-1].messages
	}
	return p.settleOnto(shown, segment)
}

// settleOnto is settle onto shown, the last span's messages or a copy of them.
func (p *sessionParse) settleOnto(shown, segment []SessionMessage) int {
	n := p.lead(segment)
	if n < 2 || len(shown) == 0 {
		return n
	}
	copies := conversationEntries(segment[1:n])
	for i, j := len(shown)-1, len(copies)-1; i >= 0 && j >= 0; i-- {
		if shown[i].DisplayKind != "" {
			continue
		}
		shown[i].TurnEnd = cmp.Or(shown[i].TurnEnd, copies[j].TurnEnd)
		shown[i].Recap = cmp.Or(shown[i].Recap, copies[j].Recap)
		j--
	}
	return n
}

func (p *sessionParse) add(line []byte) {
	if len(line) == 0 {
		return
	}
	var entry SessionMessage
	if err := json.Unmarshal(line, &entry); err != nil {
		return // skip malformed lines
	}

	switch entry.Type {
	case "usage":
		if entry.Usage != nil && entry.Usage.SessionID == p.sessionId && entry.Usage.RequestID != "" && !p.seenUsage[entry.Usage.RequestID] {
			p.seenUsage[entry.Usage.RequestID] = true
			p.usageRecords = append(p.usageRecords, *entry.Usage)
			p.hasContent = true
		}
	case "session":
		p.session = entry.Session
	case "message", "display":
		if entry.Message != nil {
			if entry.Type == "message" {
				var held bool
				if entry, held = p.joinReply(entry); held {
					p.hasContent = true
					break
				}
			}
			p.messages = placeResult(p.messages, entry)
			// A session that holds only lines about itself, such as a hook's warning on load, holds nothing anyone put there.
			p.hasContent = p.hasContent || !noticeKind(entry.DisplayKind)
		}
	case "compaction":
		p.flushReply()
		// On compaction, the entries after it are the preserved ones. Reset
		// messages and activations to just keep what follows; PersistCompaction
		// re-appends the live activations so skills stay active across compaction.
		// (Older files without re-appended records lose activation state here,
		// which fails closed: the skill just needs re-invoking.)
		switch c := entry.Compaction; {
		case p.compacted == nil || c == nil:
		case c.ResetHistory:
			p.compacted.spans, p.compacted.reset = nil, true
			p.kept, p.keptFrom = 0, nil
		case c.Summary == rewindCompaction:
			// A rewind into what the last compaction kept takes those messages out of its span.
			if c.Kept == nil || len(p.compacted.spans) == 0 {
				break
			}
			if p.keptFrom != nil {
				p.kept, p.keptFrom = keptByContent(p.keptFrom, p.messages), nil
			}
			if *c.Kept < p.kept {
				last := &p.compacted.spans[len(p.compacted.spans)-1]
				cut := len(last.messages)
				for removed := 0; cut > 0 && removed < p.kept-*c.Kept; {
					cut--
					if last.messages[cut].DisplayKind == "" {
						removed++
					}
				}
				last.messages = last.messages[:cut]
				p.kept = *c.Kept
			}
		default:
			skip := p.settle(p.messages)
			span := compactedSpan{messages: p.messages[skip:], marker: *c}
			if p.compacted.keepContext {
				span.lead, span.activations = p.messages[:skip], p.activations
			}
			p.compacted.spans = append(p.compacted.spans, span)
			if c.Kept != nil {
				p.kept, p.keptFrom = *c.Kept, nil
			} else {
				p.keptFrom = p.messages
			}
		}
		p.messages = nil
		p.activations = nil
		p.hasContent = true
	case "skill_activation":
		if entry.SkillActivation != nil {
			p.activations = append(p.activations, *entry.SkillActivation)
		}
	case "turn":
		p.flushReply()
		if entry.TurnEnd != nil && len(p.messages) > 0 {
			p.messages[len(p.messages)-1].TurnEnd = entry.TurnEnd
		}
	case "recap":
		p.flushReply()
		if entry.Recap != "" && len(p.messages) > 0 {
			p.messages[len(p.messages)-1].Recap = entry.Recap
		}
	case "decision":
		if entry.Decision != nil {
			if p.decisions == nil {
				p.decisions = map[string]serverapi.ToolDecision{}
			}
			p.decisions[entry.Decision.CallId] = *entry.Decision
		}
	case "instructions":
		if in := entry.Instructions; in != nil {
			if p.instructions == nil {
				p.instructions = map[string]string{}
			}
			if _, ok := p.instructions[in.Workspace]; !ok {
				p.instructions[in.Workspace] = in.Text
			}
		}
	case "repository_baseline":
		if entry.RepositoryBaseline != nil {
			p.repositoryBaseline = entry.RepositoryBaseline
		}
	}
}

// joinReply holds a reply's parts and returns them joined at its closing record.
func (p *sessionParse) joinReply(entry SessionMessage) (SessionMessage, bool) {
	if p.reply != nil && entry.ReplyID == "" && answers(*p.reply.Message, entry) {
		p.replyResults = append(p.replyResults, entry)
		return entry, true
	}
	if p.reply != nil && p.reply.ReplyID != entry.ReplyID {
		p.flushReply()
	}
	if entry.ReplyID == "" {
		return entry, false
	}
	if entry.ReplyPart {
		if p.reply == nil {
			p.reply = &entry
			return entry, true
		}
		joined := joinReplyRecords(*p.reply, entry, nil)
		p.reply = &joined
		return entry, true
	}
	if p.reply == nil {
		return entry, false
	}
	joined := joinReplyRecords(*p.reply, entry, entry.ReplyOrder)
	p.reply = &joined
	p.flushReply()
	return joined, true
}

// flushReply keeps the parts of a reply whose closing record never came as the reply.
func (p *sessionParse) flushReply() {
	if p.reply == nil {
		return
	}
	reply := *p.reply
	p.reply = nil
	p.messages = append(p.messages, reply)
	for _, result := range p.replyResults {
		p.messages = placeResult(p.messages, result)
	}
	p.replyResults = nil
	p.hasContent = true
}

// answers reports whether entry is the result of one of reply's calls.
func answers(reply parallelworks.ChatMessage, entry SessionMessage) bool {
	msg := entry.Message
	if entry.Type != "message" || msg.Role != "tool" || msg.ToolCallID == nil {
		return false
	}
	return slices.ContainsFunc(reply.ToolCalls, func(tc parallelworks.ToolCall) bool { return toolUseID(tc) == *msg.ToolCallID })
}

// placeResult puts a result written as its call finished back in its call's place, as the conversation recorded it.
func placeResult(messages []SessionMessage, entry SessionMessage) []SessionMessage {
	msg := entry.Message
	if entry.Type != "message" || msg.Role != "tool" || msg.ToolCallID == nil {
		return append(messages, entry)
	}
	reply := len(messages) - 1
	for reply >= 0 && (messages[reply].DisplayKind != "" || messages[reply].Message.Role == "tool") {
		reply--
	}
	if reply < 0 || messages[reply].Message.Role != "assistant" {
		return append(messages, entry)
	}
	place := map[string]int{}
	for i, tc := range messages[reply].Message.ToolCalls {
		place[toolUseID(tc)] = i
	}
	mine, ok := place[*msg.ToolCallID]
	if !ok {
		return append(messages, entry)
	}
	at := len(messages)
	for i := len(messages) - 1; i > reply; i-- {
		if messages[i].DisplayKind != "" {
			continue
		}
		id := messages[i].Message.ToolCallID
		if id == nil {
			break
		}
		if theirs, ok := place[*id]; !ok || theirs < mine {
			break
		}
		at = i
	}
	return slices.Insert(messages, at, entry)
}

// joinReplyRecords joins text and calls in order, taking the rest from next.
func joinReplyRecords(first, next SessionMessage, order []string) SessionMessage {
	message := *next.Message
	message.Content = contentText(first.Message.Content) + contentText(next.Message.Content)
	calls := append(slices.Clone(first.Message.ToolCalls), next.Message.ToolCalls...)
	if len(order) > 0 {
		byID := map[string]parallelworks.ToolCall{}
		for _, tc := range calls {
			byID[callKey(tc)] = tc
		}
		calls = calls[:0:0]
		for _, id := range order {
			if tc, ok := byID[id]; ok {
				calls = append(calls, tc)
			}
		}
	}
	message.ToolCalls = calls
	if len(message.ToolCalls) == 0 {
		message.ToolCalls = nil
	}
	joined := next
	joined.Message = &message
	if next.ReplyPart {
		joined.Timestamp = first.Timestamp
	}
	return joined
}

// keptByContent infers how many of before's last messages a compaction wrote
// again after its summary, for markers that predate SessionCompaction.Kept.
func keptByContent(before, after []SessionMessage) int {
	before, after = conversationEntries(before), conversationEntries(after)
	if len(after) > 0 && isCompactSummaryMessage(*after[0].Message) {
		after = after[1:]
	}
	for k := min(len(before), len(after)); k > 0; k-- {
		if slices.EqualFunc(before[len(before)-k:], after[:k], sameKeptMessage) {
			return k
		}
	}
	return 0
}

// sameKeptMessage compares what compaction leaves of a message it keeps: it
// prunes tool output and strips images, but keeps roles, call ids and text.
func sameKeptMessage(a, b SessionMessage) bool {
	x, y := a.Message, b.Message
	if x.Role != y.Role || !samePtr(x.ToolCallID, y.ToolCallID) ||
		!slices.EqualFunc(x.ToolCalls, y.ToolCalls, func(p, q parallelworks.ToolCall) bool { return samePtr(p.ID, q.ID) }) {
		return false
	}
	if x.Role == "tool" {
		return true
	}
	s, sok := x.Content.(string)
	t, tok := y.Content.(string)
	return !sok || !tok || s == t
}

func samePtr[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

// latestActivationsPerName keeps only each skill's most recent activation
// (ordered by last occurrence) and caps the result at maxActiveSkillPrompts,
// so a long or externally edited activation log can't bloat resume replay.
func latestActivationsPerName(activations []SessionSkillActivation) []SessionSkillActivation {
	if len(activations) == 0 {
		return activations
	}
	seen := make(map[string]bool, len(activations))
	deduped := make([]SessionSkillActivation, 0, len(activations))
	for _, act := range slices.Backward(activations) {
		if seen[act.Name] {
			continue
		}
		seen[act.Name] = true
		deduped = append(deduped, act)
	}
	if len(deduped) > maxActiveSkillPrompts {
		deduped = deduped[:maxActiveSkillPrompts]
	}
	// Restore oldest-first activation order after the reverse scan.
	slices.Reverse(deduped)
	return deduped
}

// LoadSession reads all messages and skill activation records from a session file.
func LoadSession(sessionId string) (*Session, []parallelworks.ChatMessage, []SessionSkillActivation, error) {
	return loadSessionAsOf(sessionId, time.Time{})
}

// loadSessionAsOf is LoadSession for the session as it stood at asOf, when set, under its current header.
func loadSessionAsOf(sessionId string, asOf time.Time) (*Session, []parallelworks.ChatMessage, []SessionSkillActivation, error) {
	session, entries, activations, _, err := readSessionEntriesAsOf(sessionId, nil, asOf)
	if err != nil {
		return nil, nil, nil, err
	}
	return session, entriesToMessages(entries), activations, nil
}

// readSessionFile reads a session file; with asOf set, only its headers and the lines written before asOf, so a
// reader racing a writer also leaves out the line it hasn't finished.
func readSessionFile(path string, asOf time.Time) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil || asOf.IsZero() {
		return data, err
	}
	kept, _ := linesBefore(data, asOf)
	return kept, nil
}

// linesBefore keeps a session file's headers, which hold its current settings, and the lines written before asOf;
// existed reports whether any line was.
func linesBefore(data []byte, asOf time.Time) (kept []byte, existed bool) {
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		var entry struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		before := entry.Timestamp.Before(asOf)
		existed = existed || before
		if before || entry.Type == "session" {
			kept = append(append(kept, line...), '\n')
		}
	}
	return kept, existed
}

// entriesToMessages restores the skill markers onto already-parsed entries and
// repairs tool-call pairing left dangling by an interrupt.
func entriesToMessages(entries []SessionMessage) []parallelworks.ChatMessage {
	return entriesToTranscriptMessages(conversationEntries(entries))
}

func entriesToTranscriptMessages(entries []SessionMessage) []parallelworks.ChatMessage {
	return repairToolCallPairing(transcriptMessages(entries))
}

func timedTranscript(entries []SessionMessage) ([]parallelworks.ChatMessage, []time.Time) {
	times := make([]time.Time, len(entries))
	for i := range entries {
		times[i] = entries[i].Timestamp
	}
	return repairToolCallPairingAt(transcriptMessages(entries), times)
}

func transcriptMessages(entries []SessionMessage) []parallelworks.ChatMessage {
	messages := make([]parallelworks.ChatMessage, 0, len(entries))
	for _, entry := range entries {
		message := *entry.Message
		if entry.DisplayKind != "" {
			setMessageProperty(&message, displayKindProperty, entry.DisplayKind)
		}
		markTerminalTurn(&message, entry.TurnId)
		if entry.SkillActivationMarker != "" {
			markSkillActivationMessage(&message, entry.SkillActivationMarker)
		}
		if entry.SkillActivationName != "" {
			markSkillActivationName(&message, entry.SkillActivationName)
		}
		if len(entry.SkillActivations) > 0 {
			markSkillActivationRecords(&message, entry.SkillActivations)
		}
		if entry.SkillInvocation != "" {
			markSkillInvocationMessage(&message, entry.SkillInvocation)
		}
		if entry.TurnEnd != nil {
			markTurnEnd(&message, *entry.TurnEnd)
		}
		if entry.Recap != "" {
			markRecap(&message, entry.Recap)
		}
		if entry.ReasoningMs > 0 {
			markReasoningMs(&message, entry.ReasoningMs)
		}
		markPasteRecords(&message, entry.Pastes)
		messages = append(messages, message)
	}
	return messages
}

// repairToolCallPairing drops unmatched tool calls and orphaned tool results left by a Ctrl+C interrupt, which would cause the API to reject every subsequent request.
func repairToolCallPairing(messages []parallelworks.ChatMessage) []parallelworks.ChatMessage {
	paired, _ := repairToolCallPairingAt(messages, nil)
	return paired
}

func repairToolCallPairingAt(messages []parallelworks.ChatMessage, times []time.Time) ([]parallelworks.ChatMessage, []time.Time) {
	answered := map[string]bool{}
	for _, m := range messages {
		if m.Role == "tool" && m.ToolCallID != nil && *m.ToolCallID != "" {
			answered[*m.ToolCallID] = true
		}
	}

	referenced := map[string]bool{}
	pruned := make([]parallelworks.ChatMessage, 0, len(messages))
	for _, m := range messages {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			kept := make([]parallelworks.ToolCall, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				if tc.ID != nil && answered[*tc.ID] {
					kept = append(kept, tc)
					referenced[*tc.ID] = true
				}
			}
			if len(kept) != len(m.ToolCalls) {
				// Replaying the provider output would put the unmatched calls back.
				m.ResponsesOutput = nil
			}
			m.ToolCalls = kept
		}
		pruned = append(pruned, m)
	}

	out := make([]parallelworks.ChatMessage, 0, len(pruned))
	kept := times[:0]
	for i, m := range pruned {
		if m.Role == "tool" && (m.ToolCallID == nil || !referenced[*m.ToolCallID]) {
			continue
		}
		out = append(out, m)
		if times != nil {
			kept = append(kept, times[i])
		}
	}
	return out, kept
}

// summarizeSession parses one transcript into its listing summary. hidden
// marks header-only files where nothing was ever sent, which stay out of the
// list unless the user explicitly named one.
func summarizeSession(sessionId string) (summary SessionSummary, hidden bool, err error) {
	session, entries, _, hasContent, err := loadSessionEntries(sessionId)
	if err != nil {
		return SessionSummary{}, false, err
	}
	summary, hidden = summarizeEntries(session, entries, hasContent)
	return summary, hidden, nil
}

// withoutImagePlaceholders keeps an image-only prompt's placeholders, so it
// still previews as something rather than as an untitled session.
func withoutImagePlaceholders(s string) string {
	if text := strings.TrimSpace(serverapi.ImagePlaceholderPattern.ReplaceAllString(s, "")); text != "" {
		return text
	}
	return s
}

// summarizeEntries derives the listing summary from already-parsed entries, so
// a caller that also needs the messages doesn't re-read the transcript.
func summarizeEntries(session *Session, entries []SessionMessage, hasContent bool) (summary SessionSummary, hidden bool) {
	var said listedMessages
	for _, entry := range entries {
		said.add(entry)
	}
	var inputTokens, outputTokens int64
	for _, u := range session.usageRecords {
		inputTokens += u.Usage.PromptTokens
		outputTokens += u.Usage.CompletionTokens
	}
	return said.summary(session, inputTokens, outputTokens, hasContent)
}

// listedMessages is what a listing shows of a session's messages: how many the user sent, and
// the first of them.
type listedMessages struct {
	preview         string
	commandFallback string
	sent            int
}

func (l *listedMessages) add(entry SessionMessage) {
	msg := *entry.Message
	if msg.Role != "user" || entry.IsCompactSummary || isCompactSummaryMessage(msg) {
		return
	}
	markPasteRecords(&msg, entry.Pastes)
	s := entry.SkillInvocation
	if s == "" {
		if isInjectedContext(contentText(displayMessage(msg).Content)) {
			return
		}
		s = userVisibleText(msg)
	}
	if isSyntheticUserMessage(s) {
		// A session with no typed prompt at all still previews as
		// "/status" rather than empty.
		if l.commandFallback == "" {
			l.commandFallback = recordedCommandLabel(s)
		}
		return
	}
	l.sent++
	if l.preview == "" && s != "" {
		l.preview = withoutImagePlaceholders(s)
	}
}

func (l *listedMessages) summary(session *Session, inputTokens, outputTokens int64, hasContent bool) (SessionSummary, bool) {
	preview := cmp.Or(l.preview, l.commandFallback)
	// Collapse newlines and indentation into single spaces so a multi-line
	// message reads as one preview line.
	preview = strings.Join(strings.Fields(preview), " ")
	if len(preview) > 80 {
		// ToValidUTF8 drops the rune the byte cut lands inside, so a
		// multi-byte preview truncates without a mojibake tail.
		preview = strings.ToValidUTF8(preview[:80], "") + "..."
	}
	return SessionSummary{
		Id:             session.Id,
		Name:           session.Name,
		AutoName:       session.AutoName,
		Model:          session.Model,
		Workspace:      session.Workspace,
		Worktree:       session.Worktree.root(),
		CreatedAt:      session.CreatedAt,
		UpdatedAt:      session.UpdatedAt,
		Messages:       l.sent,
		Preview:        preview,
		PermissionMode: session.PermissionMode,
		Effort:         session.Effort,
		Allocation:     session.Allocation,
		RemoteControl:  session.RemoteControl,
		InputTokens:    inputTokens,
		OutputTokens:   outputTokens,
	}, !hasContent && session.Name == "" && session.AutoName == ""
}

// ListSessionsAndLeases reads the listing and every lease from one scan, halving the syscalls of the daemon's hottest route on network homes.
func ListSessionsAndLeases() ([]SessionSummary, map[string]*SessionLease, error) {
	dir, entries, err := readSessionDir()
	if err != nil {
		return nil, nil, err
	}
	leases := leasesIn(dir, entries)
	// A leased session's transcript moves every turn, so caching its freshly
	// parsed summary rewrites and fsyncs the whole index on every poll only to
	// miss again on the next one.
	busy := make(map[string]bool, len(leases))
	for id, lease := range leases {
		if !lease.stale() {
			busy[id] = true
		}
	}
	summaries, err := summarize(dir, entries, busy)
	if err != nil {
		return nil, nil, err
	}
	views := viewsIn(dir, entries)
	for i := range summaries {
		summaries[i].View = views[summaries[i].Id]
	}
	return summaries, leases, nil
}

func readSessionDir() (string, []os.DirEntry, error) {
	dir, err := sessionDirPath()
	if err != nil {
		return "", nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return dir, nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("read session dir: %w", err)
	}
	return dir, entries, nil
}

// summarize builds the listing, serving unchanged transcripts from the index.
// busy names sessions whose fresh parse is not worth caching (their stamp will
// have moved by the next call); they are summarized but never stored. The
// parses run outside the index lock, as in cachedSummary: held across them, a
// cold index would serialize every listing and detail request behind the
// largest session's parse. Concurrent listings may then parse the same session
// twice and last-write the index, which its own header licenses — the index is
// derived state whose lost updates only cost a re-parse.
func summarize(dir string, entries []os.DirEntry, busy map[string]bool) ([]SessionSummary, error) {
	sessionIndexMu.Lock()
	idx := loadSessionIndex(dir)
	sessionIndexMu.Unlock()
	fresh := map[string]sessionIndexEntry{}

	var summaries []SessionSummary
	live := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}

		sessionId := strings.TrimSuffix(entry.Name(), ".jsonl")
		info, err := entry.Info()
		if err != nil {
			continue
		}
		live[sessionId] = true

		if cached, ok := idx.Entries[sessionId]; ok && cached.Size == info.Size() && cached.MtimeNs == info.ModTime().UnixNano() {
			if !cached.Hidden {
				summaries = append(summaries, cached.Summary)
			}
			continue
		}
		// Busy sessions never reach the disk index, so without the in-process
		// memo every listing re-parses exactly the transcripts being worked in.
		if busy[sessionId] {
			if cached, ok := memoSummary(sessionId, info.Size(), info.ModTime().UnixNano()); ok {
				if !cached.Hidden {
					summaries = append(summaries, cached.Summary)
				}
				continue
			}
		}

		// Only a session at work is read from where its last read ended: what goes into
		// the index on disk comes from the whole transcript.
		var summary SessionSummary
		var hidden bool
		if busy[sessionId] {
			summary, hidden, err = foldedSummary(sessionId)
		} else {
			forgetFold(sessionId)
			summary, hidden, err = summarizeSession(sessionId)
		}
		if err != nil {
			continue
		}
		entry := sessionIndexEntry{
			Summary: summary,
			Hidden:  hidden,
			Size:    info.Size(),
			MtimeNs: info.ModTime().UnixNano(),
		}
		if busy[sessionId] {
			storeMemoSummary(sessionId, entry)
		} else {
			fresh[sessionId] = entry
		}
		if !hidden {
			summaries = append(summaries, summary)
		}
	}
	pruneMemoSummaries(live)

	// A fully-cached listing with nothing to prune skips the write-back — and
	// with it a second full load-and-parse of the index on the daemon's hottest
	// route. Prune detection uses the already-loaded idx: a concurrent lister
	// that pruned first only makes this one skip, which the derived-state
	// contract allows.
	pruneNeeded := false
	for id := range idx.Entries {
		if !live[id] {
			pruneNeeded = true
			break
		}
	}
	if len(fresh) > 0 || pruneNeeded {
		sessionIndexMu.Lock()
		idx = loadSessionIndex(dir)
		maps.Copy(idx.Entries, fresh)
		dirty := len(fresh) > 0
		for id := range idx.Entries {
			if !live[id] {
				delete(idx.Entries, id)
				dirty = true
			}
		}
		sessionIndexMu.Unlock()
		// Written outside the lock: the save fsyncs, and holding a process-global
		// mutex across that flush would serialize every listing and detail
		// request behind it. A concurrent write is last-writer-wins, which the
		// derived-state contract above already licenses.
		if dirty {
			saveSessionIndex(dir, idx)
		}
	}

	sort.Slice(summaries, func(i, j int) bool {
		return summaries[i].UpdatedAt.After(summaries[j].UpdatedAt)
	})

	return summaries, nil
}

// appendJSONL appends each value as one JSON line in a single open; the parent
// directory is created only on the first write's failure, not per append.
func appendJSONL(path string, vs ...any) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		if mkErr := os.MkdirAll(filepath.Dir(path), 0o700); mkErr != nil {
			return fmt.Errorf("create jsonl dir: %w", mkErr)
		}
		if f, err = os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err != nil {
			return fmt.Errorf("open jsonl file: %w", err)
		}
	}
	defer f.Close()

	// Network homes (NFS, SMB, some FUSE mounts) can reject chmod outright, and
	// losing the transcript there is worse than leaving a loose mode.
	if info, err := f.Stat(); err == nil && info.Mode().Perm() != 0o600 {
		_ = f.Chmod(0o600)
	}

	var buf []byte
	for _, v := range vs {
		data, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("marshal jsonl entry: %w", err)
		}
		buf = append(buf, data...)
		buf = append(buf, '\n')
	}
	_, err = f.Write(buf)
	return err
}
