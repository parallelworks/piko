// Package serverapi defines the wire types of the piko app-server protocol.
// It is a leaf package so server, TUI client, and future consumers share one
// vocabulary without importing the agent implementation.
package serverapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// SessionIdPattern matches NewSessionId; the suffix width is a range so older ids still parse.
var SessionIdPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-fA-F]{4,8}$`)

// ProtocolVersion is bumped on breaking wire changes; clients check it via
// GET /v1/status before assuming anything else.
const ProtocolVersion = 2

const (
	SessionStatusIdle             = "idle"
	SessionStatusRunning          = "running"
	SessionStatusAwaitingApproval = "awaiting_approval"
	// SessionStatusLiveElsewhere marks a session whose lease another
	// host/process holds; this daemon can only read its transcript.
	SessionStatusLiveElsewhere = "live_elsewhere"
)

// A pull request's state as GitHub shows it, and GitLab a merge request's; "" until it has been looked up.
const (
	PullRequestOpen   = "open"
	PullRequestDraft  = "draft"
	PullRequestMerged = "merged"
	PullRequestClosed = "closed"
)

// LegacyPermissionModes are what a daemon that reports no PermissionModes accepts.
var LegacyPermissionModes = []string{"read-only", "accept-edits", "bypass-permissions", "plan"}

type Status struct {
	ClaudeCodeAllowed bool `json:"claudeCodeAllowed"`
	ClaudeInstalled   bool `json:"claudeInstalled,omitempty"`
	ClaudeAccounts    bool `json:"claudeAccounts,omitempty"`
	ClaudeLogin       bool `json:"claudeLogin,omitempty"`
	// AntigravityAllowed reports that the host's own settings allow Antigravity; the organization's policy is the platform's to add.
	AntigravityAllowed bool `json:"antigravityAllowed,omitempty"`
	// AntigravityInstalled reports that the host has the Antigravity CLI.
	AntigravityInstalled bool `json:"antigravityInstalled,omitempty"`
	// AntigravityAccounts reports that the daemon has the Antigravity account routes and that session requests take
	// antigravityAccount; an older daemon refuses the unknown field.
	AntigravityAccounts bool `json:"antigravityAccounts,omitempty"`
	// AntigravityLogin reports that the host can open an Antigravity sign-in terminal.
	AntigravityLogin bool   `json:"antigravityLogin,omitempty"`
	ProtocolVersion  int    `json:"protocolVersion"`
	Version          string `json:"version"`
	// BuildVersion is the daemon's build; canary builds share a Version, so only it tells them apart.
	BuildVersion string `json:"buildVersion,omitempty"`
	Pid          int    `json:"pid"`
	Hostname     string `json:"hostname"`
	// Os is the host's operating system as Go names it: darwin, linux, windows.
	Os       string `json:"os,omitempty"`
	Sessions int    `json:"sessions"`
	// Busy reports work that stopping the machine would cut off: a turn, queued message, goal, schedule, subagent or
	// detached call, a background command in a session active within the last 30 minutes, or an approval or question
	// asked in the last day.
	Busy bool `json:"busy"`
	// LastActivityAt is when a hosted session last did or took anything, a window opening it included, or when the
	// daemon started.
	LastActivityAt time.Time `json:"lastActivityAt"`
	// Health is empty for a serviceable daemon, else the reason it should be
	// replaced; clients act on it (see the Health* constants).
	Health string `json:"health,omitempty"`
	// RemoteStart reports whether a remote origin may start sessions here (the
	// owner's remoteStart setting), and RemoteMaxPermissionMode the widest mode
	// it may drive.
	RemoteStart             bool   `json:"remoteStart"`
	RemoteMaxPermissionMode string `json:"remoteMaxPermissionMode"`
	// RemoteRewindCode reports that remote file restores enforce the session's current edit permissions and workspace.
	RemoteRewindCode bool `json:"remoteRewindCode,omitempty"`
	// RewindPreview reports that /v1/sessions/{id}/checkpoints/{checkpointId}/files previews a file restore and that a
	// rewind takes its Revision; an older daemon refuses the unknown field.
	RewindPreview bool `json:"rewindPreview,omitempty"`
	// PermissionModes are the modes this daemon accepts; a daemon that predates
	// the list accepts LegacyPermissionModes.
	PermissionModes []string `json:"permissionModes,omitempty"`
	// Backends are the backends this daemon was built with, whether or not they can run here; a daemon that predates
	// the list has native, and claude-code when it sets ClaudeAccounts.
	Backends []string `json:"backends,omitempty"`
	// MachineId is this machine's stable id on the platform: a computer the
	// daemon connects itself is listed under it.
	MachineId string `json:"machineId,omitempty"`
	// StoreId is the same on every login node sharing a home, so their listings can be merged.
	StoreId string `json:"storeId,omitempty"`
	// TerminalEnv reports that session requests take terminalEnv; an older
	// daemon refuses the unknown field, so a client sends it only when this is set.
	TerminalEnv bool `json:"terminalEnv,omitempty"`
	// InferenceServers prevents older daemons from routing host-configured models to ACTIVATE.
	InferenceServers bool `json:"inferenceServers,omitempty"`
	// ClaudeAccountRemove reports that a remote caller may remove Claude Code accounts.
	ClaudeAccountRemove bool `json:"claudeAccountRemove,omitempty"`
	ClaudeAccountRename bool `json:"claudeAccountRename,omitempty" doc:"The daemon supports changing Claude Code account display names."`
	// SessionImages reports that /v1/sessions/{id}/images/{ref} serves an image's original.
	SessionImages bool `json:"sessionImages,omitempty"`
	// StagedImages reports that POST /v1/images stages an image before a session exists, and that a session's image
	// upload takes its token as Staged; an older daemon refuses the unknown field.
	StagedImages bool `json:"stagedImages,omitempty"`
	// SessionWorktreeRemove reports that DELETE /v1/sessions/{id} takes worktree=remove; an older daemon ignores it and
	// keeps the worktree.
	SessionWorktreeRemove bool `json:"sessionWorktreeRemove,omitempty"`
	// SessionWorktreeLeave reports that /v1/sessions/{id}/worktree/exit answers with an Outcome, and that a guarded keep
	// leaves any worktree, not only one the session created.
	SessionWorktreeLeave bool `json:"sessionWorktreeLeave,omitempty"`
	// ArchiveAfterTurn reports that the archive route takes ArchiveRequest.AfterTurn; an older daemon ignores the body and stops the turn.
	ArchiveAfterTurn bool `json:"archiveAfterTurn,omitempty"`
	// ForkMidTurn reports that a fork while a turn runs copies the session up to its last reply; an older daemon refuses it.
	ForkMidTurn    bool `json:"forkMidTurn,omitempty"`
	BranchMessages bool `json:"branchMessages,omitempty"`
	// SendIds reports that a message and direction take a SendId, so one whose answer was lost is safe to send again; an
	// older daemon refuses the unknown field, as does one still running a session after this one took over.
	SendIds bool `json:"sendIds,omitempty"`
	// HoldStartHooks reports that a new session takes HoldStartHooks; an older daemon refuses the unknown field.
	HoldStartHooks bool `json:"holdStartHooks,omitempty"`
	// SessionGroups reports that /v1/sessions/{id}/group stores a session's group.
	SessionGroups bool `json:"sessionGroups,omitempty"`
	// Directories reports that /v1/directories lists the machine's folders.
	Directories bool `json:"directories,omitempty"`
	// Home is the daemon user's home directory, where a session starts on a machine with no recent directory.
	Home string `json:"home,omitempty"`
	// SubagentDismiss reports that /v1/sessions/{id}/subagents/{subId}/dismiss takes a subagent off the session's list.
	SubagentDismiss bool `json:"subagentDismiss,omitempty"`
	// Update is the newer pw the platform serves, while this daemon runs an older one.
	Update *PwUpdate `json:"update,omitempty"`
	// Upgrade reports that a session's /upgrade command installs the platform's newest pw; an older daemon refuses it.
	Upgrade bool `json:"upgrade,omitempty"`
	// HandoffTaskWaits reports that a session handed to this daemon goes on with its background tasks' handed-over waits.
	HandoffTaskWaits bool `json:"handoffTaskWaits,omitempty"`
	// HandoffCommands reports that this daemon picks up background commands another daemon left running.
	HandoffCommands bool `json:"handoffCommands,omitempty"`
}

func (s *Status) HasBackend(name string) bool {
	if len(s.Backends) > 0 {
		return slices.Contains(s.Backends, name)
	}
	return name == "native" || name == "claude-code" && s.ClaudeAccounts
}

// PwUpdate is a newer pw than the daemon runs, and how far the daemon got installing it.
type PwUpdate struct {
	// Version is the newer pw's release, or its build on canary.
	Version string `json:"version"`
	// Canary marks a newer canary build, which shares its release version with the one running.
	Canary bool `json:"canary,omitempty"`
	// State is PwUpdateAvailable, PwUpdateInstalling, PwUpdateInstalled or PwUpdateNeedsAdmin.
	State string `json:"state" enum:"available,installing,installed,needs_admin"`
	// Path is the pw binary the update replaces.
	Path string `json:"path,omitempty"`
	// Host is the platform that serves Version.
	Host string `json:"host,omitempty"`
	// Progress is how much of the download has arrived, in percent, while State is installing.
	Progress int `json:"progress,omitempty" minimum:"0" maximum:"100"`
	// Error is why the last install failed, while State is available.
	Error string `json:"error,omitempty"`
}

// UpgradeResponse answers /upgrade.
type UpgradeResponse struct {
	Output string `json:"output"`
	// Installing names the pw the daemon began installing; "" when it installed nothing.
	Installing string `json:"installing,omitempty"`
}

const (
	// PwUpdateAvailable: automatic updates are off, or the last attempt failed and waits for the next check.
	PwUpdateAvailable  = "available"
	PwUpdateInstalling = "installing"
	// PwUpdateInstalled: the new pw sits at Path; windows and the daemon still run the old one until they restart.
	PwUpdateInstalled = "installed"
	// PwUpdateNeedsAdmin: the user cannot write Path, so only an administrator can update pw.
	PwUpdateNeedsAdmin = "needs_admin"
)

type ClaudeLogin struct {
	Id        string    `json:"id"`
	Account   string    `json:"account"`
	Status    string    `json:"status" enum:"running,checking,signed_in,failed,canceled,expired"`
	ExpiresAt time.Time `json:"expiresAt"`
	ExitCode  int       `json:"exitCode,omitempty"`
	Email     string    `json:"email,omitempty"`
}

type ClaudeLoginEvent struct {
	Login  ClaudeLogin `json:"login"`
	Data   []byte      `json:"data,omitempty"`
	Offset int64       `json:"offset"`
	Next   int64       `json:"next"`
}

type ClaudeLoginRequest struct {
	Account   string `json:"account" minLength:"1" maxLength:"64" pattern:"^[a-zA-Z0-9_.@-]+$"`
	SessionId string `json:"sessionId,omitempty"`
	Columns   uint16 `json:"columns" minimum:"1" maximum:"500"`
	Rows      uint16 `json:"rows" minimum:"1" maximum:"200"`
}

type ClaudeLoginInput struct {
	Data    []byte `json:"data,omitempty"`
	Columns uint16 `json:"columns,omitempty" minimum:"1" maximum:"500"`
	Rows    uint16 `json:"rows,omitempty" minimum:"1" maximum:"200"`
}

const (
	// HealthExecutableDeleted: the daemon's binary is gone (a `go run` temp
	// binary reclaimed, an uninstall). On macOS such a process fails every
	// Security.framework call, so TLS — and therefore every turn — is dead;
	// clients replace the daemon immediately, live sessions notwithstanding.
	HealthExecutableDeleted = "executable_deleted"
	// HealthExecutableReplaced: another binary now sits at the daemon's path
	// (pw was updated). The daemon still works; clients replace it when idle.
	HealthExecutableReplaced = "executable_replaced"
	HealthLoginSessionEnded  = "login_session_ended"
)

type Session struct {
	Id   string `json:"id"`
	Name string `json:"name,omitempty"`
	// AutoName is the harness-generated label; Name wins over it.
	AutoName  string    `json:"autoName,omitempty"`
	Model     string    `json:"model"`
	Workspace string    `json:"workspace"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Messages  int       `json:"messages"`
	Preview   string    `json:"preview"`
	// Status is running while a turn, a goal's check, a detached child or a background command of the session still
	// runs, awaiting_approval while a decision waits, and idle otherwise.
	Status string `json:"status" enum:"idle,running,awaiting_approval,live_elsewhere"`
	// PermissionMode, Effort, and Allocation report the authority the session
	// actually runs at — live values for a hosted session, the header's record
	// otherwise — so a client can see a clamp the daemon applied silently.
	PermissionMode string `json:"permissionMode,omitempty"`
	Effort         string `json:"effort,omitempty"`
	Allocation     string `json:"allocation,omitempty"`
	// RemoteControl reports whether the session may be driven from a remote
	// origin; remote clients see only sessions that may.
	RemoteControl bool `json:"remoteControl,omitempty"`
	// LiveHost is set when a lease exists: this host when the daemon owns the
	// session, the holder's host when it is live elsewhere.
	LiveHost string `json:"liveHost,omitempty"`
	// TurnStartedAt is when the running turn began, so a client that opens the
	// session mid-turn can show how long it has been working.
	TurnStartedAt *time.Time `json:"turnStartedAt,omitempty"`
	// WaitingForUsageLimit reports that the running turn waits for a usage
	// limit to reset, so a listing can tell it from a turn at work.
	WaitingForUsageLimit bool `json:"waitingForUsageLimit,omitempty"`
	// UsageLimitResumeAt is when the usage limit the running turn waits for resets.
	UsageLimitResumeAt *time.Time `json:"usageLimitResumeAt,omitempty"`
	// Approvals are the decisions the session is waiting on, oldest first, so a
	// listing can show what needs answering without opening each session.
	Approvals []ApprovalRequest `json:"approvals,omitempty"`
	// Worktree is the root of the worktree the session works in, empty while
	// it works in its workspace.
	Worktree string `json:"worktree,omitempty"`
	// Branch is the git branch checked out now where the session works: its
	// Worktree when it works in one, else its workspace.
	Branch       string   `json:"branch,omitempty"`
	PullRequests []string `json:"pullRequests,omitempty"`
	// PullRequestStates is each PullRequests URL's state the last time the daemon asked gh or glab; a URL not looked up yet has none.
	PullRequestStates map[string]string `json:"pullRequestStates,omitempty"`
	// ArchivedAt is set while the session is archived; opening it again
	// restores it.
	ArchivedAt *time.Time `json:"archivedAt,omitempty"`
	// InputTokens and OutputTokens total the session's own model usage; each
	// subagent counts its own.
	InputTokens  int64 `json:"inputTokens,omitempty"`
	OutputTokens int64 `json:"outputTokens,omitempty"`
	// LastError is why a hosted session's last turn failed, cleared when the
	// next turn starts.
	LastError string `json:"lastError,omitempty"`
	// PinnedAt is set while the session is pinned to the top of the agents
	// list.
	PinnedAt *time.Time `json:"pinnedAt,omitempty"`
	// Group is the id of the reader's group the session is in. The groups'
	// names are an account preference; the daemon keeps only the id.
	Group string `json:"group,omitempty"`
}

// SessionLabel resolves a session's display label. Callers that pass no preview
// get "" for an unlabelled session and supply their own placeholder.
func SessionLabel(name, autoName, preview string) string {
	switch {
	case name != "":
		return name
	case autoName != "":
		return autoName
	default:
		return preview
	}
}

type CreateSessionRequest struct {
	Backend       string `json:"backend,omitempty" enum:",native,claude-code,acp"`
	ClaudeAccount string `json:"claudeAccount,omitempty"`
	// AntigravityAccount is the Antigravity login the session's Antigravity models run as.
	AntigravityAccount string `json:"antigravityAccount,omitempty"`
	// Workspace is required: the daemon's own working directory is never the
	// caller's, so there is no safe default to fall back to.
	Workspace      string `json:"workspace"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	Allocation     string `json:"allocation,omitempty"`
	PermissionMode string `json:"permissionMode,omitempty" enum:",read-only,accept-edits,auto,bypass-permissions,plan"`
	// RemoteControl opens the session to remote drive from the start (the
	// --remote flag); absent, the owner's remoteControl setting decides.
	RemoteControl *bool `json:"remoteControl,omitempty"`
	// Prompt optionally starts the first turn immediately.
	Prompt string `json:"prompt,omitempty"`
	// AllowedTools extends the saved permission allowlist for this session
	// (the --allowedTools flag). Refused for remote origins: it pre-approves
	// commands, the same class of standing grant as an approval's allowDir.
	AllowedTools []string `json:"allowedTools,omitempty"`
	// AddDirs pre-approves extra directories for this session only (--add-dir), including for remote callers.
	AddDirs []string `json:"addDirs,omitempty"`
	// Notebook pairs the session with a notebook and the kernel it runs on
	// (--notebook, --kernel), enabling the notebook tools.
	Notebook *NotebookPairing `json:"notebook,omitempty"`
	NoTools  bool             `json:"noTools,omitempty"`
	// Agent names an agent definition to run the main session as (--agent).
	Agent string `json:"agent,omitempty"`
	// AgentsJSON carries ad-hoc agent definitions (--agents), verbatim.
	AgentsJSON string `json:"agentsJson,omitempty"`
	// Worktree moves the new session into its repository's worktree WorktreeName
	// as EnterWorktree does: an existing one is reopened, and an empty name
	// makes a new one with a random name.
	Worktree     bool   `json:"worktree,omitempty"`
	WorktreeName string `json:"worktreeName,omitempty"`
	// HoldStartHooks keeps the SessionStart hooks back until the session's first turn, for one a window opened only to
	// leave another. One nothing runs in fires neither SessionStart nor SessionEnd.
	HoldStartHooks bool `json:"holdStartHooks,omitempty"`
	// MoveWorkspace adopts a saved session in Workspace instead of the one its
	// transcript records. Only an attach that asks for it sets it; a create
	// request cannot.
	MoveWorkspace bool `json:"-"`
	// TerminalEnv is the local client's terminal (TERM_PROGRAM, TMUX_PANE, ...),
	// handed to command hooks; ignored from remote origins. Empty, not nil,
	// reports a terminal with none of them, so omitzero keeps it on the wire.
	TerminalEnv map[string]string `json:"terminalEnv,omitzero"`
}

// ImageContent is a preview of an image; Ref, when set, names the full-size
// image at /v1/sessions/{id}/images/{ref}.
type ImageContent struct {
	Mime string `json:"mime"`
	Data []byte `json:"data"`
	Ref  string `json:"ref,omitempty"`
	// Width and Height are the preview's size in pixels, so a reader that loads it by its ref
	// can hold its place before it arrives.
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
	// OriginalMime and OriginalSize describe the image Ref names, not this preview.
	OriginalMime string `json:"originalMime,omitempty"`
	OriginalSize int    `json:"originalSize,omitempty"`
}

// HistoryItem is one transcript entry; a plan_view, goal_view or compaction's ToolName is its /plan, /goal or /compact (empty when automatic), and Text the file, answer or summary.
type HistoryItem struct {
	Images   []ImageContent `json:"images,omitempty"`
	Kind     string         `json:"kind" enum:"user,assistant,thinking,tool_call,tool_result,notice,warning,error,plan_view,goal_view,goal_progress,turn_end,recap,compaction"`
	Text     string         `json:"text,omitempty"`
	ToolName string         `json:"toolName,omitempty"`
	ToolArgs string         `json:"toolArgs,omitempty"`
	FromMain bool           `json:"fromMain,omitempty"`
	// TurnId names the turn an error or a stop ended, and, on the reply still streaming at a read, the turn streaming it.
	TurnId string `json:"turnId,omitempty"`
	// PlanBody is a plan_view record's plan as the file reads now. The daemon
	// resolves it because the file is on its host, not the viewer's.
	PlanBody string `json:"planBody,omitempty"`
	// Pastes describe the "[Pasted text #N ...]" placeholders in a user
	// item's Text; the model received each one inline or as a saved file.
	Pastes []PasteView `json:"pastes,omitempty"`
	// CallId names the tool call: on a tool_result the call it answers, since results can finish out of order.
	CallId string `json:"callId,omitempty"`
	// Decision is set on a tool_call that needed approval: who answered it, and how.
	Decision *ToolDecision `json:"decision,omitempty"`
	// TurnEnd is set on a turn_end record.
	TurnEnd *TurnEnd `json:"turnEnd,omitempty"`
	// StartLine is the 1-based line an EditFile call's hunk begins on, as a live tool_start carries it; 0 when unknown.
	StartLine int `json:"startLine,omitempty"`
	// DurationMs is how long a thinking item's thought took, or has run while it still streams; 0 when it was not recorded.
	DurationMs int64 `json:"durationMs,omitempty"`
	// Scheduled is set on a user item a scheduled task sent rather than a person.
	Scheduled *ScheduledRun `json:"scheduled,omitempty"`
	// Untyped is set on a user item whose text opens a command that no record says the user typed, such as one a prompt
	// hook wrote. A window that offered it to send again would run it.
	Untyped bool `json:"untyped,omitempty"`
	// MessageId is set on a prompt or a steered note, as its user_message or user_note carried it.
	MessageId string `json:"messageId,omitempty"`
	// ReplyId is the reply the item is drawn in, as the live frames that drew it named it.
	ReplyId string `json:"replyId,omitempty"`
}

// ScheduledRun names the scheduled task whose prompt started a turn.
type ScheduledRun struct {
	// TaskId is the CronCreate task's id; empty for a self-paced loop's wakeup.
	TaskId string `json:"taskId,omitempty"`
}

// ToolDecision is who answered a tool call that needed approval, and how.
type ToolDecision struct {
	CallId string `json:"callId"`
	// By is the person or the automatic reviewer; Username names the person.
	By       string `json:"by" enum:"user,auto-reviewer"`
	Username string `json:"username,omitempty"`
	// Status reviewing marks a review that has started, and aborted a review or a person's prompt the turn cut short; only the event stream carries them.
	Status string `json:"status" enum:"reviewing,approved,denied,timed_out,failed,aborted"`
	// Action is what was approved or refused, as the prompt showed it.
	Action string `json:"action,omitempty"`
	// Note is what an approval also granted, such as a directory or allow rules.
	Note              string    `json:"note,omitempty"`
	RiskLevel         string    `json:"riskLevel,omitempty" enum:",low,medium,high,critical"`
	UserAuthorization string    `json:"userAuthorization,omitempty" enum:",unknown,low,medium,high"`
	Rationale         string    `json:"rationale,omitempty"`
	At                time.Time `json:"at"`
	// Answers are an AskUserQuestion's answer to each question; denied means the user chose to chat about them instead.
	Answers []AskQuestionAnswer `json:"answers,omitempty"`
}

const (
	DecisionByUser         = "user"
	DecisionByAutoReviewer = "auto-reviewer"

	DecisionReviewing = "reviewing"
	DecisionApproved  = "approved"
	DecisionDenied    = "denied"
	DecisionTimedOut  = "timed_out"
	DecisionFailed    = "failed"
	DecisionAborted   = "aborted"
)

// PullRequestStatus leaves State empty when the machine could not read it.
type PullRequestStatus struct {
	URL   string `json:"url"`
	State string `json:"state,omitempty"`
}

type SessionPullRequests struct {
	PullRequests []PullRequestStatus `json:"pullRequests"`
}

type SessionDetail struct {
	Session
	ClaudeAccount      string        `json:"claudeAccount,omitempty"`
	AntigravityAccount string        `json:"antigravityAccount,omitempty"`
	History            []HistoryItem `json:"history"`
	// HistoryStart is where History begins in the session's whole history, when it is only the end of it.
	HistoryStart int `json:"historyStart,omitempty"`
	// HistoryPrefix is the HistoryPrefix of the history before HistoryStart, on the end of a
	// history read without the rest: a page of it is asked for with it.
	HistoryPrefix   string `json:"historyPrefix,omitempty"`
	HistoryRevision string `json:"historyRevision,omitempty" doc:"Revision of the whole displayed history, including earlier pages. Send it when branching from a message."`
	// Earlier is what a reader of the end of a history needs of the history before it.
	Earlier   *HistoryEarlier   `json:"earlier,omitempty"`
	Approvals []ApprovalRequest `json:"approvals,omitempty"`
	// WorkspaceUntrusted reports that the workspace carries settings or
	// definitions the owner has not trusted, so they were left unloaded (the
	// daemon has no stdin to prompt on). Trust from a local `pw piko` run in
	// that workspace, then resume.
	WorkspaceUntrusted bool `json:"workspaceUntrusted,omitempty"`
	// LastSeq is the event feed's high-water mark at this read (hosted sessions
	// only). A client that just seeded from History passes it as the watcher's
	// ?after cursor, so the feed tails instead of replaying turns the history
	// already covers.
	LastSeq int64 `json:"lastSeq,omitempty"`
	// TurnId is the turn running at LastSeq, whose end the feed after it carries.
	TurnId string `json:"turnId,omitempty"`
	// ReplyId is the reply the feed last named at LastSeq; a frame after it that names none is drawn in that reply.
	ReplyId string `json:"replyId,omitempty"`
	// Goal is where the /goal loop stood at this read; state events carry it after.
	Goal GoalStatus `json:"goal,omitzero"`
	// AddDirs and AllowedDirs are SessionState's at this read, for a client to show before a state event arrives.
	AddDirs     []AddedDirectory   `json:"addDirs,omitempty"`
	AllowedDirs []AllowedDirectory `json:"allowedDirs,omitempty"`
	// Context is SessionState's at this read, or as the session was unloaded; unset when the daemon has neither.
	Context ContextUsage `json:"context,omitzero"`
	// Queued wait for turns of their own, in run order, and Steered for the running turn's next step; their echoes come past LastSeq.
	Queued           []PendingMessage `json:"queued,omitempty"`
	Steered          []PendingMessage `json:"steered,omitempty"`
	WithdrawnNoteIds []string         `json:"withdrawnNoteIds,omitempty"`
}

// PendingMessage is a message the session holds that the model has not been handed yet, as its echo will show it.
type PendingMessage struct {
	Text   string         `json:"text"`
	Pastes []PasteView    `json:"pastes,omitempty"`
	Images []ImageContent `json:"images,omitempty"`
	// ImageRefs are the uploads Images show, in the same order, to send again once taken back.
	ImageRefs []ImageRef `json:"imageRefs,omitempty"`
	// TurnId takes back a queued message, and NoteId steered direction.
	TurnId string `json:"turnId,omitempty"`
	NoteId string `json:"noteId,omitempty"`
}

// HistoryEarlier is what the end of a session's history leaves out that its reader shows.
type HistoryEarlier struct {
	// TodoArgs are the arguments of the last TodoWrite before the end that carry a task list, when none in the end does.
	TodoArgs string `json:"todoArgs,omitempty"`
	// Prompts are the last prompts typed before the end, oldest first: at most 100, and 100,000 characters as JavaScript counts them.
	Prompts []string `json:"prompts,omitempty"`
	// ImageSeq is the highest N of an [Image #N] a user message before the end names, so a new image takes a number past it.
	ImageSeq int `json:"imageSeq,omitempty"`
	// Prompt is the last prompt before the end, which a reader pins over the end's first items, when the end does not begin with one.
	Prompt string `json:"prompt,omitempty"`
	// FromMain reports a message before the end that the main session sent a subagent, so its reader names who sent each.
	FromMain bool `json:"fromMain,omitempty"`
}

// HistoryMark is a place in a history, named by the HistoryPrefix of what comes before it.
type HistoryMark struct {
	At     int    `json:"at"`
	Prefix string `json:"prefix"`
}

// HistoryPage is the page of a session's history before where its reader holds it from.
type HistoryPage struct {
	Items []HistoryItem `json:"items"`
	// Start is where Items begin in the session's whole history.
	Start int `json:"start"`
	// Prefix is the HistoryPrefix of the history before Start, which asks for the page before this one.
	Prefix string `json:"prefix"`
	// Prompt is the last prompt before Start, which a reader pins over the page's first items, when the page does not begin with one.
	Prompt string `json:"prompt,omitempty"`
}

// HistorySearch is where in a session's history its search matched.
type HistorySearch struct {
	// Matches are the indexes in the whole history of the items that matched, ascending.
	Matches []int `json:"matches"`
	// Truncated reports matches before the first of Matches that were left out.
	Truncated bool `json:"truncated"`
}

// ImageRef references an image previously uploaded via the images route,
// travelling with the message that mentions its placeholder.
type ImageRef struct {
	Placeholder string `json:"placeholder"`
	Path        string `json:"path"`
	Mime        string `json:"mime,omitempty"`
}

// PasteRef references a text previously uploaded via the texts route,
// travelling with the message that mentions its placeholder. The daemon
// decides when the turn starts whether the model gets it inline or as a file.
type PasteRef struct {
	Placeholder string `json:"placeholder" minLength:"1"`
	Id          int    `json:"id" minimum:"1"`
	// Session saved the paste; hidden because only a local window names another session's paste.
	Session string `json:"session,omitempty" hidden:"true"`
}

// PasteView is one paste as a user message shows it. Inline pastes carry the
// text the model received; the rest were sent as a pointer to a saved file.
type PasteView struct {
	Placeholder string `json:"placeholder"`
	Id          int    `json:"id"`
	Lines       int    `json:"lines"`
	Bytes       int    `json:"bytes"`
	Inline      bool   `json:"inline,omitempty"`
	Text        string `json:"text,omitempty"`
}

// MaxMessageBodyBytes bounds a message request: room for the largest paste a
// client sends inline (1MiB) even when JSON escaping doubles it.
const MaxMessageBodyBytes = 2 << 20

type MessageRequest struct {
	// SendId names this send, the same each time it is sent: a repeat is answered as the first was, not taken again.
	SendId string `json:"sendId,omitempty" maxLength:"64"`
	// Text may be empty: a promptless message is a continuation turn, as after a ! command.
	Text string `json:"text"`
	// Workspace adopts a session whose transcript records none; when the
	// header already names one, the header wins.
	Workspace   string            `json:"workspace,omitempty"`
	Images      []ImageRef        `json:"images,omitempty"`
	Pastes      []PasteRef        `json:"pastes,omitempty"`
	TerminalEnv map[string]string `json:"terminalEnv,omitzero"`
	// Unattended starts a turn nobody can switch accounts or models for, so a usage limit fails it at once; taken from a local request's header.
	Unattended bool `json:"-"`
}

// MessageResponse reports how the daemon took the message: started a turn now,
// or queued it behind the active turn. TurnId identifies the turn this message
// will run as; its stream events carry the same id.
type MessageResponse struct {
	Queued bool   `json:"queued"`
	TurnId string `json:"turnId"`
}

// ReviewDenial is an action the automatic reviewer denied that /approve can approve one retry of.
type ReviewDenial struct {
	Id        string `json:"id"`
	Action    string `json:"action"`
	Rationale string `json:"rationale"`
	// OutsideSandbox is always sent, so a client can tell false from a daemon that predates it.
	OutsideSandbox bool `json:"outsideSandbox"`
}

// PermissionRules are the session's allow, ask and deny rules, and the settings files /permissions add saves a rule to.
type PermissionRules struct {
	Rules  []PermissionRule  `json:"rules"`
	Scopes []PermissionScope `json:"scopes"`
	// WorkingDirectory and Directories are the Workspace tab's: where the session works, then each directory added to it.
	// For a request that names a subagent, WorkingDirectory is where the subagent works.
	WorkingDirectory string           `json:"workingDirectory,omitempty"`
	Directories      []AddedDirectory `json:"directories,omitempty"`
	// Allowed are the directories approvals opened for the session.
	Allowed []AllowedDirectory `json:"allowed,omitempty"`
}

// AddedDirectory is a directory open to the file tools besides the working directory, and the settings files listing it; none means this session only.
type AddedDirectory struct {
	Path   string   `json:"path"`
	Scopes []string `json:"scopes,omitempty"`
}

// AllowedDirectory is a directory an approval opened for the session: Subtree when everything under it is open too, Edit when the file tools may change files there and not only read them.
type AllowedDirectory struct {
	Path    string `json:"path"`
	Subtree bool   `json:"subtree,omitempty"`
	Edit    bool   `json:"edit,omitempty"`
}

// DirectoryCheckRequest asks what /add-dir would make of a path as typed.
type DirectoryCheckRequest struct {
	Path string `json:"path"`
}

// DirectoryCheck is the directory a path names, why /add-dir can't add it when it can't, and the absolute paths of the directories it could complete to.
type DirectoryCheck struct {
	Path        string   `json:"path,omitempty"`
	Problem     string   `json:"problem,omitempty"`
	Completions []string `json:"completions,omitempty"`
}

// PermissionRule is a rule, its kind and every scope it is in; "cli" is --allowedTools, for this session only.
type PermissionRule struct {
	Rule   string   `json:"rule"`
	Kind   string   `json:"kind" enum:"allow,ask,deny"`
	Scopes []string `json:"scopes"`
	// BlockedBy is the deny rule that takes away the whole tool an allow rule names.
	BlockedBy string `json:"blockedBy,omitempty"`
	// ShadowedBy is the ask rule on the whole tool an allow rule names, which asks before every call it would allow.
	ShadowedBy string `json:"shadowedBy,omitempty"`
	// Unenforceable says why an ask or deny rule can match no call, so it protects nothing.
	Unenforceable string `json:"unenforceable,omitempty"`
}

type PermissionScope struct {
	Scope string `json:"scope" enum:"user,project,local"`
	Path  string `json:"path"`
}

type RewindCheckpoint struct {
	Timeline   bool      `json:"timeline,omitempty"`
	ID         string    `json:"id"`
	Prompt     string    `json:"prompt"`
	CreatedAt  time.Time `json:"createdAt"`
	HasChanges bool      `json:"hasChanges"`
	// Summarized is a checkpoint whose turn a compaction replaced and the transcript cannot place; only its code can be restored.
	Summarized bool `json:"summarized,omitempty"`
}

type RewindRequest struct {
	CheckpointId string     `json:"checkpointId"`
	Mode         RewindMode `json:"mode" enum:"code_and_conversation,conversation,code"`
	// Revision accepts a RewindFiles: only its Changes are restored, and nothing is if they would now differ. Without
	// one, a remote rewind restores every file or refuses.
	Revision string `json:"revision,omitempty"`
}

type RewindResponse struct {
	UndoID string `json:"undoId,omitempty"`
	// UndoMode is the mode that switches back to UndoID; an older daemon leaves it out, and restored files then mean code_and_conversation.
	UndoMode RewindMode `json:"undoMode,omitempty"`
	// Prompt is the message with its pastes' text in place of their labels, for a client that takes no references. It keeps
	// the labels where a prompt hook changed them, and for a local request also where only a skill's subagent took the
	// paste or its text would run something once typed. Other text nobody typed that would open a command has a word before it.
	Prompt string `json:"prompt"`
	// Typed is the message as it was typed and Pastes what its labels name, for sending it again as it was sent. They are
	// set for a message with pastes when the request's pastes query is true; an older daemon leaves them out. Text nobody
	// typed that would open a command, as a prompt hook, a schedule or a removed command may leave, is one paste.
	Typed         string      `json:"typed,omitempty"`
	Pastes        []PasteView `json:"pastes,omitempty"`
	FilesRestored int         `json:"filesRestored"`
	FilesSkipped  int         `json:"filesSkipped,omitempty"`
	Mode          RewindMode  `json:"mode"`
}

// RewindFiles previews restoring a checkpoint's files by the rules a remote session is held to, whoever asks.
type RewindFiles struct {
	// Revision names this preview for a RewindRequest to accept.
	Revision string `json:"revision"`
	// Changes are what the restore would do to the files as they are now, every file named and the first of them with
	// their lines, but for files whose contents a remote session isn't shown; a file already as it was isn't listed.
	Changes DiffSource          `json:"changes"`
	Skipped []RewindSkippedFile `json:"skipped" nullable:"false"`
}

// RewindSkippedFile is a file the restore would leave as it is.
type RewindSkippedFile struct {
	Path   string           `json:"path"`
	Reason RewindSkipReason `json:"reason" enum:"outside_workspace,other_checkout,protected,denied,not_regular"`
}

type RewindSkipReason string

const (
	RewindSkipOutsideWorkspace RewindSkipReason = "outside_workspace"
	// RewindSkipOtherCheckout is a file in a worktree or repository other than the one the session works in.
	RewindSkipOtherCheckout RewindSkipReason = "other_checkout"
	// RewindSkipProtected is piko's own settings, the repository's .git or stored credentials.
	RewindSkipProtected RewindSkipReason = "protected"
	// RewindSkipDenied is a file the session's rules deny writing or ask about first.
	RewindSkipDenied RewindSkipReason = "denied"
	// RewindSkipNotRegular is a path that is, or is reached through, a link or anything else that isn't a plain file.
	RewindSkipNotRegular RewindSkipReason = "not_regular"
)

type RewindMode string

const (
	RewindCodeAndConversation RewindMode = "code_and_conversation"
	RewindConversation        RewindMode = "conversation"
	RewindCode                RewindMode = "code"
)

// SessionWorktree is the worktree a session works in, empty while it works where it launched.
type SessionWorktree struct {
	Root     string `json:"root,omitempty"`
	Instance string `json:"instance,omitempty"`
	// Name is set for a worktree EnterWorktree created or reopened by name, which leaving the session may remove with its Branch.
	Name   string `json:"name,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Hook marks a worktree a WorktreeCreate hook made, whose contents and removal git can't fully vouch for.
	Hook bool `json:"hook,omitempty"`
	// FileCount uncommitted files and CommitCount commits no other branch, tag or remote has are what removing the
	// worktree would delete; Files and Commits are the first of them, as git status --porcelain and git log --oneline
	// list them. Unchecked reports that git could not read one of them.
	FileCount   int      `json:"fileCount,omitempty"`
	Files       []string `json:"files,omitempty"`
	CommitCount int      `json:"commitCount,omitempty"`
	Commits     []string `json:"commits,omitempty"`
	Unchecked   bool     `json:"unchecked,omitempty"`
	// Removable reports that deleting the session can remove the worktree with it: git made it for EnterWorktree by
	// name. An older daemon never sets it.
	Removable bool `json:"removable,omitempty"`
	// Shared reports another live session works in the worktree, which keeps leaving this one from removing it.
	Shared bool `json:"shared,omitempty"`
}

// ExitWorktreeRequest takes the session out of its worktree, keeping the worktree on disk or removing it.
type ExitWorktreeRequest struct {
	Action string `json:"action" enum:"keep,remove"`
	// Discard removes a worktree that holds changes.
	Discard          bool   `json:"discard,omitempty"`
	ExpectedRoot     string `json:"expected_root,omitempty"`
	ExpectedInstance string `json:"expected_instance,omitempty"`
}

// ExitWorktreeResponse says what leaving the worktree did.
type ExitWorktreeResponse struct {
	Message string `json:"message"`
	// Outcome is what happened, for a caller that says it in its own words; an older daemon leaves it empty.
	Outcome WorktreeExitOutcome `json:"outcome,omitempty" enum:"left,removed,remove_failed,changed,in_use,busy,refused"`
}

// WorktreeExitOutcome is what leaving a worktree did.
type WorktreeExitOutcome string

const (
	// WorktreeLeft is a session that left its worktree, which stays on disk.
	WorktreeLeft WorktreeExitOutcome = "left"
	// WorktreeRemoved is a session that left its worktree and removed it.
	WorktreeRemoved WorktreeExitOutcome = "removed"
	// WorktreeRemoveFailed is a session that left its worktree, which stays on disk because removing it failed.
	WorktreeRemoveFailed WorktreeExitOutcome = "remove_failed"
	// WorktreeChanged changed nothing: the session works in another worktree than the request named, or in none.
	WorktreeChanged WorktreeExitOutcome = "changed"
	// WorktreeInUse changed nothing: another session may be working in the worktree to remove.
	WorktreeInUse WorktreeExitOutcome = "in_use"
	// WorktreeBusy changed nothing: commands the session started still run in the worktree to remove.
	WorktreeBusy WorktreeExitOutcome = "busy"
	// WorktreeRefused changed nothing: removing the worktree needs a confirmation, or it isn't one the session may remove.
	WorktreeRefused WorktreeExitOutcome = "refused"
)

// WorkspaceDiff is what /diff shows: the files this session's turns changed, each turn's changes, newest first, and git's uncommitted changes.
type WorkspaceDiff struct {
	Session DiffSource `json:"session"`
	Turns   []DiffTurn `json:"turns"`
	// Uncommitted is nil outside a git repository.
	Uncommitted *DiffSource `json:"uncommitted,omitempty"`
}

// DiffTurn is the files one turn changed; Number is its place among the turns /rewind keeps, from 1.
type DiffTurn struct {
	Number int        `json:"number"`
	Prompt string     `json:"prompt"`
	Diff   DiffSource `json:"diff"`
}

// DiffSource lists changed files, sorted by path; More counts those past the list's cap.
type DiffSource struct {
	Files []DiffFile `json:"files"`
	More  int        `json:"more,omitempty"`
	Error string     `json:"error,omitempty"`
}

// DiffFile is one changed file. A binary or large file has no hunks or line counts.
type DiffFile struct {
	Path    string     `json:"path"`
	Status  DiffStatus `json:"status" enum:"added,modified,deleted"`
	Added   int        `json:"added"`
	Removed int        `json:"removed"`
	Binary  bool       `json:"binary,omitempty"`
	Large   bool       `json:"large,omitempty"`
	Hunks   []DiffHunk `json:"hunks,omitempty"`
}

type DiffStatus string

const (
	DiffAdded    DiffStatus = "added"
	DiffModified DiffStatus = "modified"
	DiffDeleted  DiffStatus = "deleted"
)

// DiffHunk is a run of changes and up to three lines of context around them; each line starts with ' ', '-' or '+'.
type DiffHunk struct {
	OldStart int      `json:"oldStart"`
	NewStart int      `json:"newStart"`
	Lines    []string `json:"lines"`
}

// InterruptRequest stops only TurnId's turn, or whatever is running when it is empty.
type InterruptRequest struct {
	TurnId string `json:"turnId,omitempty"`
	// Retract hands the turn's prompt back: the stopping client showed no sign the model read it.
	Retract bool `json:"retract,omitempty"`
}

type RenameRequest struct {
	Name string `json:"name" minLength:"1"`
}

type GroupRequest struct {
	Group string `json:"group" minLength:"1" maxLength:"64" pattern:"^[A-Za-z0-9_-]+$"`
}

// SessionsChangedEvent is one message on GET /v1/events: the sessions whose
// listing changed since the last one, and the current row of each still
// listed; an id with no row left the listing. Both are empty for a remote
// origin, which re-reads its filtered listing instead.
type SessionsChangedEvent struct {
	Ids      []string  `json:"ids,omitempty"`
	Sessions []Session `json:"sessions,omitempty"`
}

// ForkRequest's Prompt, when set, names the copy and starts its first turn.
type ForkRequest struct {
	RequireIdle bool       `json:"requireIdle,omitempty"`
	Prompt      string     `json:"prompt,omitempty"`
	Pastes      []PasteRef `json:"pastes,omitempty"`
	// TerminalEnv is the local client's terminal, for the hooks of the copy's first turn.
	TerminalEnv map[string]string `json:"terminalEnv,omitzero"`
}

type ForkResponse struct {
	Id          string        `json:"id"`
	DraftImages []BranchImage `json:"draftImages,omitempty"`
	// Output is the line every client shows for /fork, including a prompt the copy refused.
	Output string `json:"output"`
}

// FeedCompressFrom is the smallest frame a session's feed deflates for a reader that asked for
// compression. Each frame is deflated on its own, and one smaller than this grows.
const FeedCompressFrom = 512

// StreamEvent is one event on a session's watcher feed. Seq is a per-session
// monotonic counter — monotonic across re-adoptions of the same id too, each
// generation numbering above the last; reconnecting watchers pass ?after=<seq>
// to replay what they missed. Args and Result carry pre-serialized JSON as
// opaque strings. Some events carry an out-of-band Seq that must be handled by
// Type before any Seq-based dedupe: EventReplayTruncated echoes the cursor, and
// the "live elsewhere" notice the watcher route prepends (when another process
// holds the session) carries Seq=0 — a blanket seq<=cursor filter would drop
// the very message that explains the silence.
type StreamEvent struct {
	Images  []ImageContent `json:"images,omitempty"`
	Seq     int64          `json:"seq"`
	Type    string         `json:"type"`
	Content string         `json:"content,omitempty"`
	Name    string         `json:"name,omitempty"`
	Args    string         `json:"args,omitempty"`
	Result  string         `json:"result,omitempty"`
	IsError bool           `json:"isError,omitempty"`
	Iters   int            `json:"iters,omitempty"`
	// Interrupted is set on the "error" or "subagent_end" ending a turn or task someone
	// stopped, so watchers that did not send the stop need not read it as a failure.
	Interrupted bool `json:"interrupted,omitempty"`
	// Recorded is set on a "notice" or "warning" the session's history also holds; one without a TurnId was filed above any reply still streaming.
	Recorded bool `json:"recorded,omitempty"`
	// Subagent correlation fields, mirroring the agent event stream.
	Id         string `json:"id,omitempty"`
	Background bool   `json:"background,omitempty"`
	Color      string `json:"color,omitempty"`
	AgentType  string `json:"agentType,omitempty"`
	// Notice is set on "subagent_delivered": the notice the main conversation recorded, which a resume reads back.
	Notice    string `json:"notice,omitempty"`
	StartLine int    `json:"startLine,omitempty"`
	// CallId is set on "tool_start", "tool_update", "tool_end" and "images": the tool call's id, which its decision names too.
	// A "subagent_start", "subagent_end" or a step of its run carries the main conversation's call that started the run, as its history item names it.
	CallId string `json:"callId,omitempty"`
	// NoteId names the steered message the model read (user_note or subagent_user_note) or a window took back (user_note_withdrawn).
	NoteId string `json:"noteId,omitempty"`
	// MessageId is set on user_message and user_note, as the message's HistoryItem carries it.
	MessageId string `json:"messageId,omitempty"`
	// Before is set on a user_note, a subagent_delivered or an automatic compaction's notice as a turn begins: the
	// MessageId of the prompt it is recorded ahead of.
	Before string `json:"before,omitempty"`
	// ReplyId is the reply the frame is drawn in; the turn's own frames name it only where it changes.
	ReplyId string `json:"replyId,omitempty"`
	// TurnId names the turn this event was drained from, matching a
	// MessageResponse.TurnId, so a client with several attached watchers can
	// attribute events to the message that caused them. Out-of-band events
	// (detached-subagent traffic, a background agent's own subagents included,
	// approvals, state) carry none.
	TurnId string `json:"turnId,omitempty"`
	// Approval is set on "approval_request" events; "approval_resolved" events
	// carry only its id in ApprovalId.
	Approval   *ApprovalRequest `json:"approval,omitempty"`
	ApprovalId string           `json:"approvalId,omitempty"`
	// State is set on "state" events: the full control-surface snapshot after
	// something in it changed.
	State *SessionState `json:"state,omitempty"`
	// NewId is set on "cleared" events: the fresh session id the live session
	// moved to. The feed continues uninterrupted; REST calls must re-target.
	NewId string `json:"newId,omitempty"`
	// Mcp is set on "mcp_status" events.
	Mcp *MCPStatus `json:"mcp,omitempty"`
	// Client is set on "draft", "history_changed", "cleared", and "command_started" events: the
	// window that asked, so that window drops its own echo, or learns its command began.
	Client string `json:"client,omitempty"`
	// Turn is set on "done" events: the completed turn's outcome summary.
	Turn *TurnResult `json:"turn,omitempty"`
	// TurnEnd is set on the event that ends a main-conversation turn nobody stopped: the line the turn ends with.
	TurnEnd *TurnEnd `json:"turnEnd,omitempty"`
	// Goal is set on "goal" events: where the /goal loop stands.
	Goal *GoalProgress `json:"goalProgress,omitempty"`
	// Pastes is set on "user_message" events: the placeholders in Content and
	// how the model received each.
	Pastes []PasteView `json:"pastes,omitempty"`
	// Scheduled is set on a "user_message" a scheduled task sent rather than a person.
	Scheduled *ScheduledRun `json:"scheduled,omitempty"`
	// PasteRefs is set on "draft" events: the draft's DraftRequest.Pastes.
	PasteRefs []PasteRef `json:"pasteRefs,omitempty" hidden:"true"`
	// Decision is set on "decision" and "subagent_decision" events: a review starting, or an approval answered.
	Decision *ToolDecision `json:"decision,omitempty"`
	// ShellProgress is set on "shell_progress" events.
	ShellProgress *ShellProgress `json:"shellProgress,omitempty"`
	// ResumeAt is set on a "usage_limit_wait" that starts a wait: when the usage limit resets and the turn goes on.
	ResumeAt *time.Time `json:"resumeAt,omitempty"`
	// Archive is set on "archived" and "restored" events.
	Archive *ArchiveChange `json:"archive,omitempty"`
	// At is set on "tool_start" and "approval_resolved": when the daemon sent it, which a replayed frame keeps, so a client times a call from when it began.
	At *time.Time `json:"at,omitempty"`
}

// ArchiveChange is when a session was archived or restored, and where from.
type ArchiveChange struct {
	At time.Time `json:"at"`
	// Remote is set when the change came through the platform, such as the web app's Agents page.
	Remote bool `json:"remote,omitempty"`
	// Agent is set when the session's own agent archived it, as the user asked it to.
	Agent bool `json:"agent,omitempty"`
}

// ArchiveRequest is the optional body of an archive.
type ArchiveRequest struct {
	// AfterTurn waits for the running turn to end instead of stopping it. A message sent, the turn stopped, or the turn ending in an error cancels the archive.
	AfterTurn bool `json:"afterTurn,omitempty"`
}

// ArchiveResponse says whether the archive happened or waits on the running turn.
type ArchiveResponse struct {
	// Deferred is set when the session archives once its running turn ends.
	Deferred bool `json:"deferred,omitempty"`
}

// ShellProgress is a running `!` command's newest output.
type ShellProgress struct {
	// Tail is its last non-empty lines, raw.
	Tail []string `json:"tail"`
	// Lines counts every non-empty line it has printed, so a client can say how many the tail leaves out.
	Lines int `json:"lines"`
}

const (
	EventApprovalRequest  = "approval_request"
	EventApprovalResolved = "approval_resolved"
	// EventImages carries what a tool call returned besides its text, such as a screenshot it read.
	EventImages = "images"
	// EventDecision reports who answered a tool call's approval, or that a review of it started.
	EventDecision = "decision"
	// EventReplayTruncated leads a reconnect whose ?after cursor predates the
	// server's replay buffer: the events between are gone, so the watcher must
	// refetch the transcript over REST rather than trust what follows. Its Seq
	// echoes the cursor it answers rather than a new sequence number, so it
	// must be handled by type before any Seq-based dedupe filtering.
	EventReplayTruncated = "replay_truncated"
	// EventHookStatus names the hook dispatch currently running; empty Content
	// means it finished.
	EventHookStatus = "hook_status"
	// EventState carries a fresh SessionState snapshot whenever any field of it
	// changed; clients cache it instead of polling.
	EventState = "state"
	// EventCleared reports the live session moved to a fresh id (/clear). The
	// watcher feed continues with unbroken seq numbering.
	EventCleared = "cleared"
	// EventHistoryChanged reports the recorded conversation was rewritten out
	// of band of a turn (compaction); clients refetch the transcript.
	EventHistoryChanged = "history_changed"
	// EventCommandStarted reports that the command in Name, which the window in Client asked for, got the session and began.
	EventCommandStarted = "command_started"
	// EventMCPStatus announces one MCP server's connect outcome.
	EventMCPStatus = "mcp_status"
	// EventSkillsChanged reports a /skills change, which can move both the palette and the skills list.
	EventSkillsChanged = "skills_changed"
	// EventUserMessage carries the message text that started a turn, so clients
	// that did not submit it still show it in their transcript.
	EventUserMessage = "user_message"
	// EventTurnStart opens a turn no message started (a /goal step, an auto-wake,
	// the reply to a ! run), so watchers show it running before its first output.
	EventTurnStart = "turn_start"
	// EventUserNote carries text steered into a running turn, emitted when the
	// model is handed it, so every watcher places it where it was read.
	EventUserNote          = "user_note"
	EventUserNoteWithdrawn = "user_note_withdrawn"
	// EventPromptRead reports the model read the turn's prompt, so a stop from now on keeps it.
	EventPromptRead = "prompt_read"
	// EventUsageLimitWait has non-empty Content while the turn waits for a usage window to reset.
	EventUsageLimitWait = "usage_limit_wait"
	// EventDraft mirrors one client's composer as it types, so every attached
	// window sees the message forming. Ephemeral: Seq 0, never replayed, and
	// each client ignores its own (StreamEvent.Client).
	EventDraft = "draft"

	// EventGoal is one step of the /goal loop. Goal carries the whole payload:
	// Content is unused, so each client renders in its own idiom.
	EventGoal = "goal"

	// EventRecap carries in Content the session recap written while the user was away.
	EventRecap = "recap"

	// EventSubagentDismissed reports the subagent Id was taken off the session's list; running again lists it again.
	EventSubagentDismissed = "subagent_dismissed"

	// EventShellProgress is ephemeral, as the `!`'s response carries its whole output; Client and TurnId name its window and reply.
	EventShellProgress = "shell_progress"

	// FeedOfPromptRun is the value of an event feed's run query from a `piko -p` run, which holds the feed open for as
	// long as it runs. The background commands started meanwhile are stopped once it closes.
	FeedOfPromptRun = "prompt"
	// EventRunEnded (Seq 0) is the last event of a FeedOfPromptRun, once the run closed it and the background commands it
	// started are stopped; Content names them.
	EventRunEnded = "run_ended"

	// EventArchived (Seq 0) leads a feed opened on an archived session, the redial after an archive included.
	EventArchived = "archived"
	// EventRestored (Seq 0) tells a feed parked on an archived session that it was restored.
	EventRestored = "restored"
)

// DraftRequest is one composer snapshot; empty Text clears the draft. Client
// identifies the sending window so its own echo is suppressed.
type DraftRequest struct {
	Text   string `json:"text"`
	Client string `json:"client,omitempty"`
	// Pastes binds every placeholder in Text, so a window that sends the draft sends its pastes.
	Pastes []PasteRef `json:"pastes,omitempty"`
}

const (
	ApprovalKindConfirm = "confirm"
	ApprovalKindAsk     = "ask"
	ApprovalKindPlan    = "plan"
)

// WaitsOnAnswer reports a session held only by questions, which want an answer rather than an approval.
func WaitsOnAnswer(pending []ApprovalRequest) bool {
	return len(pending) > 0 && !slices.ContainsFunc(pending, func(a ApprovalRequest) bool { return a.Kind != ApprovalKindAsk })
}

type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	// Preview is markdown shown beside the options while this one has the cursor; a multi-select question ignores it.
	Preview string `json:"preview,omitempty"`
}

// AskQuestion is one question of an AskUserQuestion call; one with no options takes free text.
type AskQuestion struct {
	Question    string      `json:"question"`
	Header      string      `json:"header,omitempty"`
	MultiSelect bool        `json:"multiSelect,omitempty"`
	Options     []AskOption `json:"options,omitempty"`
}

// ShowsPreviews reports whether the question shows its options beside their previews, which only a single-select one does.
func (q AskQuestion) ShowsPreviews() bool {
	return !q.MultiSelect && slices.ContainsFunc(q.Options, func(o AskOption) bool { return strings.TrimSpace(o.Preview) != "" })
}

// TakesNotes reports whether the user can add notes to their pick, which a single-select question with options takes.
func (q AskQuestion) TakesNotes() bool {
	return !q.MultiSelect && len(q.Options) > 0
}

// AskQuestionAnswer answers one question: the options picked, in option order, what the user typed, and their notes on a single-select question.
type AskQuestionAnswer struct {
	Question string   `json:"question,omitempty"`
	Picked   []string `json:"picked,omitempty"`
	Text     string   `json:"text,omitempty"`
	Notes    string   `json:"notes,omitempty"`
}

func (a AskQuestionAnswer) Answered() bool {
	return a.Chose() || a.Notes != ""
}

// Chose reports whether the user picked an option or gave their own answer, notes aside.
func (a AskQuestionAnswer) Chose() bool {
	return len(a.Picked) > 0 || a.Text != ""
}

func (a AskQuestionAnswer) Joined() string {
	parts := slices.Clone(a.Picked)
	if a.Text != "" {
		parts = append(parts, a.Text)
	}
	return strings.Join(parts, ", ")
}

// AskChatResultPrefix opens AskUserQuestion's result when the user picks "Chat about this" instead of an answer, in sessions saved before several questions per call too.
const AskChatResultPrefix = "The user wants to clarify"

// ApprovalRequest is the generic envelope for every decision the agent needs
// from a human: dangerous-command confirms, AskUserQuestion prompts, and
// plan-mode approvals, with trust prompts joining later.
type ApprovalRequest struct {
	Id        string    `json:"id"`
	Kind      string    `json:"kind" enum:"confirm,ask,plan"`
	CreatedAt time.Time `json:"createdAt"`
	// Tool names the tool a confirm is for; Command is what the prompt shows.
	Tool    string `json:"tool,omitempty"`
	Command string `json:"command,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// Agent names the subagent asking; empty for the main session.
	Agent string `json:"agent,omitempty"`
	// SubagentId is that child's task id, matching StreamEvent.Id. Two children
	// can share a description, so it is the only way a UI can attach the prompt
	// to the right subagent card.
	SubagentId string `json:"subagentId,omitempty"`
	// CallId is the tool call a confirm or a question is for, which its decision names too.
	CallId string `json:"callId,omitempty"`
	// ReplyId is the main conversation's reply the request is drawn in, as its approval_request named it, so a read
	// finding it still waiting draws it there.
	ReplyId   string        `json:"replyId,omitempty"`
	Mode      string        `json:"mode,omitempty"`
	Questions []AskQuestion `json:"questions,omitempty"`
	// Plan and PlanPath are set on plan-kind requests: the finished plan body
	// and the file it was saved to.
	Plan     string `json:"plan,omitempty"`
	PlanPath string `json:"planPath,omitempty"`
	// AllowDir is the directory a confirm's allowDir answer opens for the session, set only where one can.
	AllowDir *AllowedDirectory `json:"allowDir,omitempty"`
}

const OutsideFileConfirmReason = "file is outside the workspace"

const OutsideWriteConfirmReason = "command writes outside the workspace"

func ConfirmGrantsDir(reason string) bool {
	return reason == OutsideFileConfirmReason
}

var fileConfirmTools = []string{"ReadFile", "ReadVideo", "WriteFile", "EditFile", "GlobSearch", "GrepSearch"}

func SplitFileConfirm(command, reason string) (tool, target string, ok bool) {
	if reason != OutsideFileConfirmReason {
		return "", "", false
	}
	tool, target, found := strings.Cut(command, " ")
	if !found || target == "" || !slices.Contains(fileConfirmTools, tool) {
		return "", "", false
	}
	return tool, target, true
}

// The model reads a declined call as the user's answer rather than a failure.
const (
	rejectedToolUse                 = "The user declined this tool call, so it did not run (if it was a file edit, the file is unchanged: new_string is NOT in it)."
	rejectedToolUseFeedback         = rejectedToolUse + " To tell you how to proceed, the user said:\n"
	subagentRejectedToolUse         = "Permission to make this tool call was refused, so it did not run (if it was a file edit, the file is unchanged: new_string is NOT in it)."
	subagentRejectedToolUseFeedback = subagentRejectedToolUse + " The user said:\n"
	// Sessions saved before this wording open a rejection with one of these, and carry any feedback after legacyRejectedFeedbackMark.
	legacyRejectedToolUse         = "The user doesn't want to proceed with this tool use."
	legacySubagentRejectedToolUse = "Permission for this tool use was denied. The tool use"
	legacyRejectedFeedbackMark    = "user said:\n"
)

// RejectedToolUse is the result of a call the user denied, carrying what they typed.
func RejectedToolUse(feedback string) string {
	if strings.TrimSpace(feedback) == "" {
		return rejectedToolUse + " STOP the current work and wait until the user says what to do next."
	}
	return rejectedToolUseFeedback + feedback
}

// SubagentRejectedToolUse is RejectedToolUse for a subagent, which cannot wait for the user to say how to proceed.
func SubagentRejectedToolUse(feedback string) string {
	if strings.TrimSpace(feedback) == "" {
		return subagentRejectedToolUse + " Finish your task another way, or say in your report what this blocked."
	}
	return subagentRejectedToolUseFeedback + feedback
}

// ParseRejectedToolUse reports whether result is RejectedToolUse's or SubagentRejectedToolUse's, and the feedback it carries.
func ParseRejectedToolUse(result string) (feedback string, ok bool) {
	for _, prefix := range []string{rejectedToolUseFeedback, subagentRejectedToolUseFeedback} {
		if feedback, ok := strings.CutPrefix(result, prefix); ok {
			return feedback, true
		}
	}
	if strings.HasPrefix(result, legacyRejectedToolUse) || strings.HasPrefix(result, legacySubagentRejectedToolUse) {
		_, feedback, _ = strings.Cut(result, legacyRejectedFeedbackMark)
		return feedback, true
	}
	return "", strings.HasPrefix(result, rejectedToolUse) || strings.HasPrefix(result, subagentRejectedToolUse)
}

const (
	unattendedToolUse = "Permission was refused automatically: this call needs approval, and nobody in this session can answer a permission prompt. Nothing was done, so do not report it as done and do not try it again; this action, and anything else that needs approval, will be refused the same way until the session ends. Let the user know what was blocked and why you wanted it, then go on with the parts of the task that need no approval. Needed approval for: "
	// Sessions saved before this wording open an automatic denial with this.
	legacyUnattendedToolUse = "Permission for this tool use was denied. It requires approval"
)

// UnattendedToolUse is the result of a call that needed approval in a session nobody could answer it in.
func UnattendedToolUse(what string) string { return unattendedToolUse + what }

// IsUnattendedToolUse reports whether result is UnattendedToolUse's.
func IsUnattendedToolUse(result string) bool {
	return strings.HasPrefix(result, unattendedToolUse) || strings.HasPrefix(result, legacyUnattendedToolUse)
}

// InterruptedMarker is the assistant message recorded when the user stops a turn.
const InterruptedMarker = "[Request interrupted by the user.]"

// ReportScanHeaderPrefix opens the line the daemon puts above a report or a monitor's lines when they hold instruction-shaped text.
const ReportScanHeaderPrefix = "[pw code: subagent report matched"

const (
	userInterruptedTool          = "The user interrupted "
	userInterruptedToolEnd       = " before it finished."
	userInterruptedToolBeforeRun = " before it ran."
	// Older sessions recorded this for a call the stop cut off before it ran.
	legacyUserInterruptedTool = "Tool execution was interrupted by the user."
)

// UserInterruptedTool is the result of a call the user's stop cut off, when its tool fails on the stop.
func UserInterruptedTool(name string) string {
	return userInterruptedTool + name + userInterruptedToolEnd
}

// UserInterruptedToolBeforeRun is the result of a call the user stopped as its hooks or its approval ran, so its tool never began.
func UserInterruptedToolBeforeRun(name string) string {
	return userInterruptedTool + name + userInterruptedToolBeforeRun
}

// IsUserInterruptedTool reports whether result is UserInterruptedTool's, UserInterruptedToolBeforeRun's, or older sessions' wording for them.
func IsUserInterruptedTool(result string) bool {
	return result == legacyUserInterruptedTool || strings.HasPrefix(result, userInterruptedTool) &&
		(strings.HasSuffix(result, userInterruptedToolEnd) || strings.HasSuffix(result, userInterruptedToolBeforeRun))
}

// ExitCodePrefix opens the line Bash ends a command's result with when it did not exit 0.
const ExitCodePrefix = "Exit code: "

// BashExitCode splits a Bash result into its output and the code on its ExitCodePrefix line; ok is false for a run that exited 0.
func BashExitCode(body string) (out string, code int, ok bool) {
	i := strings.LastIndex(body, "\n"+ExitCodePrefix)
	if i < 0 {
		if !strings.HasPrefix(body, ExitCodePrefix) {
			return body, 0, false
		}
		i = 0
	}
	_, _ = fmt.Sscanf(strings.TrimPrefix(body[i:], "\n"), ExitCodePrefix+"%d", &code)
	return strings.TrimRight(body[:i], "\n"), code, true
}

// A target whose root would be the home directory, a directory above it, or a filesystem root grants only itself: that root would cover nearly everything the user owns.
func GrantRoot(target string) (root string, subtree bool) {
	sep := string(filepath.Separator)
	root = filepath.Dir(target)
	if strings.HasSuffix(target, sep) {
		root = filepath.Clean(target)
		target = root
	}
	// Targets arrive canonical, so a symlinked home must be resolved before it can match.
	home, _ := os.UserHomeDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	if root == filepath.Dir(root) || (home != "" && strings.HasPrefix(home+sep, root+sep)) {
		return target, false
	}
	return root, true
}

// UnattendedHeader marks a local approval answer as Unattended.
const UnattendedHeader = "X-PW-Unattended"

// ApprovalAnswer answers any kind; confirm reads Allowed/AllowDir/AllowRules/DenyMessage,
// ask reads Answers/Chat, plan reads Allowed/Mode/Clear/Feedback/Plan.
type ApprovalAnswer struct {
	Allowed     bool     `json:"allowed,omitempty"`
	AllowDir    bool     `json:"allowDir,omitempty"`
	AllowRules  []string `json:"allowRules,omitempty"`
	DenyMessage string   `json:"denyMessage,omitempty"`
	// Answers line up with the ask's Questions; Chat asks the model to talk them through instead.
	Answers []AskQuestionAnswer `json:"answers,omitempty"`
	Chat    bool                `json:"chat,omitempty"`
	// Plan-kind fields. Mode is the permission mode the session leaves plan
	// mode into on approval; the daemon applies it. Clear means the conversation
	// restarts from the plan alone, which the session carries out once the
	// answer lands. Feedback carries a rejection message; Plan the body as
	// approved, which ctrl+g may have edited (empty means as shown), and which
	// the restart builds from.
	Mode     string `json:"mode,omitempty" enum:",read-only,accept-edits,auto,bypass-permissions,plan"`
	Clear    bool   `json:"clear,omitempty"`
	Feedback string `json:"feedback,omitempty"`
	Plan     string `json:"plan,omitempty"`
	// AnsweredBy is the remote user who answered, taken from the request rather than its body.
	AnsweredBy string `json:"-"`
	// Unattended is a confirm denied because nobody can answer it, taken from a local request's header.
	Unattended bool `json:"-"`
}

type RemotePolicyPatch struct {
	NewSessions       *bool   `json:"newSessions,omitempty"`
	Start             *bool   `json:"start,omitempty"`
	Shell             *bool   `json:"shell,omitempty"`
	MaxPermissionMode *string `json:"maxPermissionMode,omitempty" enum:",read-only,accept-edits,auto,bypass-permissions,plan"`
}

// EnableExistingResult counts newly opened sessions and those that could not be changed.
type EnableExistingResult struct {
	Enabled int `json:"enabled"`
	Skipped int `json:"skipped"`
}

// RemoteTunnel states. Off carries the reason in Detail.
const (
	RemoteTunnelConnected  = "connected"
	RemoteTunnelConnecting = "connecting"
	RemoteTunnelOff        = "off"
)

type RemoteTunnel struct {
	State  string `json:"state" enum:"connected,connecting,off"`
	Detail string `json:"detail,omitempty"`
}

type RemotePolicy struct {
	NewSessions       bool   `json:"newSessions"`
	Start             bool   `json:"start"`
	Shell             bool   `json:"shell"`
	MaxPermissionMode string `json:"maxPermissionMode"`
	// Managed reports that the machine's administrator sets the policy, so it can't be changed through piko.
	Managed bool `json:"managed,omitempty"`
}

// SessionState is the control-surface snapshot of a hosted session: everything
// a client renders per-frame (status line, settings menu) without a request.
// It is served by GET .../state and pushed as a "state" event on change.
type SessionState struct {
	ClaudeAccount      string `json:"claudeAccount,omitempty"`
	AntigravityAccount string `json:"antigravityAccount,omitempty"`
	// Carried so a viewer repaints when another window renames the session.
	Name                string       `json:"name,omitempty"`
	AutoName            string       `json:"autoName,omitempty"`
	Model               string       `json:"model"`
	Effort              string       `json:"effort,omitempty"` // counts a level held for the next turn; EffectiveEffort is the running turn's
	Allocation          string       `json:"allocation,omitempty"`
	EffectiveAllocation string       `json:"effectiveAllocation,omitempty"`
	PermissionMode      string       `json:"permissionMode,omitempty"`
	RemoteControl       bool         `json:"remoteControl,omitempty"`
	RemotePolicy        RemotePolicy `json:"remotePolicy"`
	// RemoteURL is where the web app shows this session while remote control is on.
	RemoteURL string `json:"remoteUrl,omitempty"`
	// RemoteTunnel is the daemon's own link to the platform; nil from a daemon
	// that has none.
	RemoteTunnel     *RemoteTunnel `json:"remoteTunnel,omitempty"`
	SupportedEfforts []string      `json:"supportedEfforts,omitempty"`
	// ModelNames maps model IDs to the names a client shows in their place; an ID it leaves out shows as is.
	ModelNames map[string]string `json:"modelNames,omitempty"`
	// EffectiveEffort is the effort actually applied to requests when the
	// model supports it; EffortActive reports whether it is.
	EffectiveEffort string `json:"effectiveEffort,omitempty"`
	EffortActive    bool   `json:"effortActive,omitempty"`
	ToolCallingMode string `json:"toolCallingMode,omitempty"`
	// ToolsDisabled reports the session runs without tools, whether asked to or downgraded after the model rejected them.
	ToolsDisabled        bool   `json:"toolsDisabled,omitempty"`
	UsageStatusLine      string `json:"usageStatusLine,omitempty"`
	InputTokens          int64  `json:"inputTokens,omitempty"`
	OutputTokens         int64  `json:"outputTokens,omitempty"`
	PendingSubagentWork  bool   `json:"pendingSubagentWork,omitempty"`
	SubagentsDisabled    bool   `json:"subagentsDisabled,omitempty"`
	SubagentConcurrency  int    `json:"subagentConcurrency,omitempty"`
	SubagentDailyLimit   int    `json:"subagentDailyLimit,omitempty"`
	SubagentDepth        int    `json:"subagentDepth,omitempty"`
	SubagentModel        string `json:"subagentModel,omitempty"`
	SessionRetentionDays int    `json:"sessionRetentionDays,omitempty"`
	AutoCompactWindow    int64  `json:"autoCompactWindow,omitempty"`
	// Context is unset from a daemon that predates it.
	Context ContextUsage `json:"context,omitzero"`
	// BackgroundShells counts the background commands still running.
	BackgroundShells   int `json:"backgroundShells,omitempty"`
	BackgroundMonitors int `json:"backgroundMonitors,omitempty"`
	// SubagentUsage holds each subagent's own token counts, keyed by its id; one with none yet is left out.
	SubagentUsage map[string]SubagentUsage `json:"subagentUsage,omitempty"`
	// Attribution is agent-side (it shapes the commits the agent authors),
	// unlike the purely client-local rendering preferences.
	Attribution bool       `json:"attribution,omitempty"`
	Goal        GoalStatus `json:"goal,omitzero"`
	// PasteInlineMaxBytes is the largest paste the current model gets inline;
	// bigger ones are sent as a saved file. Zero from a daemon that predates
	// paste uploads.
	PasteInlineMaxBytes int64 `json:"pasteInlineMaxBytes,omitempty"`
	// PasteSessions is set by a daemon that takes PasteRef.Session and draft pastes; older ones reject both.
	PasteSessions bool `json:"pasteSessions,omitempty" hidden:"true"`
	// Worktree is the session's directory in the git worktree it moved into, empty while it works where it launched.
	Worktree string `json:"worktree,omitempty"`
	// AddDirs are the directories open to the file tools besides the working directory: --add-dir, the settings, then /add-dir.
	AddDirs []AddedDirectory `json:"addDirs,omitempty"`
	// AllowedDirs are the directories approvals opened for the session.
	AllowedDirs []AllowedDirectory `json:"allowedDirs,omitempty"`
}

type SubagentUsage struct {
	InputTokens  int64 `json:"inputTokens,omitempty"`
	OutputTokens int64 `json:"outputTokens,omitempty"`
	// LatestInputTokens is its latest request's input, cached tokens included.
	LatestInputTokens int64 `json:"latestInputTokens,omitempty"`
}

// ContextUsage is how full the live context is, against the size auto-compaction runs at.
type ContextUsage struct {
	Tokens          int64 `json:"tokens"`
	TokensEstimated bool  `json:"tokensEstimated,omitempty"`
	// Limit is the window the context fills, the user's compaction cap when lower.
	Limit          int64 `json:"limit"`
	LimitEstimated bool  `json:"limitEstimated,omitempty"`
	CompactAt      int64 `json:"compactAt"`
}

func remoteTunnelEqual(a, b *RemoteTunnel) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Equal reports whether two snapshots would render identically, so the daemon
// can suppress no-op state events.
func (s SessionState) Equal(o SessionState) bool {
	return s.Name == o.Name &&
		s.AutoName == o.AutoName &&
		s.AntigravityAccount == o.AntigravityAccount &&
		s.Model == o.Model &&
		s.Effort == o.Effort &&
		s.Allocation == o.Allocation &&
		s.EffectiveAllocation == o.EffectiveAllocation &&
		s.PermissionMode == o.PermissionMode &&
		s.RemoteControl == o.RemoteControl &&
		s.RemotePolicy == o.RemotePolicy &&
		s.RemoteURL == o.RemoteURL &&
		remoteTunnelEqual(s.RemoteTunnel, o.RemoteTunnel) &&
		slices.Equal(s.SupportedEfforts, o.SupportedEfforts) &&
		maps.Equal(s.ModelNames, o.ModelNames) &&
		s.EffectiveEffort == o.EffectiveEffort &&
		s.EffortActive == o.EffortActive &&
		s.ToolCallingMode == o.ToolCallingMode &&
		s.ToolsDisabled == o.ToolsDisabled &&
		s.UsageStatusLine == o.UsageStatusLine &&
		s.InputTokens == o.InputTokens &&
		s.OutputTokens == o.OutputTokens &&
		s.PendingSubagentWork == o.PendingSubagentWork &&
		s.SubagentsDisabled == o.SubagentsDisabled &&
		s.SubagentConcurrency == o.SubagentConcurrency &&
		s.SubagentDailyLimit == o.SubagentDailyLimit &&
		s.SubagentDepth == o.SubagentDepth &&
		s.SubagentModel == o.SubagentModel &&
		s.SessionRetentionDays == o.SessionRetentionDays &&
		s.AutoCompactWindow == o.AutoCompactWindow &&
		s.Context == o.Context &&
		s.BackgroundShells == o.BackgroundShells &&
		s.BackgroundMonitors == o.BackgroundMonitors &&
		maps.Equal(s.SubagentUsage, o.SubagentUsage) &&
		s.Attribution == o.Attribution &&
		s.PasteInlineMaxBytes == o.PasteInlineMaxBytes &&
		s.PasteSessions == o.PasteSessions &&
		s.Worktree == o.Worktree &&
		slices.EqualFunc(s.AddDirs, o.AddDirs, func(a, b AddedDirectory) bool { return a.Path == b.Path && slices.Equal(a.Scopes, b.Scopes) }) &&
		slices.Equal(s.AllowedDirs, o.AllowedDirs) &&
		// ElapsedMs is deliberately left out: a running goal's clock would
		// otherwise make every snapshot differ and emit a state event per read.
		s.Goal.Active == o.Goal.Active &&
		s.Goal.Paused == o.Goal.Paused &&
		s.Goal.Checking == o.Goal.Checking
}

// SessionSettingsPatch mutates a hosted session's control surface; every
// present field maps to exactly one agent setter. Persist* additionally save
// the new value as the user default.
type SessionSettingsPatch struct {
	ClaudeAccount *string `json:"claudeAccount,omitempty"`
	// AntigravityAccount is the Antigravity login the session's Antigravity models run as.
	AntigravityAccount *string `json:"antigravityAccount,omitempty"`
	Model              *string `json:"model,omitempty"`
	Effort             *string `json:"effort,omitempty"`
	Allocation         *string `json:"allocation,omitempty"`
	PermissionMode     *string `json:"permissionMode,omitempty" enum:",read-only,accept-edits,auto,bypass-permissions,plan"`
	// RemoteControl opens or closes the session to remote drive; refused from a
	// remote origin.
	RemoteControl             *bool   `json:"remoteControl,omitempty"`
	SubagentModel             *string `json:"subagentModel,omitempty"`
	SubagentsDisabled         *bool   `json:"subagentsDisabled,omitempty"`
	SubagentConcurrency       *int    `json:"subagentConcurrency,omitempty"`
	SubagentDailyLimit        *int    `json:"subagentDailyLimit,omitempty"`
	SubagentDepth             *int    `json:"subagentDepth,omitempty"`
	SessionRetentionDays      *int    `json:"sessionRetentionDays,omitempty"`
	AutoCompactWindow         *int64  `json:"autoCompactWindow,omitempty"`
	Attribution               *bool   `json:"attribution,omitempty"`
	PersistModel              bool    `json:"persistModel,omitempty"`
	PersistEffort             bool    `json:"persistEffort,omitempty"`
	PersistAllocation         bool    `json:"persistAllocation,omitempty"`
	PersistClaudeAccount      bool    `json:"persistClaudeAccount,omitempty"`
	PersistAntigravityAccount bool    `json:"persistAntigravityAccount,omitempty"`
	// Announce says, without applying them, settings the session already runs on: a launch's picks from before it existed.
	Announce bool `json:"announce,omitempty"`
}

// TurnResult summarizes a completed turn on its "done" event: what one-shot
// mode prints and the JSON envelope reports.
type TurnResult struct {
	Iters        int   `json:"iters,omitempty"`
	InputTokens  int64 `json:"inputTokens,omitempty"`
	OutputTokens int64 `json:"outputTokens,omitempty"`
	// EstimatedCost is in dollars.
	EstimatedCost float64  `json:"estimatedCost,omitempty"`
	Model         string   `json:"model,omitempty"`
	Skills        []string `json:"skills,omitempty"`
	// BlockedByHook carries the reason when a hook rejected the prompt, so
	// automation can tell "blocked" from "empty".
	BlockedByHook string `json:"blockedByHook,omitempty"`
}

// TurnEnd is the line a turn ends with.
type TurnEnd struct {
	// DurationMs leaves out time the main conversation's own approvals waited, except on the line that ends a wait on background agents, which counts all the time since the first turn that waited.
	DurationMs int64     `json:"durationMs"`
	EndedAt    time.Time `json:"endedAt"`
	// PendingAgents counts the background agents the turn left running or undelivered.
	PendingAgents int `json:"pendingAgents,omitempty"`
}

// MCPStatus is one MCP server's connect outcome on an "mcp_status" event.
type MCPStatus struct {
	Server  string `json:"server"`
	Tools   int    `json:"tools,omitempty"`
	Prompts int    `json:"prompts,omitempty"`
	Err     string `json:"err,omitempty"`
}

// ClearRequest names the asking window, which skips its own reset; empty resets every window.
type ClearRequest struct {
	Client string `json:"client,omitempty"`
}

type ClearResponse struct {
	Id string `json:"id"`
}

// GoalStatus is where the session's /goal loop stands. ElapsedMs is the working
// time measured when the snapshot was taken, so a client ticking a clock adds its
// own elapsed since it received this.
type GoalStatus struct {
	Active bool `json:"active,omitempty"`
	Paused bool `json:"paused,omitempty"`
	// Checking marks an evaluation in flight, which clients render as activity:
	// the session spends tokens on it without a turn to show for it.
	Checking  bool  `json:"checking,omitempty"`
	ElapsedMs int64 `json:"elapsedMs,omitempty"`
}

// Goal loop outcomes, carried on EventGoal. An empty outcome means the loop is
// continuing with another turn.
const (
	GoalOutcomeAchieved = "achieved"
	// GoalOutcomeStopped covers every other reason the loop is not continuing:
	// the evaluator failed, or the goal was cleared or paused mid-check. Only the
	// evaluator failure has anything to say, so a stopped outcome carrying no Err
	// is a control signal for a run following the loop and renders nothing.
	GoalOutcomeStopped = "stopped"
)

// GoalProgress is an EventGoal's whole payload: facts a client renders in its own
// idiom, rather than a line formatted for one terminal.
type GoalProgress struct {
	Turns int `json:"turns,omitempty"`
	// Carried on every step so a client can show what a turn is for without
	// fetching status alongside it.
	Condition string `json:"condition,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Outcome   string `json:"outcome,omitempty" enum:",achieved,stopped"`
	// Err is set when the check itself failed rather than returning a verdict.
	Err string `json:"err,omitempty"`
	// ResumeAt is set when the goal is checked again at that time: once a usage limit resets, or, with Err, after an
	// outage failed the check.
	ResumeAt *time.Time `json:"resumeAt,omitempty"`
	// WaitedMs is set on a check-in: how long the check has waited on background
	// work still running, before a turn that checks on it.
	WaitedMs int64 `json:"waitedMs,omitempty"`
	// ElapsedMs and Tokens report the run as a whole, not this step.
	ElapsedMs int64 `json:"elapsedMs,omitempty"`
	Tokens    int64 `json:"tokens,omitempty"`
}

// DecodeGoalProgress reads a goal_progress HistoryItem's Text.
func DecodeGoalProgress(body string) (GoalProgress, bool) {
	var p GoalProgress
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		return GoalProgress{}, false
	}
	return p, true
}

// GoalRequest carries /goal's argument: a condition, empty to read, or one of
// the clear and resume words.
type GoalRequest struct {
	Args string `json:"args,omitempty"`
	// Client identifies the asking window so its own echo is suppressed.
	Client string `json:"client,omitempty"`
}

// GoalResponse is /goal's display text plus the loop state after the call. Any
// turn the command owes is started daemon-side, so it arrives on the event feed
// rather than coming back here for the caller to submit.
type GoalResponse struct {
	Output string     `json:"output"`
	Status GoalStatus `json:"status,omitzero"`
	// Condition is the unfinished goal's, read on demand by /goal edit rather
	// than riding every state snapshot.
	Condition string `json:"condition,omitempty"`
	// Turns, Tokens and Reason are the unfinished goal's run so far: the checks
	// made, the tokens spent since it was set, and why the last check found it unmet.
	Turns  int    `json:"turns,omitempty"`
	Tokens int64  `json:"tokens,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// PlanResponse.Action values, each naming what the caller owes after /plan.
const (
	// PlanActionAnswer renders Output, which is prose the session wrote.
	PlanActionAnswer = "answer"
	// PlanActionShow renders Plan: the session's plan and the file holding it.
	PlanActionShow = "show"
	// PlanActionTurn sends the request the caller passed as Args as a turn.
	PlanActionTurn = "turn"
	// PlanActionOpen hands Plan.Path to an editor, which only a client sharing
	// the daemon's filesystem can do.
	PlanActionOpen = "open"
	// PlanActionQuiet says nothing: the mode switch was the whole answer.
	PlanActionQuiet = "quiet"
)

// PlanOpenArg is the Args value that hands the plan file to an editor rather
// than answering with it.
const PlanOpenArg = "open"

type PlanRequest struct {
	Args string `json:"args,omitempty"`
	// Client identifies the asking window so its own echo is suppressed.
	Client string `json:"client,omitempty"`
}

// PlanResponse is what /plan did. PermissionMode is the mode after the call, so
// a status line drawn straight after does not show the one it just left.
type PlanResponse struct {
	Action         string   `json:"action" enum:"answer,show,turn,open,quiet"`
	Output         string   `json:"output,omitempty"`
	Plan           PlanInfo `json:"plan,omitzero"`
	PermissionMode string   `json:"permissionMode,omitempty"`
}

// CompactRequest names the asking window, which skips reseeding over the /compact it already shows, and which "command_started" names.
type CompactRequest struct {
	Focus  string `json:"focus,omitempty"`
	Client string `json:"client,omitempty"`
}

// CompactResponse's Output is the summary when Compacted, else why nothing was compacted.
type CompactResponse struct {
	Output    string `json:"output"`
	Compacted bool   `json:"compacted"`
}

// CommandRequest runs one built-in slash command against the hosted session.
// Commands with their own typed route (/clear, /compact, /goal, /plan) are
// refused here.
type CommandRequest struct {
	Name string `json:"name" minLength:"1"`
	Args string `json:"args,omitempty"`
}

type CommandResponse struct {
	Output string `json:"output"`
	// ShellSandboxDefault is the selection for this /status caller, not a record of what ran.
	ShellSandboxDefault string `json:"shellSandboxDefault,omitempty"`
	// Note is a passing condition the command hit, apart from Output so each client can say how to run it again.
	Note string `json:"note,omitempty"`
	// Refreshing is set while the answer comes from a cache the daemon is reading again, so asking again soon shows the new read.
	Refreshing bool `json:"refreshing,omitempty"`
	// Cached is set when the answer comes from a cache the daemon keeps current, which a client asks again to stay current.
	Cached bool `json:"cached,omitempty"`
	// Status, Cost and Usage are what /status, /cost and /usage printed, as data for a client that draws them.
	Status *StatusReport  `json:"status,omitempty"`
	Cost   *SessionUsage  `json:"cost,omitempty"`
	Usage  *ProviderUsage `json:"usage,omitempty"`
}

// StatusReport is what /status shows of a session.
type StatusReport struct {
	Version    string `json:"version"`
	Name       string `json:"name,omitempty"`
	Session    string `json:"session,omitempty"`
	Transcript string `json:"transcript,omitempty"`
	Workspace  string `json:"workspace"`
	// Platform is the host of the platform the session reaches.
	Platform           string `json:"platform,omitempty"`
	RemoteControl      bool   `json:"remoteControl"`
	Model              string `json:"model"`
	ClaudeAccount      string `json:"claudeAccount,omitempty"`
	AntigravityAccount string `json:"antigravityAccount,omitempty"`
	// AntigravityPlan is the Google AI plan an Antigravity session's account has, such as Google AI Ultra.
	AntigravityPlan string `json:"antigravityPlan,omitempty"`
	Effort          string `json:"effort,omitempty"`
	// EffortApplied is the level the model runs Effort as, empty when it takes no level.
	EffortApplied  string          `json:"effortApplied,omitempty"`
	Allocation     string          `json:"allocation,omitempty"`
	MCPServers     MCPServerCounts `json:"mcpServers"`
	PermissionMode string          `json:"permissionMode"`
	// Sandbox is the OS sandbox this caller's shell commands run under by default.
	Sandbox  ShellSandbox `json:"sandbox"`
	Messages int          `json:"messages"`
	Usage    SessionUsage `json:"usage"`
	// BackgroundCommands counts the background shell commands still running.
	BackgroundCommands int `json:"backgroundCommands,omitempty"`
}

// ShellSandbox is the OS sandbox a caller's shell commands run under by default.
type ShellSandbox struct {
	// State is on, off, unavailable or blocked.
	State string `json:"state"`
	// Method runs commands while on: seatbelt, bwrap, landlock or seccomp.
	Method string `json:"method,omitempty"`
	// Network is what a command may reach while on: all, loopback (the host's), private (its own loopback only) or none; empty when the method doesn't say.
	Network string `json:"network,omitempty"`
	// Sockets is set when selected Unix sockets are allowed.
	Sockets bool `json:"sockets,omitempty"`
	// Off says why it's off: bypass (bypass-permissions mode), disabled (sandbox.enabled is false) or mode (Mode runs commands without it by default).
	Off  string `json:"off,omitempty"`
	Mode string `json:"mode,omitempty"`
	// Reason is why it's unavailable or blocked, as the machine words it.
	Reason string `json:"reason,omitempty"`
}

// MCPServerCounts counts a session's MCP servers in each state.
type MCPServerCounts struct {
	Connected  int `json:"connected,omitempty"`
	Connecting int `json:"connecting,omitempty"`
	Disabled   int `json:"disabled,omitempty"`
	Failed     int `json:"failed,omitempty"`
}

// SessionUsage is a session's tokens, context and estimated cost.
type SessionUsage struct {
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
	// CachedTokens is the share of InputTokens the provider served from its prompt cache.
	CachedTokens int64 `json:"cachedTokens,omitempty"`
	Turns        int   `json:"turns"`
	// Estimated is set when the totals were counted here because the provider reported none.
	Estimated bool `json:"estimated,omitempty"`
	// Incomplete is set when earlier requests have no recorded usage, so the totals cover recorded requests only.
	Incomplete bool `json:"incomplete,omitempty"`
	// Cost is the estimated cost in US dollars, 0 for a model with no pricing.
	Cost float64 `json:"cost,omitempty"`
	// ContextTokens is the live context's size, which compaction shrinks.
	ContextTokens    int64 `json:"contextTokens"`
	ContextEstimated bool  `json:"contextEstimated,omitempty"`
	// ContextLimit is the window the context fills, the user's compaction cap when lower; 0 until the model's is known.
	ContextLimit          int64 `json:"contextLimit,omitempty"`
	ContextLimitEstimated bool  `json:"contextLimitEstimated,omitempty"`
	// Time is unset for a subagent, whose time counts toward its session's, and before any work.
	Time *SessionTime `json:"time,omitempty"`
}

// SessionTime splits a session's working time, its subagents' included, so that the three add up to it.
type SessionTime struct {
	AiMs    int64 `json:"aiMs"`
	ToolsMs int64 `json:"toolsMs"`
	// WaitingMs is the time only an approval or a question held the session up.
	WaitingMs    int64      `json:"waitingMs"`
	SlowestTools []ToolTime `json:"slowestTools,omitempty"`
	// Incomplete is set when earlier work was not timed.
	Incomplete bool `json:"incomplete,omitempty"`
}

// ToolTime is how long a session's calls of one tool took.
type ToolTime struct {
	Name       string `json:"name"`
	DurationMs int64  `json:"durationMs"`
	Calls      int    `json:"calls"`
}

// ProviderUsage is the limits of the provider, or Claude Code account, a session's model runs on.
type ProviderUsage struct {
	// Provider names the platform provider; a Claude Code subscription has an Account instead.
	Provider string `json:"provider,omitempty"`
	Account  string `json:"account,omitempty"`
	Plan     string `json:"plan,omitempty"`
	// FetchedAt is when the provider reported its limits or the daemon read the account's limits.
	FetchedAt *time.Time   `json:"fetchedAt,omitempty"`
	Limits    []UsageLimit `json:"limits"`
}

// UsageLimit is one of a provider's limits and how much of it is used.
type UsageLimit struct {
	// ID names the limit uniquely among the answer's.
	ID string `json:"id"`
	// Kind marks a limit piko names itself rather than by its window: extra_usage, or weekly_scoped for one Claude Code scopes.
	Kind string `json:"kind,omitempty"`
	// WindowMinutes is how long the limit's window runs, such as 300 for five hours or 10080 for a week; 0 when it has none.
	WindowMinutes int64 `json:"windowMinutes,omitempty"`
	// Name is the provider's own name for the limit, which tells apart limits that share a window.
	Name string `json:"name,omitempty"`
	// Model names the model a limit applies to alone.
	Model       string     `json:"model,omitempty"`
	UsedPercent *float64   `json:"usedPercent,omitempty"`
	Used        *float64   `json:"used,omitempty"`
	Limit       *float64   `json:"limit,omitempty"`
	Remaining   *float64   `json:"remaining,omitempty"`
	Unit        string     `json:"unit,omitempty"`
	ResetsAt    *time.Time `json:"resetsAt,omitempty"`
}

const ShellSandboxStatusLabel = "Shell sandbox (session default): "

// WithSandboxStatus never infers a missing machine report from the client's OS or permission mode.
func (r CommandResponse) WithSandboxStatus(name string) CommandResponse {
	if strings.TrimPrefix(strings.TrimSpace(name), "/") == "status" && r.ShellSandboxDefault == "" {
		r.ShellSandboxDefault = "unknown (not reported by this daemon)"
		r.Output = strings.TrimRight(r.Output, "\n") + "\n" + ShellSandboxStatusLabel + r.ShellSandboxDefault + "\n"
	}
	return r
}

// Text is the answer for a reader with no retry of its own to offer.
func (r CommandResponse) Text() string {
	if r.Note == "" {
		return r.Output
	}
	return strings.TrimSpace(r.Output + "\n\n" + r.Note)
}

type DirectionRequest struct {
	// SendId names this send as MessageRequest.SendId does.
	SendId string     `json:"sendId,omitempty" maxLength:"64"`
	Text   string     `json:"text" minLength:"1"`
	Pastes []PasteRef `json:"pastes,omitempty"`
	Images []ImageRef `json:"images,omitempty"`
}

type DirectionResponse struct {
	Delivered bool `json:"delivered"`
	// Id names the delivered message, for taking it back and for matching the user_note that reports the model read it.
	Id string `json:"id,omitempty"`
}

// DirectionWithdrawRequest takes back steered messages by the ids their delivery returned.
type DirectionWithdrawRequest struct {
	Ids []string `json:"ids" minItems:"1"`
}

// DirectionWithdrawResponse lists the messages taken back; the model already has the rest.
type DirectionWithdrawResponse struct {
	Withdrawn []string `json:"withdrawn"`
}

// CommandOutputRequest records a client-executed command and its output into
// the transcript, mirroring the TUI's selective recording.
type CommandOutputRequest struct {
	Name   string `json:"name" minLength:"1"`
	Args   string `json:"args,omitempty"`
	Output string `json:"output,omitempty"`
	// Client identifies the recording window so its own echo is suppressed.
	Client string `json:"client,omitempty"`
}

// RecordsOutput reports whether the conversation keeps what the named command
// printed, which also carries it into the session file. Only commands whose
// record carries state a resume rebuilds do; what a command shows is for the
// user alone, so display output never reaches the model.
func RecordsOutput(name string) bool {
	return slices.Contains([]string{"plan", "goal", "fork", "subtask", "approve"}, name)
}

type ImageUploadRequest struct {
	Seq  int    `json:"seq"`
	Mime string `json:"mime,omitempty"`
	// Data is the raw image, base64 in JSON; empty when Staged names it.
	Data []byte `json:"data,omitempty" maxLength:"8388608"`
	// Staged is the token POST /v1/images answered with, for an image uploaded before the session existed.
	Staged string `json:"staged,omitempty" pattern:"^[0-9a-f]{32}$"`
}

type ImageUploadResponse struct {
	Path string `json:"path"`
}

// StagedImageRequest is an image uploaded before there is a session to save it with.
type StagedImageRequest struct {
	Mime string `json:"mime" enum:"image/png,image/jpeg,image/gif,image/webp"`
	// Data is the raw image, base64 in JSON.
	Data []byte `json:"data" maxLength:"8388608"`
}

// StagedImageResponse names a staged image for a session's image upload to take as Staged.
type StagedImageResponse struct {
	Token string `json:"token"`
}

const MaxPasteBytes = 16 << 20

// MaxImageBytes caps one image attachment; the TUI's own paste cap is 5MiB, so
// anything past this is not a paste the TUI produced.
const MaxImageBytes = 6 << 20

// AttachmentUploadTimeout lets base64-encoded images and pastes cross a slow agent relay.
const AttachmentUploadTimeout = 10 * time.Minute

// MaxImageBodyBytes bounds the base64 image and its JSON envelope.
const MaxImageBodyBytes = (MaxImageBytes+2)/3*4 + 4096

// MaxFileBytes caps one attached file, such as a video the agent reads with its tools.
const MaxFileBytes = 512 << 20

// FileUploadTimeout lets the largest file cross a slow agent relay.
const FileUploadTimeout = 30 * time.Minute

// FileUploadResponse is where the machine saved an attached file, for the message to name.
type FileUploadResponse struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

// RecapTimeout bounds the model call a recap makes, and so how long a request asking for one stays open.
const RecapTimeout = time.Minute

// CompactTimeout bounds a manual compaction, and so how long a request asking for one stays open.
const CompactTimeout = 5 * time.Minute

// MaxPasteBodyBytes bounds a paste upload: the largest paste, base64-encoded, plus its JSON.
const MaxPasteBodyBytes = (MaxPasteBytes+2)/3*4 + 4096

type TextUploadRequest struct {
	// Data is the raw text, base64 in JSON (like images) so escaping can't
	// inflate it; the limit is 16MiB encoded.
	Data []byte `json:"data" maxLength:"22369624"`
}

// TextUploadResponse names the saved paste. The daemon numbers pastes per
// session, so windows sharing one never reuse a number.
type TextUploadResponse struct {
	Id          int    `json:"id"`
	Placeholder string `json:"placeholder"`
	Lines       int    `json:"lines"`
	Bytes       int    `json:"bytes"`
	Path        string `json:"path"`
	Session     string `json:"session,omitempty"`
}

// SubagentStatus is how a subagent's latest run stands.
type SubagentStatus string

const (
	// SubagentRunning is a delegated task or a turn the user prompted still in flight.
	SubagentRunning SubagentStatus = "running"
	// SubagentDone is also a subagent revived from disk, whose last run is unknown.
	SubagentDone    SubagentStatus = "done"
	SubagentFailed  SubagentStatus = "failed"
	SubagentStopped SubagentStatus = "stopped"
)

// Subagent describes one live child of the session root.
type Subagent struct {
	ID          string `json:"id"`
	Description string `json:"description,omitempty"`
	Background  bool   `json:"background,omitempty"`
	Color       string `json:"color,omitempty"`
	AgentType   string `json:"agentType,omitempty"`
	Model       string `json:"model,omitempty"`
	// Status is always sent; a daemon that predates it sends none.
	Status SubagentStatus `json:"status" enum:"running,done,failed,stopped"`
	// StartedAt and EndedAt bound the latest run: EndedAt is unset while it runs, and both for a subagent revived from disk.
	StartedAt *time.Time `json:"startedAt,omitempty"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
	// Current is set while it runs, and after that until the session's next message from the user.
	Current bool `json:"current,omitempty"`
	// AwaitingApproval is set while it runs and waits on an approval.
	AwaitingApproval bool `json:"awaitingApproval,omitempty"`
	// Usage is its entry in SessionState.SubagentUsage, unset while it has none.
	Usage *SubagentUsage `json:"usage,omitempty"`
}

// SubagentDetail is a subagent with its conversation, to follow on the session's event feed.
type SubagentDetail struct {
	Subagent
	History []HistoryItem `json:"history"`
	// HistoryStart, HistoryPrefix and Earlier are as SessionDetail's, on the end of a history read without the rest.
	HistoryStart  int             `json:"historyStart,omitempty"`
	HistoryPrefix string          `json:"historyPrefix,omitempty"`
	Earlier       *HistoryEarlier `json:"earlier,omitempty"`
	// Settled is how far the history only a rewrite changes reaches, on such an end: a reader sends it with its next
	// read, whose History then begins no later, so what the reader holds before that still stands.
	Settled          *HistoryMark      `json:"settled,omitempty"`
	Approvals        []ApprovalRequest `json:"approvals"`
	WithdrawnNoteIds []string          `json:"withdrawnNoteIds,omitempty"`
	// LastSeq is the session feed's high-water mark at this read: History and Approvals hold what the feed carried up to it.
	LastSeq int64 `json:"lastSeq"`
}

type ShellRequest struct {
	Command string `json:"command" minLength:"1"`
	// Client is the asking window, which already shows the run.
	Client string `json:"client,omitempty"`
	// ReplyTurnId names the reply the session starts, so the asking window routes its events before the response lands.
	ReplyTurnId string `json:"replyTurnId,omitempty"`
}

// ShellBackgroundRequest names the window moving commands to the background, as only the `!` command it ran is its to move.
type ShellBackgroundRequest struct {
	Client string `json:"client"`
}

// ShellDetachResponse says whether a `!` command moved; the run's own response follows once it has.
type ShellDetachResponse struct {
	Moved bool `json:"moved"`
}

type ShellResponse struct {
	Output string `json:"output"`
	// Stop is why the owner's hook asked that the model not react to the run.
	Stop string `json:"stop,omitempty"`
	// ReplyTurnId is the reply the session started; empty after a Stop or a move to the background, or when a turn already running or waiting reads the output.
	ReplyTurnId string `json:"replyTurnId,omitempty"`
	// ReplyId is the reply the run is drawn in, which the turn reading its output goes on.
	ReplyId string `json:"replyId,omitempty"`
}

// PromptCheckRequest pre-validates a /name invocation of a skill or custom
// command before submit, mirroring ValidateSlashPrompt.
type PromptCheckRequest struct {
	Name string `json:"name" minLength:"1"`
	Args string `json:"args,omitempty"`
}

type PromptCheckResponse struct {
	Ok bool `json:"ok"`
	// Error is the validation message when not ok.
	Error string `json:"error,omitempty"`
}

type MCPPromptResponse struct {
	Prompt string `json:"prompt"`
}

type MCPEnabledRequest struct {
	Enabled bool `json:"enabled"`
}

type ReauthRequest struct {
	// Credential is empty for a plain re-resolve of the stored credential.
	Credential string `json:"credential,omitempty"`
}

type ReauthResponse struct {
	Message string `json:"message,omitempty"`
}

// SlashCommand is one palette entry.
type SlashCommand struct {
	Name        string `json:"name"`
	Usage       string `json:"usage,omitempty"`
	Description string `json:"description,omitempty"`
	// MCP marks a merged MCP prompt entry, so re-merges replace it without touching a user command named mcp__….
	MCP     bool     `json:"mcp,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
}

// Palette is everything the client's slash palette and pre-submit checks need.
type Palette struct {
	Commands   []SlashCommand `json:"commands,omitempty"`
	MCPPrompts []SlashCommand `json:"mcpPrompts,omitempty"`
	// Prompts are the invocable skill and custom-command names (HasSlashPrompt).
	Prompts []string `json:"prompts,omitempty"`
	// ToolHeaders maps wire tool names to their transcript headers; refreshed
	// on mcp_status events, since MCP tools register theirs dynamically.
	ToolHeaders map[string]ToolHeader `json:"toolHeaders,omitempty"`
}

// MaxDirectories is how many folders one Directories answer lists.
const MaxDirectories = 1000

// Directories is the folders in one directory of the machine, for choosing where a session starts.
type Directories struct {
	// Path is the directory listed, absolute, with ~ expanded.
	Path string `json:"path"`
	// Home is the home directory of the daemon's user, which an empty path and ~ list.
	Home    string      `json:"home,omitempty"`
	Entries []Directory `json:"entries"`
	// Truncated reports more folders than MaxDirectories; a name filter reaches the rest.
	Truncated bool `json:"truncated,omitempty"`
}

type Directory struct {
	Name string `json:"name"`
	// Repository marks a folder holding a .git, as a repository or one of its worktrees does.
	Repository bool `json:"repository,omitempty"`
}

// ToolHeader titles a tool in the transcript: Label replaces the wire name, and Arg is the one argument shown bare.
type ToolHeader struct {
	Label string `json:"label"`
	Arg   string `json:"arg,omitempty"`
}

type PlanInfo struct {
	Body string `json:"body,omitempty"`
	Path string `json:"path,omitempty"`
}

type WorkspaceFilePreview struct {
	Content string `json:"content"`
}

// Shell is a background command still running, as the background panel lists it.
type Shell struct {
	ID      string    `json:"id"`
	Command string    `json:"command"`
	Started time.Time `json:"started"`
}

// ShellOutput is the end of a background command's output and how many bytes it wrote in all.
type ShellOutput struct {
	Content string `json:"content"`
	Bytes   int    `json:"bytes"`
}

// MCPServer is one MCP server's state for the /mcp browser.
type MCPServer struct {
	Name       string      `json:"name"`
	Connected  bool        `json:"connected,omitempty"`
	Connecting bool        `json:"connecting,omitempty"`
	Disabled   bool        `json:"disabled,omitempty"`
	Err        string      `json:"err,omitempty"`
	Transport  string      `json:"transport,omitempty"`
	Command    string      `json:"command,omitempty"`
	Args       []string    `json:"args,omitempty"`
	URL        string      `json:"url,omitempty"`
	ConfigPath string      `json:"configPath,omitempty"`
	Tools      []MCPTool   `json:"tools,omitempty"`
	Prompts    []MCPPrompt `json:"prompts,omitempty"`
}

type MCPTool struct {
	Name        string `json:"name"`
	FullName    string `json:"fullName,omitempty"`
	Description string `json:"description,omitempty"`
	// Parameters is the tool's JSON-Schema parameter object, pre-serialized.
	Parameters string `json:"parameters,omitempty"`
}

type MCPPrompt struct {
	Name        string   `json:"name"`
	FullName    string   `json:"fullName,omitempty"`
	Description string   `json:"description,omitempty"`
	Args        []string `json:"args,omitempty"`
}

// HooksStatus is the configured-hooks snapshot for the /hooks browser.
type HooksStatus struct {
	Available    bool        `json:"available,omitempty"`
	Disabled     bool        `json:"disabled,omitempty"`
	HasUntrusted bool        `json:"hasUntrusted,omitempty"`
	Events       []HookEvent `json:"events,omitempty"`
	Activity     []string    `json:"activity,omitempty"`
}

type HookEvent struct {
	Name         string        `json:"name"`
	Description  string        `json:"description,omitempty"`
	MatcherField string        `json:"matcherField,omitempty"` // empty for a matcher-less event
	Dormant      bool          `json:"dormant,omitempty"`
	DormantNote  string        `json:"dormantNote,omitempty"`
	Matchers     []HookMatcher `json:"matchers,omitempty"`
}

type HookMatcher struct {
	Matcher string     `json:"matcher,omitempty"`
	Hooks   []HookInfo `json:"hooks,omitempty"`
}

type HookInfo struct {
	Display   string  `json:"display,omitempty"`
	Type      string  `json:"type,omitempty"`
	Timeout   float64 `json:"timeout,omitempty"` // seconds; 0 is the event's default
	Source    string  `json:"source,omitempty"`
	Untrusted bool    `json:"untrusted,omitempty"`
}

// SkillsStatus is the session's skills, then the custom commands whose shell trust gates, for /skills.
type SkillsStatus struct {
	Skills   []SkillInfo    `json:"skills,omitempty"`
	Problems []SkillProblem `json:"problems,omitempty"`
}

// SkillInfo is one skill, or a custom command when Command is set.
type SkillInfo struct {
	Name         string `json:"name"`
	Command      bool   `json:"command,omitempty"`
	ArgumentHint string `json:"argumentHint,omitempty"`
	Description  string `json:"description,omitempty"`
	Source       string `json:"source,omitempty"`
	// Path is the skill's directory or the command's file; a built-in skill has none.
	Path           string     `json:"path,omitempty"`
	Disabled       bool       `json:"disabled,omitempty"`
	UserInvocable  bool       `json:"userInvocable,omitempty"`
	ModelInvocable bool       `json:"modelInvocable,omitempty"`
	OverModelLimit bool       `json:"overModelLimit,omitempty"`
	Reserved       bool       `json:"reserved,omitempty"` // a built-in command has the name
	ShadowsCommand bool       `json:"shadowsCommand,omitempty"`
	Shadowed       []string   `json:"shadowed,omitempty"` // same-named skills this one hides
	Trust          SkillTrust `json:"trust,omitempty"`
	AllowedTools   []string   `json:"allowedTools,omitempty"`
	DynamicShell   bool       `json:"dynamicShell,omitempty"`
	// Active means the skill was invoked in this session, so its resources are open to the model.
	Active bool `json:"active,omitempty"`
	// Tokens estimates what the skill's catalog entry costs the model's context.
	Tokens int `json:"tokens,omitempty"`
}

// SkillTrust says whether a skill's shell and allowed tools may run; empty when it declares neither.
type SkillTrust string

const (
	SkillTrustImplicit SkillTrust = "implicit" // personal or built-in, trusted for where it lives
	SkillTrustSaved    SkillTrust = "saved"
	SkillTrustRequired SkillTrust = "required"
)

type SkillProblem struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// NotebookPairing names the .ipynb a session is paired with and the platform
// kernel that notebook runs on; Kernel is empty when only the file is paired.
type NotebookPairing struct {
	Path   string `json:"path"`
	Kernel string `json:"kernel,omitempty"`
}

type ClaudeAccount struct {
	FiveHourResetsAt    *time.Time `json:"fiveHourResetsAt,omitempty"`
	WeeklyResetsAt      *time.Time `json:"weeklyResetsAt,omitempty"`
	FetchedAt           *time.Time `json:"fetchedAt,omitempty"`
	SignInRequired      bool       `json:"signInRequired,omitempty"`
	Refreshing          bool       `json:"refreshing,omitempty"`
	FiveHourUsedPercent *float64   `json:"fiveHourUsedPercent,omitempty"`
	WeeklyUsedPercent   *float64   `json:"weeklyUsedPercent,omitempty"`
	Name                string     `json:"name"`
	DisplayName         string     `json:"displayName,omitempty" doc:"Local account label when it differs from the stable name used for requests."`
	Email               string     `json:"email,omitempty"`
	Plan                string     `json:"plan,omitempty"`
	Usage               string     `json:"usage,omitempty"`
	// Error says why the last usage read failed; off the computer it is ErrorCode's fixed message, never Claude Code's output.
	Error     string `json:"error,omitempty"`
	ErrorCode string `json:"errorCode,omitempty"`
	// Sessions are the live sessions running Claude Code on the account that the reader may move to another.
	Sessions []string `json:"sessions,omitempty"`
}

// AntigravityAccount is one of the computer's Antigravity logins, with the usage of its Google AI plan.
type AntigravityAccount struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty" doc:"Local account label when it differs from the stable name used for requests."`
	Email       string `json:"email,omitempty"`
	Plan        string `json:"plan,omitempty"`
	// Limits are the plan's limits, one for each group of models and window.
	Limits         []AntigravityLimit `json:"limits,omitempty"`
	FetchedAt      *time.Time         `json:"fetchedAt,omitempty"`
	SignInRequired bool               `json:"signInRequired,omitempty"`
	Refreshing     bool               `json:"refreshing,omitempty"`
	// Error says why the last usage read failed; off the computer it is ErrorCode's fixed message, never Antigravity's output.
	Error     string `json:"error,omitempty"`
	ErrorCode string `json:"errorCode,omitempty"`
	// Sessions are the live sessions running Antigravity as the account that the reader may move to another.
	Sessions []string `json:"sessions,omitempty"`
}

type AntigravityLimit struct {
	// ID names the limit uniquely among the account's.
	ID string `json:"id"`
	// Models is Antigravity's name for the models that share the limit, such as Gemini Models.
	Models string `json:"models,omitempty"`
	// WindowMinutes is how long the limit's window runs: 300 for five hours or 10080 for a week, 0 when unknown.
	WindowMinutes int64 `json:"windowMinutes,omitempty"`
	// UsedPercent is absent while Antigravity doesn't say how much is left.
	UsedPercent *float64   `json:"usedPercent,omitempty"`
	ResetsAt    *time.Time `json:"resetsAt,omitempty"`
}

// ClaudeAccountMoveRequest moves the live sessions running on one of a CLI's accounts to To.
type ClaudeAccountMoveRequest struct {
	To string `json:"to" pattern:"^[A-Za-z0-9_.@-]{1,64}$"`
	// Except stays where it is, as the session a client switches by itself.
	Except string `json:"except,omitempty"`
}

type ClaudeAccountMoveResponse struct {
	Moved []string `json:"moved"`
}

type ClaudeAccountRenameRequest struct {
	DisplayName string `json:"displayName" pattern:"^[A-Za-z0-9_.@-]{1,64}$"`
}
