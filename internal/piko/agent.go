package piko

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/clipimage"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/skilldef"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/backend"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/mcpclient"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/internal/sleep"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog"
)

// remoteControlLink is the hosting daemon's connection to the platform, which remote control turns on and reports.
type remoteControlLink interface {
	nudge(explicit bool)
	snapshot() *serverapi.RemoteTunnel
}

// Agent orchestrates the agentic coding loop.
type Agent struct {
	claudeModels  *claudeModelCache
	antigravityMu sync.Mutex
	antigravity   *antigravityRuntime
	claudeUsage   *claudeUsageCache
	// antigravityUsage is the daemon's, which /usage shares with the account panel; nil reads usage on each /usage.
	antigravityUsage *antigravityUsageCache
	client           *parallelworks.Client
	username         string     // authenticated platform username, resolved lazily by FetchUsername
	usernameMu       sync.Mutex // guards username: the fetch runs off the UI goroutine
	model            string
	claudeAccount    string
	// antigravityAccount is the Antigravity login its Antigravity models run as.
	antigravityAccount string
	modelMu            sync.Mutex // guards model, effort, and disableTools: the TUI and task_id resumes write them while a turn goroutine reads
	effort             string     // the level on piko's scale; requests carry the nearest one the model takes
	effortDropped      bool       // the current model rejected the configured effort; stop sending it
	skillEffort        string     // a skill's effort for the rest of the running turn; wins over effort
	appliedEffort      string     // the gateway's applied-effort report for the last turn
	summaryDenied      bool
	allocation         string
	workspace          string // where the session launched; cwd() is where it works
	addDirsMu          sync.RWMutex
	addDirs            []string // --add-dir, the settings, then /add-dir; read through AddedDirs
	dirNoticeMu        sync.Mutex
	dirNotice          []string // directories /add-dir opened since the last user message, which it announces
	notebook           *serverapi.NotebookPairing
	mainAgent          string
	agentsJSON         string
	messages           []parallelworks.ChatMessage
	tools              *ToolRegistry
	engine             *permissions.Engine
	// worktree is the worktree the agent entered, read without a lock by request and UI goroutines; worktreeMu serializes entering and leaving it.
	worktree   atomic.Pointer[activeWorktree]
	worktreeMu sync.Mutex
	// worktreeNotice is what resuming said about a worktree the session couldn't return to, until the daemon shows it.
	worktreeNotice string
	// spawnIsolation is what kept a subagent's spawner out of a checkout it left, which holds for the subagent too.
	spawnIsolation *worktreeIsolation
	// isolatedChild marks a subagent that runs in a worktree of its own, which it has no ExitWorktree to leave.
	isolatedChild bool
	// modeNotice is a permission-mode change waiting to be announced on the next
	// user message; the TUI writes it, the turn goroutine takes it.
	modeNotice atomic.Pointer[string]
	// remoteControl opens the session to remote drive; /rc flips it from the
	// UI while the daemon reads it per remote request.
	remoteControl atomic.Bool
	// stagedFork is a forked skill a prompt invoked, held for that prompt's turn.
	stagedFork atomic.Pointer[stagedForkedSkill]
	// scheduledRefs is what the @file references of a scheduled skill's prompt are read from, held for that prompt's turn.
	scheduledRefs atomic.Pointer[promptRefText]
	// remoteLink is nil outside a daemon.
	remoteLink   remoteControlLink
	usage        *UsageTracker
	usageParent  *usageRecorder
	sessionClock workClock
	currentWork  atomic.Pointer[turnWork]
	// sessionId changes with /clear, under headerMu and labelMu both. What can run beside it, as anything a window asks
	// for outside a turn, reads it with SessionId, and the next read can give another id. So a line and a usage record
	// each keep the id they began with.
	sessionId   string
	checkpoints *checkpointStore
	// headerMu guards the session header: turns write it from the turn goroutine
	// while /goal changes it from the UI and its checker.
	headerMu sync.Mutex
	// owner is the platform identity the session was created under; see Owner.
	ownerMu sync.Mutex
	owner   string
	// turnHold, when set, keeps a model, effort or allocation change for the
	// turn boundary. Only the daemon installs it: a change landing mid-turn
	// would switch models under the request in flight.
	turnHold turnSettingsHold
	// archiver is the daemon's hosted session, which ArchiveSession archives when the turn ends.
	archiver sessionArchiver
	// ruleEditMu serializes rule edits, so that two at once, such as an
	// "always allow" answer and a /permissions edit mid-turn, end in the same
	// order in their file and in the session. An edit can wait for a file that
	// another program holds.
	ruleEditMu sync.Mutex
	// rulesMu serializes changes to the session's rules, each of which reads
	// them and swaps in a new set, so two at once would drop one. It is never
	// held while waiting for a file. An edit takes it after ruleEditMu.
	rulesMu sync.Mutex

	// onTurnPanic, when set, contains a panic in the turn goroutine to this
	// agent instead of letting it end the process. Only the daemon installs
	// it: a `pw piko` run dying with its own turn is one user's crash, while
	// the daemon dying takes every hosted session on the machine with it.
	onTurnPanic   func(recovered any)
	session       *Session // in-memory header state; see sessionHeaderLocked
	headerSaved   bool     // the session file is known to exist on disk
	iterations    int      // tool call iterations in current turn
	turnHitLimit  bool     // last turn ended by maxTurns/token budget, not the model
	compactAt     int64    // auto-compaction token threshold (0 = use model context window)
	maxTurnTokens int64    // per-turn token budget (0 = unlimited)

	// promptDropped reports the last turn ended before it kept its prompt, so it left nothing.
	promptDropped bool
	// unreadTask is a subagent's prompt that its last turn dropped unread, sent again ahead of its next follow-up; touched only in its turn window.
	unreadTask string
	// unreadRefText is unreadTask as its @file references are read.
	unreadRefText string
	// limitWaitHandoff, set by a daemon handing its sessions over, ends this agent's usage-limit or outage wait so the session can move.
	limitWaitHandoff atomic.Bool
	// /retry cancels only the current usage-limit sleep, never the turn or a later wait.
	retryUsageLimit atomic.Pointer[context.CancelFunc]
	// handedOffWait is the wait the last main turn handed over, for the daemon to send its successor.
	handedOffWait atomic.Pointer[waitHandoff]
	// outageWaiting is set while the main turn waits out an outage, which, like a usage-limit wait, applies held settings at once and can move to the next daemon.
	outageWaiting atomic.Bool
	// subagentWaiting is set while a subagent's turn waits out a usage limit or an outage with nothing in flight.
	subagentWaiting atomic.Bool
	// Between ending a wait for handoff and starting its continuation, the child still takes direction.
	betweenTaskTurns atomic.Bool
	taskHasOutput    atomic.Bool // The task's accumulated report lives only in runChildTurn.
	// reviewOutage is an approval review the model's outage failed in the running turn, waited out before its next
	// request; reviewOutages spaces those waits out.
	reviewOutageMu sync.Mutex
	reviewOutage   *reviewOutage
	reviewOutages  outageWait
	// onTurnEnd, which the daemon installs on the main conversation, records the line a turn ends with.
	onTurnEnd func(end AgentStreamEvent) *serverapi.TurnEnd
	// onPullRequest, which the daemon installs on the main conversation, hears which session linked a pull request.
	onPullRequest func(sessionId string)
	// onDirsChanged, which the daemon installs on the main conversation, hears that an approval opened a directory.
	onDirsChanged func()

	disableTools      bool // set to true if model doesn't support tool calling
	disableToolsCfg   bool // chat-only mode requested at startup; survives model switches
	disableSkillShell bool // policy: skip dynamic-context shell placeholders in skills/commands
	disableTask       bool // no Task tool: explicit, or this agent sits at the nesting-depth limit

	// Runtime dir approvals, shared into the tools so a registry rebuild keeps them.
	approvedReadDirs  *approvedDirectories
	approvedWriteDirs *approvedDirectories

	depth                  int    // 0 = root; children get parent depth + 1
	maxSubagentDepth       int    // configured Task nesting limit (subagentDepth setting; default 1)
	subagentDailyLimit     int    // subagents the session may start within subagentLimitWindow; 0 = default (200)
	subagentMaxTurns       int    // delegated step limit; 0 or negative = unlimited
	subagentTimeoutMinutes int    // delegated no-progress budget; 0 = ecosystem default, negative = unlimited
	parentRoot             *Agent // session root for depth > 0; owns the child registry and budget
	rootSessionId          string // a child's root session id at spawn; the root's own changes on /clear
	spawnedRemotely        bool
	spawnedBy              *Agent // the agent that spawned this child; only it may resume this child by task_id
	forkedSkill            string // the context: fork skill this child was started to run; "" otherwise
	taskId                 string // a child's task id (agent_id in subagent hook payloads); "" on the root
	agentType              string // a child's agent-type name; the SubagentStart/SubagentStop matcher value
	agentSource            string // the definition used to create this child, even if the catalog has since changed

	agents       *agentCatalog // subagent types selectable via subagent_type; children share the root's
	agentColor   string        // agent-type display color
	isFork       bool          // child seeded with the parent conversation; forks cannot re-fork
	onlyTools    []string      // agent-type tool restriction; survives registry rebuilds
	denyTools    []string      // agent-type tool denylist; survives registry rebuilds
	maxTurns     int           // agentic iteration cap per turn (agent-type maxTurns)
	stallTimeout time.Duration // how long a delegated turn may go without progress; 0 = unlimited

	skillStateMu     sync.RWMutex
	customCommands   map[string]skilldef.Command
	skills           map[string]skilldef.Skill
	skillDiagnostics []skilldef.Diagnostic // discovery problems, surfaced by /skills
	skillRuntime     *SkillRuntime
	skillStateGen    uint64
	// defsWorkspace is the workspace only when its definition files are trusted;
	// kept so /skills reload re-scans commands and skills under the same approval.
	defsWorkspace string
	// worktreeDefs are the folders followProjectConfig last read skills and commands from, once a worktree moved them.
	worktreeDefs [2]string

	mcpManager       *mcpclient.Manager              // nil when no MCP servers are configured
	mcpMu            sync.Mutex                      // guards mcpTools, mcpPrompts, mcpStatus, and the tools-registry swap
	mcpTools         []ToolImpl                      // tools discovered from MCP servers, reused across registry rebuilds
	mcpPrompts       map[string][]mcpclient.Prompt   // prompts discovered from MCP servers, invocable as slash commands
	mcpStatus        map[string]*serverapi.MCPServer // per-server connection state for /mcp
	mcpGen           map[string]int                  // per-server action counter; a stale reconnect won't override a newer action
	mcpConnMu        map[string]*sync.Mutex          // per-server dial+apply lock (guarded by mcpMu); a stale path can only close its own session
	mcpInitDone      chan struct{}                   // closed when the initial MCP connect round finishes; nil when no servers
	mcpReadyOnce     sync.Once                       // guards closing mcpInitDone exactly once
	mcpConnectOnce   sync.Once
	mcpStatusChanged mcpStatusFunc
	mcpPending       map[string]mcpclient.ServerResult
	mcpCtx           context.Context                     // what servers connect under once ConnectMCPBackground ran; nil before (guarded by mcpMu)
	mcpInline        map[string]settings.MCPServerConfig // the main agent definition's own servers, kept when the settings' are reread

	fileListMu sync.Mutex
	fileList   []string  // cached workspace file list for the @ picker
	fileListAt time.Time // when the last walk started; zero = never walked

	onContent        func(string)      // callback for streaming text display
	onStreamProgress func()            // every stream event, rendered or not; feeds a child's stall watchdog
	onNotice         func(string)      // harness diagnostics; nil falls back onto onContent
	onRetract        func(string) bool // takes streamed text back off the surface; nil = cannot be taken back
	onReasoning      func(string)
	onToolStart      func(name, args, callID string)
	onToolEnd        func(name, args, callID, result string, isError bool)
	confirmDangerous approval.ConfirmFunc
	turnConfirm      approval.ConfirmFunc
	subagentEmitMu   sync.Mutex
	subagentEmit     func(AgentStreamEvent) bool // funnels subagent progress onto the active turn's channel, false = teardown dropped it; guarded (background children read it after the turn)
	uiSend           func(any) bool              // out-of-band delivery to the hosting daemon; set once before any turn runs
	logCtx           context.Context
	askUser          AskUserFunc
	approvePlan      PlanApprovalFunc

	// planMu guards planPath: the TUI goroutine assigns it while rebuilding the
	// system prompt, and the turn goroutine reads it from ExitPlanMode.
	planMu   sync.Mutex
	planPath string
	// planPetName is the plan file's unique suffix, generated once so renaming
	// the readable half keeps the same file identity.
	planPetName string
	// planUnnamed marks a path assigned before the first request existed, so it
	// is re-derived (and the file renamed) once there is something to name it after.
	planUnnamed bool

	// labelMu guards the session's labels. They are live agent state stamped by
	// sessionHeaderLocked, like Model and Owner, so a listing served off a request
	// goroutine never reads a.session while a turn owns it.
	labelMu     sync.Mutex
	sessionName string // user-assigned, via /rename
	autoName    string // harness-generated
	// autoNameAttempted latches one generation per conversation; a failed
	// attempt clears it so the next turn tries again.
	autoNameAttempted bool
	// namingLife outlives turns but not the agent: Close cancels it and waits on
	// naming, so no label or usage write lands after teardown releases the lease.
	namingLife    context.Context
	endNamingLife context.CancelFunc
	naming        sync.WaitGroup

	claudeAccountSwitchMu sync.Mutex
	turnMu                sync.Mutex
	turnDone              chan struct{} // closed when the active turn goroutine exits; gates the next turn
	// pasteMu serializes paste numbering, so two windows pasting at once never
	// claim the same number.
	pasteMu sync.Mutex
	// adoptMu holds a copy of another session's paste start to finish, so two
	// turns naming it make one copy; it guards adoptedPastes.
	adoptMu       sync.Mutex
	adoptedPastes map[adoptedPaste]sessionPaste
	// held is a model, effort or allocation set while this agent's own turn runs,
	// applied as the turn frees its slot; guarded by turnMu.
	held *serverapi.SessionSettingsPatch

	// messagesMu guards a.messages: the TUI goroutine reads it via
	// ConversationHistory while a subagent's turn goroutine appends to it.
	messagesMu     sync.Mutex
	displayHistory []displayHistoryMessage
	// promptBuilds counts the system prompts begun; promptBuild, guarded by messagesMu, is the one the messages hold.
	promptBuilds atomic.Int64
	promptBuild  int64
	// nextReply is the reply begun by a frame sent after a command, before anything recorded names it.
	nextReply string
	// compactedReply is the reply the last automatic compaction cut, which its record is read in.
	compactedReply string
	// named keeps the names of the history its readers follow while the conversation is in memory; guarded by namedMu.
	namedMu sync.Mutex
	named   *serverapi.GrowingHistory
	// settledCalls holds the running batch's finished results by call id, which history reads show before the batch appends them.
	settledCalls map[string]parallelworks.ChatMessage
	// inFlight is the reply streaming now whose calls may already run, until the reply joins the conversation.
	inFlight  streamingReply
	announced *announcedPrompt
	// replies counts the assistant messages appended to the conversation, raised under messagesMu, so a read of the
	// history can tell whether the reply a chunk streamed is in it yet.
	replies atomic.Int64
	// noticesMu guards the notices held while a turn's prompt is on its way to the file.
	noticesMu   sync.Mutex
	noticesHeld bool
	heldNotices []heldNotice
	// heldPrompt is the turn's prompt the held notices wait for, recorded after what leads the turn off.
	heldPrompt string
	// echoedImages holds the originals of images watchers were shown.
	echoedImages echoedImages
	// hibernated (guarded by messagesMu) marks a finished child whose
	// conversation buffer was released; the session file holds the transcript
	// and wake() reloads it on the next view or turn. hibMsgs/hibStamp cache
	// the parsed transcript (validated by file size+mtime) so peeks and the
	// wake don't re-parse the JSONL per call.
	hibernated bool
	hibMsgs    []parallelworks.ChatMessage
	hibStamp   fileStamp

	promptSuffixMu     sync.RWMutex
	systemPromptSuffix string
	preloadedSkills    []preloadedSkill
	// fixedSystemPrompt replaces the built prompt for an agent with one job, such as the auto reviewer.
	fixedSystemPrompt string
	// reviewDenials counts this turn's auto-review denials.
	reviewDenials reviewDenials
	reviewers     reviewerPool
	deniedActions deniedActions
	// retained keeps what the person said and answered for the reviewer, past compaction.
	retained retainedContext
	// authorizationRevision moves with every new instruction or rewritten history, so a review can tell it was outrun.
	authorizationRevision atomic.Int64
	// maxRetries caps a failed request's retries; zero keeps maxStreamRetries.
	maxRetries int

	subagentsMu       sync.Mutex                    // guards subagents, subagentCancels, promptedCancels, subagentRuns, subagentDismissed, subagentStarts, subagentDailyLimit, pendingResults, backgroundRuns, stoppedRuns, taskWaits, detachedCalls
	dismissMu         sync.Mutex                    // orders a dismissal and a rerun's undoing of it, each with its header write
	skillMutationMu   sync.Mutex                    // serializes session-wide skill mutations with child registration
	skillMutations    atomic.Uint64                 // finished skill mutations; a child framed before one re-renders its preloads when it registers
	skillMutationSeen uint64                        // the root's skillMutations when this child read its skill state
	subagents         map[string]*Agent             // live child agents, kept alive for the switcher (id → child)
	subagentCancels   map[string]context.CancelFunc // per-child turn cancel, for stop controls
	promptedCancels   map[string]context.CancelFunc // per-child cancel of the turn the user prompted, which runs on no delegated task's context
	subagentRuns      map[string]*subagentRun       // where each child's latest run stands, for the list
	subagentDismissed map[string]bool               // children the user took off the list; still registered, and listed again once they run
	subagentStarts    []time.Time                   // when each subagent counting toward subagentDailyLimit started, oldest first
	subagentSlots     chan struct{}                 // semaphore bounding concurrent subagent tasks
	pendingResults    []subagentOutcome             // finished background tasks awaiting delivery to the model
	backgroundRuns    map[string]bool               // background tasks whose outcome is still to queue
	stoppedRuns       map[string]bool               // a stop is pending; true for TaskStop, whose result replaces the cancellation notice
	taskWaits         map[string]taskWait           // background tasks between ending their wait and registering a continuation
	detachedCalls     map[string]string             // the root's calls send now left running (id → tool), until they end: they hold a goal's check and could change the workspace's repository while a `!` runs
	subagentWorktrees map[string]subagentWorktree   // isolated children's worktrees, reaped when clean on /clear
	subagentEpoch     int                           // bumped by ClearSubagents; a stale spawn may not register into the new conversation
	shellTasks        *shellTaskRegistry
	schedules         *scheduleManager

	sendToMain func(message string) bool // child-only: queues an interim message for the root session, false = it was dropped
	decisions  toolDecisions
	// decisionSink streams each decision to the running turn's watchers.
	decisionSink atomic.Pointer[func(serverapi.ToolDecision)]
	// toolUpdateSink streams a hook's rewrite of a call's args to the running turn's watchers. It lives here, not on the
	// registry, because a settings change rebuilds the registry mid-turn.
	toolUpdateSink atomic.Pointer[func(name, args, callID string)]
	// instructionSnapshots holds each workspace's AGENTS.md files as this session first read them;
	// instructionsRecorded names those its session file already holds.
	instructionSnapshots map[string]string
	instructionsRecorded map[string]bool
	instructionsMu       sync.Mutex
	// repoBaseline is what the workspace's repository named for git to run at session start; subagents use the root's.
	repoBaseline *gitguard.Baseline
	notesMu      sync.Mutex     // guards pendingNotes, pendingCommandRecords and send now
	sendNowCuts  map[int]func() // cut the waits in progress on a reply or on calls that can move to the background
	sendNowSeq   int
	// sendNowAsked holds a send now until its direction reaches the model or is taken back, so one asked for between cuts isn't lost.
	sendNowAsked bool
	// pendingNotes holds direction sent to this agent mid-turn, injected as user
	// messages at the next clean model-call boundary so tool pairing stays valid.
	pendingNotes []userNote
	noteSeq      int
	// pendingCommandRecords holds slash-command records taken mid-turn, delivered
	// at the turn's own boundary.
	pendingCommandRecords []commandRecord
	// unsentShellRecord marks a `!` record appended since the last turn, so the
	// promptless turn that follows it has input to send even with no queued work.
	unsentShellRecord atomic.Bool
	// shortcutMu guards the running `!`: the window that ran it, and the channel that moves it to the background.
	shortcutMu     sync.Mutex
	shortcutClient string
	shortcutMove   chan struct{}

	// goalMu guards goal: the TUI goroutine reads it to draw the marker while an
	// evaluation goroutine advances it.
	goalMu sync.Mutex
	goal   *sessionGoal // the session's standing /goal condition; nil = none

	clientMu sync.Mutex // guards a.client swaps during re-authentication
	// ownCredential marks a session given a credential the process's own resolution would not pick, as under PW_API_KEY; set on the session root.
	ownCredential bool

	modelMetadataLoaded bool
	responsesModels     map[string]bool // model IDs the gateway serves via the native Responses API
	toolCallingModes    map[string]string
	visionSupport       map[string]bool
	reasoningEfforts    map[string][]string // effort levels the platform reports per model; absent = unknown
	contextWindows      map[string]int64    // context window in tokens the platform reports per model; absent = unknown
	learnedWindows      map[string]int64    // per-model window bound observed from an overflow rejection
	requestByteLimits   map[string]int64    // per-model byte bound below a request the provider rejected as too large; only the session root's is used
	acceptedTokens      map[string]int64    // per-model estimate of the largest request the provider accepted
	apiContextWindow    int64               // active model's context window from the platform (0 = unknown)
	autoCompactWindow   int64               // user cap on the window auto-compaction sizes against (0 = model window)
	contextRefreshAfter time.Time           // retry point when cold provider discovery returned an unknown active window
	contextRefreshModel string
	contextRefreshTried bool
	claudeContextLookup chan struct{} // closed when the running Claude window lookup ends, so a turn can wait for it
	providerUsageModels map[string]providerUsageTarget
	modelAllocations    map[string]string
	modelMetadataMu     sync.RWMutex

	hookAgentState // lifecycle hook engine + per-turn hook state (hooks_wiring.go)
}

type providerUsageTarget struct {
	owner string
	name  string
}

// AgentConfig holds initialization parameters for a new Agent.
type AgentConfig struct {
	ClaudeAccount      string
	AntigravityAccount string
	AntigravityUsage   *antigravityUsageCache
	ClaudeModels       *claudeModelCache // the daemon's, so a catalog loaded before the session names its model; nil gives the agent its own
	ClaudeUsage        *claudeUsageCache // the daemon's, which /usage shares with the account panel; nil reads usage on each /usage
	Client             *parallelworks.Client
	Model              string
	Effort             string // the level on piko's scale; empty is the default level
	Allocation         string
	Workspace          string
	Mode               permissions.Mode
	Rules              []permissions.Rule
	AddDirs            []string // extra directories the file tools may read, search, and edit without prompting
	Notebook           *serverapi.NotebookPairing
	MainAgent          string
	AgentsJSON         string
	RemoteControl      bool // the session may be driven from a remote origin
	SessionId          string
	DisableTools       bool // chat-only mode, no function calling
	DisableTask        bool // omit the Task tool regardless of depth
	SubagentDepth      int  // this agent's depth (0 = root)
	MaxSubagentDepth   int  // Task nesting limit; <= 0 means the default of 1
	Agents             *agentCatalog
	OnlyTools          []string      // restrict the agent to these tool names (agent-type scoping)
	DenyTools          []string      // remove these tool names (agent-type denylist)
	MaxTurns           int           // agentic iteration cap per turn; 0 = unlimited
	StallTimeout       time.Duration // delegated-turn no-progress limit; 0 = unlimited
	Color              string        // agent-type display color (switcher/task dots)
	CompactAt          int64         // auto-compaction token threshold (0 = size from the model's context window)
	AutoCompactWindow  int64         // user cap on the window auto-compaction sizes against (0 = model window)
	MaxTurnTokens      int64         // per-turn token budget (0 = unlimited)
	DisableSkillShell  bool          // policy: skip dynamic-context shell placeholders
	Schedules          *scheduleManager
	LogCtx             context.Context // carries the logger for what the agent cannot hand to a daemon

	sharedBaseline   *gitguard.Baseline
	resuming         bool // restore the baseline and worktree before taking any initial snapshot
	approvedReadDirs *approvedDirectories
	spawnIsolation   *worktreeIsolation
	isolatedChild    bool

	// MaxConcurrentSubagents bounds simultaneous subagent tasks; 0 = default (10).
	MaxConcurrentSubagents int
	// SubagentDailyLimit bounds the subagents a session starts in any 24 hours; 0 = default (200).
	SubagentDailyLimit     int
	SubagentMaxTurns       int
	SubagentTimeoutMinutes int
	CustomCommands         map[string]skilldef.Command
	Skills                 map[string]skilldef.Skill
	SkillDiagnostics       []skilldef.Diagnostic
	DefsWorkspace          string // workspace for trust-gated definition scans; "" = untrusted
	MCPServers             map[string]settings.MCPServerConfig
	MCPConfigPaths         map[string]string                   // settings file each MCP server came from (for /mcp display)
	InlineMCPServers       map[string]settings.MCPServerConfig // those of MCPServers the main agent definition adds

	OnContent        func(string)
	OnReasoning      func(string)
	OnNotice         func(string)               // harness diagnostics (retry/stop/auth); nil falls back onto OnContent
	OnRetract        func(streamed string) bool // takes streamed text back off the surface; nil = cannot be taken back
	ConfirmDangerous approval.ConfirmFunc
	AskUser          AskUserFunc
	SendToMain       func(message string) bool // gives a child the SendMessage tool targeting the root session; reports whether the message was accepted
}

// NewAgent creates an Agent with the given configuration.
func NewAgent(cfg AgentConfig) *Agent {
	skillRuntime := NewSkillRuntime(cfg.Workspace, cfg.SessionId, skilldef.SavedTrust())
	slotCap := cfg.MaxConcurrentSubagents
	if slotCap <= 0 {
		slotCap = maxConcurrentSubagents
	}
	maxDepth := cfg.MaxSubagentDepth
	if maxDepth <= 0 {
		maxDepth = 1
	}
	agents := cfg.Agents
	if agents == nil {
		agents = staticAgentCatalog(nil)
	}
	a := &Agent{
		client:                 cfg.Client,
		logCtx:                 cfg.LogCtx,
		model:                  cfg.Model,
		effort:                 sessionEffort(cfg.Effort),
		allocation:             cfg.Allocation,
		workspace:              cfg.Workspace,
		addDirs:                cfg.AddDirs,
		notebook:               cfg.Notebook,
		mainAgent:              cfg.MainAgent,
		agentsJSON:             cfg.AgentsJSON,
		engine:                 permissions.NewEngine(cfg.Mode, nil),
		claudeAccount:          cfg.ClaudeAccount,
		antigravityAccount:     cfg.AntigravityAccount,
		claudeModels:           cmp.Or(cfg.ClaudeModels, &claudeModelCache{}),
		claudeUsage:            cfg.ClaudeUsage,
		antigravityUsage:       cfg.AntigravityUsage,
		usage:                  &UsageTracker{sessionID: cfg.SessionId},
		sessionClock:           workClock{sessionID: cfg.SessionId},
		sessionId:              cfg.SessionId,
		checkpoints:            newCheckpointStore(cfg.SessionId, cfg.Workspace),
		compactAt:              cfg.CompactAt,
		autoCompactWindow:      clampAutoCompactWindow(cfg.AutoCompactWindow),
		maxTurnTokens:          cfg.MaxTurnTokens,
		disableTools:           cfg.DisableTools,
		disableToolsCfg:        cfg.DisableTools,
		disableTask:            cfg.DisableTask || cfg.SubagentDepth >= maxDepth,
		depth:                  cfg.SubagentDepth,
		spawnIsolation:         cfg.spawnIsolation,
		isolatedChild:          cfg.isolatedChild,
		maxSubagentDepth:       maxDepth,
		subagentDailyLimit:     cfg.SubagentDailyLimit,
		subagentMaxTurns:       cfg.SubagentMaxTurns,
		subagentTimeoutMinutes: cfg.SubagentTimeoutMinutes,
		customCommands:         cfg.CustomCommands,
		skills:                 cfg.Skills,
		skillDiagnostics:       cfg.SkillDiagnostics,
		defsWorkspace:          cfg.DefsWorkspace,
		skillRuntime:           skillRuntime,
		disableSkillShell:      cfg.DisableSkillShell,
		onContent:              cfg.OnContent,
		onReasoning:            cfg.OnReasoning,
		onNotice:               cfg.OnNotice,
		onRetract:              cfg.OnRetract,
		confirmDangerous:       cfg.ConfirmDangerous,
		askUser:                cfg.AskUser,
		sendToMain:             cfg.SendToMain,
		subagentSlots:          make(chan struct{}, slotCap),
		agents:                 agents,
		agentColor:             cfg.Color,
		onlyTools:              cfg.OnlyTools,
		denyTools:              cfg.DenyTools,
		maxTurns:               cfg.MaxTurns,
		stallTimeout:           cfg.StallTimeout,
		// Runtime directory approvals live on the agent, not the tools, so a
		// registry rebuild (settings toggle, every subagent turn end) does not
		// discard a "whitelist this directory for the session" grant. The sets
		// must be non-nil so every rebuilt registry shares the same instance.
		approvedReadDirs:  cfg.approvedReadDirs,
		approvedWriteDirs: newApprovedDirectories(approvedDirSet(cfg.AddDirs)),
		schedules:         cfg.Schedules,
	}
	a.remoteControl.Store(cfg.RemoteControl)
	if a.approvedReadDirs == nil {
		a.approvedReadDirs = newApprovedDirectories(approvedDirSet(cfg.AddDirs))
	} else {
		for dir := range approvedDirSet(cfg.AddDirs) {
			a.approvedReadDirs.add(dir, true)
		}
	}
	// The plan directory sits outside the workspace, so without this every plan
	// write would raise an out-of-workspace confirmation the user never asked for.
	if dir, err := statedirs.Plans(); err == nil {
		// The directory may not exist yet; a write's target resolves through its deepest existing ancestor, so this must too.
		canon := fspath.CanonicalizeAncestor(dir)
		a.approvedReadDirs.add(canon, true)
		// Writing there is the session root's: a child cannot leave plan mode, and
		// pre-approving it would let one overwrite the plan under review with no
		// prompt at all.
		if cfg.SubagentDepth == 0 {
			a.approvedWriteDirs.add(canon, true)
		}
	}
	a.pinWorkspaceSandbox(regularfile.NoWait)
	a.engine.SetRules(cfg.Rules)
	a.usage.SetContextLimit(defaultContextWindow, true)
	a.usage.SetContextCap(a.autoCompactWindow)
	a.seedClaudeContextWindow()
	a.seedAntigravityContextWindow()
	if cfg.SubagentDepth == 0 {
		a.shellTasks = newShellTaskRegistry(a.currentSubagentEpoch, a.queueShellExit, a.shellsChanged)
		a.shellTasks.remote = a.engine.RemoteTurn
		a.shellTasks.onEvents = a.queueMonitorEvents
		a.shellTasks.folder = a.savedCommandsFolder
	}

	// Servers connect later via ConnectMCP so startup never blocks; failures
	// surface via the status callback and /mcp, never to the TUI-corrupting stderr.
	if len(cfg.MCPServers) > 0 {
		a.mcpInline = cfg.InlineMCPServers
		a.mcpManager = mcpclient.NewManager(cfg.MCPServers, nil)
		a.mcpManager.OnChange = a.refreshMCPServer
		a.mcpManager.Dir = cfg.Workspace
		a.mcpInitDone = make(chan struct{})
		a.mcpGen = make(map[string]int, len(cfg.MCPServers))
		a.mcpConnMu = make(map[string]*sync.Mutex, len(cfg.MCPServers))
		a.mcpPrompts = make(map[string][]mcpclient.Prompt, len(cfg.MCPServers))
		a.mcpStatus = make(map[string]*serverapi.MCPServer, len(cfg.MCPServers))
		for name, sc := range cfg.MCPServers {
			a.mcpStatus[name] = &serverapi.MCPServer{
				Name:       name,
				Transport:  sc.EffectiveType(),
				Command:    sc.Command,
				Args:       sc.Args,
				URL:        sc.URL,
				ConfigPath: cfg.MCPConfigPaths[name],
			}
		}
	}

	a.repoBaseline = cfg.sharedBaseline
	if a.repoBaseline == nil {
		a.repoBaseline = &gitguard.Baseline{Record: a.recordRepositoryBaseline}
		if !cfg.resuming {
			a.repoBaseline.Capture(a.workspace)
		}
	}
	approvePlan, savePlan := a.planToolHooks()
	a.tools = NewToolRegistry(ToolRegistryConfig{
		Workspace:          cfg.Workspace,
		Engine:             a.engine,
		ConfirmDangerous:   cfg.ConfirmDangerous,
		AutoReview:         a.autoReview,
		RecordDecision:     a.recordDecision,
		OnToolUpdate:       a.reportToolUpdate,
		AskUser:            a.recordingAskUser(cfg.AskUser),
		ApprovePlan:        approvePlan,
		SavePlan:           savePlan,
		Skills:             cfg.Skills,
		SkillRuntime:       skillRuntime,
		DisableSkillShell:  cfg.DisableSkillShell,
		Effort:             a.Effort,
		AddDirs:            cfg.AddDirs,
		Notebook:           cfg.Notebook,
		Client:             a.currentClient,
		ApprovedReadDirs:   a.approvedReadDirs,
		ApprovedWriteDirs:  a.approvedWriteDirs,
		SessionFiles:       a.ownsSessionFile,
		RepositoryBaseline: a.repositoryBaseline,
		DisableTask:        a.disableTask,
		ChildrenNestable:   a.childrenCanNest(),
		Agents:             agents,
		OnlyTools:          cfg.OnlyTools,
		DenyTools:          cfg.DenyTools,
		SendToMain:         a.sendToMain,
		Subagent:           a.depth > 0,
		ShellTasks:         a.shellTasks,
		MainShellTasks:     a.mainShellTasks,
		Detach:             a.detachFunc(),
		Checkpoints:        a.checkpoints,
		Schedules:          a.schedules,
		Goals:              a.goalTools(),
		Archive:            a.archiveTools(),
		Worktrees:          a.worktreeTools(),
		Isolation:          a.isolation(),
		Branch:             a.worktreeBranch,
		SpawnSubagent: func(ctx context.Context, req SubagentRequest) (string, bool, error) {
			return a.runSubagent(ctx, req)
		},
		StopTask:         a.stopTaskFunc(),
		ApplySkillEffort: a.applySkillEffort,
		RunForkedSkill:   a.runForkedSkill,
	})

	return a
}

// mcpStatusFunc is called once per server as it resolves, with its tool and
// prompt counts and any error.
type mcpStatusFunc func(server string, toolCount, promptCount int, err error)

// mcpTurnReadyWait bounds how long the first turn waits for the initial MCP
// connect round so a slow/dead server can't stall a prompt for long.
const mcpTurnReadyWait = 3 * time.Second

// ConnectMCPBackground connects without blocking: it runs the initial round and
// then retries any failed servers with backoff, registering tools and reporting
// status as servers come online.
func (a *Agent) ConnectMCPBackground(ctx context.Context, onStatus mcpStatusFunc) {
	a.mcpMu.Lock()
	a.mcpStatusChanged = onStatus
	a.mcpCtx = ctx
	a.mcpMu.Unlock()
	if a.mcpManager == nil {
		a.markMCPReady()
		return
	}
	go func() {
		failed := a.connectMCPOnce(ctx, onStatus)
		a.retryMCP(ctx, failed, onStatus)
	}()
}

func (a *Agent) refreshMCPServer(result mcpclient.ServerResult) {
	a.mcpMu.Lock()
	info := a.mcpStatus[result.Server]
	if info == nil || info.Disabled || !a.mcpManager.Current(result) {
		a.mcpMu.Unlock()
		return
	}
	if !info.Connected || info.Connecting {
		if a.mcpPending == nil {
			a.mcpPending = map[string]mcpclient.ServerResult{}
		}
		a.mcpPending[result.Server] = result
		a.mcpMu.Unlock()
		return
	}
	if result.Err != nil {
		info.Err = result.Err.Error()
	} else {
		a.applyMCPResultLocked(result.Server, result)
	}
	// A failed refresh keeps the server's previous catalog, so report what stays registered.
	tools, prompts := len(info.Tools), len(info.Prompts)
	onStatus := a.mcpStatusChanged
	a.mcpMu.Unlock()
	if onStatus != nil {
		onStatus(result.Server, tools, prompts, result.Err)
	}
}

// connectMCPOnce is the initial connect round over every configured server.
func (a *Agent) connectMCPOnce(ctx context.Context, onStatus mcpStatusFunc) []string {
	defer a.markMCPReady()
	if a.mcpManager == nil {
		return nil
	}
	return a.connectMCPServers(ctx, a.mcpManager.Names(), onStatus)
}

// connectMCPServers runs one guarded connect attempt per server concurrently,
// registers the tools of those that succeed, and returns the names that failed.
func (a *Agent) connectMCPServers(ctx context.Context, names []string, onStatus mcpStatusFunc) []string {
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex // serializes onStatus and guards failed
		failed []string
	)
	report := func(server string, toolCount, promptCount int, err error) {
		mu.Lock()
		defer mu.Unlock()
		if onStatus != nil {
			onStatus(server, toolCount, promptCount, err)
		}
	}
	for _, name := range names {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			r, applied := a.connectServerGuarded(ctx, name, a.currentMCPGen(name), report)
			if applied && r.Err != nil {
				mu.Lock()
				failed = append(failed, name)
				mu.Unlock()
			}
		}(name)
	}
	wg.Wait()
	return failed
}

// retryMCP re-attempts the given servers with increasing backoff until they
// connect or the schedule is exhausted, reporting status only on success.
func (a *Agent) retryMCP(ctx context.Context, servers []string, onStatus mcpStatusFunc) {
	reportSuccess := func(server string, toolCount, promptCount int, err error) {
		if err == nil && onStatus != nil {
			onStatus(server, toolCount, promptCount, err)
		}
	}
	pending := servers
	for _, delay := range []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second} {
		if len(pending) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		var stillFailed []string
		for _, name := range pending {
			// A superseding user action (reconnect/disable) drops the server from the schedule.
			r, applied := a.connectServerGuarded(ctx, name, a.currentMCPGen(name), reportSuccess)
			if applied && r.Err != nil {
				stillFailed = append(stillFailed, name)
			}
		}
		pending = stillFailed
	}
}

// serverConnMu returns the per-server connect lock, creating it on first use.
func (a *Agent) serverConnMu(name string) *sync.Mutex {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	mu := a.mcpConnMu[name]
	if mu == nil {
		mu = &sync.Mutex{}
		a.mcpConnMu[name] = mu
	}
	return mu
}

// connectServerGuarded dials and applies one server under its connect lock, so
// a superseded attempt only ever closes the session it opened. onStatus fires
// only when the result was applied.
func (a *Agent) connectServerGuarded(ctx context.Context, name string, gen int, onStatus mcpStatusFunc) (r mcpclient.ServerResult, applied bool) {
	mu := a.serverConnMu(name)
	mu.Lock()
	defer mu.Unlock()

	if a.currentMCPGen(name) != gen {
		return mcpclient.ServerResult{Server: name}, false // superseded before dialing
	}
	r = a.mcpManager.ConnectServer(ctx, name)
	statusErr := r.Err

	a.mcpMu.Lock()
	stale := a.mcpGen[name] != gen
	if info := a.mcpStatus[name]; !stale && info != nil && info.Disabled {
		stale = true // disabled while dialing; don't silently re-enable
	}
	if !stale {
		r, statusErr = a.applyMCPConnectionLocked(name, r)
	}
	a.mcpMu.Unlock()

	if stale {
		if r.Err == nil {
			_ = a.mcpManager.CloseServer(name) // with the lock held this can only be our own session
		}
		return r, false
	}
	if onStatus != nil {
		onStatus(name, len(r.Tools), len(r.Prompts), statusErr)
	}
	return r, true
}

func (a *Agent) applyMCPConnectionLocked(name string, r mcpclient.ServerResult) (mcpclient.ServerResult, error) {
	statusErr := r.Err
	a.applyMCPResultLocked(name, r)
	if pending, ok := a.mcpPending[name]; ok {
		delete(a.mcpPending, name)
		if r.Err == nil && pending.SameConnection(r) && a.mcpManager.Current(pending) {
			if pending.Err == nil {
				r = pending
				a.applyMCPResultLocked(name, r)
			} else {
				a.mcpStatus[name].Err = pending.Err.Error()
				statusErr = pending.Err
			}
		}
	}
	return r, statusErr
}

// MCPServers returns the state of every configured MCP server, sorted by name, for the /mcp browser.
func (a *Agent) MCPServers() []serverapi.MCPServer {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	out := make([]serverapi.MCPServer, 0, len(a.mcpStatus))
	for _, s := range a.mcpStatus {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b serverapi.MCPServer) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// applyMCPResultLocked records a connect result and registers its tools. Caller holds mcpMu.
func (a *Agent) applyMCPResultLocked(name string, r mcpclient.ServerResult) {
	info := a.mcpStatus[name]
	if info == nil {
		info = &serverapi.MCPServer{Name: name}
		a.mcpStatus[name] = info
	}
	info.Connecting = false
	if r.Err == nil {
		// Replace any prior registration for this server; appending would leave
		// duplicates (and possibly closed-session tools) after a connect race.
		prefix := permissions.MCPToolPrefix + name + "__"
		replaced := make(map[string]bool, len(r.Tools))
		for _, t := range r.Tools {
			replaced[t.Name()] = true
		}
		// Tools that survive a catalog refresh are overwritten in place, so a concurrent lookup never misses them.
		var stale []string
		kept := a.mcpTools[:0]
		for _, t := range a.mcpTools {
			if !strings.HasPrefix(t.Name(), prefix) {
				kept = append(kept, t)
			} else if !replaced[t.Name()] {
				stale = append(stale, t.Name())
			}
		}
		a.mcpTools = kept
		a.tools.RemoveTools(stale)

		impls := make([]ToolImpl, len(r.Tools))
		infos := make([]serverapi.MCPTool, len(r.Tools))
		for i, t := range r.Tools {
			impls[i] = wrapMCPTool(t)
			full := t.Name()
			infos[i] = serverapi.MCPTool{
				Name:        strings.TrimPrefix(full, "mcp__"+name+"__"),
				FullName:    full,
				Description: t.Description(),
				Parameters:  marshalToolParameters(t.Parameters()),
			}
		}
		a.mcpTools = append(a.mcpTools, impls...)
		a.tools.AddTools(impls)
		a.mcpPrompts[name] = r.Prompts
		pinfos := make([]serverapi.MCPPrompt, len(r.Prompts))
		for i, p := range r.Prompts {
			args := make([]string, len(p.Arguments))
			for j, arg := range p.Arguments {
				args[j] = arg.Name
			}
			pinfos[i] = serverapi.MCPPrompt{
				Name:        p.Name,
				FullName:    "mcp__" + name + "__" + p.Name,
				Description: p.Description,
				Args:        args,
			}
		}
		info.Connected, info.Disabled, info.Err, info.Tools, info.Prompts = true, false, "", infos, pinfos
	} else {
		delete(a.mcpPrompts, name)
		info.Connected, info.Err, info.Tools, info.Prompts = false, r.Err.Error(), nil, nil
	}
}

// marshalToolParameters pre-serializes an MCP tool's JSON-Schema, which the wire carries opaquely.
func marshalToolParameters(params map[string]any) string {
	if len(params) == 0 {
		return ""
	}
	data, err := json.Marshal(params)
	if err != nil {
		return ""
	}
	return string(data)
}

// nextMCPGen bumps and returns a server's action generation, superseding any in-flight action.
func (a *Agent) nextMCPGen(name string) int {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	a.mcpGen[name]++
	delete(a.mcpPending, name)
	return a.mcpGen[name]
}

func (a *Agent) currentMCPGen(name string) int {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	return a.mcpGen[name]
}

// ReconnectMCPServer re-attempts the connection to one server, replacing its
// tools (blocking). A newer superseding action discards the result and closes
// the freshly opened session.
func (a *Agent) ReconnectMCPServer(ctx context.Context, name string) {
	if a.mcpManager == nil {
		return
	}
	gen := a.nextMCPGen(name)
	a.removeMCPServerTools(name)
	a.mcpMu.Lock()
	if info := a.mcpStatus[name]; info != nil && a.mcpGen[name] == gen {
		info.Connecting, info.Connected, info.Disabled, info.Err, info.Tools = true, false, false, "", nil
	}
	a.mcpMu.Unlock()

	a.connectServerGuarded(ctx, name, gen, nil)
}

// SetMCPServerEnabled disables a server (closing its session and removing its
// tools) or re-enables it (reconnecting).
func (a *Agent) SetMCPServerEnabled(ctx context.Context, name string, enabled bool) {
	if a.mcpManager == nil {
		return
	}
	if enabled {
		a.ReconnectMCPServer(ctx, name)
		return
	}
	a.nextMCPGen(name) // supersede any in-flight reconnect
	_ = a.mcpManager.CloseServer(name)
	a.removeMCPServerTools(name)
	a.mcpMu.Lock()
	if info := a.mcpStatus[name]; info != nil {
		info.Connecting, info.Connected, info.Disabled, info.Err, info.Tools, info.Prompts = false, false, true, "", nil, nil
	}
	a.mcpMu.Unlock()
}

// removeMCPServerTools unregisters all of one server's tools and prompts.
func (a *Agent) removeMCPServerTools(name string) {
	prefix := permissions.MCPToolPrefix + name + "__"
	a.mcpMu.Lock()
	var names []string
	kept := a.mcpTools[:0]
	for _, t := range a.mcpTools {
		if strings.HasPrefix(t.Name(), prefix) {
			names = append(names, t.Name())
		} else {
			kept = append(kept, t)
		}
	}
	a.mcpTools = kept
	delete(a.mcpPrompts, name)
	// Capture the registry pointer under the lock: rebuildTools swaps a.tools
	// under mcpMu, so reading the field after unlocking would race that swap.
	tools := a.tools
	a.mcpMu.Unlock()
	tools.RemoveTools(names)
}

// markMCPReady signals that the initial connect round has finished.
func (a *Agent) markMCPReady() {
	if a.mcpInitDone != nil {
		a.mcpReadyOnce.Do(func() { close(a.mcpInitDone) })
	}
}

// waitMCPReady briefly blocks until the initial MCP connect round finishes, so
// the first turn can use tools from servers that connect quickly.
func (a *Agent) waitMCPReady(ctx context.Context) {
	if a.mcpInitDone == nil {
		return
	}
	select {
	case <-a.mcpInitDone:
	case <-ctx.Done():
	case <-time.After(mcpTurnReadyWait):
	}
}

func (a *Agent) connectOwnMCP(ctx context.Context) (string, bool) {
	if a.mcpManager == nil {
		return "", false
	}
	started := false
	a.mcpConnectOnce.Do(func() {
		started = true
		go a.connectMCPOnce(context.WithoutCancel(ctx), nil)
	})
	if !started {
		return "", false
	}
	select {
	case <-a.mcpInitDone:
	case <-ctx.Done():
	}
	return a.ownMCPSummary(), true
}

func (a *Agent) ownMCPSummary() string {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	parts := make([]string, 0, len(a.mcpStatus))
	for _, name := range slices.Sorted(maps.Keys(a.mcpStatus)) {
		info := a.mcpStatus[name]
		switch {
		case info.Connected:
			parts = append(parts, fmt.Sprintf("%s: %d tools", name, len(info.Tools)))
		case info.Err != "":
			parts = append(parts, name+": "+info.Err)
		default:
			parts = append(parts, name+": still connecting")
		}
	}
	return "mcp " + strings.Join(parts, "; ")
}

func (a *Agent) closeOwnMCP() error {
	if a.mcpManager == nil {
		return nil
	}
	return a.mcpManager.Close()
}

// Close releases resources held by the agent, including any MCP server sessions.
func (a *Agent) Close(ctx context.Context) error {
	a.stopNaming(ctx)
	a.shellTasks.KillAllAndWait(ctx)
	a.reapCleanSubagentWorktrees(ctx)
	var errs []error
	for _, child := range a.liveSubagents() {
		errs = append(errs, child.closeOwnMCP())
		child.closeAntigravity()
	}
	errs = append(errs, a.closeOwnMCP())
	a.closeAntigravity()
	return errors.Join(errs...)
}

// SetSystemPrompt prepends a system message to the conversation.
func (a *Agent) SetSystemPrompt(prompt string) {
	sys := parallelworks.ChatMessage{
		Role:    "system",
		Content: prompt,
	}
	a.messagesMu.Lock()
	a.messages = append([]parallelworks.ChatMessage{sys}, a.messages...)
	a.messagesMu.Unlock()
	a.refreshLiveContextEstimate()
}

// SetMessages replaces the message history (used for session resume);
// activations are the session's structured skill activation records.
func (a *Agent) SetMessages(messages []parallelworks.ChatMessage, activations []skilldef.Activation) {
	a.replaceMessages(messages, activations)
	a.rebuildRetained(messages)
	a.decisions.replace(nil)
}

func (a *Agent) replaceMessages(messages []parallelworks.ChatMessage, activations []skilldef.Activation) {
	skills := a.skillsSnapshot()
	messages = sanitizeInactiveSkillMessages(messages, activations, skills)
	a.messagesMu.Lock()
	a.replaceMessagesLocked(messages)
	a.messagesMu.Unlock()
	a.historyReplaced()
	a.unsentShellRecord.Store(false)
	a.refreshLiveContextEstimate()
	// Defensive parity with ResumeLoadedSession: turn-scoped grants never carry
	// over into a restored history.
	a.engine.ResetSkillAllowedTools()
	a.skillRuntime.RestoreActive(activations, skills, messages)
}

// replaceMessagesLocked puts a copy of messages in place of the conversation. The system prompt stays the
// conversation's own, which can have changed since the caller took messages.
func (a *Agent) replaceMessagesLocked(messages []parallelworks.ChatMessage) {
	messages = slices.Clone(messages)
	if len(messages) > 0 && messages[0].Role == "system" && len(a.messages) > 0 && a.messages[0].Role == "system" {
		messages[0] = a.messages[0]
	}
	a.messages, a.displayHistory = messages, nil
}

func (a *Agent) refreshLiveContextEstimate() {
	a.messagesMu.Lock()
	estimatedTokens := estimateMessagesTokens(a.messages)
	a.messagesMu.Unlock()
	a.usage.SetLiveContextEstimate(estimatedTokens)
}

func (a *Agent) skillStateSnapshot() (map[string]skilldef.Skill, map[string]skilldef.Command, []skilldef.Diagnostic) {
	a.skillStateMu.RLock()
	defer a.skillStateMu.RUnlock()
	return a.skills, a.customCommands, a.skillDiagnostics
}

func (a *Agent) skillsSnapshot() map[string]skilldef.Skill {
	skills, _, _ := a.skillStateSnapshot()
	return skills
}

func (a *Agent) customCommandsSnapshot() map[string]skilldef.Command {
	_, commands, _ := a.skillStateSnapshot()
	return commands
}

func (a *Agent) defsWorkspaceSnapshot() string {
	a.skillStateMu.RLock()
	defer a.skillStateMu.RUnlock()
	return a.defsWorkspace
}

func (a *Agent) replaceSkillState(skills map[string]skilldef.Skill, commands map[string]skilldef.Command, diagnostics []skilldef.Diagnostic, defsWorkspace string) {
	a.skillStateMu.Lock()
	defer a.skillStateMu.Unlock()
	a.skills = skills
	a.customCommands = commands
	a.skillDiagnostics = diagnostics
	a.defsWorkspace = defsWorkspace
	a.skillStateGen++
}

func (a *Agent) syncSkillStateTo(child *Agent) {
	for {
		a.skillStateMu.RLock()
		skills, commands := a.skills, a.customCommands
		diagnostics, defsWorkspace, generation := a.skillDiagnostics, a.defsWorkspace, a.skillStateGen
		a.skillStateMu.RUnlock()
		child.replaceSkillState(skills, commands, diagnostics, defsWorkspace)
		a.skillStateMu.RLock()
		current := a.skillStateGen
		a.skillStateMu.RUnlock()
		if current == generation {
			if a.skillRuntime != nil && child.skillRuntime != nil {
				child.skillRuntime.replaceTrusted(a.skillRuntime.trustedSnapshot())
			}
			return
		}
	}
}

func (a *Agent) skillStateAgents() []*Agent {
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	targets := make([]*Agent, 0, len(root.subagents)+1)
	targets = append(targets, root)
	for _, child := range root.subagents {
		targets = append(targets, child)
	}
	root.subagentsMu.Unlock()
	return targets
}

func (a *Agent) tryBeginSkillMutation() (release func(), ok bool) {
	root := a.subagentRoot()
	root.skillMutationMu.Lock()
	agents := root.skillStateAgents()
	releases := make([]func(), 0, len(agents))
	for _, agent := range agents {
		releaseTurn, idle := agent.tryBeginTurn()
		if !idle {
			for _, release := range slices.Backward(releases) {
				release()
			}
			root.skillMutationMu.Unlock()
			return nil, false
		}
		releases = append(releases, releaseTurn)
	}
	return func() {
		for _, release := range slices.Backward(releases) {
			release()
		}
		root.skillMutations.Add(1)
		root.skillMutationMu.Unlock()
	}, true
}

// Messages returns the current message history.
func (a *Agent) Messages() []parallelworks.ChatMessage {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	a.wakeLocked()
	return a.messages
}

// MessageCount returns the number of messages in the current history.
func (a *Agent) MessageCount() int {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	return len(a.messages)
}

// snapshotMessages clones the history while still under the message lock, so a
// reader on another goroutine (a detached fork seeding itself) never races the
// turn's in-place edits to the live elements.
func (a *Agent) snapshotMessages() []parallelworks.ChatMessage {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	a.wakeLocked()
	return slices.Clone(a.messages)
}

// snapshotThrough is the conversation with the reply callID came from, as far as it streamed before that call.
func (a *Agent) snapshotThrough(callID string) []parallelworks.ChatMessage {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	a.wakeLocked()
	return append(slices.Clone(a.messages), a.inFlightLocked(callID)...)
}

// replySoFar is the reply still streaming as far as it reached before callID, or nothing once it joined the conversation.
func (a *Agent) replySoFar(callID string) []parallelworks.ChatMessage {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	return a.inFlightLocked(callID)
}

// streamingReply is a reply whose calls may run before the conversation holds it.
type streamingReply interface {
	soFar(before string) []parallelworks.ChatMessage
}

func (a *Agent) inFlightLocked(callID string) []parallelworks.ChatMessage {
	if a.inFlight == nil {
		return nil
	}
	return a.inFlight.soFar(callID)
}

func (a *Agent) setInFlight(r streamingReply) {
	a.messagesMu.Lock()
	a.inFlight = r
	a.messagesMu.Unlock()
}

// appendReply appends a reply whose earlier parts its calls already wrote to the session file.
func (a *Agent) appendReply(msg parallelworks.ChatMessage, r *replyCalls) {
	a.messagesMu.Lock()
	a.joinReplyLocked(&msg)
	a.messages = append(a.messages, msg)
	a.replies.Add(1)
	if a.inFlight == r {
		a.inFlight = nil
	}
	a.messagesMu.Unlock()
	if a.sessionId == "" {
		return
	}
	a.ensureSessionHeader()
	if rest, order, ok := r.closing(msg); ok {
		_ = appendReplyRecord(a.sessionId, rest, r.replyID, false, order)
		return
	}
	_ = AppendMessageAs(a.sessionId, msg, a.messageAuthor(msg))
}

// hibernate releases a finished child's conversation buffer (the transcript
// lives in the session file). Callers must hold the agent's turn — between
// RunTurn and its release — so no other turn can be mid-append. A child
// without a session file keeps its buffer: it is the only copy.
func (a *Agent) hibernate() {
	if a.sessionId == "" {
		return
	}
	a.messagesMu.Lock()
	if len(a.messages) > 0 {
		a.hibMsgs = slices.Clone(dropLeadingSystem(a.messages))
		a.hibStamp, _ = statSessionFile(a.sessionId)
		a.messages = a.messages[:1:1]
		a.hibernated = true
	}
	a.messagesMu.Unlock()
	a.namedMu.Lock()
	a.named = nil
	a.namedMu.Unlock()
}

// historyPrefixes is serverapi.HistoryPrefixes of this agent's history. While its conversation is in memory a reader
// follows it as it grows, and only what it gained since the last read is hashed.
func (a *Agent) historyPrefixes(history []serverapi.HistoryItem, lengths ...int) []string {
	a.namedMu.Lock()
	defer a.namedMu.Unlock()
	a.messagesMu.Lock()
	hibernated := a.hibernated
	a.messagesMu.Unlock()
	if a.named == nil || hibernated {
		a.named = &serverapi.GrowingHistory{}
	}
	prefixes := a.named.Prefixes(history, lengths...)
	if hibernated {
		a.named = nil
	}
	return prefixes
}

func (a *Agent) wake() {
	a.messagesMu.Lock()
	a.wakeLocked()
	a.messagesMu.Unlock()
}

// wakeLocked restores a hibernated conversation (from the peek cache when
// still valid, else the session file); callers hold messagesMu. A failed load
// keeps the agent awake with what it has rather than erroring a view.
func (a *Agent) wakeLocked() {
	if !a.hibernated {
		return
	}
	a.hibernated = false
	msgs := a.hibernatedMessagesLocked()
	a.hibMsgs = nil
	if msgs == nil {
		return
	}
	a.messages = append(a.messages[:1:1], dropLeadingSystem(msgs)...)
}

// hibernatedMessagesLocked returns the hibernated transcript, re-parsing the
// session file only when its stamp moved since the cache was taken. A cache
// held over an unreadable file is served as-is: it is the only copy left.
func (a *Agent) hibernatedMessagesLocked() []parallelworks.ChatMessage {
	st, ok := statSessionFile(a.sessionId)
	if a.hibMsgs != nil && (!ok || st == a.hibStamp) {
		return a.hibMsgs
	}
	session, msgs, _, err := LoadSession(a.sessionId)
	if err != nil {
		return a.hibMsgs
	}
	a.displayHistory = slices.Clone(session.displayHistory)
	a.hibMsgs = msgs
	a.hibStamp, _ = statSessionFile(a.sessionId)
	return msgs
}

// dropLeadingSystem returns msgs without their leading system message, for
// seeding one conversation's history under another's system prompt.
func dropLeadingSystem(msgs []parallelworks.ChatMessage) []parallelworks.ChatMessage {
	if len(msgs) > 0 && msgs[0].Role == "system" {
		return msgs[1:]
	}
	return msgs
}

// Usage returns the usage tracker.
func (a *Agent) Usage() *UsageTracker {
	return a.usage
}

// isBadRequestError reports whether the provider rejected the request payload
// outright, as opposed to a transient failure.
func isBadRequestError(err error) bool {
	var apiErr *parallelworks.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest
}

// isConnectionProblem reports whether a turn failed on the AI connection itself
// (deleted, renamed, or unreachable), where switching models is the way out.
func isConnectionProblem(err error) bool {
	var apiErr *parallelworks.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusBadGateway
}

const imageInputUnsupportedNotice = "\n⚠️ This model doesn't support image input. Remove the image and resend, or switch to a vision model with `/model`.\n"

// imageTurnRejected reports whether a failed turn that carried image parts was
// rejected because the model can't accept images. The rejection reaches us in
// three shapes: a clean HTTP 400 (typed APIError), an upstream 400 forwarded
// mid-stream as an SSE error string (HTTP 200 + a data:{"error":...} event, so
// there is no status code to match on), or a message that names the modality.
// Callers gate this on having actually sent images, so a plain "bad request" is
// enough to treat as an image rejection.
func imageTurnRejected(err error) bool {
	if err == nil {
		return false
	}
	if isBadRequestError(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, s := range []string{"bad request", "image", "vision", "multimodal"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

func isUnauthorizedError(err error) bool {
	var apiErr *parallelworks.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized
}

// isToolEmulationFailure matches the gateway's tool_call_emulation_failed
// failure, arriving as a typed 502 or as a mid-stream SSE error string.
func isToolEmulationFailure(err error) bool {
	if err == nil {
		return false
	}
	if apiErr, ok := errors.AsType[*parallelworks.APIError](err); ok && strings.Contains(string(apiErr.Body), "tool_call_emulation_failed") {
		return true
	}
	return strings.Contains(err.Error(), "could not produce a valid tool call")
}

var namedByteLimit = regexp.MustCompile(`(\d{4,}) ?bytes`)

// requestTooLarge reports a provider rejecting a request for its size in bytes, with the limit its message names, if any.
func requestTooLarge(err error) (limit int64, ok bool) {
	if err == nil {
		return 0, false
	}
	msg := err.Error()
	apiErr, isAPIErr := errors.AsType[*parallelworks.APIError](err)
	ok = (isAPIErr && apiErr.StatusCode == http.StatusRequestEntityTooLarge) ||
		providerErrorCode(err) == "ai_request_too_large" ||
		problems.SaysRequestTooLarge(msg)
	if !ok {
		return 0, false
	}
	for _, match := range namedByteLimit.FindAllStringSubmatch(msg, -1) {
		if n, err := strconv.ParseInt(match[1], 10, 64); err == nil && (limit == 0 || n < limit) {
			limit = n
		}
	}
	return limit, true
}

func isContextLengthError(err error) bool {
	var streamErr *inference.ResponseError
	if errors.As(err, &streamErr) && streamErr.Code == "context_length_exceeded" {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, pattern := range []string{
		"context_length_exceeded",
		"context length exceeded",
		"context window exceeded",
		"exceeds the context window",
		"exceeds the maximum context length",
		"input token count exceeds",
		"exceeds the maximum number of tokens allowed",
		"input is too long",
		"prompt is too long",
		"request_too_large",
	} {
		if strings.Contains(msg, pattern) {
			return true
		}
	}
	return false
}

// ApiErrorMessage extracts the user-facing message from a failed request: the
// platform's problem details (or older envelope) through the SDK, and the AI
// endpoints' OpenAI-style {"error":{"message"}} envelope here.
func ApiErrorMessage(err error) string {
	problem, ok := parallelworks.AsProblem(err)
	if !ok {
		return ""
	}
	if d := problem.Problem.Detail; d != nil && *d != "" {
		if *d == problems.UnknownErrorMessage {
			return ""
		}
		return *d
	}
	envelope, _ := readAIErrorEnvelope(problem.Body)
	return envelope.Error.Message
}

type aiErrorEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
}

// readAIErrorEnvelope parses the AI endpoints' {"error":{...}} body, bare or in an SSE frame.
func readAIErrorEnvelope(body []byte) (aiErrorEnvelope, bool) {
	var envelope aiErrorEnvelope
	if len(body) == 0 {
		return envelope, false
	}
	if payload, ok := sseEventPayload(body); ok {
		body = payload
	}
	return envelope, json.Unmarshal(body, &envelope) == nil
}

// manualModelRejected reports the provider refusing a model its connection's owner
// added by name: no smaller request shape fixes a wrong name, so nothing is retried.
func manualModelRejected(err error) bool {
	problem, ok := parallelworks.AsProblem(err)
	if !ok {
		return false
	}
	envelope, ok := readAIErrorEnvelope(problem.Body)
	return ok && envelope.Error.Code == problems.AIManualModelRejectedCode
}

// sseEventPayload joins the data lines of an SSE-framed body: a streaming
// request rejected before its first chunk answers with the failing status and
// an `event: error` frame rather than a bare JSON document.
func sseEventPayload(body []byte) ([]byte, bool) {
	var payload []byte
	for line := range bytes.Lines(body) {
		data, ok := bytes.CutPrefix(bytes.TrimRight(line, "\r\n"), []byte("data:"))
		if !ok {
			continue
		}
		if len(payload) > 0 {
			payload = append(payload, '\n')
		}
		payload = append(payload, bytes.TrimPrefix(data, []byte(" "))...)
	}
	return payload, len(payload) > 0
}

// currentClient returns the active SDK client under the client lock.
func (a *Agent) currentClient() *parallelworks.Client {
	a.clientMu.Lock()
	defer a.clientMu.Unlock()
	return a.client
}

// CurrentClient exposes the active SDK client to the TUI.
func (a *Agent) CurrentClient() *parallelworks.Client {
	return a.currentClient()
}

// ReauthenticateWithCredential applies a credential obtained from the secure
// prompt subprocess. It exists so the TUI can use Bubble Tea's ExecProcess
// path, preserving normal Ctrl-C behavior during password entry.
func (a *Agent) ReauthenticateWithCredential(ctx context.Context, credential string) (string, error) {
	credential = strings.TrimSpace(credential)
	if credential == "" {
		return "Re-authentication cancelled.", nil
	}
	platform := host.Current()
	subject, err := platform.Save(ctx, credential, nil)
	override := platform.PinnedBy()
	// Saving it may have renewed the very context PW_CONTEXT or --context pins, which every session then follows.
	if err != nil || override == "" || platform.Resolves(credential) {
		return a.finishReauthentication(ctx, subject, nil, err)
	}
	// The saved credential is not what this process resolves, so only this session takes it.
	client, err := platform.ClientFor(credential)
	if err != nil {
		return "", err
	}
	message, err := a.finishReauthentication(ctx, subject, client, nil)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s New sessions still use the credential %s sets.", message, override), nil
}

// ReauthenticateFromStore rebuilds the SDK client from the credential store and
// swaps it across the session, for a daemon told the store just changed; the
// daemon has no stdin to prompt on.
func (a *Agent) ReauthenticateFromStore(ctx context.Context) (string, error) {
	host.Current().Reset()
	return a.finishReauthentication(ctx, "", nil, nil)
}

// HoldsOwnCredential reports a session reauthenticated with a credential the process's PW_API_KEY or pinned context would not pick.
func (a *Agent) HoldsOwnCredential() bool {
	root := a.subagentRoot()
	root.clientMu.Lock()
	defer root.clientMu.Unlock()
	return root.ownCredential
}

// finishReauthentication swaps newClient across the session, or the client the
// process resolves when newClient is nil.
func (a *Agent) finishReauthentication(ctx context.Context, subject string, newClient *parallelworks.Client, err error) (string, error) {
	if err != nil {
		return "", err
	}

	ownCredential := newClient != nil
	if newClient == nil {
		newClient, err = host.Current().Client(ctx)
		if err != nil {
			return "", fmt.Errorf("failed to rebuild client after re-authentication: %w", err)
		}
	}
	// Re-auth is session-wide: swap the client on the root and every live child
	// too. A child copied the old client at spawn, so without this a mid-session
	// re-auth would leave subagents (and, when /auth ran from a child window, the
	// root and its siblings) failing on the expired credential for the rest of
	// the session.
	root := a.subagentRoot()
	// Hold subagentsMu across the whole swap so a child registering concurrently
	// (registerSubagent takes the same lock and syncs its client) is either in
	// this set or reads the new client at registration — never stranded on the
	// old one. Include `a` explicitly: /auth may run on a child whose
	// registration was already dropped (e.g. by /clear).
	root.subagentsMu.Lock()
	defer root.subagentsMu.Unlock()
	agents := append([]*Agent{root, a}, slices.Collect(maps.Values(root.subagents))...)
	seen := map[*Agent]bool{}
	for _, ag := range agents {
		if seen[ag] {
			continue
		}
		seen[ag] = true
		ag.clientMu.Lock()
		ag.client = newClient
		if ag == root {
			ag.ownCredential = ownCredential
		}
		ag.clientMu.Unlock()
		if subject != "" {
			ag.usernameMu.Lock()
			ag.username = subject
			ag.usernameMu.Unlock()
		}

		// Clear cached pricing/transport flags so they re-resolve for the new account.
		ag.modelMetadataMu.Lock()
		ag.modelMetadataLoaded = false
		ag.responsesModels = nil
		ag.toolCallingModes = nil
		ag.reasoningEfforts = nil
		ag.contextWindows = nil
		ag.learnedWindows = nil
		ag.requestByteLimits = nil
		ag.acceptedTokens = nil
		ag.apiContextWindow = 0
		ag.contextRefreshAfter = time.Time{}
		ag.contextRefreshModel = ""
		ag.contextRefreshTried = false
		ag.providerUsageModels = nil
		ag.modelAllocations = nil
		ag.modelMetadataMu.Unlock()
		ag.usage.SetContextLimit(defaultContextWindow, true)
	}

	return reauthenticatedMessage(subject), nil
}

func reauthenticatedMessage(subject string) string {
	if subject == "" {
		return "Re-authenticated successfully. You can continue chatting."
	}
	return fmt.Sprintf("Re-authenticated as %s. You can continue chatting.", subject)
}

// retryDowngrades handles a 400 that may mean the model can't accept tools or
// tools: it retries progressively reduced request shapes (no cached reasoning,
// no tools) and latches the capability flags of the shape that worked, so later
// turns send that shape pre-flight. Image rejection is handled in runTurn, not
// here.
func (a *Agent) retryDowngrades(ctx context.Context, failed inference.Result, outgoing []parallelworks.ChatMessage, toolDefs []parallelworks.Tool, emit turnEmitter, retryState *streamRetryState) inference.Result {
	// Only emulated mode proves the gateway itself serves tools; native is a
	// pass-through whose upstream may still reject them, so keep the fallback.
	dropTools := a.iterations == 1 && !a.toolsDisabled() && len(toolDefs) > 0 && a.modelToolCallingMode() != "emulated"
	effort := a.requestEffort()

	transport := a.turnTransport(ctx)

	type attempt struct {
		msgs    []parallelworks.ChatMessage
		tools   []parallelworks.Tool
		effort  string
		summary bool
		notice  string
		latch   func()
	}
	var attempts []attempt
	// Replayed reasoning (Responses items, or Anthropic thinking blocks on chat
	// completions) is the most likely 400 cause (e.g. items produced by a
	// different model); retry without it first, and keep it stripped in the
	// later fallbacks so a combined failure (reasoning + tools) is still salvageable.
	if inference.HasResponsesOutput(outgoing) {
		attempts = append(attempts, attempt{inference.WithoutResponsesOutput(outgoing), toolDefs, effort, transport.Summary,
			"*Retrying without cached reasoning...*\n\n",
			func() { a.clearResponsesOutput() }})
		outgoing = inference.WithoutResponsesOutput(outgoing)
	}
	// OpenAI rejects reasoning summaries for unverified organizations, and a
	// non-reasoning model rejects the reasoning block outright.
	if transport.Summary {
		attempts = append(attempts, attempt{outgoing, toolDefs, effort, false,
			"*Retrying without reasoning summaries...*\n\n",
			func() { a.setSummaryDenied() }})
	}
	// Backstop for models the capability catalog doesn't cover (or covers
	// stalely): an unsupported level surfaces as a 400, and dropping effort
	// before tools keeps a working shape for models that never accepted it.
	if effort != "" {
		attempts = append(attempts, attempt{outgoing, toolDefs, "", false,
			fmt.Sprintf("*Retrying without reasoning effort %q...*\n\n", effort),
			func() { a.setEffortDropped() }})
	}
	if dropTools {
		attempts = append(attempts, attempt{outgoing, nil, "", false,
			"*Tool calling failed for this model. Retrying in chat-only mode...*\n\n",
			func() {
				a.setToolsDisabled(true)
				a.rebuildSystemPrompt(ctx)
			}})
	}

	for _, at := range attempts {
		if ctx.Err() != nil {
			break
		}
		emit.notice(at.notice)
		model := a.Model()
		recorder := a.usageRecorder(ctx, "conversation")
		retryState.onResult = func(result inference.Result) { recorder.record(model, result, at.msgs, at.tools) }
		// The caller handles an oversized request before downgrading, so it can't act on one here.
		retryState.oversized = nil
		retry := collectStreamWithRetry(ctx, func() <-chan inference.Event {
			return startTurnStream(ctx, a.currentClient(), model, at.msgs, at.tools, a.Allocation(), at.effort, inference.Transport{Responses: transport.Responses, Summary: at.summary})
		}, emit, retryState)
		retry.RequestedEffort = at.effort
		if retry.Err == nil {
			a.noteAcceptedRequest(model, estimateMessagesTokens(at.msgs))
			at.latch()
			return retry
		}
		if streamResultHasOutput(retry) || !isBadRequestError(retry.Err) {
			return retry
		}
	}
	return failed
}

func messagesHaveImages(msgs []parallelworks.ChatMessage) bool {
	for i := range msgs {
		if chatcontent.HasImage(msgs[i].Content) {
			return true
		}
	}
	return false
}

// Attempts and backoff ceiling for a retried request: enough attempts to
// outlast a provider incident, capped so a late attempt is not an unbounded
// wait.
const (
	maxStreamRetries    = 10
	maxStreamRetryDelay = 30 * time.Second
	// A provider asking for a longer wait has run out of a budget that resets
	// on its own schedule, such as a daily credit allowance or a subscription's
	// weekly window. The turn sleeps until then however far off it is, apart
	// from the retry budget, since switching models during the wait continues it.
	// A wait no switch can take over, a subagent's or a goal check's, gives up past a day.
	maxProviderRetryAfter = 2 * time.Minute
	maxUsageLimitWait     = 25 * time.Hour
	maxUsageLimitWaits    = 3
	// Short so a model or account switched during the wait takes over promptly.
	usageLimitPollPeriod = 2 * time.Second
	// Zoned because a remote daemon's clock zone is rarely the reader's.
	usageLimitTimeLayout = "Jan 2 15:04 MST"
	// A gateway with a per-minute token limit queues a request over it and
	// rejects it at the next window, so one bigger than the whole window is
	// rate limited on every attempt, while one that fits gets in once the
	// window resets. This many in a row over at least this long, on a request
	// at least this big and bigger than any the model accepted, ends its retries.
	rateWindowOverflowStreak    = 3
	rateWindowOverflowSpan      = time.Minute
	rateWindowOverflowMinTokens = int64(200_000)
)

type streamRetryState struct {
	retries    int
	limitWaits int
	rateLimits int
	// rateLimitSpan is how long the current run of rate limits has lasted, waits included.
	rateLimitSpan time.Duration
	// limit overrides maxStreamRetries when set, and a caller that sets it
	// fails at a usage limit or an outage rather than waiting it out.
	limit int
	// unattended, for a turn nobody watches, fails at a usage limit or an outage too.
	unattended bool
	onResult   func(inference.Result)
	// moved, polled through a usage-limit or outage wait, reports that the turn
	// now runs on another model, which ends the wait with errMovedDuringWait.
	moved func() bool
	// handedOff, polled through a usage-limit or outage wait, ends it with a waitHandoff.
	handedOff func() bool
	// resumeAt resumes a usage-limit wait, or an outage wait when resumeOutage is set, before the first request: one the
	// turn took over from another daemon, or one an approval review left it. resumeFailure, when set, says why.
	resumeAt      time.Time
	resumeOutage  bool
	resumeFailure string
	// outage spaces out the tries once the retries run out on an outage.
	outage outageWait
	// waitingOut and waitingAtLimit, when set, mark the turn as waiting out an outage or a usage limit.
	waitingOut, waitingAtLimit *atomic.Bool
	// oversized reports whether the request may be too big for the provider's
	// per-minute window; nil keeps retrying rate limits to the end.
	oversized func() bool
}

type rateWindowOverflowError struct{ err error }

func (e *rateWindowOverflowError) Error() string { return e.err.Error() }
func (e *rateWindowOverflowError) Unwrap() error { return e.err }

func isRateWindowOverflow(err error) bool {
	_, ok := errors.AsType[*rateWindowOverflowError](err)
	return ok
}

func isRateLimitError(err error) bool {
	if apiErr, ok := errors.AsType[*parallelworks.APIError](err); ok {
		return apiErr.StatusCode == http.StatusTooManyRequests
	}
	return providerErrorCode(err) == "rate_limit_exceeded"
}

// errMovedDuringWait ends a request whose usage-limit or outage wait the user cut short by switching models.
var errMovedDuringWait = errors.New("the model changed while the request waited to retry")

// waitHandoff ends a turn waiting out a usage limit, or an outage, so the daemon can hand its session to its successor, which waits on until resumeAt.
type waitHandoff struct {
	resumeAt time.Time
	outage   bool
	retry    waitRetryHistory
}

func (e *waitHandoff) Error() string { return "the wait moved to the updated daemon" }

type waitRetryHistory struct {
	// The resumed wait charges itself, so count only earlier usage-limit waits.
	LimitWaits    int           `json:"limitWaits,omitempty"`
	Retries       int           `json:"retries,omitempty"`
	RateLimits    int           `json:"rateLimits,omitempty"`
	RateLimitSpan time.Duration `json:"rateLimitSpan,omitempty"`
	Outage        outageHistory `json:"outage,omitzero"`
	Compaction    outageHistory `json:"compaction,omitzero"`
	Review        outageHistory `json:"review,omitzero"`
}

// A timestamp crossing the wire loses its monotonic clock and counts time the machine slept.
type outageHistory struct {
	Elapsed time.Duration `json:"elapsed"`
	Tries   int           `json:"tries"`
}

func (o outageWait) history() outageHistory {
	if o.since.IsZero() {
		return outageHistory{}
	}
	return outageHistory{Elapsed: time.Since(o.since), Tries: o.tries}
}

func (h outageHistory) restore() outageWait {
	if h.Tries <= 0 {
		return outageWait{}
	}
	return outageWait{since: time.Now().Add(-max(0, h.Elapsed)), tries: h.Tries}
}

// providerRetryAfter reads the wait the gateway relays from a rate-limited
// provider; the SDK's error carries the body but not the Retry-After header.
func providerRetryAfter(err error) (time.Duration, bool) {
	apiErr, ok := errors.AsType[*parallelworks.APIError](err)
	if !ok {
		return 0, false
	}
	body := apiErr.Body
	if payload, ok := sseEventPayload(body); ok {
		body = payload
	}
	var parsed struct {
		Error struct {
			RetryAfterSeconds *float64 `json:"retry_after_seconds"`
			// A Codex subscription's usage limit reaches the client verbatim through the Responses passthrough.
			ResetsInSeconds *float64 `json:"resets_in_seconds"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return 0, false
	}
	seconds := cmp.Or(parsed.Error.RetryAfterSeconds, parsed.Error.ResetsInSeconds)
	if seconds == nil || *seconds < 0 {
		return 0, false
	}
	return time.Duration(*seconds * float64(time.Second)), true
}

func streamRetryDelay(attempt int, sample float64) time.Duration {
	return jitteredBackoff(time.Second, maxStreamRetryDelay, attempt, sample)
}

// jitteredBackoff doubles first with each attempt up to ceiling, spread ±20% by sample.
func jitteredBackoff(first, ceiling time.Duration, attempt int, sample float64) time.Duration {
	base := min(first<<min(attempt, 16), ceiling)
	jitter := time.Duration((sample*2 - 1) * float64(base) / 5)
	return base + jitter
}

var waitForStreamRetry = sleep.For

// sleepUntil waits for a wall-clock time. A monotonic timer stops while the
// machine sleeps, so a long wait polls the clock instead. keepWaiting, when
// set, runs at each poll and ends the wait early by returning false.
func sleepUntil(ctx context.Context, at time.Time, keepWaiting func() bool) error {
	at = at.Round(0)
	for {
		remaining := at.Sub(time.Now().Round(0))
		if remaining <= 0 {
			return nil
		}
		if err := sleep.For(ctx, min(remaining, usageLimitPollPeriod)); err != nil {
			return err
		}
		if keepWaiting != nil && !keepWaiting() {
			return nil
		}
	}
}

var waitForUsageLimit = sleepUntil

// waitsOutUsageLimit reports whether a provider's requested wait is a usage
// limit, longer than any retry waits, that this retry state sleeps through.
func waitsOutUsageLimit(wait time.Duration, state *streamRetryState) bool {
	return wait > maxProviderRetryAfter && (state.moved != nil || wait <= maxUsageLimitWait) &&
		state.limit == 0 && !state.unattended && state.limitWaits < maxUsageLimitWaits
}

// refusedAtUsageLimit reports a request refused because its usage limit is reached, which nothing in the prompt causes.
func refusedAtUsageLimit(err error) bool {
	if backend.IsUsageLimit(err) {
		return true
	}
	wait, hinted := providerRetryAfter(err)
	return hinted && wait > maxProviderRetryAfter
}

func isContextError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "context canceled") || strings.Contains(msg, "context deadline exceeded")
}

// isTransientStreamError recognizes failures where re-sending a request on a
// fresh connection is safe before the response has emitted anything.
func isTransientStreamError(err error) bool {
	if err == nil || isContextError(err) {
		return false
	}
	_, ok := errors.AsType[*inference.TransportError](err)
	return ok
}

var retryableProviderCodes = []string{"server_error", "internal_error", "rate_limit_exceeded", "overloaded_error"}

// Fallback for a failure carrying neither status nor code, since providers word an outage many ways.
var retryableProviderMessages = []string{
	"an error occurred while processing your request",
	"internal server error",
	"service unavailable",
	"temporarily unavailable",
	"overloaded",
	"try again later",
}

// A gateway that never reached the provider forwards the Go transport error verbatim,
// sometimes under a status that is otherwise permanent.
var upstreamTransportMessages = []string{
	"tls handshake timeout",
	"no such host",
	"connection refused",
	"connection reset by peer",
	"i/o timeout",
}

func containsAnyPhrase(msg string, phrases []string) bool {
	return slices.ContainsFunc(phrases, func(phrase string) bool { return strings.Contains(msg, phrase) })
}

// providerErrorCode returns the code attached to a failure forwarded mid-stream
// as an SSE error event, which arrives inside a 200 and so carries no status.
func providerErrorCode(err error) string {
	if streamErr, ok := errors.AsType[*inference.ResponseError](err); ok {
		return streamErr.Code
	}
	if sseErr, ok := errors.AsType[*parallelworks.SSEStreamError](err); ok {
		return sseErr.Code
	}
	return ""
}

// isRetryableProviderError matches a failure the provider reports as retryable:
// a 5xx or 429 response, or the same failure forwarded as an SSE error event.
func isRetryableProviderError(err error) bool {
	msg := strings.ToLower(err.Error())
	if apiErr, ok := errors.AsType[*parallelworks.APIError](err); ok {
		if apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= http.StatusInternalServerError {
			return true
		}
		// Older gateways wrap a transport failure in a 400; the overload phrases stay
		// out because a 4xx body can echo the request text.
		return containsAnyPhrase(msg, upstreamTransportMessages)
	}
	if slices.Contains(retryableProviderCodes, providerErrorCode(err)) {
		return true
	}
	return containsAnyPhrase(msg, retryableProviderMessages) || containsAnyPhrase(msg, upstreamTransportMessages)
}

// shouldRetryStreamError decides whether re-sending the same request can
// plausibly succeed. Failures with their own handling downstream — a context
// overflow that compaction fixes, a model that cannot emit a tool call — are
// left for it rather than burned through the retry budget.
func shouldRetryStreamError(err error) bool {
	if err == nil || isContextError(err) {
		return false
	}
	if isTransientStreamError(err) {
		return true
	}
	if isContextLengthError(err) || isToolEmulationFailure(err) {
		return false
	}
	return isRetryableProviderError(err)
}

// outageFailure reports a failure that is the provider's, not the request's, so the same request can succeed once the provider recovers.
func outageFailure(err error) bool {
	if backend.IsOutage(err) {
		return true
	}
	return shouldRetryStreamError(err)
}

func streamResultHasOutput(result inference.Result) bool {
	return result.Content != "" || len(result.ToolCalls) > 0 || len(result.ResponsesOutput) > 0
}

// collectStreamWithRetry replays an interrupted request on a fresh connection.
// An attempt that already streamed text, a tool call, or terminal Responses
// output is replayed only where the surface can take back what it showed, since
// the replacement response repeats it; where it cannot, the partial attempt is
// returned for the caller to preserve.
func collectStreamWithRetry(ctx context.Context, start func() <-chan inference.Event, emit turnEmitter, retryState *streamRetryState) inference.Result {
	if resumeAt := retryState.resumeAt; !resumeAt.IsZero() {
		retryState.resumeAt = time.Time{}
		var err error
		if retryState.resumeOutage {
			err = waitOutStreamOutage(ctx, emit, retryState.resumeFailure, resumeAt, retryState)
		} else {
			err = waitOutStreamLimit(ctx, emit, nil, resumeAt, retryState)
		}
		if err != nil {
			return inference.Result{Err: err}
		}
	}
	for {
		attemptStart := time.Now()
		emit.calls.reset()
		result := inference.CollectCalls(start(), emit.onChunk, emit.onReasoning, emit.onProgress, emit.calls.streamHooks())
		if retryState.onResult != nil {
			retryState.onResult(result)
		}
		if ctx.Err() != nil {
			result.Err = ctx.Err()
			return result
		}
		if result.Err == nil || !shouldRetryStreamError(result.Err) {
			retryState.rateLimits, retryState.rateLimitSpan = 0, 0
			return result
		}
		// A call of the reply ran, so the reply stands as far as it streamed rather than being asked again.
		if emit.calls.startedAny() {
			return result
		}
		retryAfter, hinted := providerRetryAfter(result.Err)
		waitOutLimit := hinted && waitsOutUsageLimit(retryAfter, retryState)
		if hinted && retryAfter > maxProviderRetryAfter && !waitOutLimit {
			return result
		}
		partial := streamResultHasOutput(result)
		if !waitOutLimit && !partial && isRateLimitError(result.Err) {
			retryState.rateLimits++
			retryState.rateLimitSpan += time.Since(attemptStart)
		} else {
			retryState.rateLimits, retryState.rateLimitSpan = 0, 0
		}
		if retryState.rateLimits >= rateWindowOverflowStreak && retryState.rateLimitSpan >= rateWindowOverflowSpan &&
			retryState.oversized != nil && retryState.oversized() {
			result.Err = &rateWindowOverflowError{err: result.Err}
			return result
		}
		var outageResumeAt time.Time
		if !waitOutLimit && retryState.retries >= cmp.Or(retryState.limit, maxStreamRetries) {
			// As at a usage limit, a caller that caps its retries, or an unattended turn, fails rather than waiting out an outage.
			waits := false
			if retryState.limit == 0 && !retryState.unattended {
				outageResumeAt, waits = retryState.outage.next()
			}
			if !waits {
				return result
			}
			if hinted && time.Until(outageResumeAt) < retryAfter {
				outageResumeAt = time.Now().Add(retryAfter)
			}
		}
		if partial || result.Thinking {
			if !emit.retract(result.Content) && partial {
				return result
			}
		}
		if waitOutLimit {
			if err := waitOutStreamLimit(ctx, emit, result.Err, time.Now().Add(retryAfter), retryState); err != nil {
				return inference.Result{Err: err}
			}
			continue
		}
		if !outageResumeAt.IsZero() {
			after := fmt.Sprintf(", even after %d retries", maxStreamRetries)
			if retryState.outage.tries > 1 {
				after = " again"
			}
			failure := fmt.Sprintf("%s (%s)%s", streamFailureHeadline(result.Err), streamFailureDetail(result.Err), after)
			if err := waitOutStreamOutage(ctx, emit, failure, outageResumeAt, retryState); err != nil {
				// The partial was taken off the screen for the retry, so none of it stands.
				return inference.Result{Err: err}
			}
			continue
		}
		delay := streamRetryDelay(retryState.retries, rand.Float64())
		if hinted {
			delay = retryAfter
		}
		if retryState.rateLimits > 0 {
			retryState.rateLimitSpan += delay
		}
		retryState.retries++
		countdown := max(time.Second, delay.Round(time.Second))
		emit.notice(fmt.Sprintf("\n%s (%s).\n%s in about %s… (attempt %d/%d)\n\n", streamFailureHeadline(result.Err), streamFailureDetail(result.Err), retryAction(partial), countdown, retryState.retries, cmp.Or(retryState.limit, maxStreamRetries)))
		if err := waitForStreamRetry(ctx, delay); err != nil {
			// The partial was taken off the screen for the retry, so none of it stands.
			return inference.Result{Err: err}
		}
	}
}

// waitOutUsageLimit shows the usage-limit notice and sleeps until resumeAt. A nil cause resumes a wait another daemon already announced.
// A manual retry does not spend one of the turn's automatic waits.
func waitOutUsageLimit(ctx context.Context, emit turnEmitter, cause error, resumeAt time.Time, waiting *atomic.Bool, keepWaiting func() bool) (retried bool, err error) {
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if emit.retryUsageLimit != nil {
		emit.retryUsageLimit.Store(&cancel)
		defer emit.retryUsageLimit.Store(nil)
	}
	if emit.onUsageLimit != nil {
		emit.onUsageLimit(resumeAt)
		defer emit.onUsageLimit(time.Time{})
	}
	if waiting != nil {
		waiting.Store(true)
		defer waiting.Store(false)
	}
	if cause != nil {
		headline := fmt.Sprintf("Usage limit reached (%v)", cause)
		if msg := ApiErrorMessage(cause); msg != "" {
			headline = strings.TrimSuffix(msg, ".")
		}
		emit.warning(fmt.Sprintf("\n%s.\nResuming at %s (in about %s). Stop the turn to cancel.\n\n", headline, resumeAt.Format(usageLimitTimeLayout), formatLimitWait(time.Until(resumeAt))))
	}
	// A delegated turn's stall watchdog would otherwise read the wait as a stall.
	err = waitForUsageLimit(waitCtx, resumeAt, func() bool {
		if emit.onProgress != nil {
			emit.onProgress()
		}
		return keepWaiting()
	})
	if waitCtx.Err() != nil && ctx.Err() == nil {
		// Honor a concurrent switch or handoff without spending an automatic retry.
		keepWaiting()
		return true, ctx.Err()
	}
	return false, err
}

// waitOutStreamLimit waits out a platform request's usage limit, returning errMovedDuringWait or a waitHandoff for a wait cut short.
func waitOutStreamLimit(ctx context.Context, emit turnEmitter, cause error, resumeAt time.Time, retryState *streamRetryState) error {
	return waitOutStreamPause(retryState, waitHandoff{resumeAt: resumeAt}, func(keepWaiting func() bool) error {
		retried, err := waitOutUsageLimit(ctx, emit, cause, resumeAt, retryState.waitingAtLimit, keepWaiting)
		if !retried {
			retryState.limitWaits++
		}
		return err
	})
}

// waitOutStreamOutage waits out a platform request's outage until its next try, returning errMovedDuringWait or a
// waitHandoff for a wait cut short. An empty failure resumes a wait another daemon already announced.
func waitOutStreamOutage(ctx context.Context, emit turnEmitter, failure string, resumeAt time.Time, retryState *streamRetryState) error {
	return waitOutStreamPause(retryState, waitHandoff{resumeAt: resumeAt, outage: true}, func(keepWaiting func() bool) error {
		return waitOutOutage(ctx, emit, failure, resumeAt, retryState.waitingOut, keepWaiting)
	})
}

// waitOutStreamPause runs a wait, unless the turn has already moved on, and ends it once the turn moves to another
// model or the daemon hands the session over.
func waitOutStreamPause(retryState *streamRetryState, handoff waitHandoff, wait func(keepWaiting func() bool) error) error {
	priorWaits := retryState.limitWaits
	moved, handedOff := false, false
	keepWaiting := func() bool {
		moved = retryState.moved != nil && retryState.moved()
		handedOff = !moved && retryState.handedOff != nil && retryState.handedOff()
		return !moved && !handedOff
	}
	if keepWaiting() {
		if err := wait(keepWaiting); err != nil {
			return err
		}
	}
	switch {
	case moved:
		return errMovedDuringWait
	case handedOff:
		handoff.retry = waitRetryHistory{
			LimitWaits: priorWaits, Retries: retryState.retries, Outage: retryState.outage.history(),
			RateLimits: retryState.rateLimits, RateLimitSpan: retryState.rateLimitSpan,
		}
		return &handoff
	}
	return nil
}

// Once an outage outlasts a request's own retries, the turn tries again after widening waits until it has waited maxOutageWait.
const (
	firstOutageRetryDelay = time.Minute
	maxOutageRetryDelay   = 5 * time.Minute
	maxOutageWait         = 6 * time.Hour
)

var waitForOutage = sleepUntil

// outageWait spaces out the tries a turn makes through a provider's outage.
type outageWait struct {
	since time.Time
	tries int
}

// next returns when to try again, or false once the outage has been waited on for maxOutageWait. The wait is timed on
// the monotonic clock, which stops while the machine sleeps, so a laptop asleep overnight still goes on when it wakes;
// the wall-clock wait in sleepUntil ends as soon as it does.
func (o *outageWait) next() (time.Time, bool) {
	now := time.Now()
	if o.since.IsZero() {
		o.since = now
	}
	if now.Sub(o.since) >= maxOutageWait {
		return time.Time{}, false
	}
	delay := jitteredBackoff(firstOutageRetryDelay, maxOutageRetryDelay, o.tries, rand.Float64())
	o.tries++
	return now.Add(delay), true
}

// waitOutOutage shows why the request failed, when failure is set, and sleeps until resumeAt. waiting, when set, marks
// the main turn as waiting with nothing in flight; keepWaiting, polled through the wait, ends it early.
func waitOutOutage(ctx context.Context, emit turnEmitter, failure string, resumeAt time.Time, waiting *atomic.Bool, keepWaiting func() bool) error {
	if failure != "" {
		emit.warning(fmt.Sprintf("\n%s.\nTrying again in about %s. Stop the turn to cancel.\n\n", failure, formatLimitWait(time.Until(resumeAt))))
	}
	if waiting != nil {
		waiting.Store(true)
		defer waiting.Store(false)
	}
	// A delegated turn's stall watchdog would otherwise read the wait as a stall.
	return waitForOutage(ctx, resumeAt, func() bool {
		if emit.onProgress != nil {
			emit.onProgress()
		}
		return keepWaiting == nil || keepWaiting()
	})
}

// formatLimitWait rounds a long wait to minutes, or past a day to hours: "45m", "1h", "1h20m", "6d2h".
func formatLimitWait(d time.Duration) string {
	d = max(time.Minute, d.Round(time.Minute))
	hours, minutes := int(d/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case hours >= 24:
		hours = int(d.Round(time.Hour) / time.Hour)
		if hours%24 == 0 {
			return fmt.Sprintf("%dd", hours/24)
		}
		return fmt.Sprintf("%dd%dh", hours/24, hours%24)
	case hours == 0:
		return fmt.Sprintf("%dm", minutes)
	case minutes == 0:
		return fmt.Sprintf("%dh", hours)
	default:
		return fmt.Sprintf("%dh%dm", hours, minutes)
	}
}

func streamFailureHeadline(err error) string {
	if isTransientStreamError(err) {
		return "Connection interrupted"
	}
	return "The request failed"
}

// streamFailureDetail names a failed response by its status and the
// provider's message rather than the raw body.
func streamFailureDetail(err error) string {
	apiErr, ok := errors.AsType[*parallelworks.APIError](err)
	msg := ApiErrorMessage(err)
	if !ok || msg == "" {
		return err.Error()
	}
	status := cmp.Or(apiErr.Status, fmt.Sprintf("%d %s", apiErr.StatusCode, http.StatusText(apiErr.StatusCode)))
	return status + ": " + msg
}

func retryAction(partial bool) string {
	if partial {
		return "Discarding the partial response and retrying"
	}
	return "Retrying"
}

func setReasoning(msg *parallelworks.ChatMessage, result inference.Result) {
	if strings.TrimSpace(result.Reasoning) == "" {
		return
	}
	msg.ReasoningContent = &result.Reasoning
	if ms := result.ReasoningDuration.Milliseconds(); ms > 0 {
		markReasoningMs(msg, ms)
	}
}

const reasoningMsProperty = "pw_reasoning_ms"

func markReasoningMs(m *parallelworks.ChatMessage, ms int64) {
	setMessageProperty(m, reasoningMsProperty, ms)
}

func messageReasoningMs(m parallelworks.ChatMessage) int64 {
	ms, _ := m.AdditionalProperties[reasoningMsProperty].(int64)
	return ms
}

func interruptedAssistantContent(result inference.Result) string {
	notice := "[Response interrupted by a connection error before completion.]"
	if len(result.ToolCalls) > 0 {
		notice = "[Response interrupted by a connection error before completion. An incomplete tool call was discarded; no tool was run.]"
	}
	if result.Content == "" {
		return notice
	}
	return result.Content + "\n\n" + notice
}

type turnEmitter struct {
	onToolImages func(callID string, images []modelimage.Attachment)
	onChunk      func(string)
	onReasoning  func(string)
	onToolStart  func(name, args, callID string)
	onToolEnd    func(name, args, callID, result string, isError bool)
	// onProgress fires for every stream event, including ones that render
	// nothing. Only a delegated turn's stall watchdog uses it.
	onProgress func()
	// onNotice carries harness diagnostics (retry/stop/auth notices). When
	// unset they fall back onto onChunk; one-shot mode sets it so diagnostics
	// reach stderr instead of polluting the piped answer.
	onNotice func(string)
	// onWarning carries notices the TUI renders in the warning style; unset
	// falls back onto onNotice.
	onWarning       func(string)
	onUsageLimit    func(time.Time)
	retryUsageLimit *atomic.Pointer[context.CancelFunc]
	// onRetract takes back text already handed to the surface and reports
	// whether it is gone. Unset means the text cannot be taken back — piped
	// stdout — so an interrupted response is preserved rather than replayed.
	onRetract func(streamed string) bool
	// onUserNote reports direction the moment it joins the conversation, so a
	// watcher that did not send it can place it where the model read it.
	onUserNote func(userNote)
	// onPromptRead reports the model has read the turn's prompt, so a stop no longer takes it back.
	onPromptRead      func()
	onInferenceResult func(inferenceResultMetadata)
	// calls runs the reply's tool calls as their arguments finish streaming; nil runs none early.
	calls *replyCalls
	// onToolStartInReply and onToolEndInReply show calls that start or end before their reply is saved.
	onToolStartInReply func(name, args, callID string)
	onToolEndInReply   func(name, args, callID, result string, isError bool)
}

func (e turnEmitter) promptRead() {
	if e.onPromptRead != nil {
		e.onPromptRead()
	}
}

func (e turnEmitter) notice(s string) {
	if e.onNotice != nil {
		e.onNotice(s)
		return
	}
	if e.onChunk != nil {
		e.onChunk(s)
	}
}

func (e turnEmitter) retract(streamed string) bool {
	return e.onRetract != nil && e.onRetract(streamed)
}

func (e turnEmitter) warning(s string) {
	if e.onWarning != nil {
		e.onWarning(s)
		return
	}
	e.notice(s)
}

const limitSummaryInstruction = `The agentic step limit has been reached. Do not call tools. Return a concise final response that summarizes completed work and evidence, then names any remaining work or uncertainty. Do not claim unfinished work was completed.`

const (
	cutOffReplyNotice      = "\nThe reply reached the model's output limit and was cut off.\n"
	cutOffToolCallNotice   = "\nThe reply reached the model's output limit before its tool call was complete, so the call was not run. Asking the model to retry in smaller steps.\n"
	cutOffToolCallReminder = "Your previous reply reached the output token limit before its tool call was complete, so the call was not run. Make it again in smaller steps, for example by writing a large file as a short first version followed by edits."
)

const emptyTurnNudge = `[Your previous message was empty and made no tool calls, so the user saw nothing and the turn was about to end. Nothing runs between turns and every tool result above is complete and final — no further results will arrive on their own. If the task is finished, state the outcome now; otherwise continue it with tool calls.]`

func withLimitSummaryInstruction(messages []parallelworks.ChatMessage) []parallelworks.ChatMessage {
	for i := range messages {
		if messages[i].Role == "system" {
			messages[i].Content = chatcontent.Text(messages[i].Content) + "\n\n" + limitSummaryInstruction
			return messages
		}
	}
	return append([]parallelworks.ChatMessage{{Role: "system", Content: limitSummaryInstruction}}, messages...)
}

// errPromptRetracted stops a turn whose client handed its unread prompt back, so the turn keeps none of it.
var errPromptRetracted = errors.New("the turn was stopped before the model read its prompt")

func (a *Agent) publishAgentTypes(emit turnEmitter) {
	changed, notices := a.agents.publish()
	for _, notice := range notices {
		emit.notice(notice)
	}
	if changed {
		a.rebuildTools()
	}
}

// errSwitchedRuntime hands a turn to the other runtime after the user switched
// between a Claude Code model and a platform one at a usage limit. Its history
// already holds the prompt and a reminder to continue.
var errSwitchedRuntime = errors.New("the turn moved to another runtime")

type resumedTurnKey struct{}

// resumedTurn reports a continuation that carries on a turn handed over from
// the other runtime, which runs with nothing newly delivered.
func resumedTurn(ctx context.Context) bool {
	resumed, _ := ctx.Value(resumedTurnKey{}).(bool)
	return resumed
}

type resumedLimitWaitKey struct{}

// withResumedLimitWait starts a continuation turn by waiting, until resumeAt, on the usage limit or outage a turn handed over from another daemon waited on.
func withResumedLimitWait(ctx context.Context, resumeAt time.Time, outage bool) context.Context {
	return withResumedWait(ctx, waitHandoff{resumeAt: resumeAt, outage: outage})
}

func withResumedWait(ctx context.Context, wait waitHandoff) context.Context {
	if wait.resumeAt.IsZero() {
		return ctx
	}
	return context.WithValue(context.WithValue(ctx, resumedTurnKey{}, true), resumedLimitWaitKey{}, wait)
}

func resumedLimitWait(ctx context.Context) waitHandoff {
	wait, _ := ctx.Value(resumedLimitWaitKey{}).(waitHandoff)
	return wait
}

// withoutResumedLimitWait is a turn's context once its runtime has resumed the wait.
func withoutResumedLimitWait(ctx context.Context) context.Context {
	if resumedLimitWait(ctx).resumeAt.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, resumedLimitWaitKey{}, waitHandoff{})
}

type unattendedTurnKey struct{}

// withUnattendedTurn marks a turn nobody is there to switch accounts or models for, as a -p run's, which fails at a usage limit rather than waiting it out.
func withUnattendedTurn(ctx context.Context, unattended bool) context.Context {
	if !unattended {
		return ctx
	}
	return context.WithValue(ctx, unattendedTurnKey{}, true)
}

func unattendedTurn(ctx context.Context) bool {
	unattended, _ := ctx.Value(unattendedTurnKey{}).(bool)
	return unattended
}

const switchedModelReminder = "PW switched models while the turn waited. Continue the existing task."

// pastes locates the saved pastes expanded into userPrompt, so the transcript
// can show the message as typed.
func (a *Agent) runTurn(ctx context.Context, userPrompt string, pastes []pasteRecord, emit turnEmitter, images []modelimage.Attachment) (string, error) {
	defer a.workClock().beginTurn(a.taskId)(ctx)
	ctx, _ = a.withTurnWork(withWorkCall(ctx, nil))
	if a.parentRoot != nil {
		// A handoff flag set as an earlier wait ended on its own would end this turn's first wait.
		a.limitWaitHandoff.Store(false)
	}
	// A review's pending wait belongs only to its turn. A continuation has the wait in ctx already.
	a.reviewOutageMu.Lock()
	a.reviewOutage = nil
	a.reviewOutages = resumedLimitWait(ctx).retry.Review.restore()
	a.reviewOutageMu.Unlock()
	defer a.clearSkillEffort()
	// Here rather than with the checkpoint's start, so a turn handed to the other runtime keeps recording into it.
	if a.depth == 0 {
		defer a.checkpoints.end()
	}
	if notice := a.leaveMissingWorktree(ctx); notice != "" {
		emit.notice(notice)
	}
	if a.parentRoot == nil {
		emit.retryUsageLimit = &a.retryUsageLimit
		a.publishAgentTypes(emit)
	}
	for {
		run := a.runPlatformTurn
		switch {
		case runsOnClaudeCode(a.Model()):
			run = a.runClaudeTurn
		case runsOnAntigravity(a.Model()):
			run = a.runAntigravityTurn
		}
		text, err := run(ctx, userPrompt, pastes, emit, images)
		if handoff, ok := errors.AsType[*waitHandoff](err); ok {
			a.reviewOutageMu.Lock()
			handoff.retry.Review = a.reviewOutages.history()
			a.reviewOutageMu.Unlock()
		}
		if !errors.Is(err, errSwitchedRuntime) {
			return text, err
		}
		userPrompt, pastes, images = "", nil, nil
		ctx = withoutResumedLimitWait(context.WithValue(ctx, resumedTurnKey{}, true))
	}
}

func (a *Agent) runPlatformTurn(ctx context.Context, userPrompt string, pastes []pasteRecord, emit turnEmitter, images []modelimage.Attachment) (string, error) {
	ctx, work := a.withTurnWork(ctx)
	defer a.engine.ResetSkillAllowedTools()
	hasPrompt, promptKept := userPrompt != "" || len(images) > 0, false
	defer func() { a.promptDropped = hasPrompt && !promptKept }()
	a.wake() // a resumed hibernated child needs its conversation back first
	if a.parentRoot != nil {
		if note, started := a.connectOwnMCP(ctx); started && note != "" {
			emit.notice(note)
		}
	}
	a.waitMCPReady(ctx) // let fast MCP servers register before the first turn builds its tool list
	if a.parentRoot != nil {
		// A child revived by rehydrateSubagents built its registry before the
		// root's MCP servers connected; refresh so this turn (whether resumed via
		// task_id or prompted from the switcher) sees the root's current tools.
		a.rebuildTools()
	}
	a.namePlanFile(ctx, displayText(userPrompt, pastes))
	a.iterations = work.stepCount()
	a.stopHookActive = false
	a.consecStopBlocks = 0
	a.turnHitLimit = false
	a.reviewDenials.reset()
	a.ensureModelMetadata(ctx)
	// After the metadata, which picks the reviewer's effort and so its key.
	a.prewarmReviewer(ctx)
	a.refreshUnknownContextWindow(ctx)

	// Taken before the held notes are delivered, since their images are this turn's own.
	earlier := a.MessageCount()
	if resumedTurn(ctx) {
		// A handoff kept its prompt unanswered.
		earlier = latestUserTurnStart(a.snapshotMessages())
	}
	// Compaction keeps the newest messages, so the turn's own stay last.
	compact := func() (bool, error) {
		own := a.MessageCount() - earlier
		_, compacted, err := a.compactConversation(ctx, "auto", "")
		if compacted {
			earlier = max(a.MessageCount()-own, 0)
		}
		return compacted, err
	}
	delivered := a.deliverTurnNotices(emit)

	prepared, err := a.prepareTurnPrompt(ctx, userPrompt, pastes, images, emit)
	if err != nil {
		return "", err
	}
	a.nameSession(ctx, prepared.namingRequest())
	continuation := prepared.continuation
	if continuation && delivered == 0 && !resumedTurn(ctx) {
		return "", nil
	}
	userMsgSaved := true
	contextLimitRetried := false
	tooLargeRetries := 0
	// Each request of the turn would otherwise decode and shrink the same images again.
	shrunkImages := map[string]string{}
	compactFailed := false
	userMsg := prepared.message
	activation, isSkillInvocation := prepared.activation, prepared.skill
	userMsgIndex := -1
	a.messagesMu.Lock()
	turnStart := len(a.messages)
	a.messagesMu.Unlock()
	if !continuation && a.depth == 0 {
		a.checkpoints.startTurn(emit, prepared.rewindLabel(), prepared.rewindExpanded(), turnStart, messageId(userMsg), a.skillRuntime.ActiveRecords(), a.retained.nextOrder(), prepared.typedRefs...)
	}
	stageUserMessage := func() {
		if continuation {
			return
		}
		a.messagesMu.Lock()
		userMsgIndex = len(a.messages)
		a.joinReplyLocked(&userMsg)
		a.messages = append(a.messages, userMsg)
		a.holdAnnouncedLocked(true)
		a.messagesMu.Unlock()
		turnStart = userMsgIndex
		userMsgSaved = false
	}
	if !continuation {
		stageUserMessage()
	}
	rollbackUnaccepted := func() {
		if userMsgSaved {
			return
		}
		a.messagesMu.Lock()
		if userMsgIndex >= 0 && userMsgIndex < len(a.messages) &&
			skillActivationMessageMarker(a.messages[userMsgIndex]) == skillActivationMessageMarker(userMsg) {
			a.messages = append(a.messages[:userMsgIndex], a.messages[userMsgIndex+1:]...)
			a.holdAnnouncedLocked(false)
		}
		a.messagesMu.Unlock()
		if isSkillInvocation {
			a.skillRuntime.RollbackActivation(activation.Marker)
		}
		userMsgSaved = true
	}
	read := false
	markRead := func() {
		if !read {
			read = true
			emit.promptRead()
		}
	}
	acceptUserMessage := func() {
		if userMsgSaved {
			return
		}
		feedback := a.acceptTurnPrompt(userMsg)
		userMsgSaved = true
		promptKept = true
		markRead()
		if feedback != "" {
			emit.notice(feedback)
		}
	}
	defer rollbackUnaccepted()
	// The first output shows the model read the prompt, while a skill's invocation waits for
	// acceptance. Notices fall back onto onChunk and aren't output.
	streamEmit := emit
	if !continuation && !isSkillInvocation {
		streamEmit.onNotice = emit.notice
		streamEmit.onChunk = func(chunk string) {
			markRead()
			if emit.onChunk != nil {
				emit.onChunk(chunk)
			}
		}
		streamEmit.onReasoning = func(chunk string) {
			markRead()
			if emit.onReasoning != nil {
				emit.onReasoning(chunk)
			}
		}
	}
	if a.modelToolCallingMode() == "none" && !a.toolsDisabled() {
		return "", fmt.Errorf("model %q does not support tool calling; relaunch with --no-tools to use it in chat-only mode, or use /model to pick a different model", a.Model())
	}

	limitNoticeSent := false
	resumedWait := resumedLimitWait(ctx)
	// Compaction has its own outage budget, independent of the request it retries.
	compactOutages := resumedWait.retry.Compaction.restore()
	// The wait is the turn's own, so a tool call, an approval review or a subagent it starts doesn't wait on it again.
	ctx = withoutResumedLimitWait(ctx)
	resumeFailure := ""
	emptyNudgeSent := false
	// A reply that ends without dispatching its calls cuts what it started.
	var calls *replyCalls
	defer func() {
		calls.abandon()
		a.setInFlight(nil)
	}()
	for {
		calls.abandon()
		calls = nil
		a.setInFlight(nil)
		if reason := a.stopAtTokenBudget(work, emit); reason != "" {
			rollbackUnaccepted()
			return reason, ctx.Err()
		}
		var finalizing bool
		a.iterations, finalizing = work.nextStep()
		if finalizing {
			a.turnHitLimit = true
			if !limitNoticeSent {
				emit.notice(stepLimitNotice(a.maxTurns))
				limitNoticeSent = true
			}
		}

		toolDefs := a.currentTools().Definitions()
		if a.toolsDisabled() || finalizing {
			toolDefs = nil
		}
		requestModel := a.Model()
		// Cloned, not aliased: the TUI goroutine can rewrite element fields
		// mid-stream (SetModel's clearResponsesOutput, rebuildSystemPrompt),
		// and the stream goroutine reads outgoing without the lock.
		outgoing := a.withEarlierImagesAsNotes(a.snapshotMessages(), earlier)
		if finalizing {
			outgoing = withLimitSummaryInstruction(outgoing)
		}
		outgoing = a.withinRequestLimit(outgoing, toolDefs, a.requestByteLimit(requestModel), shrunkImages)
		sentImages := messagesHaveImages(outgoing[min(turnStart, len(outgoing)):])
		visionSupported, visionKnown := a.modelVision()
		if sentImages && visionKnown && !visionSupported {
			emit.notice(imageInputUnsupportedNotice)
			return "", nil
		}
		effort := a.requestEffort()
		recorder := a.usageRecorder(ctx, "conversation")
		outgoingTokens := estimateMessagesTokens(outgoing)
		history := resumedWait.retry
		retryState := streamRetryState{
			retries: history.Retries, limitWaits: history.LimitWaits, outage: history.Outage.restore(),
			rateLimits: history.RateLimits, rateLimitSpan: history.RateLimitSpan,
			limit: a.maxRetries, unattended: unattendedTurn(ctx),
			resumeAt: resumedWait.resumeAt, resumeOutage: resumedWait.outage, resumeFailure: resumeFailure,
			waitingOut: a.waitFlag(true), waitingAtLimit: a.waitFlag(false), handedOff: a.handingOffLimitWait,
			onResult: func(result inference.Result) {
				recorder.record(requestModel, result, outgoing, toolDefs)
			},
			oversized: func() bool {
				return !contextLimitRetried && a.outgrewAcceptedRequests(requestModel, outgoingTokens)
			},
		}
		resumedWait, resumeFailure = waitHandoff{}, ""
		if a.parentRoot == nil {
			retryState.moved = func() bool {
				a.applyHeldAtUsageLimit()
				return a.Model() != requestModel
			}
		}
		replyCtx, cutReply := context.WithCancelCause(ctx)
		var result inference.Result
		var transport inference.Transport
		replyEmit := streamEmit
		if len(toolDefs) > 0 {
			// Its calls run on the turn's context, not the reply's: a cut reply leaves a call that started running.
			calls = a.newReplyCalls(ctx, emit)
			// A started call can't be taken back, so neither can its prompt, which the file then needs before the reply.
			calls.onStart = acceptUserMessage
			replyEmit.calls = calls
			replyEmit.onChunk = func(chunk string) {
				calls.noteText(chunk)
				if streamEmit.onChunk != nil {
					streamEmit.onChunk(chunk)
				}
			}
			a.setInFlight(calls)
		}
		unpark, sentNow := a.parkSendNow(func() { cutReply(errSentNow) })
		if sentNow {
			// No reply ran, so a stop that lands meanwhile ends the turn as interrupted, not as an empty reply.
			result.Err = errSentNow
		} else {
			result = collectStreamWithRetry(replyCtx, func() <-chan inference.Event {
				transport = a.turnTransport(replyCtx)
				return startTurnStream(replyCtx, a.currentClient(), requestModel, outgoing, toolDefs, a.Allocation(), effort, transport)
			}, replyEmit, &retryState)
			result.RequestedEffort = effort
			unpark()
			sentNow = result.Err != nil && errors.Is(context.Cause(replyCtx), errSentNow)
		}
		cutReply(nil)
		// Once a call started, the reply stands as far as it streamed: asking again would run the call twice.
		var keptErr error
		cutBySendNow := false
		keepStartedCalls := func() {
			if calls.startedAny() && result.Err != nil {
				keptErr, cutBySendNow = result.Err, sentNow
				result.ToolCalls, result.ResponsesOutput, result.Err, sentNow = calls.whole(), nil, nil, false
			}
		}
		keepStartedCalls()
		if sentNow && ctx.Err() == nil {
			notes := a.takePendingNotes()
			// Every message was taken back before the model had it, so the reply is asked again as if never cut.
			if len(notes) == 0 {
				emit.retract(result.Content)
				continue
			}
			// Keep the text the user saw, not tool calls that never ran.
			acceptUserMessage()
			if result.Content != "" {
				partial := parallelworks.ChatMessage{Role: "assistant", Content: result.Content}
				setReasoning(&partial, result)
				a.appendMessage(partial)
			}
			a.deliverBetweenRequests(notes, emit)
			continue
		}

		if result.Err == nil {
			a.noteAcceptedRequest(requestModel, outgoingTokens)
		} else {
			if ctx.Err() == nil && shouldRetryStreamError(result.Err) && (result.Content != "" || len(result.ToolCalls) > 0) {
				acceptUserMessage()
				partial := interruptedAssistantContent(result)
				assistantMsg := parallelworks.ChatMessage{Role: "assistant", Content: partial}
				setReasoning(&assistantMsg, result)
				a.appendMessage(assistantMsg)
				emit.notice(fmt.Sprintf("\n*Response interrupted (%v). The partial output was kept and marked incomplete. Send a message to continue once the connection is stable.*\n", result.Err))
				a.compactAndSave(ctx, emit)
				return chatcontent.Text(assistantMsg.Content), fmt.Errorf("stream error after partial output: %w", result.Err)
			}
			namedLimit, tooLarge := requestTooLarge(result.Err)
			if tooLarge && ctx.Err() == nil && !streamResultHasOutput(result) && tooLargeRetries < maxTooLargeRetries && messagesHaveImages(outgoing) {
				tooLargeRetries++
				a.noteRequestTooLarge(requestModel, jsonBytes([]any{outgoing, toolDefs}), namedLimit)
				emit.notice(requestTooLargeNotice)
				a.iterations = work.retryStep()
				continue
			}
			rateWindowOverflow := isRateWindowOverflow(result.Err)
			if ctx.Err() == nil && result.Content == "" && len(result.ToolCalls) == 0 && !contextLimitRetried && (rateWindowOverflow || isContextLengthError(result.Err)) {
				// Compact only the accepted history. The rejected prompt and its
				// pending skill authority are staged again for the retry so a
				// failed retry cannot leave either one persisted or active.
				rollbackUnaccepted()
				// A rejection of the request's bytes says nothing of the model's token window.
				if !tooLarge {
					a.noteContextOverflow(requestModel, outgoingTokens)
				}
				compacted, compactErr := compact()
				if compactErr == nil && compacted {
					contextLimitRetried = true
					if isSkillInvocation {
						var readmitErr error
						if activation, readmitErr = a.skillRuntime.readmitPending(activation); readmitErr != nil {
							return "", readmitErr
						}
					}
					stageUserMessage()
					a.iterations = work.retryStep()
					if rateWindowOverflow {
						emit.notice(a.rateWindowOverflowNotice(outgoingTokens))
					}
					emit.notice(autoCompactNotice)
					continue
				}
				// An outage passes, so the turn waits it out and sends the request again: it overflows again, and
				// compacts then. A caller that caps its retries, and an unattended turn, end here instead.
				resumeAt, waits := time.Time{}, false
				if compactErr != nil && ctx.Err() == nil && outageFailure(compactErr) && a.maxRetries == 0 && !unattendedTurn(ctx) {
					resumeAt, waits = compactOutages.next()
				}
				if waits {
					if isSkillInvocation {
						var readmitErr error
						if activation, readmitErr = a.skillRuntime.readmitPending(activation); readmitErr != nil {
							return "", readmitErr
						}
					}
					stageUserMessage()
					// After compaction the loop starts a fresh request, even across a handoff.
					pause := streamRetryState{moved: retryState.moved, handedOff: retryState.handedOff, waitingOut: retryState.waitingOut}
					waitErr := waitOutStreamOutage(ctx, emit, overflowCompactionFailure(compactErr), resumeAt, &pause)
					if waitErr == nil {
						a.iterations = work.retryStep()
						continue
					}
					// A move or a handoff ends the turn's request as a wait cut short does, below.
					result.Err = waitErr
				} else if rateWindowOverflow && ctx.Err() == nil {
					emit.notice(rateWindowOverflowUncompactedNotice(outgoingTokens, compactErr))
				}
			}
			// A model that got images and rejected the request almost always
			// can't take images (a clean 400, an upstream 400 forwarded as a
			// mid-stream SSE error string, or a message that names the modality).
			// Only this turn's images count; images already accepted into history
			// would blame every later rejection on image support.
			// A bare 400 on a turn that also carried an effort is ambiguous,
			// though: let the downgrade retries drop the effort first and only
			// call it an image rejection once those fail too.
			// Preserve a real context overflow or too-large request instead of misreporting an image capability error.
			manualRejected := manualModelRejected(result.Err)
			imageRejected := ctx.Err() == nil && sentImages && (!visionKnown || !visionSupported) && !isContextLengthError(result.Err) && !tooLarge && !manualRejected && imageTurnRejected(result.Err)
			// A provider or proxy may reject a request as too large with a 400, and dropping tools would only send more images.
			if ctx.Err() == nil && isBadRequestError(result.Err) && !tooLarge && !manualRejected && (!imageRejected || effort != "") {
				result = a.retryDowngrades(ctx, result, outgoing, toolDefs, replyEmit, &retryState)
				// The retry's calls start as it streams too, so one that broke after they did is kept as the first attempt is.
				keepStartedCalls()
			}
			if handoff, ok := errors.AsType[*waitHandoff](result.Err); ok {
				handoff.retry.Compaction = compactOutages.history()
				// Kept, so the turn the session's next daemon resumes answers it.
				acceptUserMessage()
				return "", handoff
			}
			if errors.Is(result.Err, errMovedDuringWait) {
				a.iterations = work.retryStep()
				if runsExternally(a.Model()) {
					acceptUserMessage()
					a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(switchedModelReminder)})
					return "", errSwitchedRuntime
				}
				a.ensureModelMetadata(ctx)
				continue
			}
			if result.Err != nil && imageRejected && ctx.Err() == nil {
				emit.notice(imageInputUnsupportedNotice)
				return "", nil
			}
			if result.Err != nil {
				if ctx.Err() == nil {
					// Kept, so the next turn answers it on whichever model it runs: a read prompt, which clients no
					// longer give back, and one refused at a usage limit.
					if a.maxRetries == 0 && (read || refusedAtUsageLimit(result.Err)) {
						acceptUserMessage()
					}
					a.fireStopFailure(result.Err)
				} else {
					// A read prompt stays, with the reply so far, unless the window that stopped the turn
					// had shown no sign of the read and hands the prompt back.
					if read && !errors.Is(context.Cause(ctx), errPromptRetracted) {
						acceptUserMessage()
					}
					if userMsgSaved && result.Content != "" {
						partial := parallelworks.ChatMessage{Role: "assistant", Content: result.Content}
						setReasoning(&partial, result)
						a.appendMessage(partial)
					}
				}
				// The gateway reports an emulation failure only after its corrective
				// retry also failed, so warn about the model instead of erroring.
				if ctx.Err() == nil && isToolEmulationFailure(result.Err) {
					const guidance = "couldn't produce a valid tool call. Try again, give a more detailed prompt, or switch to a more capable model with `/model`"
					// A caller with no warning channel is piped output or a subagent
					// report, where an empty successful turn reads as an empty answer.
					if emit.onWarning == nil {
						return "", errors.New("this model " + guidance)
					}
					emit.warning("\nThis model " + guidance + ".\n")
					return "", nil
				}
				// 401 means expired/invalid credentials; the SDK won't retry, so nudge /auth.
				if ctx.Err() == nil && isUnauthorizedError(result.Err) {
					if inference.IsModel(requestModel) {
						name, _, _ := inference.ParseModel(requestModel)
						message := fmt.Sprintf("Inference server %s rejected its credential. Update its locally saved configuration on the session host with `pw piko inference-servers auth %s`, or update its configured environment variable or token file.", name, name)
						emit.notice("\n" + message + "\n")
						return "", errors.New(message)
					}
					if host.Current().PinnedBy() == "PW_API_KEY" && !a.HoldsOwnCredential() {
						message := fmt.Sprintf("The PW_API_KEY in piko's environment was refused by %s: it is expired or invalid. Restart %s with a valid PW_API_KEY, or without it to use your saved sign-in. If you attached to this session from another machine, `/auth` there reauthenticates just this session.", a.currentClient().PlatformHost(), host.Current().PikoCommand())
						emit.notice("\n⚠️ " + message + "\n")
						return "", fmt.Errorf("%s: %w", message, result.Err)
					}
					emit.notice("\n⚠️ Authentication failed: your sign-in, token or API key is expired or invalid.\nRun `/auth` to sign in again without leaving this session.\n")
					return "", fmt.Errorf("authentication expired or invalid (run /auth to sign in again): %w", result.Err)
				}
				if notSignedIn, ok := errors.AsType[*inference.NotSignedInError](result.Err); ok {
					return "", notSignedIn
				}
				if msg := ApiErrorMessage(result.Err); msg != "" {
					// The connection, not the request, is broken; /model is the way out.
					// A name refused by the provider already says how to fix it, which isn't the connection.
					if ctx.Err() == nil && isConnectionProblem(result.Err) && !manualModelRejected(result.Err) {
						return "", &providerMessageError{msg: msg + ". Fix the connection, or pick another model with `/model`", err: result.Err}
					}
					return "", &providerMessageError{msg: msg, err: result.Err}
				}
				if cause := host.Current().SignInFailure(result.Err); cause != nil {
					return "", cause
				}
				return "", fmt.Errorf("stream error: %w", result.Err)
			}
		}

		a.recordAppliedEffort(result.AppliedEffort)
		if emit.onInferenceResult != nil {
			kind := "chat_completions"
			if transport.Responses {
				kind = "responses"
			}
			emit.onInferenceResult(inferenceResultMetadata{
				model: requestModel, transport: kind, requestedEffort: result.RequestedEffort, appliedEffort: result.AppliedEffort,
				requestID: result.RequestID, finishReason: result.FinishReason, thinking: result.Thinking,
				textBytes: len(result.Content),
			})
		}

		acceptUserMessage()

		cutOff := result.FinishReason == "length" && !finalizing
		cutOffCalls := false
		if cutOff && len(result.ToolCalls) > 0 {
			// Drop only a call cut mid-arguments; a whole one may already have run.
			result.ToolCalls, cutOffCalls = calls.wholeOf(result.ToolCalls)
			if cutOffCalls {
				result.ResponsesOutput = nil
			}
		}
		result.ToolCalls = calls.reconcile(result.ToolCalls)

		assistantMsg := parallelworks.ChatMessage{
			Role:    "assistant",
			Content: result.Content,
		}
		setReasoning(&assistantMsg, result)
		if len(result.ToolCalls) > 0 && !finalizing {
			assistantMsg.ToolCalls = result.ToolCalls
		}
		if len(result.ResponsesOutput) > 0 && !finalizing {
			assistantMsg.ResponsesOutput = result.ResponsesOutput
		}
		if finalizing && strings.TrimSpace(result.Content) == "" {
			assistantMsg.Content = stepLimitFallback(a.maxTurns)
		}
		a.appendReply(assistantMsg, calls)
		a.messageDisplayed(result.Content)
		if keptErr != nil && ctx.Err() == nil && !cutBySendNow {
			// After the reply, where a reload files it too.
			emit.notice(fmt.Sprintf("\n*Response interrupted (%v). The calls that had started are kept with their results.*\n", keptErr))
		}

		if cutOffCalls {
			emit.warning(cutOffToolCallNotice)
			if len(result.ToolCalls) == 0 {
				a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(cutOffToolCallReminder)})
				continue
			}
		} else if cutOff {
			emit.warning(cutOffReplyNotice)
		}

		if len(result.ToolCalls) == 0 || finalizing {
			if a.stopAtTokenBudget(work, emit) != "" {
				return chatcontent.Text(assistantMsg.Content), ctx.Err()
			}
			if !finalizing && !emptyNudgeSent && a.iterations > 1 && len(toolDefs) > 0 &&
				len(assistantMsg.ResponsesOutput) == 0 && strings.TrimSpace(chatcontent.Text(assistantMsg.Content)) == "" {
				emptyNudgeSent = true
				a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: emptyTurnNudge})
				continue
			}
			// A Stop hook at the natural end of a turn may ask to keep working;
			// a finalizing turn skips it since the limit already forced the end.
			if len(result.ToolCalls) == 0 && !finalizing {
				if a.continueAfterStopHook(ctx, emit, result.Content) {
					continue
				}
				if a.nudgeOpenTodos() {
					// The model may settle its list and end silently; that is not an empty turn.
					emptyNudgeSent = true
					continue
				}
			}
			a.compactAndSave(ctx, emit)
			return chatcontent.Text(assistantMsg.Content), nil
		}

		endReason, end, pendingTokens := a.dispatchBatch(ctx, result.ToolCalls, emit, calls)
		if cutOffCalls {
			a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(cutOffToolCallReminder)})
		}
		if keptErr != nil && !cutBySendNow {
			// What ran is recorded first; a broken stream then goes on from it unless the error can't be retried.
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if !shouldRetryStreamError(keptErr) {
				a.compactAndSave(ctx, emit)
				return "", fmt.Errorf("stream error after tool calls started: %w", keptErr)
			}
		}
		if reason := a.stopAtTokenBudget(work, emit); reason != "" {
			return reason, ctx.Err()
		}
		if end {
			a.compactAndSave(ctx, emit)
			return endReason, nil
		}
		if !compactFailed && a.needsCompaction(pendingTokens) {
			compacted, compactErr := compact()
			switch {
			case compactErr == nil && compacted:
				userMsgSaved = true
				emit.notice(autoCompactNotice)
			case compactErr != nil:
				// One attempt per turn: the condition re-fires every iteration
				// while the history stays oversized, and each retry pays a
				// failed summarization request. An outage passes, so it alone is tried again.
				compactFailed = !outageFailure(compactErr)
				next := "."
				if !compactFailed {
					next = ", and trying again after the next response."
				}
				emit.notice(fmt.Sprintf("\n⚠️ Auto-compaction failed: %v. Continuing with the full history%s\n", compactErr, next))
			}
		}
		if reminder := a.todoReminder(); reminder != "" {
			a.appendMessage(todoReminderMessage(reminder))
		}
		// A review the model's outage failed waits it out before the next request, where the model asks for the call
		// again: between requests, so a model picked meanwhile takes over and a pw update moves the wait.
		if pending := a.takeReviewOutage(); pending != nil {
			resumedWait, resumeFailure = waitHandoff{resumeAt: pending.resumeAt, outage: true}, reviewOutageFailure(pending.err)
		}
	}
}

// toolCallOutcome is one tool call's result held for in-order appending after a
// parallel batch joins.
type toolCallOutcome struct {
	text            string
	images          []modelimage.Attachment
	skillActivation *skilldef.Activation
	isError         bool
	endTurn         bool
	endReason       string
	hookNotices     []string
	warnings        []string
	stopsTurn       bool
	notRun          bool
}

// executeToolCall runs one tool call and normalizes its outcome, mirroring the
// error-to-text handling the tool loop has always used.
func (a *Agent) executeToolCall(ctx context.Context, tc parallelworks.ToolCall) toolCallOutcome {
	if a.ToolsEffectivelyDisabled() {
		return toolCallOutcome{text: "Error: tools are disabled in this session", isError: true}
	}
	call, end := a.workClock().beginCall(a.taskId, tc.Function.Name)
	defer end()
	toolResult, err := a.currentTools().Execute(withWorkCall(ctx, call), tc)
	if err != nil {
		return toolCallOutcome{text: fmt.Sprintf("Error: %s", err.Error()), isError: true}
	}
	a.recordPullRequest(toolResult.pullRequests...)
	return toolCallOutcome{
		text:            toolResult.Text,
		images:          toolResult.Images,
		isError:         toolResult.IsError,
		skillActivation: toolResult.skillActivation,
		endTurn:         toolResult.EndTurn,
		endReason:       toolResult.EndReason,
		hookNotices:     toolResult.HookNotices,
		warnings:        toolResult.warnings,
		stopsTurn:       toolResult.stopsTurn,
		notRun:          toolResult.notRun,
	}
}

// dispatchToolCalls runs a batch's calls and records their results in call order; it reports why the turn ends, if it does.
func (a *Agent) dispatchToolCalls(ctx context.Context, calls []parallelworks.ToolCall, emit turnEmitter) (string, bool, int64) {
	return a.dispatchBatch(ctx, calls, emit, nil)
}

// dispatchBatch is dispatchToolCalls taking over the calls the reply already started.
func (a *Agent) dispatchBatch(ctx context.Context, calls []parallelworks.ToolCall, emit turnEmitter, reply *replyCalls) (string, bool, int64) {
	if reply == nil {
		reply = a.newReplyCalls(ctx, emit)
	}
	reply.join()
	queued := make([]*replyCall, len(calls))
	for i, tc := range calls {
		queued[i] = reply.add(tc)
	}
	for _, c := range queued {
		reply.await(c)
	}
	outcomes := make([]toolCallOutcome, len(calls))
	for i, c := range queued {
		outcomes[i] = c.outcome
		for _, n := range c.outcome.hookNotices {
			emit.notice("\n*" + n + "*\n")
		}
		for _, w := range c.outcome.warnings {
			emit.warning(w)
		}
		if c.written {
			a.rememberMessage(c.message)
		} else {
			a.appendMessage(c.message)
		}
	}
	a.dropSettledCalls()
	return a.finishToolBatch(ctx, calls, outcomes, emit)
}

// showsTaskCalls reports whether Task calls render as tool calls rather than through subagent events.
func (a *Agent) showsTaskCalls() bool {
	return a.parentRoot != nil || !a.hasSubagentEventSurface()
}

func toolResultMessage(tc parallelworks.ToolCall, outcome toolCallOutcome) parallelworks.ChatMessage {
	message := parallelworks.ChatMessage{
		Role:       "tool",
		Content:    multimodalContent(outcome.text, outcome.images),
		ToolCallID: tc.ID,
	}
	if outcome.isError {
		setMessageProperty(&message, "claude_tool_error", true)
	}
	if rec := outcome.skillActivation; rec != nil {
		markSkillActivationMessage(&message, rec.Marker)
		markSkillActivationName(&message, rec.Name)
	}
	return message
}

// settleCall returns a finished call's result and keeps it until its batch joins the conversation, so a history read
// meanwhile shows it; a call with no id couldn't be told from another one, so it waits for the batch.
func (a *Agent) settleCall(tc parallelworks.ToolCall, outcome toolCallOutcome) parallelworks.ChatMessage {
	message := toolResultMessage(tc, outcome)
	a.holdSettled(toolUseID(tc), message)
	return message
}

// holdSettled keeps a result that showed before the conversation records it, which a history read meanwhile shows.
func (a *Agent) holdSettled(id string, message parallelworks.ChatMessage) {
	if id == "" {
		return
	}
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	if a.settledCalls == nil {
		a.settledCalls = map[string]parallelworks.ChatMessage{}
	}
	a.settledCalls[id] = message
}

func (a *Agent) dropSettledCalls() {
	a.messagesMu.Lock()
	a.settledCalls = nil
	a.messagesMu.Unlock()
}

// withSettledCalls adds the finished results the conversation doesn't hold yet; each names its call.
func withSettledCalls(msgs []parallelworks.ChatMessage, settled map[string]parallelworks.ChatMessage) []parallelworks.ChatMessage {
	if len(settled) == 0 {
		return msgs
	}
	// The exchange is the assistant and tool messages since the last other one: a reply can come in several messages.
	start := len(msgs)
	for start > 0 && (msgs[start-1].Role == "assistant" || msgs[start-1].Role == "tool") {
		start--
	}
	answered := map[string]bool{}
	for _, msg := range msgs[start:] {
		if msg.Role == "tool" && msg.ToolCallID != nil {
			answered[*msg.ToolCallID] = true
		}
	}
	out := slices.Clip(msgs)
	for _, msg := range msgs[start:] {
		for _, tc := range msg.ToolCalls {
			id := toolUseID(tc)
			if result, ok := settled[id]; ok && !answered[id] {
				answered[id] = true
				out = append(out, result)
			}
		}
	}
	return out
}

func (a *Agent) executeTaskCall(ctx context.Context, call parallelworks.ToolCall) (outcome toolCallOutcome) {
	defer func() {
		if recovered := recover(); recovered != nil {
			outcome = toolCallOutcome{text: fmt.Sprintf("Error: subagent panicked: %v", recovered), isError: true}
		}
	}()
	return a.executeToolCall(ctx, call)
}

// executeRecovered runs a call off the turn's goroutine, where the turn's recover can't keep its panic from ending the daemon.
func (a *Agent) executeRecovered(ctx context.Context, call parallelworks.ToolCall) (outcome toolCallOutcome) {
	defer func() {
		if recovered := recover(); recovered != nil {
			outcome = toolCallOutcome{text: fmt.Sprintf("Error: %s panicked: %v", call.Function.Name, recovered), isError: true}
		}
	}()
	return a.executeToolCall(ctx, call)
}

func (a *Agent) finishToolBatch(ctx context.Context, calls []parallelworks.ToolCall, outcomes []toolCallOutcome, emit turnEmitter) (string, bool, int64) {
	var stop, endTurn bool
	var endReason string
	var pendingTokens int64
	batch := make([]hooks.BatchToolCall, 0, len(calls))
	for i, call := range calls {
		outcome := outcomes[i]
		pendingTokens += estimateTextTokens(outcome.text)
		if call.Function.Name != "Task" && outcome.stopsTurn {
			stop = true
		}
		if outcome.endTurn && !endTurn {
			endTurn, endReason = true, outcome.endReason
		}
		batch = append(batch, hooks.BatchToolCall{ToolName: call.Function.Name, ToolUseID: toolUseID(call), IsError: outcome.isError})
	}
	// Notices queued mid-batch (PermissionRequest dispatches inside Bash or the
	// file tools) surface right after the batch instead of a turn later.
	for _, n := range a.drainHookNotices() {
		emit.notice("\n*" + n + "*\n")
	}

	notes := a.takePendingNotes()
	a.deliverBetweenRequests(notes, emit)
	// A note the user sent mid-turn still needs its answer, and an interrupt's bare
	// denial of its pending prompt ends the turn as an interrupt.
	if stop && len(notes) == 0 && ctx.Err() == nil {
		return "", true, pendingTokens
	}
	if endTurn {
		if endReason == "" {
			endReason = "Turn ended by hook."
		}
		return endReason, true, pendingTokens
	}

	if a.hooks.HasHooks(hooks.PostToolBatch) {
		out := a.dispatchHook(ctx, hooks.PostToolBatch, hooks.PostToolBatchInput(batch))
		emitHookNotices(out, emit.notice)
		for _, c := range out.AdditionalContext {
			a.appendMessage(parallelworks.ChatMessage{
				Role:    "user",
				Content: systemReminder(c),
			})
		}
		if !out.Continue || out.Block {
			return hooks.Reason(out, "Turn ended by PostToolBatch hook."), true, pendingTokens
		}
	}
	return "", false, pendingTokens
}

// maxConsecutiveStopBlocks caps Stop-hook continuation loops.
const maxConsecutiveStopBlocks = 8

// toolUseID is the provider's id for one tool call, used as hooks' tool_use_id.
func toolUseID(tc parallelworks.ToolCall) string {
	if tc.ID == nil {
		return ""
	}
	return *tc.ID
}

// fireStopHook runs Stop hooks at the natural end of a turn, SubagentStop on a
// child. A blocking outcome means "keep working"; the reason is the next
// instruction.
func (a *Agent) fireStopHook(ctx context.Context, emit turnEmitter, lastMessage string) (string, bool) {
	ev, in := hooks.Stop, hooks.StopInput(a.stopHookActive, lastMessage)
	if a.parentRoot != nil {
		// transcript_path is the parent session's; this is the child's own.
		var childTranscript string
		if a.sessionId != "" {
			childTranscript, _ = sessionFilePath(a.sessionId)
		}
		ev, in = hooks.SubagentStop, hooks.SubagentStopInput(a.taskId, a.agentType, childTranscript, lastMessage, a.stopHookActive)
	}
	if !a.hooks.HasHooks(ev) {
		return "", false
	}
	if a.consecStopBlocks >= maxConsecutiveStopBlocks {
		emit.notice("\n*" + string(ev) + " hook blocked " + strconv.Itoa(maxConsecutiveStopBlocks) + " times in a row. Ignoring it and ending the turn.*\n")
		return "", false
	}
	out := a.dispatchHook(ctx, ev, in)
	emitHookNotices(out, emit.notice)
	a.queueHookContext(out.AdditionalContext...)
	// additionalContext alone also continues, under the same loop protections as
	// decision:"block", but presented as feedback rather than a hook error.
	contextOnly := !out.Block && len(out.AdditionalContext) > 0
	if (!out.Block && !contextOnly) || !out.Continue {
		if !out.Continue && strings.TrimSpace(out.StopReason) != "" {
			emit.notice("\n*" + string(ev) + " hook stopped the turn: " + out.StopReason + "*\n")
		}
		a.stopHookActive = false
		a.consecStopBlocks = 0
		return "", false
	}
	a.stopHookActive = true
	a.consecStopBlocks++
	if contextOnly {
		if emit.onChunk != nil {
			emit.onChunk("\n*" + string(ev) + " hook feedback: continuing.*\n")
		}
		return "", true
	}
	reason := hooks.Reason(out, "continue working")
	if emit.onChunk != nil {
		emit.onChunk("\n*" + string(ev) + " hook: continuing — " + reason + "*\n")
	}
	return reason, true
}

// fireStopFailure reports a turn that ended in an API error; outcomes are
// informational only. Root only: a child's failure reaches the delegator as a
// tool error, not a session stop failure.
func (a *Agent) fireStopFailure(err error) {
	if a.parentRoot != nil || !a.hooks.HasHooks(hooks.StopFailure) {
		return
	}
	a.hooks.DispatchAsync(hooks.StopFailure, hooks.StopFailureInput(stopFailureType(err), err.Error()))
}

// stopFailureType maps turn errors onto the error matcher values, best-effort.
func stopFailureType(err error) string {
	if backend.IsUsageLimit(err) {
		return "rate_limit"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "429") || strings.Contains(strings.ToLower(msg), "rate limit"):
		return "rate_limit"
	case strings.Contains(msg, "401") || strings.Contains(msg, "403"):
		return "auth_error"
	case strings.Contains(msg, "400"):
		return "bad_request"
	case strings.Contains(msg, "500") || strings.Contains(msg, "502") || strings.Contains(msg, "503"):
		return "server_error"
	default:
		return "unknown"
	}
}

// pruneToolOutput drops stale tool output from the live history so a full
// compaction can be skipped. The saving is measured with the local estimator,
// which undercounts against the provider's tokenizer, so subtracting it from the
// provider-reported size can only overstate what remains — never enough to
// suppress a compaction that is genuinely needed.
func (a *Agent) pruneToolOutput(minProtect int64) int64 {
	window := a.compactionWindow()
	a.messagesMu.Lock()
	freed := pruneLiveToolOutput(a.messages, window, minProtect)
	a.messagesMu.Unlock()
	if freed > 0 {
		a.usage.ReduceLiveContext(freed)
	}
	return freed
}

// needsCompaction reports whether the context is still over the threshold once
// stale tool output has been dropped. Pruning is free where a summarization
// round trip is not, so it always gets the first attempt.
func (a *Agent) needsCompaction(pendingTokens int64) bool {
	threshold := a.compactThreshold()
	if !shouldCompactWithPending(a.usage, threshold, pendingTokens) {
		return false
	}
	a.pruneToolOutput(pendingTokens)
	return shouldCompactWithPending(a.usage, threshold, pendingTokens)
}

func (a *Agent) compactAndSave(ctx context.Context, emit turnEmitter) {
	if a.needsCompaction(0) {
		_, compacted, err := a.compactConversation(ctx, "auto", "")
		switch {
		case err != nil:
			// Otherwise the oversized history is silently kept and re-sent every turn.
			emit.notice(fmt.Sprintf("\n*Auto-compaction failed: %v. Context was not reduced; use /clear if errors persist.*\n", err))
		case compacted:
			emit.notice(autoCompactNotice)
		}
	}
	if a.sessionId != "" {
		_ = a.saveHeader()
	}
}

// CompactConversation compacts the history and reports whether it actually did:
// a refusal ("nothing to compact", "still working") is a normal result with no
// error, and a caller showing progress must not present it as a compaction. Its
// text is the summary, or why nothing was compacted.
func (a *Agent) CompactConversation(ctx context.Context, args string) (string, bool, error) {
	// Claim the turn slot instead of sampling turnActive(): a delegated turn can run on a
	// detached goroutine, so a bare check is TOCTOU and a follow-up's appends would be lost.
	release, ok := a.tryBeginTurn()
	if !ok {
		return "This agent is still working; wait for its turn to finish before compacting.", false, nil
	}
	defer release()
	defer a.workClock().beginTurn(a.taskId)(ctx)

	summary, compacted, err := a.compactConversation(ctx, "manual", strings.TrimSpace(args))
	if err != nil {
		return "", false, fmt.Errorf("compaction failed: %w", err)
	}
	if !compacted {
		// A non-empty summary here is a PreCompact hook's skip reason.
		if summary != "" {
			return "Compaction skipped: " + summary, false, nil
		}
		return "Not enough messages to compact.", false, nil
	}
	return summary, true, nil
}

// compactConversation runs one compaction pass. trigger ("auto"/"manual")
// labels the PreCompact/PostCompact hooks; a PreCompact block returns its reason
// with compacted=false and a nil error. An optional focus steers the summary.
func (a *Agent) compactConversation(ctx context.Context, trigger, focus string) (string, bool, error) {
	snapshot := a.snapshotMessages()
	if tooShortToCompact(snapshot) {
		return "", false, nil
	}
	// Taken before a PreCompact hook adds its context to the focus.
	var command string
	if trigger == "manual" {
		command = slashInvocationText("compact", focus)
	}
	if a.hooks.HasHooks(hooks.PreCompact) {
		out := a.dispatchHook(ctx, hooks.PreCompact, hooks.PreCompactInput(trigger, ""))
		if out.Block || !out.Continue {
			return hooks.Reason(out, "compaction blocked by PreCompact hook"), false, nil
		}
		if extra := strings.Join(out.AdditionalContext, "\n"); extra != "" {
			if focus == "" {
				focus = extra
			} else {
				focus += "\n" + extra
			}
		}
	}
	originalCount := len(snapshot)
	settings := a.completionSettings("")
	model := settings.model
	recorder := a.usageRecorder(ctx, "compaction")
	complete := helperBackendFor(model).compactionCompleter(a, helperRequest{settings: settings, retryConnection: true})
	compacted, summary, omittedSkills, _, err := CompactMessages(
		ctx,
		settings.client,
		model,
		snapshot,
		CompactOptions{
			Complete:      complete,
			Allocation:    settings.allocation,
			UseResponses:  a.modelUsesResponses(ctx),
			ActiveSkills:  a.skillRuntime.ActiveRecords(),
			Focus:         focus,
			ContextWindow: a.compactionWindow(),
			ImageNote:     a.imageNote,
			OnResult: func(result inference.Result, messages []parallelworks.ChatMessage) {
				recorder.record(model, result, messages, nil)
			},
		},
	)
	if err != nil {
		return "", false, err
	}
	cut := a.endReply()
	keepReply(compacted, cut, command != "")
	a.messagesMu.Lock()
	a.replaceMessagesLocked(compacted)
	if command == "" {
		a.compactedReply = cut
	}
	a.messagesMu.Unlock()
	a.historyReplaced()
	a.refreshLiveContextEstimate()
	a.skillRuntime.Deactivate(omittedSkills...)
	PersistCompaction(a.sessionId, compacted, SessionCompaction{Summary: summary, OriginalCount: originalCount, Command: command}, a.skillRuntime.ActiveRecords())
	if a.hooks.HasHooks(hooks.PostCompact) {
		a.hooks.DispatchAsync(hooks.PostCompact, hooks.PostCompactInput(trigger, summary, originalCount, len(compacted)))
	}
	// Compaction re-fires SessionStart(source:"compact") so re-inject-context
	// hooks can restore what the summary dropped.
	a.fireSessionStartAsync("compact")
	return summary, true, nil
}

func (a *Agent) RunTurn(ctx context.Context, userPrompt string, images ...modelimage.Attachment) (string, error) {
	return a.runTurn(ctx, userPrompt, nil, turnEmitter{
		onChunk:     a.onContent,
		onReasoning: a.onReasoning,
		onNotice:    a.onNotice,
		onRetract:   a.onRetract,
		onToolStart: a.onToolStart,
		onToolEnd:   a.onToolEnd,
		onProgress:  a.onStreamProgress,
	}, images)
}

// Iterations returns how many streaming iterations the last turn took.
func (a *Agent) Iterations() int {
	return a.iterations
}

// SessionId returns the current local session ID, which changes when a different
// session is resumed mid-run.
func (a *Agent) SessionId() string {
	a.labelMu.Lock()
	defer a.labelMu.Unlock()
	return a.sessionId
}

// SaveImageAttachment writes a pasted image into the session's cache folder so
// the transcript placeholder can link to it.
func (a *Agent) SaveImageAttachment(seq int, data []byte, mime string) (string, error) {
	return saveImageIn(a.pasteSession(), seq, data, mime)
}

// saveImageIn is SaveImageAttachment for an upload to session, which /clear can have left since.
func saveImageIn(session string, seq int, data []byte, mime string) (string, error) {
	path, err := appdirs.CacheFile("code-images", session, fmt.Sprintf("image-%d.%s", seq, imageExt(mime)))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// Model returns the current model.
func (a *Agent) Model() string {
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	return a.model
}

// SetModel updates the model for subsequent turns, dropping per-model state so ensureModelMetadata re-resolves it.
func (a *Agent) SetModel(model string) {
	a.modelMu.Lock()
	old := a.model
	changed := model != old
	a.model = model
	// A different model may accept the tools or effort the previous one rejected.
	a.disableTools = a.disableToolsCfg
	a.effortDropped = false
	a.summaryDenied = false
	a.appliedEffort = ""
	a.modelMu.Unlock()
	if changed {
		if backends.ForModel(old).Name() != backends.ForModel(model).Name() {
			a.messagesMu.Lock()
			a.messages = repairToolCallPairing(a.messages)
			a.messagesMu.Unlock()
			// Platform turns advance PW's history independently of Claude's transcript.
			a.headerMu.Lock()
			if a.session != nil {
				a.session.clearClaudeRuntime()
			}
			a.headerMu.Unlock()
		}
		// Encrypted reasoning items are scoped to the provider/model that
		// produced them; a different model must get plain chat-shaped history.
		a.clearResponsesOutput()
		a.modelMetadataMu.Lock()
		a.modelMetadataLoaded = false
		// Seed from the last catalog fetch so the status line isn't stale until the next turn re-resolves; 0 (unknown) falls back to the default.
		seeded := a.contextWindows[model]
		a.apiContextWindow = seeded
		a.usage.SetContextLimit(ContextWindowFor(seeded), seeded == 0)
		a.modelMetadataMu.Unlock()
		a.seedClaudeContextWindow()
		a.seedAntigravityContextWindow()
		a.refreshLiveContextEstimate()
	}
	a.notifyConfigChange("model", "model", old, model)
}

// noteContextOverflow bounds a model's window below the size of a request the
// provider rejected for exceeding it. The bound outlives a catalog refresh, or a
// too-large platform figure would be restored and overflow again next turn.
func (a *Agent) noteContextOverflow(model string, rejectedTokens int64) {
	bound := rejectedTokens - rejectedTokens/10
	if model == "" || bound < minLearnableWindow {
		return
	}
	a.modelMetadataMu.Lock()
	if prev, ok := a.learnedWindows[model]; ok && prev <= bound {
		a.modelMetadataMu.Unlock()
		return
	}
	if a.learnedWindows == nil {
		a.learnedWindows = map[string]int64{}
	}
	a.learnedWindows[model] = bound
	active := model == a.Model()
	if active && (a.apiContextWindow == 0 || bound < a.apiContextWindow) {
		a.apiContextWindow = bound
	}
	window := a.apiContextWindow
	a.modelMetadataMu.Unlock()
	if active {
		a.usage.SetContextLimit(ContextWindowFor(window), window == 0)
	}
}

// maxTooLargeRetries bounds a turn's resends of requests the provider rejected as too large; after the first, every request fits the learned limit.
const maxTooLargeRetries = 2

const requestTooLargeNotice = "*The request is larger than the provider accepts. Retrying with its images smaller or sent as file paths...*\n\n"

// noteRequestTooLarge bounds every agent's requests to model below the limit its provider named, or a quarter below the size it rejected.
func (a *Agent) noteRequestTooLarge(model string, rejected, named int64) {
	bound := rejected - rejected/4
	// A number at or above the rejected size is the request's own size, not a limit.
	if named > 0 && named < rejected {
		bound = named
	}
	// The gateway adds to what piko sends, such as folded history or an emulated tool protocol.
	bound -= bound / 10
	root := a.subagentRoot()
	root.modelMetadataMu.Lock()
	defer root.modelMetadataMu.Unlock()
	if prev, ok := root.requestByteLimits[model]; ok && prev <= bound {
		return
	}
	if root.requestByteLimits == nil {
		root.requestByteLimits = map[string]int64{}
	}
	root.requestByteLimits[model] = bound
}

func (a *Agent) requestByteLimit(model string) int64 {
	root := a.subagentRoot()
	root.modelMetadataMu.RLock()
	defer root.modelMetadataMu.RUnlock()
	return root.requestByteLimits[model]
}

func rateWindowOverflowCause(rejectedTokens int64) string {
	return fmt.Sprintf("The provider kept rate limiting a request of about %s tokens, bigger than any it accepted in this session, so it is likely over the provider's per-minute token limit.", formatTokens(rejectedTokens))
}

// rateWindowOverflowNotice gives the /autocompact value that keeps a rate-window compaction in later sessions.
func (a *Agent) rateWindowOverflowNotice(rejectedTokens int64) string {
	window := a.compactionWindow()
	return fmt.Sprintf("\n%s This session now compacts at about %s tokens; to do the same in later sessions, run /autocompact %dk (it applies to every model).\n",
		rateWindowOverflowCause(rejectedTokens), formatTokens(CompactThreshold(a.compactAt, window)), window/10_000*10)
}

func rateWindowOverflowUncompactedNotice(rejectedTokens int64, compactErr error) string {
	reason := "the conversation could not be compacted"
	if compactErr != nil {
		reason = fmt.Sprintf("compacting the conversation failed (%v)", compactErr)
	}
	return fmt.Sprintf("\n%s It was not retried because %s. Run /compact, then try again.\n", rateWindowOverflowCause(rejectedTokens), reason)
}

func (a *Agent) noteAcceptedRequest(model string, tokens int64) {
	a.modelMetadataMu.Lock()
	defer a.modelMetadataMu.Unlock()
	if tokens <= a.acceptedTokens[model] {
		return
	}
	if a.acceptedTokens == nil {
		a.acceptedTokens = map[string]int64{}
	}
	a.acceptedTokens[model] = tokens
}

func (a *Agent) outgrewAcceptedRequests(model string, tokens int64) bool {
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	return tokens >= rateWindowOverflowMinTokens && tokens > a.acceptedTokens[model]
}

// platformContextWindow returns the active model's platform-reported context window (0 = unknown).
func (a *Agent) platformContextWindow() int64 {
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	return a.apiContextWindow
}

// compactionWindow is effectiveContextWindow over the live cap and platform window.
func (a *Agent) compactionWindow() int64 {
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	return effectiveContextWindow(a.autoCompactWindow, a.apiContextWindow)
}

func (a *Agent) compactThreshold() int64 {
	return CompactThreshold(a.compactAt, a.compactionWindow())
}

// Effort returns the session's level on piko's scale; a model may run it as another.
func (a *Agent) Effort() string {
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	return a.effort
}

// SetEffort updates the reasoning effort for subsequent turns.
func (a *Agent) SetEffort(effort string) {
	a.modelMu.Lock()
	a.effort = sessionEffort(effort)
	a.effortDropped = false
	a.appliedEffort = ""
	a.modelMu.Unlock()
}

// SupportedEfforts returns the effort levels the platform reports for the
// current model; empty means unknown and the gateway passes requests through.
func (a *Agent) SupportedEfforts() []string {
	return a.effortsFor(a.Model())
}

func (a *Agent) effortsFor(model string) []string {
	if runsOnClaudeCode(model) {
		cache := a.claudeModels.forAccount(a.ClaudeAccount())
		cache.mu.Lock()
		defer cache.mu.Unlock()
		for _, entry := range cache.models {
			if entry.ID == model {
				return slices.Clone(entry.ReasoningEfforts)
			}
		}
		return nil
	}
	if runsOnAntigravity(model) {
		return a.antigravityModels().effortsOf(model)
	}
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	return a.reasoningEfforts[model]
}

// EffectiveEffort returns the effort in force for the last turn: the
// gateway-applied level when reported, and active=false when the configured
// level was dropped (by the gateway's report or the local retry latch).
func (a *Agent) EffectiveEffort() (string, bool) {
	supported := a.SupportedEfforts()
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	if a.effortDropped || strings.HasPrefix(a.appliedEffort, inference.EffortDroppedPrefix) {
		return a.effort, false
	}
	if a.appliedEffort != "" {
		return a.appliedEffort, true
	}
	return serverapi.ModelEffort(a.effort, supported), true
}

// sessionEffort puts a level from an older client or a hand-edited file on piko's scale.
func sessionEffort(effort string) string {
	if level, ok := serverapi.ParseEffort(effort); ok {
		return level
	}
	return serverapi.DefaultEffort
}

// recordAppliedEffort stores the turn's applied-effort report; the header is
// only present when the request carried an effort, so an empty report on a
// turn that sent one clears the previous value rather than sticking.
func (a *Agent) recordAppliedEffort(applied string) {
	a.modelMu.Lock()
	a.appliedEffort = applied
	a.modelMu.Unlock()
}

// requestEffort returns the effort to send with the next request: the
// configured level, unless the current model already rejected it.
func (a *Agent) requestEffort() string {
	a.modelMu.Lock()
	dropped := a.effortDropped
	a.modelMu.Unlock()
	if dropped {
		return ""
	}
	return a.turnEffort()
}

// setEffortDropped latches a rejected effort off; a skill's rejected level drops only for its turn, leaving the session's.
func (a *Agent) setEffortDropped() {
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	if a.skillEffort != "" {
		a.skillEffort = ""
		return
	}
	a.effortDropped = true
}

func (a *Agent) setSummaryDenied() {
	a.modelMu.Lock()
	a.summaryDenied = true
	a.modelMu.Unlock()
}

// turnTransport resolves the request shape for the current model: the
// Responses transport where the gateway advertises it, with reasoning
// summaries requested there unless the provider already rejected them.
func (a *Agent) turnTransport(ctx context.Context) inference.Transport {
	responses := a.modelUsesResponses(ctx)
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	return inference.Transport{Responses: responses, Summary: responses && !a.summaryDenied}
}

// SaveEffortPreference persists the effort choice to user config, from the
// session root only.
func (a *Agent) SaveEffortPreference(effort string) {
	a.persistGlobal(func() error { return settings.SaveCodeEffort(effort) })
}

func (a *Agent) toolsDisabled() bool {
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	return a.disableTools
}

func (a *Agent) setToolsDisabled(disabled bool) {
	a.modelMu.Lock()
	a.disableTools = disabled
	a.modelMu.Unlock()
}

// clearResponsesOutput drops cached Responses output items from the in-memory
// history, down-converting it to plain chat shape.
func (a *Agent) clearResponsesOutput() {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	for i := range a.messages {
		a.messages[i].ResponsesOutput = nil
	}
}

// SaveModelPreference persists the model choice to user config. A model picked
// for a subagent window is session-scoped, never the global default.
func (a *Agent) SaveModelPreference(model string) {
	a.persistGlobal(func() error { return SaveLastModel(model) })
}

// persistGlobal writes a preference to the user's global settings from the
// session root only: a pick made while viewing a subagent window is
// session-scoped and must never rewrite the global default.
func (a *Agent) persistGlobal(save func() error) {
	if a.depth == 0 {
		a.reportUnsaved(save())
	}
}

// settingsUnsavedMsg reports a settings change that could not be saved; every window shows it as a warning.
type settingsUnsavedMsg struct{ err error }

// reportUnsaved hands a settings save that failed to the hosting daemon, which logs it and warns every window.
func (a *Agent) reportUnsaved(err error) {
	if err == nil || (a.uiSend != nil && a.uiSend(settingsUnsavedMsg{err: err})) {
		return
	}
	if a.logCtx != nil {
		log := zerolog.Ctx(a.logCtx)
		log.Warn().Err(err).Msg("Could not save a piko setting")
		return
	}
	fmt.Fprintf(os.Stderr, "piko: settings not saved: %v\n", err)
}

// SubagentsDisabled reports whether the session root withholds the Task tool.
func (a *Agent) SubagentsDisabled() bool {
	return a.subagentRoot().taskDisabled()
}

// SetSubagentsDisabled toggles the Task tool at the session root and persists
// the choice.
func (a *Agent) SetSubagentsDisabled(disabled bool) {
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	root.disableTask = disabled
	root.subagentsMu.Unlock()
	root.rebuildTools()
	a.reportUnsaved(settings.SaveCodeDisableSubagents(disabled))
}

// taskDisabled reads disableTask under the registry lock: the TUI toggles it
// on the root while spawn goroutines rebuild registries.
func (a *Agent) taskDisabled() bool {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	return a.disableTask
}

// depthLimit reads maxSubagentDepth under the registry lock: the TUI changes
// it on the root while detached spawns read it.
func (a *Agent) depthLimit() int {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	return a.maxSubagentDepth
}

// SubagentConcurrency returns the concurrent-subagent bound.
func (a *Agent) SubagentConcurrency() int {
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	defer root.subagentsMu.Unlock()
	return cap(root.subagentSlots)
}

// SubagentModel returns the default model for delegated tasks; empty means
// children inherit the session's model.
func (a *Agent) SubagentModel() string {
	return config.Load(a.subagentRoot().cwd()).SubagentModel
}

// SetSubagentModel persists the default model for delegated tasks. Empty
// clears it, restoring inheritance from the session.
func (a *Agent) SetSubagentModel(model string) {
	a.reportUnsaved(settings.SaveCodeSubagentModel(model))
}

// SessionRetentionDays is how long the startup sweep keeps saved sessions;
// zero or negative = keep forever (the default). User-level policy, never
// read from workspace files.
func (a *Agent) SessionRetentionDays() int {
	return settings.LoadCode().SessionRetentionDays
}

// SetSessionRetentionDays persists the retention window; the sweep runs at
// launch, so a change applies from the next start.
func (a *Agent) SetSessionRetentionDays(n int) {
	a.reportUnsaved(settings.SaveCodeSessionRetentionDays(n))
}

// AutoCompactWindow is the user's cap on the window auto-compaction sizes
// against; 0 means the model's own window.
func (a *Agent) AutoCompactWindow() int64 {
	root := a.subagentRoot()
	root.modelMetadataMu.RLock()
	defer root.modelMetadataMu.RUnlock()
	return root.autoCompactWindow
}

// SetAutoCompactWindow applies and persists the cap. Children spawned from now
// on inherit it; running ones keep the cap they were spawned with.
func (a *Agent) SetAutoCompactWindow(n int64) {
	n = clampAutoCompactWindow(n)
	root := a.subagentRoot()
	root.modelMetadataMu.Lock()
	root.autoCompactWindow = n
	root.modelMetadataMu.Unlock()
	root.usage.SetContextCap(n)
	a.reportUnsaved(settings.SaveCodeAutoCompactWindow(n))
}

// SetSubagentConcurrency swaps the root's slot pool and persists the bound.
// Tasks already holding a slot release into the pool they acquired from, so
// in-flight work drains the old pool while new spawns see the new cap.
func (a *Agent) SetSubagentConcurrency(n int) {
	if n < 1 {
		n = 1
	}
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	root.subagentSlots = make(chan struct{}, n)
	root.subagentsMu.Unlock()
	a.reportUnsaved(settings.SaveCodeSubagentConcurrency(n))
}

// SubagentDailyLimit returns how many subagents the session may start in any 24 hours.
func (a *Agent) SubagentDailyLimit() int {
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	defer root.subagentsMu.Unlock()
	return root.subagentDailyLimitLocked()
}

// SetSubagentDailyLimit applies and persists the limit; subagents already started still count toward it.
func (a *Agent) SetSubagentDailyLimit(n int) {
	if n < 1 {
		n = 1
	}
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	root.subagentDailyLimit = n
	root.subagentsMu.Unlock()
	a.reportUnsaved(settings.SaveCodeSubagentDailyLimit(n))
}

// SubagentDepthLimit returns the Task nesting limit.
func (a *Agent) SubagentDepthLimit() int {
	return a.subagentRoot().depthLimit()
}

// childrenCanNest reports whether a child this agent spawns would sit above
// the nesting floor and so receives its own Task tool.
func (a *Agent) childrenCanNest() bool { return a.depth+1 < a.depthLimit() }

// SetSubagentDepthLimit updates the nesting limit for future spawns and
// persists it; already-running children keep the depth they were spawned with.
func (a *Agent) SetSubagentDepthLimit(n int) {
	if n < 1 {
		n = 1
	}
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	root.maxSubagentDepth = n
	root.subagentsMu.Unlock()
	root.rebuildTools()
	a.reportUnsaved(settings.SaveCodeSubagentDepth(n))
}

// Allocation returns the current budget allocation name. Guarded by modelMu:
// /allocation writes from the TUI goroutine while turns read every iteration.
func (a *Agent) Allocation() string {
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	return a.allocation
}

func (a *Agent) EffectiveAllocation() string {
	model := a.Model()
	if serverapi.IsOrgModel(model) {
		return a.Allocation()
	}
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	return a.modelAllocations[model]
}

// SetAllocation updates the allocation for subsequent turns.
func (a *Agent) SetAllocation(allocation string) {
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	a.allocation = allocation
}

// applyTurnSettings sets what every request of a turn reads.
func (a *Agent) applyTurnSettings(p serverapi.SessionSettingsPatch) {
	if p.ClaudeAccount != nil {
		a.setClaudeAccount(*p.ClaudeAccount)
		if p.PersistClaudeAccount {
			a.persistGlobal(func() error { return settings.SaveCodeClaudeAccount(*p.ClaudeAccount) })
		}
	}
	if p.AntigravityAccount != nil {
		a.setAntigravityAccount(*p.AntigravityAccount)
		if p.PersistAntigravityAccount {
			a.persistGlobal(func() error { return settings.SaveCodeAntigravityAccount(*p.AntigravityAccount) })
		}
	}
	if p.Model != nil {
		a.SetModel(*p.Model)
		if p.PersistModel {
			a.SaveModelPreference(*p.Model)
		}
	}
	if p.Effort != nil {
		a.SetEffort(*p.Effort)
		if p.PersistEffort {
			a.SaveEffortPreference(*p.Effort)
		}
	}
	if p.Allocation != nil {
		a.SetAllocation(*p.Allocation)
		if p.PersistAllocation {
			a.SaveAllocationPreference(*p.Allocation)
		}
	}
	if p.Model != nil || p.ClaudeAccount != nil || p.AntigravityAccount != nil {
		a.reportUnsaved(a.saveHeader())
	}
}

// turnSettingsHold keeps a model, effort or allocation set mid-turn for the turn's end.
type turnSettingsHold interface {
	// holdForTurn keeps p for the running turn's end, reporting false when no turn runs.
	holdForTurn(p serverapi.SessionSettingsPatch) bool
	// heldSettings returns what waits for the running turn's end.
	heldSettings() serverapi.SessionSettingsPatch
}

// mergeHeld lays p's model, effort and allocation over what is already held.
func mergeHeld(prev *serverapi.SessionSettingsPatch, p serverapi.SessionSettingsPatch) *serverapi.SessionSettingsPatch {
	held := serverapi.SessionSettingsPatch{}
	if prev != nil {
		held = *prev
	}
	if p.Model != nil {
		held.Model, held.PersistModel = p.Model, p.PersistModel
	}
	if p.Effort != nil {
		held.Effort, held.PersistEffort = p.Effort, p.PersistEffort
	}
	if p.ClaudeAccount != nil {
		held.ClaudeAccount, held.PersistClaudeAccount = p.ClaudeAccount, p.PersistClaudeAccount
	}
	if p.AntigravityAccount != nil {
		held.AntigravityAccount, held.PersistAntigravityAccount = p.AntigravityAccount, p.PersistAntigravityAccount
	}
	if p.Allocation != nil {
		held.Allocation, held.PersistAllocation = p.Allocation, p.PersistAllocation
	}
	return &held
}

// holdable reports a patch with a setting that waits for the running turn's end.
func holdable(p serverapi.SessionSettingsPatch) bool {
	return p.Model != nil || p.Effort != nil || p.Allocation != nil || p.ClaudeAccount != nil || p.AntigravityAccount != nil
}

// holdForTurn keeps p while this agent's own turn holds its slot: a subagent's
// task, a compaction or a `!` command, none of which the daemon's hold sees.
func (a *Agent) holdForTurn(p serverapi.SessionSettingsPatch) bool {
	if !holdable(p) {
		return false
	}
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	if !a.turnActiveLocked() {
		return false
	}
	a.held = mergeHeld(a.held, p)
	return true
}

func (a *Agent) heldSettings() serverapi.SessionSettingsPatch {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	if a.held == nil {
		return serverapi.SessionSettingsPatch{}
	}
	return *a.held
}

// applyHeldSettings applies a patch leaving a hold; tests replace it to look inside the switch.
var applyHeldSettings = (*Agent).applyTurnSettings

// releaseTurnSlot applies what was held for the turn before freeing its slot,
// so a turn chained behind it starts on the new settings. The slot closes under
// turnMu, so a hold either lands before the last drain or sees the turn over.
func (a *Agent) releaseTurnSlot(done chan struct{}) {
	a.claudeAccountSwitchMu.Lock()
	defer a.claudeAccountSwitchMu.Unlock()
	for {
		a.turnMu.Lock()
		p := a.held
		if p == nil {
			close(done)
			a.turnMu.Unlock()
			return
		}
		a.turnMu.Unlock()
		release := claimHeld(p)
		a.turnMu.Lock()
		if a.held != p {
			a.turnMu.Unlock()
			release()
			continue
		}
		a.held = nil
		a.turnMu.Unlock()
		applyHeldSettings(a, *p)
		release()
	}
}

// changeTurnSettings applies a slash command's model, effort or allocation,
// reporting whether it waits for the running turn to end.
func (a *Agent) changeTurnSettings(p serverapi.SessionSettingsPatch) (held bool) {
	if a.turnHold != nil && a.turnHold.holdForTurn(p) {
		return true
	}
	if a.holdForTurn(p) {
		return true
	}
	a.applyTurnSettings(p)
	return false
}

func (a *Agent) heldTurnSettings() serverapi.SessionSettingsPatch {
	held := a.heldSettings()
	if a.turnHold == nil {
		return held
	}
	return *mergeHeld(&held, a.turnHold.heldSettings())
}

// nextModel is the model the next turn runs on, counting one held for it.
func (a *Agent) nextModel() string {
	if held := a.heldTurnSettings(); held.Model != nil {
		return *held.Model
	}
	return a.Model()
}

// nextClaudeAccount is the Claude Code account the next turn runs on, counting one held for it.
func (a *Agent) nextClaudeAccount() string {
	if held := a.heldTurnSettings(); held.ClaudeAccount != nil {
		return *held.ClaudeAccount
	}
	return a.ClaudeAccount()
}

// nextEffort is the effort the next turn runs at, counting one held for it.
func (a *Agent) nextEffort() string {
	if held := a.heldTurnSettings(); held.Effort != nil {
		return *held.Effort
	}
	return a.Effort()
}

// nextAllocation is the allocation the next turn runs on, counting one held for it.
func (a *Agent) nextAllocation() string {
	if held := a.heldTurnSettings(); held.Allocation != nil {
		return *held.Allocation
	}
	return a.Allocation()
}

// SaveAllocationPreference persists the allocation choice to user config.
func (a *Agent) SaveAllocationPreference(allocation string) {
	a.persistGlobal(func() error { return settings.SaveCodeAllocation(allocation) })
}

// PermissionModeString returns the current permission mode as a string.
func (a *Agent) PermissionModeString() string {
	return a.engine.Mode().String()
}

// RemoteControl reports whether the session may be driven from a remote origin.
func (a *Agent) RemoteControl() bool { return a.remoteControl.Load() }

// SetRemoteControl opens or closes the session to remote drive and records the
// choice in the header, so it survives eviction and a daemon restart.
func (a *Agent) SetRemoteControl(enabled bool) {
	a.updateSessionHeader(func(header *Session) {
		a.remoteControl.Store(enabled)
		header.RemoteControl = enabled
	})
	if a.remoteLink != nil {
		// Only turning it on asks for a connection the platform turned away.
		a.remoteLink.nudge(enabled)
	}
}

func (a *Agent) RemoteControlStatus() permissions.RemoteControlStatus {
	policy := loadRemotePolicy()
	status := permissions.RemoteControlStatus{
		Enabled:     a.RemoteControl(),
		URL:         remoteSessionURL(a),
		NewSessions: policy.newSessionsOn,
		RemoteStart: policy.remoteStart,
		RemoteShell: policy.remoteShell,
		Ceiling:     policy.ceiling.String(),
		Managed:     policy.managed,
	}
	if a.remoteLink != nil {
		status.Tunnel = a.remoteLink.snapshot()
	}
	return status
}

func (a *Agent) SetRemoteControlNewSessions(enabled bool) {
	a.persistRemotePolicy(func() error { return settings.SaveCodeRemoteNewSessions(enabled) })
}

func (a *Agent) SetRemoteStart(enabled bool) {
	a.persistRemotePolicy(func() error { return settings.SaveCodeRemoteStart(enabled) })
}

func (a *Agent) SetRemoteShell(enabled bool) {
	a.persistRemotePolicy(func() error { return settings.SaveCodeRemoteShell(enabled) })
}

func (a *Agent) CycleRemoteCeiling() string {
	a.SetRemoteCeiling(remoteCeiling().Cycle(true).String())
	return remoteCeiling().String()
}

func (a *Agent) SetRemoteCeiling(mode string) {
	if _, ok := permissions.ParseMode(mode); !ok {
		return
	}
	a.persistRemotePolicy(func() error { return settings.SaveCodeRemoteMaxPermissionMode(mode) })
}

// persistRemotePolicy saves a remote control setting to the user's file, which a managed machine doesn't read.
func (a *Agent) persistRemotePolicy(save func() error) {
	a.persistGlobal(func() error {
		if loadRemotePolicy().managed {
			return errMachineManaged
		}
		return save()
	})
}

// CyclePermissionMode advances to the next permission mode, persists it as the
// last-chosen mode, and returns its name. The registry shares the same engine
// pointer, so tool decisions need no rebuild, and the change reaches the model as
// a reminder on the next user message: rewriting the system prompt would drop the
// provider's prompt cache for the whole session. Plan mode is the exception, its
// instructions live in the prompt and have to appear and disappear with it.
func (a *Agent) CyclePermissionMode(ctx context.Context) string {
	oldMode := a.engine.Mode()
	mode := a.engine.CycleMode(false)
	a.recordModeChange(ctx, oldMode, mode)
	return mode.String()
}

// SetPermissionModeByName moves to a named mode; an unknown name is ignored.
func (a *Agent) SetPermissionModeByName(ctx context.Context, mode string) {
	if parsed, ok := permissions.ParseMode(mode); ok {
		a.SetPermissionMode(ctx, parsed)
	}
}

// SetPermissionMode moves the session to a specific mode, as approving a plan
// does.
func (a *Agent) SetPermissionMode(ctx context.Context, mode permissions.Mode) {
	oldMode := a.engine.Mode()
	if oldMode == mode {
		return
	}
	a.engine.SetMode(mode)
	a.recordModeChange(ctx, oldMode, mode)
}

// recordModeChange is the bookkeeping a mode change owes however it was made:
// persisted as the last chosen mode, system prompt rebuilt across a plan-mode
// boundary, the model told where it landed, hooks told.
func (a *Agent) recordModeChange(ctx context.Context, oldMode, mode permissions.Mode) {
	// Bypass is chosen per launch, so a later launch never starts in it unasked.
	if mode != permissions.ModeBypass {
		a.persistGlobal(func() error { return settings.SaveCodePermissionMode(mode.String()) })
	}
	if oldMode == permissions.ModePlan || mode == permissions.ModePlan {
		a.rebuildSystemPrompt(ctx)
	}
	a.queueModeNotice(mode)
	// HookString so old/new match the envelope's permission_mode spelling.
	a.notifyConfigChange("permission_mode", "permissionMode", oldMode.HookString(), mode.HookString())
}

func modeNoticeText(mode permissions.Mode) string {
	return fmt.Sprintf("The permission mode is now %s. It decides which tool calls run, which ask the user first, and which are denied.", mode)
}

// queueModeNotice replaces any undelivered notice, so cycling several modes in a
// row announces where it landed rather than every rung on the way.
func (a *Agent) queueModeNotice(mode permissions.Mode) {
	notice := modeNoticeText(mode)
	a.modeNotice.Store(&notice)
}

func (a *Agent) drainModeNotice() string {
	if notice := a.modeNotice.Swap(nil); notice != nil {
		return *notice
	}
	return ""
}

// PermissionRules returns the allow rules, then the ask rules, then the deny rules.
func (a *Agent) PermissionRules() []permissions.Rule {
	return a.engine.Rules()
}

// ReloadPermissionRules re-reads the settings files' rules; the session's --allowedTools rules stay.
func (a *Agent) ReloadPermissionRules() {
	root := a.subagentRoot()
	root.rulesMu.Lock()
	defer root.rulesMu.Unlock()
	// Read with the lock, or rules from before an edit could take the place of what it left.
	cfg := config.Now(a.cwd())
	// An edit nobody has answered for is the launch prompt's to settle; until then the rules the session was trusted with stay.
	if !cfg.Files.Decided() {
		return
	}
	rules := cfg.PermissionRules()
	for _, r := range a.PermissionRules() {
		if r.Source == permissions.SourceCLI {
			rules = append(rules, r)
		}
	}
	a.engine.SetRules(rules)
}

func (a *Agent) SkillAllowedRules() []string {
	return a.engine.SkillAllowedTools()
}

func (a *Agent) TrustSkill(ctx context.Context, name string) (skilldef.Skill, error) {
	target := a.subagentRoot()
	skill, ok := target.skillsSnapshot()[name]
	if !ok || isReservedSlashName(name) {
		return skilldef.Skill{}, fmt.Errorf("skill not found: %s", name)
	}
	if skill.Source == skilldef.SourceUser || skill.Source == skilldef.SourceBuiltin {
		return skill, fmt.Errorf("%s skill %q is implicitly trusted", skillTrustKind(skill.Source), name)
	}
	if !skillNeedsTrust(skill) {
		return skill, fmt.Errorf("skill %q does not declare allowed-tools or dynamic shell; no execution trust is needed", name)
	}
	hash, err := skilldef.BundleHash(skill.ResourceRoot(), skill.ContentHash)
	if err != nil {
		return skill, fmt.Errorf("cannot trust skill %q: %w", name, err)
	}
	if err := skilldef.SaveTrust(skill.ResourceRoot(), hash); err != nil {
		return skilldef.Skill{}, err
	}
	for _, current := range target.skillStateAgents() {
		if current.skillRuntime != nil {
			current.skillRuntime.trustContent(skill.Source, skill.ResourceRoot(), hash)
		}
		if current.preloadsSkill(name) {
			current.refreshPreloadedSkills(ctx, name)
			current.rebuildSystemPrompt(ctx)
		}
	}
	return skill, nil
}

func (a *Agent) UntrustSkill(ctx context.Context, name string) (skilldef.Skill, error) {
	target := a.subagentRoot()
	skill, ok := target.skillsSnapshot()[name]
	if !ok || isReservedSlashName(name) {
		return skilldef.Skill{}, fmt.Errorf("skill not found: %s", name)
	}
	if skill.Source == skilldef.SourceUser || skill.Source == skilldef.SourceBuiltin {
		return skill, fmt.Errorf("%s skill %q is implicitly trusted and cannot be untrusted; disable skill shell execution instead", skillTrustKind(skill.Source), name)
	}
	if !skillNeedsTrust(skill) {
		return skill, fmt.Errorf("skill %q does not declare allowed-tools or dynamic shell; no execution trust exists to revoke", name)
	}
	if err := skilldef.RemoveTrust(skill.ResourceRoot()); err != nil {
		return skilldef.Skill{}, err
	}
	for _, current := range target.skillStateAgents() {
		if current.skillRuntime != nil {
			current.skillRuntime.Untrust(skill)
		}
		if current.engine != nil {
			current.engine.ResetSkillAllowedTools()
		}
		if current.preloadsSkill(name) {
			current.refreshPreloadedSkills(ctx, name)
			current.rebuildSystemPrompt(ctx)
		}
	}
	return skill, nil
}

func (a *Agent) SetSkillDisabled(ctx context.Context, name string, disabled bool) (skilldef.Skill, error) {
	target := a.subagentRoot()
	skills, commands, diagnostics := target.skillStateSnapshot()
	skill, ok := skills[name]
	if !ok {
		return skilldef.Skill{}, fmt.Errorf("skill not found: %s", name)
	}
	if skill.Disabled == disabled {
		return skill, nil
	}
	if err := skilldef.SetDisabled(skill, disabled); err != nil {
		return skilldef.Skill{}, err
	}
	skills = maps.Clone(skills)
	skill.Disabled = disabled
	skills[name] = skill
	defsWorkspace := target.defsWorkspaceSnapshot()
	target.replaceSkillState(skills, commands, diagnostics, defsWorkspace)
	for _, current := range target.skillStateAgents() {
		records := current.skillRuntime.ActiveRecords()
		if current != target {
			current.replaceSkillState(skills, commands, diagnostics, defsWorkspace)
		}
		if disabled {
			current.messagesMu.Lock()
			current.messages = sanitizeInactiveSkillMessages(current.messages, records, skills)
			current.messagesMu.Unlock()
			current.skillRuntime.DeactivateAndForget(name)
			current.engine.ResetSkillAllowedTools()
		}
		current.rebuildTools()
		current.refreshPreloadedSkills(ctx, name)
		current.rebuildSystemPrompt(ctx)
	}
	return skill, nil
}

func (a *Agent) TrustCommand(name string) (skilldef.Command, error) {
	target := a.subagentRoot()
	cmd, ok := target.customCommandsSnapshot()[name]
	if !ok || isReservedSlashName(name) {
		return skilldef.Command{}, fmt.Errorf("command not found: %s", name)
	}
	if cmd.Source == skilldef.SourceUser {
		return cmd, fmt.Errorf("personal command %q is implicitly trusted", name)
	}
	if cmd.ContentHash == "" {
		return cmd, fmt.Errorf("command %q has no content hash to bind trust to; reload and retry", name)
	}
	if err := skilldef.SaveTrust(cmd.Path, cmd.ContentHash); err != nil {
		return skilldef.Command{}, err
	}
	for _, current := range target.skillStateAgents() {
		if current.skillRuntime != nil {
			current.skillRuntime.TrustCommand(cmd)
		}
	}
	return cmd, nil
}

func (a *Agent) UntrustCommand(name string) (skilldef.Command, error) {
	target := a.subagentRoot()
	cmd, ok := target.customCommandsSnapshot()[name]
	if !ok || isReservedSlashName(name) {
		return skilldef.Command{}, fmt.Errorf("command not found: %s", name)
	}
	if cmd.Source == skilldef.SourceUser {
		return cmd, fmt.Errorf("personal command %q is implicitly trusted and cannot be untrusted; disable skill shell execution instead", name)
	}
	if err := skilldef.RemoveTrust(cmd.Path); err != nil {
		return skilldef.Command{}, err
	}
	for _, current := range target.skillStateAgents() {
		if current.skillRuntime != nil {
			current.skillRuntime.UntrustCommand(cmd)
		}
		if current.engine != nil {
			current.engine.ResetSkillAllowedTools()
		}
	}
	return cmd, nil
}

// AddPermissionRule writes the file first, so a refused write leaves the session unchanged.
func (a *Agent) AddPermissionRule(ctx context.Context, kind permissions.RuleKind, rule string, source permissions.RuleSource) error {
	rule = strings.TrimSpace(rule)
	if _, err := permissions.ParseEntry(rule); err != nil {
		return err
	}
	root := a.subagentRoot()
	root.ruleEditMu.Lock()
	defer root.ruleEditMu.Unlock()
	// Each scope keeps its own copy; only the same scope dedupes.
	added := permissions.Rule{Raw: rule, Source: source, Kind: kind}
	held := slices.Contains(a.PermissionRules(), added)
	if a.depth == 0 {
		if err := config.UpdateRules(ctx, a.cwd(), source, string(kind), func(saved []string) []string {
			if slices.ContainsFunc(saved, config.SameRule(rule)) {
				return saved
			}
			return append(saved, rule)
		}); err != nil {
			return err
		}
	}
	a.changeRules(func(rules []permissions.Rule) []permissions.Rule {
		// A reload can have taken it from the file already.
		if slices.Contains(rules, added) {
			return rules
		}
		return append(rules, added)
	})
	if !held {
		a.notifyRulesChange(kind, "", rule)
	}
	return nil
}

func (a *Agent) changeRules(change func(rules []permissions.Rule) []permissions.Rule) {
	root := a.subagentRoot()
	root.rulesMu.Lock()
	defer root.rulesMu.Unlock()
	a.engine.SetRules(change(a.PermissionRules()))
}

// RemovePermissionRule returns the sources the rule left; a file that refuses the write keeps its session copy.
func (a *Agent) RemovePermissionRule(ctx context.Context, kind permissions.RuleKind, rule string) ([]permissions.RuleSource, error) {
	root := a.subagentRoot()
	root.ruleEditMu.Lock()
	defer root.ruleEditMu.Unlock()
	var sources []permissions.RuleSource
	for _, r := range a.PermissionRules() {
		if r.Kind == kind && r.Raw == rule && !slices.Contains(sources, r.Source) {
			sources = append(sources, r.Source)
		}
	}
	var removed []permissions.RuleSource
	var errs []error
	for _, source := range sources {
		if a.depth == 0 {
			if err := config.UpdateRules(ctx, a.cwd(), source, string(kind), config.RemoveRule(rule)); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		removed = append(removed, source)
	}
	if len(removed) > 0 {
		a.changeRules(func(rules []permissions.Rule) []permissions.Rule {
			return slices.DeleteFunc(rules, func(r permissions.Rule) bool {
				return r.Kind == kind && r.Raw == rule && slices.Contains(removed, r.Source)
			})
		})
		a.notifyRulesChange(kind, rule, "")
	}
	return removed, errors.Join(errs...)
}

func (a *Agent) notifyRulesChange(kind permissions.RuleKind, oldRule, newRule string) {
	source := "allowlist"
	switch kind {
	case permissions.KindAsk:
		source = "asklist"
	case permissions.KindDeny:
		source = "denylist"
	}
	a.notifyConfigChange(source, "permissions."+string(kind), oldRule, newRule)
}

// AttributionEnabled reports whether piko appends its co-authored-by trailer.
func (a *Agent) AttributionEnabled() bool {
	return config.Load(a.cwd()).AttributionEnabled()
}

// SetAttribution persists the co-authored-by preference and rebuilds the system
// prompt so the change applies to the current session, not just the next launch.
func (a *Agent) SetAttribution(ctx context.Context, enabled bool) {
	a.reportUnsaved(settings.SaveCodeIncludeCoAuthoredBy(enabled))
	a.rebuildSystemPrompt(ctx)
}

// AutoScrollEnabled reports whether the full-screen transcript follows new
// output. It defaults to true when unset.
func (a *Agent) AutoScrollEnabled() bool {
	return config.Load(a.cwd()).AutoScrollEnabled()
}

// SetAutoScroll persists the auto-scroll (follow) preference.
func (a *Agent) SetAutoScroll(enabled bool) {
	a.reportUnsaved(settings.SaveCodeAutoScroll(enabled))
}

// MouseClicksEnabled reports whether mouse clicks act on the full-screen UI.
func (a *Agent) MouseClicksEnabled() bool {
	return config.Load(a.cwd()).MouseClicksEnabled()
}

// SetMouseClicks persists the mouse-click preference.
func (a *Agent) SetMouseClicks(enabled bool) {
	a.reportUnsaved(settings.SaveCodeMouseClicks(enabled))
}

// ReduceMotionEnabled reports whether spinner animation is suppressed. It
// defaults to false when unset.
func (a *Agent) ReduceMotionEnabled() bool {
	return config.Load(a.cwd()).ReduceMotionEnabled()
}

// SetReduceMotion persists the reduce-motion preference.
func (a *Agent) SetReduceMotion(enabled bool) {
	a.reportUnsaved(settings.SaveCodeReduceMotion(enabled))
}

// rebuildSystemPrompt regenerates the system prompt from current settings,
// replacing the existing system message in place (or prepending one if absent).
// It runs git, so one begun earlier can be done later, and then changes nothing.
func (a *Agent) rebuildSystemPrompt(ctx context.Context) {
	build := a.promptBuilds.Add(1)
	prompt := a.systemPrompt(ctx)
	a.messagesMu.Lock()
	if build < a.promptBuild {
		a.messagesMu.Unlock()
		return
	}
	a.promptBuild = build
	if len(a.messages) > 0 && a.messages[0].Role == "system" {
		a.messages[0].Content = prompt
		a.messagesMu.Unlock()
		a.refreshLiveContextEstimate()
		return
	}
	a.messagesMu.Unlock()
	a.SetSystemPrompt(prompt)
}

func (a *Agent) systemPrompt(ctx context.Context) string {
	prompt := a.fixedSystemPrompt
	if prompt == "" {
		prompt = buildSystemPrompt(ctx, a.projectInstructions(ctx, a.cwd()), a.cwd(), a.engine.Mode(), a.planPathForPrompt(), a.currentTools(), a.skillsSnapshot(), a.ToolsEffectivelyDisabled()) + a.promptSuffix()
	}
	return prompt
}

// Tools returns the tool registry.
func (a *Agent) Tools() *ToolRegistry {
	return a.currentTools()
}

// AgentCallbacks holds callback functions for agent events.
type AgentCallbacks struct {
	OnContent   func(string)
	OnReasoning func(string)
	OnNotice    func(string)
	OnRetract   func(streamed string) bool
	OnToolStart func(name, args, callID string)
	OnToolEnd   func(name, args, callID, result string, isError bool)
	// OnStreamProgress fires for every stream event, whether or not it renders.
	OnStreamProgress func()
}

// SetCallbacks updates the agent's event callbacks.
func (a *Agent) SetCallbacks(cb AgentCallbacks) {
	a.onContent = cb.OnContent
	a.onReasoning = cb.OnReasoning
	a.onNotice = cb.OnNotice
	a.onRetract = cb.OnRetract
	a.onToolStart = cb.OnToolStart
	a.onToolEnd = cb.OnToolEnd
	a.onStreamProgress = cb.OnStreamProgress
}

// SetUISend must run before any turn: subagent confirms and lifecycle events reach the daemon through it outside a turn's channel.
func (a *Agent) SetUISend(send func(any) bool) {
	a.uiSend = send
}

// SetInteractiveCallbacks sets the confirmation and user-input callbacks.
// These are set separately because they may reference the agent itself.
func (a *Agent) SetInteractiveCallbacks(confirm approval.ConfirmFunc, ask AskUserFunc, approvePlan PlanApprovalFunc) {
	a.confirmDangerous = confirm
	a.askUser = ask
	a.approvePlan = approvePlan
	a.rebuildTools()
}

// currentTools returns the live registry under mcpMu, which guards the pointer
// swap in rebuildTools against a turn goroutine reading it.
func (a *Agent) currentTools() *ToolRegistry {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	return a.tools
}

func (a *Agent) reportToolUpdate(name, args, callID string) {
	if send := a.toolUpdateSink.Load(); send != nil {
		(*send)(name, args, callID)
	}
}

// mcpToolsSnapshot returns the MCP tools this agent should register. A child
// reflects the session root's live set rather than a construction-time copy, so
// a child revived before the root's servers connect (rehydrate runs ahead of
// ConnectMCP) still gains those tools once they register.
func (a *Agent) mcpToolsSnapshot() []ToolImpl {
	var out []ToolImpl
	if root := a.parentRoot; root != nil {
		root.mcpMu.Lock()
		out = append(out, root.mcpTools...)
		root.mcpMu.Unlock()
	}
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	return append(out, a.mcpTools...)
}

// rebuildTools recreates the registry from current fields, reusing the engine
// to keep mode/allowlist and re-seeding MCP tools; the lock guards against a
// concurrent background ConnectMCP.
func (a *Agent) rebuildTools() {
	extra := a.mcpToolsSnapshot()
	skills := a.skillsSnapshot()
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	approvePlan, savePlan := a.planToolHooks()
	a.tools = NewToolRegistry(ToolRegistryConfig{
		Workspace:          a.cwd(),
		Engine:             a.engine,
		ConfirmDangerous:   a.confirm,
		AutoReview:         a.autoReview,
		RecordDecision:     a.recordDecision,
		OnToolUpdate:       a.reportToolUpdate,
		AskUser:            a.recordingAskUser(a.askUser),
		ApprovePlan:        approvePlan,
		SavePlan:           savePlan,
		Skills:             skills,
		SkillRuntime:       a.skillRuntime,
		DisableSkillShell:  a.disableSkillShell,
		Effort:             a.Effort,
		ExtraTools:         extra,
		AddDirs:            a.AddedDirs(),
		Notebook:           a.notebook,
		Client:             a.currentClient,
		ApprovedReadDirs:   a.approvedReadDirs,
		ApprovedWriteDirs:  a.approvedWriteDirs,
		SessionFiles:       a.ownsSessionFile,
		RepositoryBaseline: a.repositoryBaseline,
		DisableTask:        a.taskDisabled(),
		ChildrenNestable:   a.childrenCanNest(),
		Agents:             a.agents,
		OnlyTools:          a.onlyTools,
		DenyTools:          a.denyTools,
		SendToMain:         a.sendToMain,
		Subagent:           a.depth > 0,
		ShellTasks:         a.shellTasks,
		MainShellTasks:     a.mainShellTasks,
		Detach:             a.detachFunc(),
		Checkpoints:        a.checkpoints,
		Schedules:          a.schedules,
		Goals:              a.goalTools(),
		Archive:            a.archiveTools(),
		Worktrees:          a.worktreeTools(),
		Isolation:          a.isolation(),
		Branch:             a.worktreeBranch,
		SpawnSubagent: func(ctx context.Context, req SubagentRequest) (string, bool, error) {
			return a.runSubagent(ctx, req)
		},
		StopTask:         a.stopTaskFunc(),
		ApplySkillEffort: a.applySkillEffort,
		RunForkedSkill:   a.runForkedSkill,
	})
	a.attachRegistryHooks()
}

// confirm dispatches a permission request to the active streaming turn's
// confirm path when one is installed, falling back to the direct callback.
func (a *Agent) confirm(ctx context.Context, tool, command, reason string) approval.Answer {
	if a.turnConfirm != nil {
		return a.turnConfirm(ctx, tool, command, reason)
	}
	if a.confirmDangerous != nil {
		return a.confirmDangerous(ctx, tool, command, reason)
	}
	return approval.Answer{Unattended: true}
}

// UsageTokens returns cumulative token counts, including a Claude Code exchange still running.
func (a *Agent) UsageTokens() (input, output int64) {
	work := a.currentWork.Load()
	if work != nil {
		work.mu.Lock()
		defer work.mu.Unlock()
	}
	input, output, _ = a.usage.snapshot()
	if work != nil {
		input += work.inflightIn
		output += work.inflightOut
	}
	return input, output
}

// catalogWait is the longest a session's first metadata load waits for an
// inference server's catalog, which carries its models' context windows.
const catalogWait = 2 * time.Second

// ensureModelMetadata resolves per-model pricing and capabilities once per
// session; non-fatal — models without a rate contribute no cost.
func (a *Agent) ensureModelMetadata(ctx context.Context) {
	if runsExternally(a.Model()) {
		return
	}
	a.modelMetadataMu.RLock()
	loaded := a.modelMetadataLoaded
	a.modelMetadataMu.RUnlock()
	if loaded {
		return
	}
	if inference.IsModel(a.Model()) {
		// The catalog (cached for minutes) carries the context windows the
		// server reports for discovered models; the saved configuration's
		// overrides still win in SetModelCatalog. A server that does not
		// answer holds the first turn up for catalogWait at most: the read
		// goes on, so a later session has its windows, and this one keeps
		// the default.
		read := make(chan []parallelworks.ModelEntry, 1)
		go func() {
			catalog, err := inference.DefaultCache.Load(context.WithoutCancel(ctx), false)
			if err != nil {
				catalog.Models = nil
			}
			read <- catalog.Models
		}()
		var models []parallelworks.ModelEntry
		wait := time.NewTimer(catalogWait)
		defer wait.Stop()
		select {
		case models = <-read:
		case <-wait.C:
		case <-ctx.Done():
		}
		a.SetModelCatalog(models)
		return
	}
	resp, err := a.currentClient().ListAiChatModels(ctx)
	if err != nil {
		return
	}
	a.SetModelCatalog(resp.Data)
}

const (
	unknownContextRefreshInterval = 15 * time.Second
	unknownContextRefreshTimeout  = 3 * time.Second
)

func (a *Agent) refreshUnknownContextWindow(ctx context.Context) {
	now := time.Now()
	a.modelMetadataMu.Lock()
	if !a.modelMetadataLoaded || a.apiContextWindow > 0 || a.contextRefreshAfter.IsZero() || now.Before(a.contextRefreshAfter) {
		a.modelMetadataMu.Unlock()
		return
	}
	a.contextRefreshAfter = time.Time{}
	a.contextRefreshTried = true
	a.modelMetadataMu.Unlock()

	refreshCtx, cancel := context.WithTimeout(ctx, unknownContextRefreshTimeout)
	defer cancel()
	resp, err := a.currentClient().ListAiChatModels(refreshCtx)
	if err == nil {
		a.SetModelCatalog(resp.Data)
	}
}

// SetModelCatalog records model capabilities and pricing returned by the platform.
func (a *Agent) SetModelCatalog(models []parallelworks.ModelEntry) {
	if endpoints, err := inference.Models(); err == nil {
		models = append(slices.Clone(models), endpoints...)
	}
	pricing := make(map[string]ModelPricing)
	responsesModels := make(map[string]bool)
	toolCallingModes := make(map[string]string)
	reasoningEfforts := make(map[string][]string)
	contextWindows := make(map[string]int64)
	visionSupport := make(map[string]bool)
	providerUsageModels := make(map[string]providerUsageTarget)
	modelAllocations := make(map[string]string)
	for _, m := range models {
		if m.Allocation != nil && *m.Allocation != "" {
			modelAllocations[m.ID] = *m.Allocation
		}
		if m.ContextWindow != nil && *m.ContextWindow > 0 {
			contextWindows[m.ID] = *m.ContextWindow
		}
		toolCallingModes[m.ID] = m.ToolCallingMode
		if m.SupportsVision != nil {
			visionSupport[m.ID] = *m.SupportsVision
		}
		if len(m.ReasoningEfforts) > 0 {
			reasoningEfforts[m.ID] = m.ReasoningEfforts
		}
		if m.SupportsResponses != nil && *m.SupportsResponses && m.ToolCallingMode != "emulated" {
			responsesModels[m.ID] = true
		}
		if m.SupportsUsage != nil && *m.SupportsUsage &&
			m.ProviderName != nil && *m.ProviderName != "" {
			owner := ""
			if m.ProviderOwner != nil {
				owner = *m.ProviderOwner
			}
			if owner != "" || strings.HasPrefix(m.ID, "org:") {
				providerUsageModels[m.ID] = providerUsageTarget{owner: owner, name: *m.ProviderName}
			}
		}
		if m.UsageNotSupported != nil && *m.UsageNotSupported {
			continue
		}
		var in, out float64
		if m.InputRate != nil {
			in = *m.InputRate
		}
		if m.OutputRate != nil {
			out = *m.OutputRate
		}
		if in > 0 || out > 0 {
			pricing[m.ID] = ModelPricing{InputPerToken: in, OutputPerToken: out, CachedInputPerToken: m.CachedInputRate, CacheWritePerToken: m.CacheWriteRate}
		}
	}
	a.usage.SetPricing(pricing)
	a.modelMetadataMu.Lock()
	// Read the model inside the critical section: a concurrent /model switch
	// between an outside read and the writes below would pin the old model's
	// window durably, since modelMetadataLoaded=true suppresses the re-resolve.
	model := a.Model()
	// The platform catalog never lists Claude Code or Antigravity models; their windows come from those programs.
	for id, window := range a.contextWindows {
		if runsExternally(id) {
			contextWindows[id] = window
		}
	}
	a.responsesModels = responsesModels
	a.toolCallingModes = toolCallingModes
	a.reasoningEfforts = reasoningEfforts
	a.contextWindows = contextWindows
	a.visionSupport = visionSupport
	// Unconditional: a model absent from the refreshed catalog must not keep a stale window.
	window := contextWindows[model]
	if learned, ok := a.learnedWindows[model]; ok && (window == 0 || learned < window) {
		window = learned
	}
	a.apiContextWindow = window
	a.providerUsageModels = providerUsageModels
	a.modelAllocations = modelAllocations
	a.modelMetadataLoaded = true
	mode := toolCallingModes[model]
	if model != a.contextRefreshModel {
		a.contextRefreshModel = model
		a.contextRefreshTried = false
	}
	if window == 0 && strings.HasPrefix(model, "org:") && !a.contextRefreshTried {
		a.contextRefreshAfter = time.Now().Add(unknownContextRefreshInterval)
	} else {
		a.contextRefreshAfter = time.Time{}
	}
	a.usage.SetContextLimit(ContextWindowFor(window), window == 0)
	a.modelMetadataMu.Unlock()
	// Only emulated mediates tools at the gateway, so only it can safely clear a
	// runtime chat-only downgrade. A native model that fell back after a tools
	// 400 must stay downgraded, or reopening the model picker re-arms tools and
	// repeats the failing request.
	if !a.disableToolsCfg && mode == "emulated" {
		a.setToolsDisabled(false)
	}
}

func (a *Agent) modelToolCallingMode() string {
	model := a.Model()
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	return a.toolCallingModes[model]
}

func (a *Agent) modelVision() (supported, known bool) {
	model := a.Model()
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	supported, known = a.visionSupport[model]
	return supported, known
}

func (a *Agent) ToolCallingMode() string {
	return a.modelToolCallingMode()
}

func (a *Agent) NoToolsMode() bool {
	return a.disableToolsCfg
}

func (a *Agent) ToolsEffectivelyDisabled() bool {
	return a.disableToolsCfg || a.toolsDisabled()
}

// modelUsesResponses reports whether the active model should be reached over
// the native Responses API. Unknown models (or a failed models fetch) fall
// back to chat completions.
func (a *Agent) modelUsesResponses(ctx context.Context) bool {
	a.ensureModelMetadata(ctx)
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	return a.responsesModels[a.Model()]
}

func (a *Agent) providerUsageTarget(ctx context.Context) (providerUsageTarget, bool) {
	a.ensureModelMetadata(ctx)
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	target, ok := a.providerUsageModels[a.Model()]
	return target, ok
}

type AgentStreamEvent struct {
	Images     []serverapi.ImageContent
	Type       string // "chunk", "reasoning", "notice", "warning", "tool_start", "tool_end", "decision", "done", "error", "subagent_start", "subagent_action", "subagent_end", "subagent_user_note", "subagent_decision"
	Content    string
	Name       string
	Args       string
	Result     string
	IsError    bool
	Iters      int
	ID         string // subagent id, correlating subagent_start/action/end events for one block
	Background bool   // subagent runs detached from the spawning turn
	Color      string // agent-type display color for the child's dot
	AgentType  string // custom agent type (subagent_type) the child runs as
	Notice     string // on subagent_delivered: the notice the main conversation recorded
	NoteID     string // on user_note and subagent_user_note: the id Steer gave the message
	MessageID  string // on user_note: the id the note is recorded under
	Before     string // on user_note, subagent_delivered and an automatic compaction's notice: the prompt it is recorded ahead of, as a turn begins
	ReplyID    string // on frames drawn in a reply: the reply, as its record names it
	StartLine  int    // 1-based file line an EditFile hunk begins at; 0 = unknown
	CallID     string // on tool_start, tool_update and tool_end: the tool call's id; on a subagent's start, end or a step of its run: the main conversation's call that started the run
	Blocked    string // on "done": the reason a UserPromptSubmit/Expansion hook rejected the prompt
	// Interrupted marks the "error" ending a turn whose context was cancelled.
	Interrupted bool
	// OutsideTurns marks a subagent's frame no turn owns, though it may drain through one, so it carries no turn's id.
	OutsideTurns bool
	// Pastes describe the placeholders in a "user_note" event's Content.
	Pastes   []serverapi.PasteView
	Decision *serverapi.ToolDecision // on "decision" and "subagent_decision": who answered an approval, or a review starting
	TurnEnd  *serverapi.TurnEnd      // on the "done" or "error" ending a main-conversation turn: the line it ends with
	ResumeAt *time.Time              // on a "usage_limit_wait" that starts a wait: when the limit resets
	// Replies is, on a "chunk" or "reasoning", the assistant messages the conversation held when it streamed: the reply it belongs to is the next.
	Replies int64
	// InReply marks a tool_start or tool_end sent before its reply was saved; Replies then counts as on a chunk.
	InReply bool
	// Recorded marks a "notice" or "warning" the session's history also holds.
	Recorded bool
	// SignedOut names the backend whose account was signed out on the "error" ending a main-conversation turn that failed for it, its prompt unread.
	SignedOut string
}

// beginTurn chains this turn onto the per-agent turn queue so turns on the same
// agent never overlap (they share a.messages/a.usage). It returns the previous
// turn's done channel — wait on it before running — and a release func to call
// when this turn finishes. The chain is set up synchronously so a rapid second
// caller observes the updated turnDone.
func (a *Agent) beginTurn() (prev <-chan struct{}, release func()) {
	a.turnMu.Lock()
	prev = a.turnDone
	done := make(chan struct{})
	a.turnDone = done
	a.turnMu.Unlock()
	return prev, func() { a.releaseTurnSlot(done) }
}

// tryBeginTurn claims the turn slot only when no turn is currently running, for a
// caller that must reject rather than queue (/compact). On success it installs
// this turn on the queue exactly like beginTurn,
// so a rapid follow-up chains behind it, and returns its release. On a busy slot it
// returns ok=false WITHOUT touching turnDone: installing then releasing a node we
// never waited on would drop the live turn from the chain and let the next caller
// run concurrently with it.
func (a *Agent) tryBeginTurn() (release func(), ok bool) {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	if a.turnActiveLocked() {
		return nil, false
	}
	done := make(chan struct{})
	a.turnDone = done
	return func() { a.releaseTurnSlot(done) }, true
}

// hasTool reports whether the agent's registry currently offers a tool.
func (a *Agent) hasTool(name string) bool {
	return a.currentTools().has(name)
}

// turnActive reports whether a turn is currently running on this agent.
func (a *Agent) turnActive() bool {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	return a.turnActiveLocked()
}

func (a *Agent) turnActiveLocked() bool {
	if a.turnDone == nil {
		return false
	}
	select {
	case <-a.turnDone:
		return false
	default:
		return true
	}
}

// busy reports whether this agent, or any child it still owns, is mid-turn or
// holding a completed child result that has yet to be delivered. A detached
// subagent outlives the turn that spawned it, so an idle main turn alone does
// not mean the session can be torn down.
func (a *Agent) busy() bool {
	a.subagentsMu.Lock()
	busy := len(a.backgroundRuns) != 0 || a.pendingSubagentWorkLocked()
	a.subagentsMu.Unlock()
	return busy || !a.turnsSettled()
}

// A filed wait is busy for eviction, but can move with its session until claimed for resume.
func (a *Agent) readyForHandoff() bool {
	waiting, ok := a.waitingSubagents()
	return ok && len(waiting) == 0 && !a.turnActive()
}

// waitingSubagents lists the background subagents waiting out a usage limit or an outage, and reports whether, beside the main turn, those waits are all that is at work.
func (a *Agent) waitingSubagents() ([]*Agent, bool) {
	if a.hasPendingNotes() || a.shellTasks.tiedToDaemon() {
		return nil, false
	}
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	if a.pendingSubagentWorkLocked() || len(a.detachedCalls) != 0 || len(a.promptedCancels) != 0 {
		return nil, false
	}
	var waiting []*Agent
	for id := range a.backgroundRuns {
		child := a.subagents[id]
		if child == nil || child.hasPendingNotes() || child.taskWaitNeedsLocalState() {
			return nil, false
		}
		if wait, ok := a.taskWaits[id]; ok {
			if wait.claimed || child.turnActive() {
				return nil, false
			}
			continue
		}
		if !child.turnActive() || !child.subagentWaiting.Load() || child.taskBudgetInUse() {
			return nil, false
		}
		waiting = append(waiting, child)
	}
	for id, child := range a.subagents {
		if !a.backgroundRuns[id] && child.turnActive() {
			return nil, false
		}
	}
	return waiting, true
}

// A successor can resolve the same custom name to a different, less restrictive definition.
func (a *Agent) hasCustomTaskType() bool {
	return a.agentType != "" && a.agentType != "fork" && a.agentSource != "built-in"
}

// Teardown may reap an isolated checkout, and child transcripts don't restore skill state or grants.
func (a *Agent) taskWaitNeedsLocalState() bool {
	return a.hasCustomTaskType() || a.taskHasOutput.Load() || a.isolatedChild || a.forkedSkill != "" ||
		len(a.skillRuntime.ActiveRecords()) != 0 || len(a.engine.SkillAllowedTools()) != 0
}

// Recheck at the wait itself: the handoff request can outlast the wait it targeted.
func (a *Agent) handingOffLimitWait() bool {
	return a.limitWaitHandoff.Load() && !a.hasPendingNotes() && (a.parentRoot == nil || !a.taskWaitNeedsLocalState() && !a.taskBudgetInUse())
}

// waitFlag marks a wait with nothing in flight: the main turn's outage wait and any subagent's; the main turn's usage-limit wait is marked by its event.
func (a *Agent) waitFlag(outage bool) *atomic.Bool {
	switch {
	case a.parentRoot != nil:
		return &a.subagentWaiting
	case outage:
		return &a.outageWaiting
	}
	return nil
}

// turnsSettled reports that neither the main conversation nor any child is
// mid-turn. Unlike busy it ignores undelivered results, so a caller that is
// discarding the session anyway (delete) can wait out the writers alone.
func (a *Agent) turnsSettled() bool {
	if a.turnActive() {
		return false
	}
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	children := slices.Collect(maps.Values(root.subagents))
	root.subagentsMu.Unlock()
	for _, child := range children {
		if child.turnActive() {
			return false
		}
	}
	return true
}

// WaitTurnsSettled polls turnsSettled until it holds or the budget lapses,
// reporting whether the writers actually settled.
func (a *Agent) WaitTurnsSettled(d time.Duration) bool {
	deadline := time.Now().Add(d)
	for !a.turnsSettled() {
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
	return true
}

// Steer delivers direction into this agent's running turn, injected at the
// next model-call boundary, and names it for taking back. Reports false when no
// turn was live to take it, so the caller can run a follow-up turn instead.
func (a *Agent) Steer(text string) (id string, delivered bool) {
	return a.steer(userNote{text: text})
}

func (a *Agent) takingDirection() bool {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	return a.turnActiveLocked() || a.betweenTaskTurns.Load()
}

// steer is Steer for direction whose text already expands the session's saved pastes.
func (a *Agent) steer(note userNote) (id string, delivered bool) {
	if !a.takingDirection() {
		return "", false
	}
	// A delivered note joins history at once, so images the model refuses would stay there; a turn of its own rolls them back.
	if supported, known := a.modelVision(); len(note.images) > 0 && known && !supported {
		return "", false
	}
	note = a.queueUserNote(note)
	// The turn can end between the check and the queue; if the note is still
	// unclaimed, pull it back so the caller runs a real follow-up turn rather
	// than reporting a delivery that would never happen.
	if !a.takingDirection() && len(a.withdrawUserNotes([]string{note.id})) > 0 {
		return "", false
	}
	words := note
	words.images = nil
	// Recorded now rather than at delivery, so an approval under review when the person speaks is retried with their words.
	a.noteUserWords(words.message())
	return note.id, true
}

// userNote is direction waiting for the model, named so a window takes back or matches its own message even when another window sent the same text.
// messageId is the id its message will carry, which the retained record of it points at.
// pastes locate the saved pastes already expanded into text.
type userNote struct {
	remote              bool
	id, text, messageId string
	pastes              []pasteRecord
	images              []modelimage.Attachment
}

func (n userNote) message() parallelworks.ChatMessage {
	m := parallelworks.ChatMessage{Role: "user", Content: multimodalContent(n.text, n.images)}
	if n.messageId != "" {
		m.AdditionalProperties = map[string]any{messageIdProperty: n.messageId}
	}
	opensReply(&m, n.messageId)
	markPasteRecords(&m, n.pastes)
	return m
}

// queueUserNote holds direction sent to this agent mid-turn until the next
// clean model-call boundary; undelivered notes lead off the agent's next turn.
func (a *Agent) queueUserNote(note userNote) userNote {
	if a.parentRoot == nil {
		note.messageId = cmp.Or(note.messageId, newMessageId())
	}
	a.notesMu.Lock()
	defer a.notesMu.Unlock()
	// Direction can inform an approval review before the model claims it.
	if note.remote {
		a.engine.SetRemoteTurn(true)
	}
	a.noteSeq++
	note.id = "note-" + strconv.Itoa(a.noteSeq)
	a.pendingNotes = append(a.pendingNotes, note)
	return note
}

// withdrawUserNotes takes back the pending notes named, returning the ids of those the model didn't have yet.
func (a *Agent) withdrawUserNotes(ids []string) []string {
	a.notesMu.Lock()
	var withdrawn, messages []string
	a.pendingNotes = slices.DeleteFunc(a.pendingNotes, func(n userNote) bool {
		if !slices.Contains(ids, n.id) {
			return false
		}
		withdrawn = append(withdrawn, n.id)
		if n.messageId != "" {
			messages = append(messages, n.messageId)
		}
		return true
	})
	if len(a.pendingNotes) == 0 {
		a.sendNowAsked = false
	}
	a.notesMu.Unlock()
	a.forgetRetained(messages)
	return withdrawn
}

// hasPendingNotes reports whether direction queued for this agent is still
// waiting for a turn boundary to deliver it.
func (a *Agent) hasPendingNotes() bool {
	a.notesMu.Lock()
	defer a.notesMu.Unlock()
	return len(a.pendingNotes) > 0
}

func (a *Agent) pendingUserNotes() []userNote {
	a.notesMu.Lock()
	defer a.notesMu.Unlock()
	return slices.Clone(a.pendingNotes)
}

// skipCall is the outcome of a batch call that mustn't start, after a rejection that stopped the turn or a send now.
func (a *Agent) skipCall(stop *toolCallOutcome) (toolCallOutcome, bool) {
	switch {
	case stop != nil:
		return toolCallOutcome{text: stop.text}, true
	case a.sendingNow():
		return toolCallOutcome{text: notRunNote}, true
	}
	return toolCallOutcome{}, false
}

// deliverBetweenRequests hands over what arrived during a request or batch, after its tool results so their pairing holds.
func (a *Agent) deliverBetweenRequests(notes []userNote, emit turnEmitter) {
	a.handOver(a.betweenRequests(notes, emit))
}

// betweenRequests takes what arrived during a request or batch, in the order the model reads it, for handOver to record.
func (a *Agent) betweenRequests(notes []userNote, emit turnEmitter) []handover {
	return slices.Concat(a.subagentHandovers(a.takePendingSubagentResults()), a.noteHandovers(notes, emit), a.takeCommandRecords())
}

// handover is a message the model reads between requests, and what shows it once it joins the conversation.
type handover struct {
	message parallelworks.ChatMessage
	joined  func()
}

func (a *Agent) handOver(handovers []handover) {
	for _, h := range handovers {
		a.appendMessage(h.message)
		if h.joined != nil {
			h.joined()
		}
	}
}

// takePendingNotes claims the notes waiting for the model, so none can be taken back while they're handed over.
func (a *Agent) takePendingNotes() []userNote {
	a.notesMu.Lock()
	defer a.notesMu.Unlock()
	notes := a.pendingNotes
	// Direction that outlived its original turn still runs at its sender's ceiling.
	if slices.ContainsFunc(notes, func(note userNote) bool { return note.remote }) {
		a.engine.SetRemoteTurn(true)
	}
	a.pendingNotes = nil
	a.sendNowAsked = false
	return notes
}

func (a *Agent) deliverPendingUserNotes(emit turnEmitter) int {
	notes := a.takePendingNotes()
	a.deliverUserNotes(notes, emit)
	return len(notes)
}

func (a *Agent) deliverUserNotes(notes []userNote, emit turnEmitter) {
	a.handOver(a.noteHandovers(notes, emit))
}

// noteHandovers are the user's notes, each reported as it joins the conversation, which takes it off the queue a window shows.
func (a *Agent) noteHandovers(notes []userNote, emit turnEmitter) []handover {
	handovers := make([]handover, 0, len(notes))
	for _, n := range notes {
		h := handover{message: n.message()}
		switch {
		// The main session's model marks its own direction to a child; a person's reads (and replays) as their message.
		case a.parentRoot != nil:
			h.joined = func() {
				a.parentRoot.emitSubagent(AgentStreamEvent{Type: "subagent_user_note", ID: a.taskId, Content: n.text, NoteID: n.id})
			}
		case emit.onUserNote != nil:
			h.joined = func() { emit.onUserNote(n) }
		}
		handovers = append(handovers, h)
	}
	return handovers
}

// commandRecord is a slash command's record and the session it was filed in.
type commandRecord struct {
	session string
	message parallelworks.ChatMessage
}

// queueCommandRecord holds a slash-command record until the turn's next clean
// boundary; see RecordCommandOutput. It refuses one whose session /clear has left.
func (a *Agent) queueCommandRecord(r commandRecord) bool {
	a.notesMu.Lock()
	defer a.notesMu.Unlock()
	if r.session != a.SessionId() {
		return false
	}
	a.pendingCommandRecords = append(a.pendingCommandRecords, r)
	return true
}

// commandRecordsDeliveredMsg announces records that reach the conversation only
// at the turn's boundary. It names no window, so every window reseeds.
type commandRecordsDeliveredMsg struct{}

func (a *Agent) deliverPendingCommandRecords() {
	a.handOver(a.takeCommandRecords())
}

// takeCommandRecords takes the slash-command records taken mid-turn; windows reseed once the last joins the conversation.
// One whose session /clear has left goes to that session's file instead.
func (a *Agent) takeCommandRecords() []handover {
	session := a.SessionId()
	a.notesMu.Lock()
	records := a.pendingCommandRecords
	a.pendingCommandRecords = nil
	a.notesMu.Unlock()
	handovers := make([]handover, 0, len(records))
	for _, r := range records {
		if r.session != session {
			a.fileMessage(r.session, r.message)
			continue
		}
		handovers = append(handovers, handover{message: r.message})
	}
	if n := len(handovers); n > 0 {
		handovers[n-1].joined = func() {
			if a.uiSend != nil {
				a.uiSend(commandRecordsDeliveredMsg{})
			}
		}
	}
	return handovers
}

func (a *Agent) RunTurnStreaming(ctx context.Context, userPrompt string, images ...modelimage.Attachment) <-chan any {
	return a.runTurnStreaming(ctx, userPrompt, nil, images)
}

// runTurnStreaming is RunTurnStreaming for a prompt with saved pastes
// expanded into it.
func (a *Agent) runTurnStreaming(ctx context.Context, userPrompt string, pastes []pasteRecord, images []modelimage.Attachment) <-chan any {
	return a.runTurnStreamingForOrigin(ctx, userPrompt, pastes, images, nil)
}

func (a *Agent) runTurnStreamingForOrigin(ctx context.Context, userPrompt string, pastes []pasteRecord, images []modelimage.Attachment, remote *bool) <-chan any {
	ch := make(chan any, 64)

	prevDone, release := a.beginTurn()

	go func() {
		defer close(ch)
		defer release()
		if a.parentRoot != nil {
			// A child idles hibernated between turns; LIFO puts this before
			// release, inside the turn window.
			defer a.hibernate()
		}
		// A turn ending on text reaches no tool batch, so this is the boundary
		// that delivers a record taken while it ran. Deferred, so it lands after
		// recordInterruption has closed the turn's dangling tool calls.
		defer a.deliverPendingCommandRecords()
		if a.onTurnPanic != nil {
			// Registered after the defers above so the recover runs first and
			// they unwind in a non-panicking state: the turn still releases,
			// the channel still closes, and the consumer's drain completes.
			defer func() {
				if r := recover(); r != nil {
					a.onTurnPanic(r)
				}
			}()
		}
		if prevDone != nil {
			<-prevDone
		}
		invocation := a.pendingInvocation(ctx)
		// A queued wire prompt must not change the running child's origin.
		if remote != nil {
			defer a.engine.SetRemoteTurn(a.spawnedRemotely)
			a.engine.SetRemoteTurn(*remote)
		}
		if a.parentRoot == nil {
			a.handedOffWait.Store(nil)
		}
		if a.parentRoot == nil && (userPrompt != "" || len(images) > 0) {
			ctx = withPromptMessageId(ctx, cmp.Or(promptMessageId(ctx), newMessageId()))
			a.holdNotices(promptMessageId(ctx))
			// A panic skips the settling below; nothing may stay held past the turn.
			defer a.releaseNotices(true)
		}
		ctx, _ = a.withTurnWork(ctx)
		// Confirm prompts ride the same channel as tool events so the TUI sees them strictly in order;
		// out-of-band delivery can race ahead of a buffered tool_start and leave the goroutine blocked.
		if a.confirmDangerous != nil {
			a.turnConfirm = turnConfirmFunc(ctx, ch, a.applyConfirmAnswer)
			defer func() { a.turnConfirm = nil }()
		}
		// Abandon sends on cancellation so a full buffer never parks a sender.
		// sendCtx has its own cancel so teardown can self-unwedge regardless of
		// how the turn ctx is managed.
		sendCtx, cancelSend := context.WithCancel(ctx)
		sendToolUpdate := func(name, args, callID string) {
			select {
			case ch <- AgentStreamEvent{Type: "tool_update", Name: name, Args: args, CallID: callID}:
			case <-sendCtx.Done():
			}
		}
		a.toolUpdateSink.Store(&sendToolUpdate)
		defer a.toolUpdateSink.Store(nil)
		send := func(ev AgentStreamEvent) bool {
			switch {
			case ev.ReplyID != "" || !drawnInReply(ev.Type):
			// No record holds a line nothing filed, as a subagent's own are: a reader draws it where the turn streams.
			case (ev.Type == "notice" || ev.Type == "warning") && !ev.Recorded:
			case ev.Type == "done":
				ev.ReplyID = a.endReply()
			default:
				ev.ReplyID = a.frameReply()
			}
			// Room in the buffer means delivery, cancelled or not: a select
			// with both cases ready picks at random, which dropped the terminal
			// event of an interrupted turn half the time and left every watcher
			// showing it running.
			select {
			case ch <- ev:
				return true
			default:
			}
			select {
			case ch <- ev:
				return true
			case <-sendCtx.Done():
				return false
			}
		}
		// A stop records the prompts it cut short after the turn's context is done, so decisions ride send too.
		sendDecision := func(d serverapi.ToolDecision) { send(AgentStreamEvent{Type: "decision", Decision: &d}) }
		a.decisionSink.Store(&sendDecision)
		defer a.decisionSink.Store(nil)
		// Subagent progress rides the same ordered channel as tool/confirm
		// events; a send aborted by teardown reports false so the emitter can
		// fall back to the out-of-band uiSend path instead of dropping the
		// event. Teardown order (LIFO): cancelSend aborts any in-flight
		// detached-child emit, THEN setSubagentEmit(nil) waits out the emit
		// mutex, THEN close(ch) — so a blocked emitter can never wedge this
		// goroutine and no emitter can ever send on the closed channel.
		a.setSubagentEmit(func(ev AgentStreamEvent) bool {
			select {
			case ch <- ev:
				return true
			case <-sendCtx.Done():
				return false
			}
		})
		defer a.setSubagentEmit(nil)
		defer cancelSend()
		emit := turnEmitter{
			onChunk: func(chunk string) {
				send(AgentStreamEvent{Type: "chunk", Content: chunk, Replies: a.replies.Load()})
			},
			onUserNote: func(note userNote) {
				send(a.userNoteEvent(note))
			},
			onPromptRead: func() {
				send(AgentStreamEvent{Type: serverapi.EventPromptRead})
			},
			onReasoning: func(chunk string) {
				send(AgentStreamEvent{Type: "reasoning", Content: chunk, Replies: a.replies.Load()})
			},
			onNotice: func(notice string) {
				send(a.turnNotice("notice", notice))
			},
			onRetract: func(string) bool {
				// The session drops its own in-flight message, so the text it
				// already showed need not ride along.
				return send(AgentStreamEvent{Type: "retract"})
			},
			onWarning: func(warning string) {
				send(a.turnNotice("warning", warning))
			},
			onUsageLimit: func(resumeAt time.Time) {
				ev := AgentStreamEvent{Type: serverapi.EventUsageLimitWait}
				if !resumeAt.IsZero() {
					ev.Content, ev.ResumeAt = "Waiting for usage limit reset", &resumeAt
				}
				send(ev)
			},
			onToolStart: func(name, args, callID string) {
				// Resolved here, not in the TUI: the event only has to reach a buffered
				// channel, which this turn's own write outruns, and a deletion's hunk can
				// only be found while the file is still pre-edit.
				send(AgentStreamEvent{Type: "tool_start", Name: name, Args: args, CallID: callID, StartLine: serverapi.DiffStartLine(a.cwd(), name, args)})
			},
			onToolStartInReply: func(name, args, callID string) {
				send(AgentStreamEvent{Type: "tool_start", Name: name, Args: args, CallID: callID, StartLine: serverapi.DiffStartLine(a.cwd(), name, args), InReply: true, Replies: a.replies.Load()})
			},
			onToolImages: func(callID string, images []modelimage.Attachment) {
				if previews := imagePreviews(images); len(previews) > 0 {
					send(AgentStreamEvent{Type: serverapi.EventImages, Images: previews, CallID: callID})
				}
			},
			onToolEnd: func(name, _, callID, result string, isError bool) {
				send(AgentStreamEvent{Type: "tool_end", Name: name, Result: result, IsError: isError, CallID: callID})
			},
			onToolEndInReply: func(name, _, callID, result string, isError bool) {
				send(AgentStreamEvent{Type: "tool_end", Name: name, Result: result, IsError: isError, CallID: callID, InReply: true, Replies: a.replies.Load()})
			},
		}
		content, err := a.runTurn(ctx, userPrompt, pastes, emit, images)
		// A hook-blocked prompt ends the turn cleanly interactively (the notice
		// already fired); the reason rides the done event so a wire client's
		// one-shot mode can still exit non-zero on it.
		blockedReason := ""
		if blocked, ok := errors.AsType[promptBlockedError](err); ok {
			err = nil
			content = ""
			blockedReason = blocked.reason
		}
		if err == nil {
			a.releaseNotices(true)
		}
		ctx = withoutResumedLimitWait(ctx)
		// Direction queued mid-turn (the user steering this session, or a task_id
		// follow-up to a child) is drained only at a model-call boundary; a turn
		// whose last response was text would otherwise strand it until the next
		// prompt. Mirrors runChildTurn's continuation loop.
		for err == nil && !a.turnHitLimit && a.hasPendingNotes() {
			var more string
			more, err = a.runTurn(ctx, "", nil, emit, nil)
			// The main session's UserPromptSubmit hook sees this promptless
			// continuation too; a block there does not fail the answered turn.
			if _, blocked := errors.AsType[promptBlockedError](err); blocked {
				err = nil
				break
			}
			if s := strings.TrimSpace(more); s != "" {
				if strings.TrimSpace(content) == "" {
					content = more
				} else {
					content += "\n\n" + more
				}
			}
		}
		// The TUI stops reading this channel after the terminal event; route
		// subagent events out-of-band from here so none are lost in teardown.
		a.setSubagentEmit(nil)
		if handoff, ok := errors.AsType[*waitHandoff](err); ok {
			// The turn goes on in the next daemon, so it ends here with no line of its own.
			a.handedOffWait.Store(handoff)
			a.releaseNotices(true)
			send(AgentStreamEvent{Type: "done", Iters: a.iterations})
			return
		}
		if err != nil {
			// Record an interruption marker so the next prompt starts fresh; a prompt handed back left nothing to mark.
			interrupted := ctx.Err() != nil
			switch {
			case interrupted && a.promptDropped:
				a.recordStoppedSchedule(ctx, userPrompt, pastes, images)
			case interrupted:
				a.recordInterruptionForTurn(ctx, terminalTurnId(ctx))
			default:
				a.recordTurnError(ctx, userPrompt, invocation, pastes, images, err)
			}
			a.releaseNotices(!a.promptDropped)
			signedOut := ""
			if !interrupted && a.promptDropped {
				signedOut = signedOutBackend(err)
			}
			closing := a.withTurnEnd(AgentStreamEvent{Type: "error", Content: turnErrorText(err), Interrupted: interrupted, SignedOut: signedOut})
			// A prompt handed back takes its turn's stop with it, which a reader removes along with the prompt.
			if a.promptDropped {
				closing.ReplyID = promptMessageId(ctx)
			}
			send(closing)
			return
		}
		send(a.withTurnEnd(AgentStreamEvent{Type: "done", Content: content, Iters: a.iterations, Blocked: blockedReason}))
	}()

	return ch
}

// recordInterruption closes dangling tool calls (interrupt can land before the tool loop records results) then appends the interruption marker.
func (a *Agent) recordInterruption() {
	a.recordStop(serverapi.UserInterruptedTool, serverapi.InterruptedMarker, "")
}

// recordInterruptionForTurn records the stop that ended ctx's turn, naming the user only when no turnstop.Reason says otherwise.
func (a *Agent) recordInterruptionForTurn(ctx context.Context, turnId string) {
	if reason, ok := turnstop.Because(ctx); ok {
		a.recordInterruptionReason(reason, turnId)
		return
	}
	a.recordStop(serverapi.UserInterruptedTool, serverapi.InterruptedMarker, turnId)
}

// recordInterruptionReason records a stop the user did not make, such as a task's expired deadline.
func (a *Agent) recordInterruptionReason(reason, turnId string) {
	a.recordStop(turnstop.Reason(reason).Unfinished, reasonMarker(reason), turnId)
}

func reasonMarker(reason string) string { return "[Request interrupted " + reason + ".]" }

// interruptionMarker is the marker recordInterruptionForTurn files for ctx's stop.
func interruptionMarker(ctx context.Context) string {
	if reason, ok := turnstop.Because(ctx); ok {
		return reasonMarker(reason)
	}
	return serverapi.InterruptedMarker
}

func (a *Agent) recordStop(toolResult func(name string) string, marker, turnId string) {
	a.messagesMu.Lock()
	a.wakeLocked()
	// Only the stopped exchange's calls: providers reject a result appended far from an older call's tool_use.
	start := len(a.messages)
	for start > 0 && (a.messages[start-1].Role == "assistant" || a.messages[start-1].Role == "tool") {
		start--
	}
	pending := map[string]parallelworks.ToolCall{}
	var order []string
	for _, message := range a.messages[start:] {
		for _, call := range message.ToolCalls {
			id := toolUseID(call)
			pending[id] = call
			order = append(order, id)
		}
		if message.ToolCallID != nil {
			delete(pending, *message.ToolCallID)
		}
	}
	a.messagesMu.Unlock()
	for _, id := range order {
		call, found := pending[id]
		if !found {
			continue
		}
		delete(pending, id)
		result := parallelworks.ChatMessage{
			Role:       "tool",
			Content:    toolResult(call.Function.Name),
			ToolCallID: call.ID,
		}
		setMessageProperty(&result, "claude_tool_error", true)
		a.appendMessage(result)
	}
	message := parallelworks.ChatMessage{Role: "assistant", Content: marker}
	markTerminalTurn(&message, turnId)
	a.appendMessage(message)
}

func (a *Agent) appendMessage(msg parallelworks.ChatMessage) string {
	msg, session := a.rememberMessage(msg)
	a.fileMessage(session, msg)
	return messageReplyId(msg)
}

// rememberMessage adds a message to the conversation, named for the reply it joins, and returns it with the session that conversation is.
func (a *Agent) rememberMessage(msg parallelworks.ChatMessage) (joined parallelworks.ChatMessage, session string) {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	a.joinReplyLocked(&msg)
	a.messages = append(a.messages, msg)
	if msg.Role == "assistant" {
		a.replies.Add(1)
	}
	return msg, a.SessionId()
}

// fileMessage writes a message to the file of session, whose conversation it joined, which /clear can have left since.
func (a *Agent) fileMessage(session string, msg parallelworks.ChatMessage) {
	if session != "" && a.ensureHeaderOf(session) {
		_ = AppendMessageAs(session, msg, a.messageAuthor(msg))
	}
}

// writeResult writes a call's result as the call finishes, for a hook reading the file; a result naming no call waits.
// It names the result's reply first, so the file and the conversation it joins later agree on it.
func (a *Agent) writeResult(msg *parallelworks.ChatMessage) bool {
	if a.sessionId == "" || msg.ToolCallID == nil || *msg.ToolCallID == "" {
		return false
	}
	if messageReplyId(*msg) == "" {
		setMessageProperty(msg, replyIdProperty, a.currentReply())
	}
	a.ensureSessionHeader()
	_ = AppendMessageAs(a.sessionId, *msg, a.messageAuthor(*msg))
	return true
}

// persistUserMessage writes a user message that is already in a.messages to the
// session file. runTurn holds the message out of the file until the model
// accepts it (so a rejected image leaves nothing behind), then calls this.
func (a *Agent) persistUserMessage(msg parallelworks.ChatMessage) {
	if a.sessionId != "" {
		a.ensureSessionHeader()
		a.recordProjectInstructions()
		marker := skillActivationMessageMarker(msg)
		if marker != "" {
			_ = appendSkillMessageAs(
				a.sessionId, msg, marker, skillInvocationMessageText(msg), a.messageAuthor(msg),
			)
			return
		}
		_ = AppendMessageAs(a.sessionId, msg, a.messageAuthor(msg))
	}
}

// messageAuthor attributes a user-role message to the authenticated person
// unless the harness or the main session's model wrote it.
func (a *Agent) messageAuthor(msg parallelworks.ChatMessage) string {
	if msg.Role != "user" || isSyntheticUserMessage(chatcontent.Text(msg.Content)) {
		return ""
	}
	return a.Username()
}

// Username returns the authenticated platform username once FetchUsername has
// resolved it; empty until then. Children answer with the session root's, so
// one fetch covers every window.
func (a *Agent) Username() string {
	a.usernameMu.Lock()
	u := a.username
	a.usernameMu.Unlock()
	if u == "" && a.parentRoot != nil {
		return a.parentRoot.Username()
	}
	return u
}

// userSubjectPrefix must match the platform's jwt.UserSubjectPrefix, which starts a user's whoami subject.
const userSubjectPrefix = "user"

// FetchUsername resolves and caches the authenticated username via the whoami
// endpoint; once one is cached it does nothing.
func (a *Agent) FetchUsername(ctx context.Context) {
	if a.Username() != "" {
		return
	}
	client := a.currentClient()
	if client == nil {
		return
	}
	whoami, err := client.GetWhoami(ctx)
	if err != nil || whoami == nil {
		return
	}
	a.usernameMu.Lock()
	a.username = strings.TrimPrefix(*whoami, userSubjectPrefix+":")
	a.usernameMu.Unlock()
}

// confirmRequestMsg asks the daemon to approve a command; a subagent's names itself in Session, Agent and Mode.
type confirmRequestMsg struct {
	Tool    string
	Command string
	Reason  string
	Result  chan<- approval.Answer
	Session string
	Agent   string
	Mode    string
	CallId  string
	Done    <-chan struct{}
	// Call is the asking call's context, whose end withdraws the prompt; unlike Done it leaves an interrupt to resolve the prompt too.
	Call context.Context
	// Taken closes once the daemon holds the prompt, which it then always answers on Result.
	Taken chan struct{}
}

// turnConfirmFunc routes confirm requests through the turn channel with cancellation on both send and reply.
// A prompt lasts only as long as its call, so a call a sibling's stop cut withdraws the prompt it waits at.
func turnConfirmFunc(ctx context.Context, events chan<- any, remember func(ctx context.Context, command, reason string, r approval.Answer)) approval.ConfirmFunc {
	return func(callCtx context.Context, tool, command, reason string) approval.Answer {
		resp, taken := make(chan approval.Answer, 1), make(chan struct{})
		select {
		case events <- confirmRequestMsg{Tool: tool, Command: command, Reason: reason, CallId: approval.ToolCallID(callCtx), Result: resp, Call: callCtx, Taken: taken}:
		case <-ctx.Done():
			return turnStopped(ctx)
		case <-callCtx.Done():
			return approval.Answer{}
		}
		var r approval.Answer
		select {
		case r = <-resp:
		case <-ctx.Done():
			r = answerOnceStopped(resp, taken)
		case <-callCtx.Done():
			r = answerOnceStopped(resp, taken)
		}
		// The daemon answers a prompt it took down with its call; that answer is no person's decision.
		if errors.Is(context.Cause(callCtx), turnstop.ErrCallWithdrawn) {
			return approval.Answer{}
		}
		if r.Withdrawn && r.Stopped == "" {
			r.Stopped = turnStopped(ctx).Stopped
		}
		remember(callCtx, command, reason, r)
		return r
	}
}

// answerOnceStopped is a stopped prompt's answer: the daemon's, a person's if one landed first, once the daemon holds it.
func answerOnceStopped(resp <-chan approval.Answer, taken <-chan struct{}) approval.Answer {
	select {
	case <-taken:
		return <-resp
	default:
		return approval.Answer{Withdrawn: true}
	}
}

// turnStopped carries the turn's stop reason, which the call's context can't give yet: the turn's is done before its cancel reaches the call's.
func turnStopped(ctx context.Context) approval.Answer {
	reason, _ := turnstop.Because(ctx)
	return approval.Answer{Stopped: reason}
}

func (a *Agent) applyConfirmAnswer(ctx context.Context, command, reason string, r approval.Answer) {
	if r.Unattended {
		return
	}
	if r.Withdrawn {
		a.recordDecision(ctx, approval.StoppedDecision(command))
		return
	}
	if r.Allowed && r.AllowDir {
		a.ApprovePathsFromCommand(command, reason)
	}
	saved := a.approveRules(ctx, command, reason, r)
	a.recordDecision(ctx, approval.PersonDecision(command, r, saved))
}

// approveRules saves the allow rules an approval carried, reporting whether they were.
func (a *Agent) approveRules(ctx context.Context, command, reason string, r approval.Answer) bool {
	rules := r.AllowRules
	if !r.Allowed || len(rules) == 0 || !permissions.RuleConfirmReason(reason) {
		return false
	}
	root := a.subagentRoot()
	if err := permissions.CheckRulesForCommand(rules, command); err != nil {
		root.queueHookNotices("allow rules were not saved: " + err.Error())
		return false
	}
	for _, rule := range rules {
		if slices.ContainsFunc(root.PermissionRules(), func(r permissions.Rule) bool { return r.Kind == permissions.KindAllow && r.Raw == rule }) {
			continue
		}
		if err := root.AddPermissionRule(ctx, permissions.KindAllow, rule, permissions.SourceLocal); err != nil {
			root.queueHookNotices("allow rule " + rule + " was not saved: " + err.Error())
			return false
		}
	}
	return true
}

func (a *Agent) ApprovePathsFromCommand(command, reason string) {
	if reason != outsideFileConfirmReason {
		return
	}
	tools := a.currentTools()
	if target, kind, ok := parseFileConfirm(command, reason); ok {
		tools.access.grant(kind, target)
		if notify := a.subagentRoot().onDirsChanged; notify != nil {
			notify()
		}
	}
}

// ensureSessionHeader creates the session file before its first entry; nothing
// is persisted at startup so launches where nothing is sent leave no session behind.
func (a *Agent) ensureSessionHeader() { a.ensureHeaderOf(a.SessionId()) }

// ensureHeaderOf is ensureSessionHeader for the session a caller is about to write to. False is one /clear has left
// without a file: its header is gone, and a line would leave the file without one.
func (a *Agent) ensureHeaderOf(session string) bool {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	if session == a.sessionId && a.headerSaved {
		return true
	}
	exists, err := sessionFileExists(session)
	if session != a.sessionId {
		return exists
	}
	switch {
	case err != nil:
	case exists:
		a.headerSaved = true
	default:
		_ = a.saveHeaderLocked()
	}
	return true
}

// saveHeader persists the current header and records that the file now exists.
func (a *Agent) saveHeader() error {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	return a.saveHeaderLocked()
}

// saveHeaderOf is saveHeader for a session /clear can have left, whose header is no longer this agent's to write.
func (a *Agent) saveHeaderOf(session string) {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	if session != "" && session == a.sessionId {
		_ = a.saveHeaderLocked()
	}
}

// updateSessionHeader changes the in-memory header and persists it, for the
// fields a turn does not own (the /goal condition). A header that has never
// been written stays in memory: the first write carries the change along, so a
// session where nothing was sent still leaves no file behind.
func (a *Agent) updateSessionHeader(mutate func(*Session)) {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	mutate(a.sessionHeaderLocked())
	if a.headerSaved {
		_ = a.saveHeaderLocked()
	}
}

// setSessionCrons persists the scheduled tasks, leaving the in-memory header
// untouched when the save fails so a task that never reached disk cannot be
// written out by an unrelated header save later.
func (a *Agent) setSessionCrons(jobs []SessionCron) error {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	header := a.sessionHeaderLocked()
	previous := header.Crons
	header.Crons = jobs
	if !a.headerSaved {
		return nil
	}
	if err := a.saveHeaderLocked(); err != nil {
		header.Crons = previous
		return err
	}
	return nil
}

// mutateSessionHeader is updateSessionHeader for a caller that reports the save
// error and saves whether or not the file exists yet. The mutation and the save
// share one critical section: a header handed out and edited afterwards would
// race the marshal of a concurrent write.
func (a *Agent) mutateSessionHeader(mutate func(*Session) error) error {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	return mutate(a.sessionHeaderLocked())
}

func (a *Agent) saveHeaderLocked() error {
	if err := SaveSession(a.sessionHeaderLocked()); err != nil {
		return err
	}
	a.headerSaved = true
	return nil
}

// saveHeaderPreservingUpdatedAt is saveHeader for writes that persist state
// without the user having touched the session — idle eviction — so the
// timestamp `--resume latest` and the listing sort on still reflects real
// activity rather than the daemon's housekeeping.
func (a *Agent) saveHeaderPreservingUpdatedAt() error {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	return a.saveHeaderPreservingUpdatedAtLocked()
}

func (a *Agent) saveHeaderPreservingUpdatedAtLocked() error {
	var prev time.Time
	if a.session != nil {
		prev = a.session.UpdatedAt
	}
	header := a.sessionHeaderLocked()
	if !prev.IsZero() {
		header.UpdatedAt, header.Context.At = prev, prev
	}
	if err := SaveSession(header); err != nil {
		return err
	}
	a.headerSaved = true
	return nil
}

// sessionHeaderLocked is the single source for header writes: headers are
// append-only and last-write-wins on load, so every save must carry all fields
// or it would clobber Name/CreatedAt written by an earlier one.
func (a *Agent) sessionHeaderLocked() *Session {
	if a.session == nil {
		if s, _, _, err := LoadSession(a.sessionId); err == nil {
			a.session = s
			a.adoptLabels(s)
		} else {
			a.session = &Session{Id: a.sessionId, UsageVersion: 1}
		}
	}
	a.session.Id = a.sessionId
	a.session.Name, a.session.AutoName = a.sessionLabels()
	a.session.Model = a.Model()
	a.session.ClaudeAccount = a.ClaudeAccount()
	a.session.AntigravityAccount = a.AntigravityAccount()
	a.session.Workspace = a.workspace
	a.session.Worktree = a.worktreeRecord()
	a.session.NoTools = a.disableToolsCfg
	a.session.Notebook = a.notebook
	a.session.MainAgent = a.mainAgent
	a.session.AgentsJSON = a.agentsJSON
	if a.engine != nil {
		a.session.PermissionMode = a.PermissionModeString()
	}
	a.session.Effort = a.Effort()
	a.session.Allocation = a.Allocation()
	a.session.RemoteControl = a.RemoteControl()
	if owner := a.Owner(); owner != "" {
		a.session.Owner = owner
	}
	if a.session.CreatedAt.IsZero() {
		a.session.CreatedAt = time.Now()
	}
	a.session.UpdatedAt = time.Now()
	if a.usage != nil {
		a.session.Context = SessionContext{ContextUsage: a.contextUsage(a.usage.Report()), At: a.session.UpdatedAt}
	}
	return a.session
}

// Owner is the platform identity the session was created under; SetOwner
// re-stamps it, which only an explicit in-session /auth does.
func (a *Agent) Owner() string {
	a.ownerMu.Lock()
	defer a.ownerMu.Unlock()
	return a.owner
}

func (a *Agent) SetOwner(owner string) {
	a.ownerMu.Lock()
	a.owner = owner
	a.ownerMu.Unlock()
}

// SeedSessionHeader adopts an already-loaded header so later saves don't re-read
// it from disk; the file is known to exist, so the header is marked saved.
func (a *Agent) SeedSessionHeader(session *Session) {
	a.headerMu.Lock()
	// Under headerMu: a header save landing between the two would stamp the
	// seeded header with this agent's stale labels and persist a blank name.
	a.adoptLabels(session)
	a.session = session
	a.headerSaved = true
	a.headerMu.Unlock()
	a.messagesMu.Lock()
	a.displayHistory = slices.Clone(session.displayHistory)
	a.messagesMu.Unlock()
	// The plan file is part of the conversation's identity: adopting a header
	// without it leaves the session planning into whatever path this process
	// assigned before it knew which conversation it had.
	a.adoptPlanFile(session.PlanPath)
	// Every path that adopts a saved conversation lands here, so this is where a
	// goal left running when the session ended comes back.
	a.restoreGoal(session.Goal)
}

// headerPlanPath reads the plan file an in-memory header records, reporting
// false when there is no header yet: a conversation with nothing in it must not
// have one written just to correct a path.
func (a *Agent) headerPlanPath() (string, bool) {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	if a.session == nil {
		return "", false
	}
	return a.session.PlanPath, true
}

// WaitForTurn blocks until any in-flight turn goroutine has finished. A slash
// command that mutates session state must call this first: after an interrupt
// the TUI returns to ready while the turn goroutine is still draining, and its
// trailing writes (the interruption marker) would otherwise land in whatever
// session the command switched to.
func (a *Agent) WaitForTurn() {
	a.turnMu.Lock()
	done := a.turnDone
	a.turnMu.Unlock()
	if done != nil {
		<-done
	}
}

// WaitForTurnTimeout is WaitForTurn with a deadline, reporting whether the turn
// finished. Session close uses it so a child turn whose only canceler is a gone
// TUI window (a switcher-started turn) can't hang the process on exit.
func (a *Agent) WaitForTurnTimeout(d time.Duration) bool {
	a.turnMu.Lock()
	done := a.turnDone
	a.turnMu.Unlock()
	if done == nil {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// windDownForSwitch stops this conversation's children ahead of a session
// switch (/clear). StopAllSubagents cancels them while the registry is still
// populated, so the settle wait actually covers them; ClearSubagents, which
// nils the registry, would otherwise make the wait a no-op and let a detached
// child keep writing the outgoing transcript after the switch commits.
func (a *Agent) windDownForSwitch(ctx context.Context) error {
	a.StopAllSubagents()
	if !a.WaitTurnsSettled(dropSettleWait) {
		return errSwitchWritersBusy
	}
	a.ClearSubagents(ctx)
	return nil
}

// errSwitchWritersBusy reports that a session switch (/clear, resume) could not
// finish because a background task was still writing the outgoing transcript.
var errSwitchWritersBusy = errors.New("a background task is still writing; try again or stop it first")

// switchSession points the agent and every store keyed by its session at id; the usage tracker resets apart, as it also clears the counters.
func (a *Agent) switchSession(id string) {
	a.headerMu.Lock()
	a.setSessionIdLocked(id)
	a.headerMu.Unlock()
	a.checkpoints.setSession(id)
	a.skillRuntime.SetSessionID(id)
}

// setSessionIdLocked changes the id under headerMu and labelMu both: a naming
// request still in flight reads it under one or the other.
func (a *Agent) setSessionIdLocked(id string) {
	a.labelMu.Lock()
	a.sessionId = id
	a.labelMu.Unlock()
}

// startFreshSession is switchSession for a conversation that begins empty. The
// id, the labels and the header change as one: a header write landing between
// them would file the conversation left behind under the id that replaced it,
// for the new one to load as its own. A message that joined since the old one was
// emptied is in its file, so it goes too.
func (a *Agent) startFreshSession(id string) {
	a.headerMu.Lock()
	a.messagesMu.Lock()
	a.setSessionIdLocked(id)
	system := len(a.messages) - len(dropLeadingSystem(a.messages))
	a.messages = a.messages[:system:system]
	a.displayHistory = nil
	a.messagesMu.Unlock()
	a.resetLabels()
	a.session = nil
	a.headerSaved = false
	a.headerMu.Unlock()
	// Now rather than at the next turn: the session left can be opened again, or in use elsewhere, before that.
	a.deliverPendingCommandRecords()
	a.checkpoints.setSession(id)
	a.skillRuntime.SetSessionID(id)
}

// ResumeLoadedSession adopts an already-loaded session and its messages, so a
// caller that just read the file (e.g. the resume path) doesn't parse it twice.
func (a *Agent) ResumeLoadedSession(ctx context.Context, session *Session, messages []parallelworks.ChatMessage, activations []skilldef.Activation) {
	a.resumeLoadedSession(ctx, session, messages, activations, nil)
}

func (a *Agent) resumeLoadedSession(ctx context.Context, session *Session, messages []parallelworks.ChatMessage, activations []skilldef.Activation, waits []handedOffTaskWait) {
	a.WaitForTurn()
	a.engine.ResetSkillAllowedTools()
	skills := a.skillsSnapshot()
	messages = sanitizeInactiveSkillMessages(messages, activations, skills)
	a.skillRuntime.RestoreActive(activations, skills, messages)
	// Adopting another conversation abandons this one's children; a surviving
	// background child would deliver its result into the resumed session.
	a.ClearSubagents(ctx)
	a.switchSession(session.Id)
	a.restoreDecisions(session)
	a.restoreProjectInstructions(session)
	a.restoreRepositoryBaseline(session)
	// Ahead of the header and the children: a header save would drop the record, and a child revives where the session works.
	a.restoreWorktree(ctx, session.Worktree)
	// Restart the adopted session's retention clock: nothing else writes the
	// file until the first new turn, and a sweep must not see a stale mtime.
	TouchSession(session.Id)
	// Before the header is adopted: seeding restores a standing goal, whose token
	// baseline is a snapshot of these counters.
	a.usage.resetForSession(session.Id)
	a.usage.restoreUsage(session, true)
	a.sessionClock.reset(session.Id)
	a.sessionClock.restore(session)
	a.setClaudeAccount(session.ClaudeAccount)
	a.setAntigravityAccount(session.AntigravityAccount)
	if session.Model != "" {
		a.SetModel(session.Model)
	}
	a.SeedSessionHeader(session)
	a.repoBaseline.Capture(a.cwd()) // A legacy session may have no recorded baseline.
	a.setToolsDisabled(a.disableToolsCfg)
	sys := parallelworks.ChatMessage{Role: "system", Content: buildSystemPrompt(ctx, a.projectInstructions(ctx, a.cwd()), a.cwd(), a.engine.Mode(), a.planPathForPrompt(), a.currentTools(), skills, a.ToolsEffectivelyDisabled()) + a.promptSuffix()}
	a.messagesMu.Lock()
	a.messages = append([]parallelworks.ChatMessage{sys}, messages...)
	a.messagesMu.Unlock()
	a.restoreRetained(messages)
	a.historyReplaced()
	a.unsentShellRecord.Store(false)
	a.refreshLiveContextEstimate()
	a.rehydrateSubagents(ctx, waits...)
	a.restoreGoal(session.Goal)
}

func (a *Agent) RewindCheckpoints() []serverapi.RewindCheckpoint {
	return a.rewindCheckpoints(true)
}

func (a *Agent) rewindCheckpoints(timelines bool) []serverapi.RewindCheckpoint {
	checkpoints := a.checkpoints.list(a.rewindableMessages())
	out := make([]serverapi.RewindCheckpoint, len(checkpoints))
	for i, cp := range checkpoints {
		out[i] = serverapi.RewindCheckpoint{ID: cp.ID, Prompt: cp.Prompt, CreatedAt: cp.CreatedAt, HasChanges: cp.HasChanges, Summarized: cp.Summarized}
	}
	if timelines {
		out = append(out, a.checkpoints.timelines()...)
	}
	return out
}

func (a *Agent) Rewind(ctx context.Context, checkpointID string, mode serverapi.RewindMode) (serverapi.RewindResponse, error) {
	return a.rewindForOrigin(ctx, serverapi.RewindRequest{CheckpointId: checkpointID, Mode: mode}, false, true)
}

// references says the client takes the answer's Typed and Pastes; without them, a paste saved for the answer would go unused.
func (a *Agent) rewindForOrigin(ctx context.Context, request serverapi.RewindRequest, remote, references bool) (serverapi.RewindResponse, error) {
	checkpointID, mode := request.CheckpointId, request.Mode
	remoteRules := remote || request.Revision != ""
	a.messagesMu.Lock()
	a.wakeLocked()
	messages := slices.Clone(a.messages)
	display := slices.Clone(a.displayHistory)
	a.messagesMu.Unlock()
	if remoteRules && mode != serverapi.RewindConversation && remoteCantEdit(a.engine.Mode()) {
		return serverapi.RewindResponse{}, errRewindReadOnly()
	}
	transcript, err := readFullTranscript(a.sessionId)
	if err != nil {
		return serverapi.RewindResponse{}, err
	}
	outgoing := a.captureTimeline(transcript, messages, display)
	if mode != serverapi.RewindCode && a.sessionId != "" {
		// Refuse a read-only transcript before replacing files or pruning checkpoints.
		a.ensureSessionHeader()
		path, err := sessionFilePath(a.sessionId)
		if err != nil {
			return serverapi.RewindResponse{}, err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return serverapi.RewindResponse{}, err
		}
		_ = file.Close()
	}
	result := serverapi.RewindResponse{Mode: mode}
	restore := a.preserveRewind(ctx, request, remoteRules, outgoing, &result)
	var restored restoredFiles
	var newMessages []parallelworks.ChatMessage
	var activations []skilldef.Activation
	original := outgoing
	resetHistory := false
	if strings.HasPrefix(checkpointID, timelinePrefix) {
		var incoming *savedTimeline
		incoming, restored, err = a.checkpoints.switchTimeline(checkpointID, mode, restore)
		if err != nil {
			return serverapi.RewindResponse{}, err
		}
		newMessages, display = incoming.conversationAfterSystem(messages)
		activations, original, resetHistory = incoming.Activations, incoming, true
		a.replayRetained(incoming.Retained)
	} else {
		cp := a.checkpoints.find(checkpointID)
		conversation := messages
		if mode != serverapi.RewindCode && cp.turnStart(messages) < 0 {
			if compacted := transcript.compactedTimelineThrough(cp.MessageID); compacted != nil {
				conversation, display = compacted.conversationAfterSystem(messages)
				original, resetHistory = compacted, true
			}
		}
		newMessages, activations, result.Prompt, restored, err = a.checkpoints.rewindWith(checkpointID, mode, conversation, restore)
		if err != nil {
			return serverapi.RewindResponse{}, err
		}
		// A command renamed or removed since its turn would no longer run; what it sent still does, unless a subagent took it and the message holds only a notice.
		// untyped is a prompt the user never typed: what such a command sent, what a prompt hook made of the message, or a schedule's own text.
		untyped := cp.Expanded != "" && (cp.Expanded == result.Prompt || !a.slashInvocationResolves(result.Prompt)) && !isForkedSkillTurnPrompt(cp.Expanded)
		if untyped {
			result.Prompt = cp.Expanded
		}
		if mode != serverapi.RewindCode && cp.MessageID != "" {
			sent := conversation[len(newMessages)]
			// Sent by name, a scheduled skill would run the shell placeholders its arguments hold or complete, which the schedule left as text. A subagent skill that is removed now could be back when the text is sent, so it counts too.
			if messageScheduledRun(sent) != nil && (!a.slashInvocationResolves(result.Prompt) || !slices.Equal(a.shellCommandsOf(result.Prompt), a.scheduledCommandsOf(result.Prompt))) {
				untyped = true
			}
			if untyped {
				sent.AdditionalProperties = maps.Clone(sent.AdditionalProperties)
				delete(sent.AdditionalProperties, skillInvocationMessageProperty)
			}
			result.Typed, result.Pastes = a.retypedPrompt(sent)
			switch {
			case untyped && opensCommand(cmp.Or(result.Typed, result.Prompt)):
				if references {
					refs := cp.TypedRefs
					if result.Prompt != cp.Expanded {
						// What a schedule wrote, without the text of the skill it names, which can name files of its own.
						refs = fileRefsIn(refs, result.Prompt)
					}
					result.Typed, result.Pastes = a.pastedPrompt(result.Prompt, refs)
				}
				result.Prompt = asMessage + result.Prompt
			case untyped && references && cp.TypedRefs != nil && a.attachesMore(result.Prompt, cp.TypedRefs):
				// The text can hold a large paste's label, and then stays as it is if it can't be saved.
				if typed, pastes := a.pastedPrompt(result.Prompt, cp.TypedRefs); typed != "" {
					result.Typed, result.Pastes = typed, pastes
				}
			case result.Typed == "":
			case !remote && (opensCommand(result.Prompt) && !opensCommand(result.Typed) || !slices.Equal(a.shellCommandsOf(result.Typed), a.shellCommandsOf(result.Prompt))):
				// Sent again as text, the pastes would run something; a window that takes no references may still hold them.
				result.Prompt = result.Typed
			case remote && result.Prompt == skillInvocationMessageText(sent) && messagePasteRecords(sent)[0].Offset == pasteNotInText:
				// The web can't tell which paste a bare label names.
				result.Prompt = a.pastedInto(result.Typed, result.Pastes)
			case opensCommand(result.Prompt) && !opensCommand(result.Typed) && !strings.HasPrefix(strings.TrimSpace(result.Prompt), "/*"):
				// Only the web gets here. It sends code that opens with a block comment as a message, where a terminal answers that /* is no command.
				result.Prompt = asMessage + result.Prompt
			}
		}
		if mode != serverapi.RewindCode {
			display = slices.DeleteFunc(display, func(message displayHistoryMessage) bool {
				return message.After > len(dropLeadingSystem(newMessages))
			})
			if resetHistory {
				a.restoreRetainedBefore(newMessages, cp.RetainedOrder)
			} else {
				a.rollbackRetained(newMessages, messages[len(newMessages):], cp.RetainedOrder)
			}
		}
	}
	result.FilesRestored, result.FilesSkipped = restored.count, len(restored.skipped)
	if mode != serverapi.RewindCode {
		a.replaceMessages(newMessages, activations)
		a.messagesMu.Lock()
		a.displayHistory = display
		a.messagesMu.Unlock()
		if runsOnClaudeCode(a.Model()) {
			// A header with no digest would otherwise resume the transcript that still holds the discarded turns.
			a.updateSessionHeader((*Session).clearClaudeRuntime)
		}
		var retained []SessionRetained
		if a.parentRoot == nil {
			retained = a.retained.set()
		}
		marker := SessionCompaction{Summary: rewindCompaction, OriginalCount: len(messages), ResetHistory: resetHistory}
		if err := persistHistory(a.sessionId, a.snapshotTranscript(), marker, activations, original, retained); err != nil {
			return serverapi.RewindResponse{}, err
		}
	}
	return result, nil
}

// ConversationHistory returns the current conversation as display items, omitting the system message.
// A hibernated child answers with a read-only (cached) peek at its session
// file — a view never materializes the buffer; only a turn (wake in runTurn)
// does.
func (a *Agent) ConversationHistory() []serverapi.HistoryItem {
	items, _ := a.historyAfter(0)
	return items
}

// historyAfter is ConversationHistory without its first skip messages, with the replies it holds.
func (a *Agent) historyAfter(skip int) ([]serverapi.HistoryItem, int64) {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	msgs := withSettledCalls(mergeDisplayHistory(a.conversationLocked(), a.displayHistory, skip), a.settledCalls)
	items := messagesToHistory(msgs, a.decisions.snapshot())
	if a.parentRoot != nil {
		// A subagent takes every prompt as words and records none as a command, typed or not.
		for i := range items {
			items[i].Untyped = false
		}
	}
	if p := a.announced; p != nil && !p.held {
		items = append(items, p.item)
	}
	return items, a.replies.Load()
}

// findImage decodes and hashes every image it passes, so it scans a copy
// rather than holding up the turn's appends.
func (a *Agent) findImage(digest string) ([]byte, bool) {
	msgs := a.snapshotTranscript()
	if data, ok := findImage(msgs, digest); ok {
		return data, true
	}
	return a.echoedImages.find(digest)
}

// Compacted reports whether the conversation opens with a compaction summary,
// so what came before it survives only in the transcript.
func (a *Agent) Compacted() bool {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	msgs := dropLeadingSystem(a.conversationLocked())
	return len(msgs) > 0 && isCompactSummaryMessage(msgs[0])
}

func (a *Agent) conversationLocked() []parallelworks.ChatMessage {
	if a.hibernated {
		if msgs := a.hibernatedMessagesLocked(); msgs != nil {
			return msgs
		}
	}
	return a.messages
}

// messagesToHistory maps chat messages to display items; the system message has
// no case and is dropped.
func messagesToHistory(messages []parallelworks.ChatMessage, decisions map[string]serverapi.ToolDecision) []serverapi.HistoryItem {
	var items []serverapi.HistoryItem
	// A tool message names only its call, so its tool comes from the call before it.
	toolNames := map[string]string{}
	for _, msg := range messages {
		items = appendMessageHistory(items, msg, decisions, toolNames)
	}
	return items
}

func appendMessageHistory(items []serverapi.HistoryItem, msg parallelworks.ChatMessage, decisions map[string]serverapi.ToolDecision, toolNames map[string]string) []serverapi.HistoryItem {
	for _, tc := range msg.ToolCalls {
		toolNames[toolUseID(tc)] = tc.Function.Name
	}
	replyId := messageReplyId(msg)
	for _, item := range messageHistory(msg, decisions, toolNames) {
		item.ReplyId = replyId
		items = append(items, item)
	}
	if te := messageTurnEnd(msg); te != nil {
		items = append(items, serverapi.HistoryItem{Kind: "turn_end", TurnEnd: te, ReplyId: replyId})
	}
	if text := messageRecap(msg); text != "" {
		items = append(items, serverapi.HistoryItem{Kind: "recap", Text: text, ReplyId: replyId})
	}
	return items
}

func messageHistory(msg parallelworks.ChatMessage, decisions map[string]serverapi.ToolDecision, toolNames map[string]string) []serverapi.HistoryItem {
	switch kind := messageDisplayKind(msg); kind {
	case "error":
		return []serverapi.HistoryItem{{Kind: "error", Text: chatcontent.Text(msg.Content), TurnId: messageTerminalTurnId(msg)}}
	case "notice", "warning":
		return []serverapi.HistoryItem{{Kind: kind, Text: chatcontent.Text(msg.Content)}}
	}
	switch msg.Role {
	case "user":
		raw := chatcontent.Text(displayMessage(msg).Content)
		if isCompactSummaryMessage(msg) || strings.TrimSpace(raw) == emptyTurnNudge || isInjectedContext(raw) {
			// The loop's own messages and added context, which a live watcher never sees either.
			return nil
		}
		text := skillInvocationMessageText(msg)
		if text == "" {
			text = messageScheduledText(msg)
		}
		if text == "" {
			text = stripFileRefContents(userVisibleText(msg))
		}
		if isSubagentNotice(text) {
			// Delivered subagent results and interim messages aren't the person's words; recorded ! blocks are skipped later.
			return []serverapi.HistoryItem{{Kind: "notice", Text: shownDetachedResult(text)}}
		}
		if item, ok := planViewRecord(text); ok {
			item.PlanBody = planBodyForRecord(item.ToolName, item.Text)
			return []serverapi.HistoryItem{item}
		}
		if item, ok := goalViewRecord(text); ok {
			return []serverapi.HistoryItem{item}
		}
		if item, ok := goalProgressViewRecord(text); ok {
			return []serverapi.HistoryItem{item}
		}
		text, fromMain := splitMainMarker(text)
		return []serverapi.HistoryItem{{Kind: "user", Text: text, FromMain: fromMain, Pastes: userMessagePastes(msg), Images: contentImagePreviews(msg.Content), Scheduled: messageScheduledRun(msg), Untyped: untypedPrompt(msg, text), MessageId: messageId(msg)}}
	case "assistant":
		var items []serverapi.HistoryItem
		if msg.ReasoningContent != nil && strings.TrimSpace(*msg.ReasoningContent) != "" {
			items = append(items, serverapi.HistoryItem{Kind: "thinking", Text: *msg.ReasoningContent, DurationMs: messageReasoningMs(msg)})
		}
		if text := chatcontent.Text(msg.Content); strings.TrimSpace(text) != "" {
			items = append(items, serverapi.HistoryItem{Kind: "assistant", Text: text, TurnId: messageTerminalTurnId(msg)})
		}
		for _, tc := range msg.ToolCalls {
			item := serverapi.HistoryItem{Kind: "tool_call", ToolName: tc.Function.Name, ToolArgs: tc.Function.Arguments, CallId: toolUseID(tc)}
			if dec, ok := decisions[toolUseID(tc)]; ok {
				item.Decision = &dec
			}
			items = append(items, item)
		}
		return items
	case "tool":
		text := chatcontent.Text(msg.Content)
		item := serverapi.HistoryItem{Kind: "tool_result", Images: contentImagePreviews(msg.Content)}
		if msg.ToolCallID != nil {
			text = shownToolResult(toolNames[*msg.ToolCallID], text)
			// A result can finish ahead of an earlier call's, so a client pairs it with its call by id.
			item.CallId = *msg.ToolCallID
		}
		item.Text = text
		return []serverapi.HistoryItem{item}
	}
	return nil
}

// untypedPrompt reports whether text, which history shows for msg, opens a command with no record that the user typed one, as when a prompt hook wrote it. A refused message is recorded as typed, and code that opens with a block comment is sent as words.
func untypedPrompt(msg parallelworks.ChatMessage, text string) bool {
	return messageDisplayKind(msg) == "" && skillInvocationMessageText(msg) == "" && opensCommand(text) && !strings.HasPrefix(strings.TrimSpace(text), "/*")
}

// stripFileRefContents collapses the @file bodies that attachFileRefs inlines
// into a prompt back to the bare @ref the user typed, for transcript display.
// The model still receives the full contents; a.messages is unchanged.
func stripFileRefContents(text string) string {
	before, _, _ := strings.Cut(text, fileRefContentsMarker)
	return before
}

// injectedBlockTags wrap context the harness adds to a turn: the model reads it,
// the person who typed the prompt never wrote it.
var injectedBlockTags = []string{"system-reminder", "hook-context"}

// The harness only ever writes a block as a whole part or behind a blank line,
// so a block the user typed themselves survives.
func cutTrailingInjectedBlocks(text string) string {
	for {
		trimmed := strings.TrimRight(text, " \t\r\n")
		cut, found := "", false
		for _, tag := range injectedBlockTags {
			closing := "</" + tag + ">"
			if !strings.HasSuffix(trimmed, closing) {
				continue
			}
			start := strings.LastIndex(trimmed[:len(trimmed)-len(closing)], "<"+tag+">")
			if start < 0 {
				continue
			}
			if prefix := trimmed[:start]; strings.TrimSpace(prefix) == "" || strings.HasSuffix(prefix, "\n\n") {
				cut, found = prefix, true
				break
			}
		}
		if !found {
			return text
		}
		text = cut
	}
}

// isInjectedContext reports whether text is nothing but injected blocks. Empty
// text is not: an image-only prompt still belongs to the person who sent it.
func isInjectedContext(text string) bool {
	return strings.TrimSpace(text) != "" && strings.TrimSpace(cutTrailingInjectedBlocks(text)) == ""
}

// userVisibleText returns what the person actually typed. Injected blocks get
// their own content part, but a message recorded before that split concatenated
// them onto the prompt, so every part is cut rather than dropped whole.
func userVisibleText(msg parallelworks.ChatMessage) string {
	var b strings.Builder
	for _, p := range chatcontent.TextParts(displayMessage(msg).Content) {
		b.WriteString(cutTrailingInjectedBlocks(p))
	}
	return strings.TrimSpace(b.String())
}

// splitMainMarker strips the main-session authorship marker from a user message
// destined for a child, reporting whether one was present.
func splitMainMarker(text string) (string, bool) {
	for _, marker := range mainAuthoredMarkers {
		if rest, ok := strings.CutPrefix(text, marker); ok {
			return strings.TrimPrefix(rest, "\n"), true
		}
	}
	return text, false
}

// shellShortcutTimeout bounds a `!` shell command; a hung command is killed
// rather than freezing the session indefinitely.
const shellShortcutTimeout = 2 * time.Minute

// userShell is the shell a `!` shortcut runs the user's command in — their login
// shell ($SHELL, e.g. zsh), falling back to bash when it's unset.
func userShell() string {
	if sh := env.Shell(); sh != "" {
		return sh
	}
	return "bash"
}

// shortcutRun is how a `!` command runs: by, when set, ends both the wait for the run ahead and the command; stopped notes a run its time cut off; after sees the output before it is recorded.
type shortcutRun struct {
	shell string
	// owner is set for a `!` the session's owner typed, whose changes to the workspace's repository are theirs.
	owner   bool
	limit   time.Duration
	by      time.Time
	stopped string
	after   func(output string) string
	client  string // the window that may move it to the background; none for ""
	watch   func(tail []string, lines int)
	// A web `!` follows the web turn's sandbox policy; the terminal's is the user's own.
	sandbox     *shellSandbox
	unsandboxed string
}

// terminalShortcut is a `!` typed in client's terminal, which skips the permission engine: typing it is the approval.
func terminalShortcut(client string) shortcutRun {
	return shortcutRun{shell: userShell(), limit: shellShortcutTimeout, client: client, owner: true}
}

// minShortcutTime is the least a run with a deadline starts with; one left less gives up instead.
const minShortcutTime = time.Second

// agentWorkRunning reports a background command, subagent or tool call send now detached of the session still running, which could change the workspace's repository while a `!` runs.
func (a *Agent) agentWorkRunning() bool {
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	runs := len(root.backgroundRuns) + len(root.detachedCalls)
	root.subagentsMu.Unlock()
	return runs > 0 || root.shellTasks != nil && root.shellTasks.Running() > 0
}

const shortcutMovedNote = "Command was moved to the background by the user with ID: %[1]s. Read its output with BashOutput (bash_id %[1]s); you will be notified when it exits."

// shortcutResult is a finished `!` run: whether it joined the conversation, as one whose caller went away doesn't, and the background shell it moved to.
type shortcutResult struct {
	output   string
	recorded bool
	movedTo  string
	replyId  string
}

// MoveToBackground moves every running Bash call to the background, and the running `!` when client is the window that ran it.
func (a *Agent) MoveToBackground(client string) {
	a.shellTasks.askBackground()
	a.moveShortcut(client)
}

// moveShortcut moves the running `!` to the background when client is the window that ran it, reporting whether it did.
func (a *Agent) moveShortcut(client string) bool {
	a.shortcutMu.Lock()
	defer a.shortcutMu.Unlock()
	if client == "" || client != a.shortcutClient || a.shortcutMove == nil {
		return false
	}
	close(a.shortcutMove)
	a.shortcutMove = nil
	return true
}

// shortcutMover lets client move the `!` about to run until done runs.
func (a *Agent) shortcutMover(client string) (moved <-chan struct{}, done func()) {
	ch := make(chan struct{})
	a.shortcutMu.Lock()
	a.shortcutClient, a.shortcutMove = client, ch
	a.shortcutMu.Unlock()
	return ch, func() {
		a.shortcutMu.Lock()
		a.shortcutClient, a.shortcutMove = "", nil
		a.shortcutMu.Unlock()
	}
}

func (a *Agent) runShortcut(ctx context.Context, command string, run shortcutRun) (shortcutResult, error) {
	// Join the turn-serialization protocol: appendMessage is not concurrency-safe,
	// so a later turn or /clear must wait for this command's write, and this
	// command must wait for any prior turn (it can outlive a UI interrupt).
	a.turnMu.Lock()
	prevDone := a.turnDone
	done := make(chan struct{})
	a.turnDone = done
	a.turnMu.Unlock()
	if prevDone != nil {
		var expired <-chan time.Time
		if !run.by.IsZero() {
			timer := time.NewTimer(time.Until(run.by) - minShortcutTime)
			defer timer.Stop()
			expired = timer.C
		}
		select {
		case <-prevDone:
		case <-expired:
			// What queued behind this run still waits for the one ahead of it.
			go func() { <-prevDone; a.releaseTurnSlot(done) }()
			return shortcutResult{}, ErrTurnBusy
		}
	}
	defer a.releaseTurnSlot(done)

	limit := run.limit
	if !run.by.IsZero() {
		limit = time.Until(run.by)
	}
	runCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	// What agent work running beside it changes isn't the user's.
	owned := run.owner && !a.agentWorkRunning()
	var before []gitguard.RepositoryProgram
	if owned {
		_, before = a.repositoryBaseline().Check(a.cwd())
	}
	task := a.shellTasks.newTask(command, "")
	task.remote = !run.owner
	moved, stopMoving := a.shortcutMover(run.client)
	output, cause, err := a.shellTasks.foreground(runCtx, task, a.cwd(), run.shell, nil, run.sandbox, foregroundHooks{byUser: moved, watch: run.watch})
	stopMoving()
	if owned && !a.agentWorkRunning() {
		a.repositoryBaseline().AdoptMade(a.cwd(), before)
	}
	if err != nil {
		return shortcutResult{output: output}, fmt.Errorf("%w: %w", errSessionClosed, err)
	}

	res := shortcutResult{output: output}
	switch {
	case cause != notMoved:
		res.movedTo = task.id
		res.output = withOutputSoFar(fmt.Sprintf(shortcutMovedNote, task.id), output)
	// An interrupted command is dropped from the display; keep the transcript
	// consistent by not recording it either.
	case ctx.Err() != nil:
		return res, nil
	case runCtx.Err() != nil && run.stopped != "":
		res.output += "\n" + run.stopped
	}
	res.output = run.sandbox.report(res.output, run.unsandboxed)
	if run.after != nil {
		res.output = run.after(res.output)
	}
	record := parallelworks.ChatMessage{
		Role:    "user",
		Content: fmt.Sprintf("<shell-input>%s</shell-input>\n<shell-stdout>%s</shell-stdout>", command, res.output),
	}
	res.replyId = opensReply(&record, "")
	a.appendMessage(record)
	a.unsentShellRecord.Store(true)
	res.recorded = true
	return res, nil
}

// RecordCommandOutput records an informational slash command and its output as a
// user message, reporting whether it joined the conversation now. A turn appends
// its assistant tool_calls message before running the tools, so a record taken
// mid-turn would splice a user message between the calls and their results and
// the next request would be rejected: those wait for the turn's own boundary, and
// their header save is left to the turn, which lands later anyway. Recording
// outside a turn saves the header itself, or a session the user added context to
// would sort in the picker behind sessions nothing happened in.
func (a *Agent) RecordCommandOutput(name, args, output string) bool {
	return a.recordCommandIn(a.SessionId(), name, args, output)
}

// recordCommandIn is RecordCommandOutput for a command given in session. Once /clear has left that session, the record
// goes to its file and joins no conversation.
func (a *Agent) recordCommandIn(session, name, args, output string) bool {
	if !serverapi.RecordsOutput(name) || strings.TrimSpace(output) == "" {
		return false
	}
	cmd := "/" + name
	if args != "" {
		cmd += " " + args
	}
	msg := parallelworks.ChatMessage{
		Role:    "user",
		Content: fmt.Sprintf("<command-input>%s</command-input>\n<command-stdout>%s</command-stdout>", cmd, output),
	}
	opensReply(&msg, "")
	if a.turnActive() && a.queueCommandRecord(commandRecord{session: session, message: msg}) {
		return false
	}
	a.messagesMu.Lock()
	joined := session == a.SessionId()
	if joined {
		a.joinReplyLocked(&msg)
		a.messages = append(a.messages, msg)
	}
	a.messagesMu.Unlock()
	a.fileMessage(session, msg)
	a.saveHeaderOf(session)
	return joined
}

// planViewRecord translates a recorded /plan block into the display record a
// resumed transcript rebuilds from: the invocation, and the plan file it named.
// Only the path is recorded, never the plan — a resumed session then shows what
// the plan says now instead of a copy that went stale, and a /plan costs the
// conversation one line rather than the whole document. Reading it is this
// process's job: the file is on this host, and a viewer may be on another.
func planViewRecord(text string) (serverapi.HistoryItem, bool) {
	invocation, ok := innerTag(text, "command-input")
	if !ok || (invocation != "/plan" && !strings.HasPrefix(invocation, "/plan ")) {
		return serverapi.HistoryItem{}, false
	}
	_, rest, _ := strings.Cut(text, "</command-input>")
	path, ok := innerTag(strings.TrimSpace(rest), "command-stdout")
	if !ok || !permissions.IsPlanFile(path) {
		return serverapi.HistoryItem{}, false
	}
	return serverapi.HistoryItem{Kind: "plan_view", ToolName: invocation, Text: path}, true
}

// goalViewRecord translates a recorded /goal block into the display record a
// resumed transcript rebuilds from. Unlike a plan, the answer is the whole
// record: there is no file to re-read.
func goalViewRecord(text string) (serverapi.HistoryItem, bool) {
	invocation, ok := innerTag(text, "command-input")
	if !ok || (invocation != "/goal" && !strings.HasPrefix(invocation, "/goal ")) {
		return serverapi.HistoryItem{}, false
	}
	_, rest, _ := strings.Cut(text, "</command-input>")
	output, ok := innerTag(strings.TrimSpace(rest), "command-stdout")
	if !ok {
		return serverapi.HistoryItem{}, false
	}
	return serverapi.HistoryItem{Kind: "goal_view", ToolName: invocation, Text: output}, true
}

// recordedCommandLabel returns the command from a recorded slash-command
// (/status) or shell (! ls) block, or "" if text is neither.
func recordedCommandLabel(text string) string {
	t := strings.TrimSpace(text)
	if cmd, ok := innerTag(t, "command-input"); ok {
		return cmd
	}
	if cmd, ok := innerTag(t, "shell-input"); ok {
		return "! " + cmd
	}
	return ""
}

// innerTag returns the text between <tag> and </tag> when text opens with <tag>.
func innerTag(text, tag string) (string, bool) {
	open := "<" + tag + ">"
	if !strings.HasPrefix(text, open) {
		return "", false
	}
	inner, _, ok := strings.Cut(text[len(open):], "</"+tag+">")
	if !ok {
		return "", false
	}
	return strings.TrimSpace(inner), true
}

// SearchFiles returns matches for the @ picker. A path-like query (~, /, ./,
// ../) browses the filesystem so out-of-workspace paths like @~/Downloads are
// discoverable; anything else fuzzy-matches the workspace file list, which is
// walked once and cached to keep typing responsive.
func (a *Agent) SearchFiles(query string) []string {
	if isPathLikeQuery(query) {
		return listPathCompletions(query, a.cwd())
	}
	return RankFiles(a.workspaceFiles(), query, 12)
}

const fileListTTL = 5 * time.Second

// A stale list is served as-is and rewalked in the background, so a keystroke
// never blocks on a large tree; the query after the walk finishes sees new files.
func (a *Agent) workspaceFiles() []string {
	a.fileListMu.Lock()
	defer a.fileListMu.Unlock()
	if a.fileListAt.IsZero() {
		a.fileListAt = time.Now()
		a.fileList = ListWorkspaceFiles(a.cwd())
	} else if time.Since(a.fileListAt) > fileListTTL {
		walkedAt := time.Now()
		a.fileListAt = walkedAt
		go func() {
			files := ListWorkspaceFiles(a.cwd())
			a.fileListMu.Lock()
			// A move to or from a worktree since the walk started resets the list, which this walk must not refill.
			if a.fileListAt.Equal(walkedAt) {
				a.fileList = files
			}
			a.fileListMu.Unlock()
		}()
	}
	return a.fileList
}

func isPathLikeQuery(q string) bool {
	return q == ".." ||
		strings.HasPrefix(q, "~") ||
		strings.HasPrefix(q, "/") ||
		strings.HasPrefix(q, "./") ||
		strings.HasPrefix(q, "../")
}

// listPathCompletions lists the directory named by a path-like @ query, filtered
// by the partial basename, so the picker can browse the filesystem. The returned
// paths keep the query's typed form (~ unexpanded) so submit-time resolution
// re-expands them; directories get a trailing slash so selecting one keeps
// browsing inward.
func listPathCompletions(query, workspace string) []string {
	var dirPrefix, partial string
	if slash := strings.LastIndex(query, "/"); slash >= 0 {
		dirPrefix = query[:slash+1]
		partial = query[slash+1:]
	} else {
		dirPrefix = query + "/"
	}

	realDir := "/"
	if trimmed := strings.TrimSuffix(dirPrefix, "/"); trimmed != "" {
		realDir = fspath.ExpandFrom(workspace, trimmed)
	}
	entries, err := os.ReadDir(realDir)
	if err != nil {
		return nil
	}
	lowerPartial := strings.ToLower(partial)
	var out []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(partial, ".") {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(name), lowerPartial) {
			continue
		}
		entry := dirPrefix + name
		if e.IsDir() {
			entry += "/"
		}
		out = append(out, entry)
	}
	slices.SortStableFunc(out, func(a, b string) int {
		ad, bd := strings.HasSuffix(a, "/"), strings.HasSuffix(b, "/")
		if ad != bd {
			if ad {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	if len(out) > 50 {
		out = out[:50]
	}
	return out
}

// RenameSession assigns a user-facing label to the current session. It need
// not wait for a turn: every header save stamps the labels under headerMu, so a
// turn's own save carries the new name, as it does a generated one. A rename is
// labelling, not activity, so it must not reorder the listing or move what
// `--resume latest` picks.
func (a *Agent) RenameSession(name string) error {
	if a.SessionId() == "" {
		return errors.New("no active session to rename")
	}
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	a.setSessionName(name)
	return a.saveHeaderPreservingUpdatedAtLocked()
}

// RenameSavedSession relabels a saved session by id. When the id is the active
// session it routes through the in-memory path so a later header save can't
// clobber the new name; otherwise it edits the header on disk directly.
func (a *Agent) RenameSavedSession(id, name string) error {
	if id == "" {
		return errors.New("no session to rename")
	}
	if id == a.SessionId() {
		return a.RenameSession(name)
	}
	// A session hosted by another process caches its header in memory and
	// rewrites it after every turn, so a rename written straight to disk here
	// would report success and then be silently reverted.
	if err := requireNotLiveElsewhere(id); err != nil {
		return err
	}
	return RenameSession(id, name)
}

// ErrTurnBusy reports that a turn did not settle within the caller's budget.
var ErrTurnBusy = errors.New("session is mid-turn")

// syncHeader saves the live settings to a saved session's header without counting as activity.
func (a *Agent) syncHeader() error {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	if !a.headerSaved {
		return nil
	}
	return a.saveHeaderPreservingUpdatedAtLocked()
}

// setMessageProperty copies the properties before it writes: a snapshot of the conversation shares the map.
func setMessageProperty(m *parallelworks.ChatMessage, key string, value any) {
	properties := maps.Clone(m.AdditionalProperties)
	if properties == nil {
		properties = map[string]any{}
	}
	properties[key] = value
	m.AdditionalProperties = properties
}

var quotedPathRe = regexp.MustCompile(`'[^']+'|"[^"]+"`)

// fileRefContentsMarker prefixes each @file body that attachFileRefs inlines
// into a prompt. The transcript strips from this marker on so a resumed session
// shows the @ref the user typed, not the whole file (stripFileRefContents).
const fileRefContentsMarker = "\n\n--- Contents of @"

// fileRefs are the files text names, as @paths or as image paths dropped into it.
func fileRefs(text string) []string {
	var refs []string
	for field := range strings.FieldsSeq(text) {
		// Trim trailing prose punctuation so "look at @a.png, @b.png." resolves
		// both refs; the picker inserts clean paths, so only hand-typed refs hit this.
		if ref, ok := strings.CutPrefix(field, "@"); ok {
			refs = append(refs, strings.TrimRight(ref, ",.;:!?)]}"))
		}
	}
	return append(refs, droppedImagePaths(text)...)
}

// keptFileRefs are the files typed names that text still names.
func keptFileRefs(typed, text string) []string {
	named := fileRefs(text)
	return slices.DeleteFunc(fileRefs(typed), func(ref string) bool { return !slices.Contains(named, ref) })
}

// attachFileRefs adds the files refs name to prompt; notice tells the person
// which it leaves out. Image files are read, size-fitted, and returned as
// attachments so the model receives them as images; other readable workspace
// files have their contents inlined as text. Image refs may point outside the
// workspace (e.g. @../shot.png or @~/Downloads/shot.png) because the user is
// explicitly attaching a file, whereas text refs stay workspace-bounded, wherever
// a symbolic link leads, but for a folder open to the file tools. Neither attaches
// a file a deny rule covers.
func (a *Agent) attachFileRefs(ctx context.Context, prompt string, refs []string, notice func(string)) (string, []modelimage.Attachment) {
	cwd := a.cwd()
	return a.attachFileRefsUnder(ctx, cwd, pathguard.Denials(a.engine, cwd), prompt, refs, notice)
}

// attachFileRefsUnder is attachFileRefs in cwd, whose deny rules the caller prepared.
func (a *Agent) attachFileRefsUnder(ctx context.Context, cwd string, denials pathguard.Rules, prompt string, refs []string, notice func(string)) (string, []modelimage.Attachment) {
	// The files share one wait for programs that hold a lease on them, as each could take as long.
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var b strings.Builder
	b.WriteString(prompt)
	var images []modelimage.Attachment
	seen := map[string]bool{}
	told := map[string]bool{}
	leaveOut := func(ref, full, reason string) {
		if file := filepath.Clean(full); !told[file] {
			told[file] = true
			notice(unattachedNotice(ref, reason))
		}
	}
	for _, ref := range refs {
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true

		full := fspath.ExpandFrom(cwd, ref)
		resolved := fspath.CanonicalizeAncestor(full)
		if reason := denials.RefRefused(cwd, full, resolved); reason != "" {
			leaveOut(ref, full, reason)
			continue
		}
		if clipimage.FileExts[strings.ToLower(filepath.Ext(ref))] {
			if img, ok := loadImageRef(ctx, cwd, ref, full, resolved); ok {
				images = append(images, img)
			}
			continue
		}

		if !fspath.Within(fspath.Canonicalize(cwd), resolved) {
			if !fspath.Within(cwd, full) {
				continue
			}
			if !a.approvedReadDirs.contains(resolved) {
				leaveOut(ref, full, leadsOutsideReason)
				continue
			}
		}
		f, err := openRegularFile(ctx, cwd, resolved)
		if err != nil {
			continue
		}
		const maxRefBytes = 50 * 1024
		data, err := io.ReadAll(io.LimitReader(f, maxRefBytes))
		f.Close()
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, fileRefContentsMarker+"%s ---\n%s", ref, string(data))
	}
	return b.String(), images
}

func droppedImagePaths(prompt string) []string {
	var paths []string
	consider := func(p string) {
		if (filepath.IsAbs(p) || strings.HasPrefix(p, "~/")) && clipimage.FileExts[strings.ToLower(filepath.Ext(p))] {
			paths = append(paths, p)
		}
	}
	for _, quoted := range quotedPathRe.FindAllString(prompt, -1) {
		consider(quoted[1 : len(quoted)-1])
	}
	for field := range strings.FieldsSeq(quotedPathRe.ReplaceAllString(prompt, " ")) {
		consider(strings.TrimRight(field, ",.;:!?)]}"))
	}
	return paths
}

// refs are read with prompt's pastes collapsed, so a pasted "@name" never pulls
// a file into the turn.
func (a *Agent) resolveTurnFileRefs(ctx context.Context, prompt string, refs []string, activation skilldef.Activation, isSkillInvocation bool, notice func(string)) (string, []modelimage.Attachment) {
	if isSkillInvocation {
		refs = fileRefs(activation.Invocation)
	}
	return a.attachFileRefs(ctx, prompt, refs, notice)
}

// openRegularFile opens a file for a prompt without waiting on a pipe, which would hold the turn until something wrote to it.
func openRegularFile(ctx context.Context, cwd, resolved string) (*os.File, error) {
	f, err := openReadFile(ctx, cwd, "", resolved)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, cmp.Or(err, errors.New("not a regular file"))
	}
	return f, nil
}

// loadImageRef reads the image ref names, full as written and resolved as its
// links lead, and fits it to the model's budget.
func loadImageRef(ctx context.Context, cwd, ref, full, resolved string) (modelimage.Attachment, bool) {
	f, err := openRegularFile(ctx, cwd, resolved)
	if err != nil {
		return modelimage.Attachment{}, false
	}
	defer f.Close()
	img, ok := modelimage.ReadFile(f, full)
	if !ok {
		return modelimage.Attachment{}, false
	}
	img.Placeholder = "@" + ref
	return img, true
}

// multimodalContent builds a ChatMessage Content value: a plain string when
// there is nothing to separate, else an OpenAI-style parts array holding the
// text, each injected block, and image_url data URLs. Injected context gets its
// own part so a rebuilt transcript can tell it from the words the user typed.
func multimodalContent(text string, images []modelimage.Attachment, injected ...string) any {
	if len(images) == 0 && len(injected) == 0 {
		return text
	}
	parts := []chatcontent.Part{{Type: "text", Text: text}}
	for _, s := range injected {
		// Blank line ahead of each block, so a provider that flattens the parts
		// back into one string sees exactly what a concatenated prompt sent.
		parts = append(parts, chatcontent.Part{Type: "text", Text: "\n\n" + s})
	}
	for _, img := range images {
		parts = append(parts, imagePart(img.Mime, img.Data))
	}
	return parts
}

// ResolveScheduledPrompt invokes only skills the model itself may invoke.
// Built-in commands, MCP prompts, custom commands, and unavailable skills stay plain text.
func (a *Agent) ResolveScheduledPrompt(ctx context.Context, name, args, original string) string {
	if prompt, ok := a.ResolvePromptCommand(ctx, name, args); ok {
		return prompt
	}
	s, ok := a.skillsSnapshot()[name]
	if !ok || !s.ModelInvocable() || isReservedSlashName(name) {
		return original
	}
	s, args, _ = withCodeReviewDefaults(s, args, a.Effort())
	// The model wrote them, and may have copied text the user pasted.
	s.PlainArguments = true
	if s.Fork {
		// A scheduled prompt waits for its fork's result.
		s.ForegroundFork = true
		return a.stageForkedSkill(s, args, false)
	}
	a.applySkillEffort(s, a.skillRuntime.IsTrusted(s))
	prompt, refText, activated := prepareSkillInvocation(ctx, a.engine, a.cwd(), a.disableSkillShell, a.skillRuntime, s, args, "", a.repositoryBaseline())
	if !activated && prompt == "" {
		return original
	}
	a.scheduledRefs.Store(&promptRefText{prompt, refText})
	return prompt
}

// ResolvePromptCommand runs a built-in whose output is the turn's directive.
// ok is false for every other name, so the caller falls through to skills and
// custom commands.
func (a *Agent) ResolvePromptCommand(ctx context.Context, name, args string) (string, bool) {
	if !backendRunsCommand(a.Model(), name) {
		return "", false
	}
	c, ok := promptSlashCommand(name)
	if !ok {
		return "", false
	}
	a.notePendingCommand(name, args)
	prompt, err := c.Handler(ctx, a, args)
	if err != nil {
		return "", false
	}
	return prompt, true
}

// ResolveSkill expands a user-invoked skill and applies trusted allowed-tools
// for the upcoming turn; ok is false for unknown, non-user-invocable, or
// reserved-name skills, keeping dispatch and palette in agreement.
func (a *Agent) ResolveSkill(ctx context.Context, name, args string) (string, bool) {
	s, ok := a.skillsSnapshot()[name]
	if !ok || s.Disabled || !s.UserInvocable || isReservedSlashName(name) {
		return "", false
	}
	// The UserPromptExpansion hook fires later on the turn goroutine so blocking
	// hooks can't stall the UI.
	a.notePendingCommand(name, args)
	s, skillArgs, remember := withCodeReviewDefaults(s, args, a.Effort())
	if remember != nil {
		a.persistGlobal(func() error { return settings.SaveCodeReview(remember) })
	}
	if s.Fork {
		return a.stageForkedSkill(s, skillArgs, true), true
	}
	a.applySkillEffort(s, a.skillRuntime.IsTrusted(s))
	prompt, _, _ := prepareSkillInvocation(ctx, a.engine, a.cwd(), a.disableSkillShell, a.skillRuntime, s, skillArgs, slashInvocationText(s.Name, args), a.repositoryBaseline())
	return prompt, true
}

// ResolveCustomCommand expands a custom command; like skills, trust follows
// authorship, so a project-dir command's allowed-tools and dynamic shell stay
// disabled until the user runs /skills trust on it.
func (a *Agent) ResolveCustomCommand(ctx context.Context, name, args string) (string, bool) {
	skills, commands, _ := a.skillStateSnapshot()
	if _, shadowed := skills[name]; shadowed {
		return "", false
	}
	cmd, ok := commands[name]
	if !ok || isReservedSlashName(name) {
		return "", false
	}
	// The UserPromptExpansion hook fires later on the turn goroutine.
	a.notePendingCommand(name, args)
	trusted := a.skillRuntime.IsTrustedCommand(cmd)
	resolved := skilldef.ResolveCommandPrompt(cmd, args)
	prompt := keepPastes(resolved, expandSkillInvocation(ctx, a.engine, a.cwd(), a.disableSkillShell, trusted, cmd.AllowedTools, resolved, a.repositoryBaseline()), args)
	if !trusted && (len(cmd.AllowedTools) > 0 || skilldef.DeclaresShell(cmd.Body)) {
		prompt = fmt.Sprintf("[Command %q (%s) is untrusted. Its prompt was loaded, but allowed-tools and dynamic shell execution are disabled. Run /skills trust %s to enable them.]\n\n%s", cmd.Name, cmd.Source, cmd.Name, prompt)
	}
	return prompt, true
}

// SlashPromptNames lists every /name HasSlashPrompt would accept, so a wire
// client can answer the same question from a palette snapshot.
func (a *Agent) SlashPromptNames() []string {
	skills, commands, _ := a.skillStateSnapshot()
	return slashPromptNames(skills, commands, a.Model())
}

func slashPromptNames(skills map[string]skilldef.Skill, commands map[string]skilldef.Command, model string) []string {
	set := make(map[string]struct{}, len(skills)+len(commands))
	for name := range skills {
		if !isReservedSlashName(name) {
			set[name] = struct{}{}
		}
	}
	for name := range commands {
		if !isReservedSlashName(name) {
			set[name] = struct{}{}
		}
	}
	for name, c := range SlashCommands() {
		if c.Prompt && c.available() && backendRunsCommand(model, name) {
			set[name] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// slashInvocationResolves reports whether text is a slash command that would still expand if sent now.
func (a *Agent) slashInvocationResolves(text string) bool {
	name, _, ok := serverapi.SplitSlashInvocation(text)
	if !ok {
		return false
	}
	if strings.HasPrefix(name, "mcp__") {
		_, found := a.findMCPPrompt(name)
		return found
	}
	if !a.HasSlashPrompt(name) {
		return false
	}
	if s, ok := a.skillsSnapshot()[name]; ok {
		return !s.Disabled && s.UserInvocable
	}
	return true
}

// HasSlashPrompt reports whether /name expands into a directive for the model —
// a skill, a custom command, or one of the built-ins that drives work rather
// than printing — so the TUI can defer the possibly shell-executing expansion
// to the cancellable turn goroutine.
func (a *Agent) HasSlashPrompt(name string) bool {
	if _, ok := promptSlashCommand(name); ok {
		return backendRunsCommand(a.Model(), name)
	}
	if isReservedSlashName(name) {
		return false
	}
	skills, commands, _ := a.skillStateSnapshot()
	if _, ok := skills[name]; ok {
		return true
	}
	_, ok := commands[name]
	return ok
}

// slashPromptDeclaresShell reports whether /name's skill or custom command
// carries dynamic-context shell placeholders, in its body or once args are
// filled in, so a caller can refuse the expansion before it runs anything. The
// commands compiled into the built-in skills never count.
func (a *Agent) slashPromptDeclaresShell(name, args string) bool {
	if _, ok := promptSlashCommand(name); ok {
		return false
	}
	skills, commands, _ := a.skillStateSnapshot()
	if s, ok := skills[name]; ok {
		if s.Source == skilldef.SourceBuiltin {
			s, args, _ = withCodeReviewDefaults(s, args, a.Effort())
			return promptHoldsShell(skilldef.ResolvePrompt(s, args), builtInSkillCommands())
		}
		return skilldef.DeclaresShell(s.Body) || promptHoldsShell(skilldef.ResolvePrompt(s, args), nil)
	}
	if c, ok := commands[name]; ok {
		return skilldef.DeclaresShell(c.Body) || promptHoldsShell(skilldef.ResolveCommandPrompt(c, args), nil)
	}
	return false
}

// promptHoldsShell reports whether expanding prompt would reach a shell command
// that except doesn't list. It makes the scan expansion makes, so text that only
// looks like a placeholder doesn't count, and neither does a blank command,
// which expansion skips.
func promptHoldsShell(prompt string, except map[string]bool) bool {
	found := false
	skilldef.MapShell(prompt, func(command string) string {
		found = found || strings.TrimSpace(command) != "" && !except[command]
		return ""
	})
	return found
}

func (a *Agent) ValidateSlashPrompt(name, args string) error {
	if _, ok := promptSlashCommand(name); ok {
		return nil
	}
	skills, commands, _ := a.skillStateSnapshot()
	if skill, ok := skills[name]; ok {
		if skill.Disabled {
			return problems.SkillUnavailable.Newf("skill /%s is disabled; run /skills enable %s to make it available again", name, name)
		}
		if !skill.UserInvocable {
			if skill.DisableModelInvocation {
				return problems.SkillUnavailable.Newf("skill /%s can't be run by you or the model: its definition disables both", name)
			}
			return problems.SkillUnavailable.Newf("skill /%s can only be started by the model; ask for it by name in a message", name)
		}
		if !skill.Fork && !a.skillRuntime.CanActivate(name) {
			return problems.SkillUnavailable.Newf("skill activation limit (%d) reached; run /clear or disable an active skill before activating /%s", maxActiveSkillPrompts, name)
		}
		return skilldef.ValidateTemplateArgs(skill.Body, args, skill.Arguments)
	}
	if command, ok := commands[name]; ok {
		return skilldef.ValidateTemplateArgs(command.Body, args, nil)
	}
	return nil
}

// ReloadSkills re-discovers skills and custom commands from disk and swaps
// them in: tool schema, system prompt catalog, and /skills all follow, so a
// skill edited mid-session doesn't need a restart. Activations whose skill was
// removed, disabled, or changed are scrubbed and cannot be restored.
func (a *Agent) ReloadSkills(ctx context.Context) string {
	target := a.subagentRoot()
	skills, commands := target.definitionsAt(config.Now(target.cwd()).Files)
	return target.loadSkills(ctx, skills, commands)
}

func (a *Agent) loadSkills(ctx context.Context, skillDefs, commandDefs settings.Definitions) string {
	target := a.subagentRoot()
	defsWorkspace := target.defsWorkspaceSnapshot()
	skills, diags := skilldef.LoadFrom(skillDefs)
	skilldef.ApplyDisabled(skills)
	commands := skilldef.LoadCommandsFrom(commandDefs)
	target.replaceSkillState(skills, commands, diags, defsWorkspace)
	for _, current := range target.skillStateAgents() {
		records := current.skillRuntime.ActiveRecords()
		if current != target {
			current.replaceSkillState(skills, commands, diags, defsWorkspace)
		}
		current.skillRuntime.Reconcile(skills)
		current.messagesMu.Lock()
		current.messages = sanitizeInactiveSkillMessages(current.messages, records, skills)
		current.messagesMu.Unlock()
		current.engine.ResetSkillAllowedTools()
		current.rebuildTools()
		current.refreshPreloadedSkills(ctx, "")
		current.rebuildSystemPrompt(ctx)
	}
	summary := fmt.Sprintf("Reloaded %d skill(s) and %d custom command(s).", len(skills), len(commands))
	if len(diags) > 0 {
		summary += fmt.Sprintf(" %d skill problem(s) found; run /skills to review.", len(diags))
	}
	return summary
}

// PaletteCommands returns the current built-in, skill, and custom command
// palette entries, so the TUI can refresh after /skills reload.
func (a *Agent) PaletteCommands() []serverapi.SlashCommand {
	skills, commands, _ := a.skillStateSnapshot()
	return paletteCommands(skills, commands, a.Model())
}

func paletteCommands(skills map[string]skilldef.Skill, commands map[string]skilldef.Command, model string) []serverapi.SlashCommand {
	return slices.DeleteFunc(slashCommandInfos(commands, skills), func(c serverapi.SlashCommand) bool {
		return isReservedSlashName(c.Name) && !backendRunsCommand(model, c.Name)
	})
}

// HandleSlashCommand executes a slash command and returns the output.
func (a *Agent) HandleSlashCommand(ctx context.Context, name, args string) (string, error) {
	if isReservedSlashName(name) {
		if err := commandBackendFor(a.Model()).refuseCommand(name); err != nil {
			return "", err
		}
	}
	// A Prompt built-in's output is a directive for the model, so dispatching it
	// here would print the instructions at the user instead of running them.
	if _, ok := promptSlashCommand(name); ok {
		return "", fmt.Errorf("/%s is a prompt command; submit it as a message rather than dispatching it", name)
	}
	cmds := SlashCommands()
	handler, ok := cmds[name]
	if !ok {
		_, _, diagnostics := a.skillStateSnapshot()
		if diagnostic, found := skillDiagnosticForName(diagnostics, name); found {
			return fmt.Sprintf(
				"Skill /%s is unavailable: %s (%s). Fix the definition, then run /skills reload.",
				name, textutil.SanitizeMetadata(diagnostic.Reason), textutil.SanitizeMetadata(diagnostic.Path),
			), nil
		}
		return fmt.Sprintf("Unknown command: /%s. Type /help for available commands.", name), nil
	}
	return handler.Handler(ctx, a, args)
}
