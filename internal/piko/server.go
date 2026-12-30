package piko

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/claudeusage"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/prstatus"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog"
)

// eventBufferCap bounds per-session replay history; watchers that fall further
// behind refetch the transcript over REST instead.
const eventBufferCap = 2048

// eventBufferBytes bounds the same history by payload. A single tool result runs
// to textutil.MaxCommandOutput, so a count-only bound leaves one hosted session holding
// hundreds of megabytes for the whole idle window, times every session the
// daemon hosts.
const eventBufferBytes = 8 << 20

// eventPayloadBytes approximates one event's retained footprint; only the
// variable-length fields matter against an 8MB budget.
func eventPayloadBytes(ev serverapi.StreamEvent) int {
	n := len(ev.Content) + len(ev.Args) + len(ev.Result) + len(ev.Name)
	for _, img := range ev.Images {
		n += len(img.Data) + len(img.Mime) + len(img.Ref)
	}
	if ev.Decision != nil {
		for _, a := range ev.Decision.Answers {
			n += len(a.Question) + len(a.Text) + len(a.Notes)
			for _, label := range a.Picked {
				n += len(label)
			}
		}
	}
	if ev.Approval == nil {
		return n
	}
	// An AskUserQuestion envelope carries each question, its header, and every
	// option; uncounted, a session that asks a lot holds them outside the budget.
	n += len(ev.Approval.Command) + len(ev.Approval.Reason)
	for _, q := range ev.Approval.Questions {
		n += len(q.Question) + len(q.Header)
		for _, o := range q.Options {
			n += len(o.Label) + len(o.Description) + len(o.Preview)
		}
	}
	return n
}

const (
	// sessionIdleTimeout is how long a hosted session with nothing happening and
	// nobody watching is kept before it is evicted. Eviction only releases the
	// in-memory agent, its MCP subprocesses, and the lease: the transcript is on
	// disk, so the next message or watcher re-adopts it transparently.
	sessionIdleTimeout = 30 * time.Minute
	// commandIdleTimeout replaces sessionIdleTimeout while a background command runs, so the session goes on showing it,
	// but not for good, as a dev server never ends. Eviction leaves a saved command running and stops any other.
	commandIdleTimeout = 24 * time.Hour
	idleSweepInterval  = time.Minute
	// autoWakeDebounce batches background completions that land close together into one continuation turn.
	autoWakeDebounce = 600 * time.Millisecond
	// maxQueuedMessages caps steering messages waiting on a busy session. Far
	// past anything a person types; it exists so a looping client cannot grow
	// the queue, and the session's own memory, without bound.
	maxQueuedMessages   = 64
	maxWithdrawnNoteIds = 64
)

// appServer hosts live agent sessions and serves them to any number of
// clients; it is the single writer for every session it runs.
type appServer struct {
	claudeModels           claudeModelCache
	claudeLogins           *loginService
	claudeUsage            *claudeUsageCache
	claudeUsagePolicy      *accountPolicy
	antigravityLogins      *loginService
	antigravityUsage       *antigravityUsageCache
	antigravityUsagePolicy *accountPolicy
	imageIndex             sessionImageIndex
	previewsByRef          previewsByRef
	transcripts            keptReads[savedTranscript]
	compacted              keptReads[*compactedFile]
	githubImages           *githubImages
	ctx                    context.Context
	client                 *parallelworks.Client
	version                string
	remotePolicyState      atomic.Pointer[serverapi.RemotePolicy]
	// lastActivity is when a session no longer hosted last did or took anything, in Unix nanoseconds, or when the
	// daemon started; guarded by mu.
	lastActivity int64
	// tunnel is the daemon's own link to the platform.
	tunnel         *agentdTunnel
	machineIdMu    sync.Mutex
	machineIdValue string
	storeIdMu      sync.Mutex
	storeIdValue   string
	storeIdTriedAt time.Time
	// newClient re-resolves credentials so a key rotated after daemon start
	// reaches every session built after it; nil (tests, in-process servers)
	// pins the startup client.
	newClient func() (*parallelworks.Client, error)
	// signIns counts the sign-ins rotateCredential passed on, so a session being built then can tell it missed one.
	signIns atomic.Int64
	// execPath/execInfo identify the binary this daemon started from, for the
	// health self-check.
	execPath string
	execInfo os.FileInfo
	updates  *pwUpdater

	// requestShutdown is set by serve; POST /v1/shutdown triggers it.
	requestShutdown context.CancelFunc

	// handoff is set while this daemon hands its sessions to a successor
	// started from an updated binary.
	handoff atomic.Pointer[daemonHandoff]
	// Set before preflight so a late handoff cannot add a backend the successor wasn't checked for.
	handingOver atomic.Bool
	// handoffRefused is the binary a successor failed to start from; the
	// handoff waits for the next update rather than retrying it.
	handoffRefused    refusedBuild
	successorRequests chan *successorRequest
	// peerRows caches each other daemon's listing, so a burst of list
	// refreshes reads it once.
	peerRows peerRowCache
	// daemons finds the daemons on this machine that are not handing over.
	daemons localDaemons

	// lists tells /v1/events subscribers which sessions' listing changed.
	lists listHub
	// pullRequests looks up the state of the pull requests listed sessions link.
	pullRequests *prstatus.Watcher

	mu       sync.Mutex
	sessions map[string]*liveSession
	// closed refuses registrations once shutdownAll has swapped the registry
	// out: a build outliving the drain window would otherwise register a
	// session nothing is left to tear down, stranding its lease and MCP
	// subprocesses past the daemon's exit.
	closed bool
	// pending holds watchers attached to a session this daemon is not hosting.
	// They are handed to the session if one is adopted, so opening a viewer
	// never has to start an agent just to have somewhere to subscribe. The
	// value is each watcher's ?after cursor, so the handover replays what it
	// asked for rather than the whole buffer.
	pending map[string]map[chan serverapi.StreamEvent]int64
	// clearedTo maps each id a /clear moved a live session off to that session, so a feed that dials the old id late still reaches it and its cleared event.
	clearedTo map[string]*liveSession
	// awaitingCommands maps the id of each unloaded session to load once a background command it left ends to how many
	// times loading it failed.
	awaitingCommands map[string]int
	// sends answers a message or direction sent again as it was first answered.
	sends sendReceipts
	// creating serializes builds per session id; two concurrent adoptions would
	// otherwise both acquire the lease, and the one that wrote its token last
	// would leave the surviving session heartbeating a lease it no longer owns.
	creating map[string]chan struct{}
	// unloaded remembers sessions this daemon released for its own reasons, so
	// re-adoption resumes them rather than treating them as newly started.
	unloaded map[string]unloadedSession
	// seqFloor is the highest sequence number any generation is known to have
	// reached; the next generation seeds strictly above it, so re-adoption
	// within one clock tick — or under a backward clock step — cannot renumber
	// into a range a watcher's cursor already consumed.
	seqFloor int64
}

// nextSeqSeed returns a strictly increasing sequence base for a new session
// generation. Microseconds, not nanoseconds: sequence numbers round-trip
// through JSON clients whose numbers are float64, and a nanosecond epoch is
// past 2^53 — cursors would round, collapse neighboring events, and break the
// ?after contract for exactly the web clients the protocol exists for.
func (s *appServer) nextSeqSeed() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	seed := time.Now().UnixMicro()
	if seed <= s.seqFloor {
		seed = s.seqFloor + 1
	}
	s.seqFloor = seed
	return seed
}

// noteSeqFloorLocked records a closing generation's high-water mark; the caller
// holds the server lock.
func (s *appServer) noteSeqFloorLocked(ls *liveSession) {
	ls.mu.Lock()
	if ls.seq > s.seqFloor {
		s.seqFloor = ls.seq
	}
	ls.mu.Unlock()
}

// unloadedSession is the state an evicted session has to carry back. Only the
// model and workspace live in the transcript, so without this a session created
// read-only returns at the user's saved default, and one created against an org
// model with an explicit allocation comes back billing a different budget — or
// none, which fails every turn.
type unloadedSession struct {
	mode          permissions.Mode
	effort        string
	allocation    string
	remoteControl bool
	// terminalEnv is the local terminal that last drove it, so an adoption that
	// reports none (a remote origin, pw piko attach) keeps targeting it.
	terminalEnv map[string]string
	// selfWake is the session's self-paced loop, which only lives in memory.
	selfWake *selfPacedWake
	// addDirs holds what /add-dir opened, which no transcript records.
	addDirs []string
	// lastRemote is the origin of its last turn, whose ceiling a command's result wakes it at.
	lastRemote bool
	// limitWait is the usage-limit or outage wait the main turn handed over, which adoption resumes.
	limitWait *handedOffLimitWait
	// taskWaits are the waits background tasks handed over, which adoption resumes in their subagents.
	taskWaits      []handedOffTaskWait
	taskHandoff    string
	taskLeaseToken string
	// sessionEnded records that SessionEnd fired at unload (a panic drop, not an
	// idle eviction), so re-adoption runs SessionStart again instead of
	// suppressing it as an idle gap.
	sessionEnded bool
	// startHooksHeld is a session nothing ran in yet, whose start hooks still wait for its first turn.
	startHooksHeld bool
	// at orders the record against the header: a header another process wrote
	// after this unload is fresher than the memory of what ran here before it.
	at time.Time
}

func (prev unloadedSession) hasTaskHandoff() bool {
	return prev.taskHandoff != "" && len(prev.taskWaits) > 0
}

func (s *appServer) rememberUnload(id string, prev unloadedSession) bool {
	prev.at = time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	// A request already past forwarding must not acknowledge a wait after our last drain check.
	if prev.hasTaskHandoff() && (s.handingOver.Load() || s.closed) {
		return false
	}
	s.unloaded[id] = prev
	return true
}

// peekUnload reads the record without consuming it: an adoption that fails part
// way through has to leave it for the next attempt, or the session comes back
// at the user's default instead of the mode it was running at.
func (s *appServer) peekUnload(id string) (unloadedSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.unloaded[id]
	return prev, ok
}

func (s *appServer) forgetTaskHandoff(id, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token != "" && s.unloaded[id].taskHandoff == token {
		delete(s.unloaded, id)
	}
}

func (s *appServer) forgetUnload(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.unloaded, id)
}

func newAppServer(ctx context.Context, client *parallelworks.Client, version string) *appServer {
	return newAppServerWithPullRequestLookup(ctx, client, version, lookupPullRequestState)
}

func newAppServerWithPullRequestLookup(ctx context.Context, client *parallelworks.Client, version string, lookup func(context.Context, string) string) *appServer {
	s := &appServer{
		ctx:       ctx,
		client:    client,
		version:   version,
		sessions:  map[string]*liveSession{},
		pending:   map[string]map[chan serverapi.StreamEvent]int64{},
		clearedTo: map[string]*liveSession{},
		creating:  map[string]chan struct{}{},
		unloaded:  map[string]unloadedSession{},

		successorRequests: make(chan *successorRequest),
	}
	s.lastActivity = time.Now().UnixNano()
	s.refreshRemotePolicy()
	s.pullRequests = prstatus.New(ctx, lookup, s.sharePullRequestStates)
	s.githubImages = newGitHubImages(ghPullRequestBody, fetchSignedAttachment)
	s.claudeUsagePolicy = newClaudeUsagePolicy(s.sdkClient)
	s.claudeUsage = &claudeUsageCache{cache: claudeusage.New(ctx, func(ctx context.Context, name string) claudeusage.Read {
		return readClaudeAccountUsage(ctx, s.claudeUsagePolicy.allow, name)
	}, formatClaudeAccountUsage, time.Now)}
	s.claudeLogins = newLoginService(ctx, claudeLoginCLI(s.claudePolicy), s.authorizeClaudeAccounts, s.pauseClaudeAccount)
	s.antigravityUsagePolicy = newAccountPolicy(func(ctx context.Context) error { return requireAntigravityPolicy(ctx, s.sdkClient()) }, antigravityLocallyDisabled)
	s.antigravityUsage = newAntigravityUsageCache(ctx, s.antigravityUsagePolicy.allow)
	s.antigravityLogins = newLoginService(ctx, antigravityLoginCLI(), s.authorizeAntigravityAccounts, s.pauseAntigravityAccount)
	s.tunnel = newAgentdTunnel(s)
	if path, err := host.Current().Executable(); err == nil {
		s.execPath = path
		if info, err := os.Stat(path); err == nil {
			s.execInfo = info
		}
	}
	s.updates = newPwUpdater(s)
	return s
}

// daemonHealth reports why this daemon can no longer be trusted with turns:
// on macOS a process whose executable was deleted fails every
// Security.framework call (all TLS dies), and a replaced executable means it
// runs stale code. Clients read it from /v1/status and replace the daemon.
func (s *appServer) daemonHealth() string {
	health := s.executableHealth()
	if health != serverapi.HealthExecutableDeleted && !s.handingOver.Load() && loginSessionEnded() {
		return serverapi.HealthLoginSessionEnded
	}
	return health
}

func (s *appServer) executableHealth() string {
	if s.execPath == "" || s.execInfo == nil {
		return ""
	}
	now, err := os.Stat(s.execPath)
	if err != nil {
		return serverapi.HealthExecutableDeleted
	}
	// A daemon that hands itself over is not one for a client to replace: a
	// replacing client's stop would also stop the daemons still handing over to it.
	if !os.SameFile(s.execInfo, now) && !s.handingOver.Load() && (!handoffSupported || s.refusedBinary()) {
		return serverapi.HealthExecutableReplaced
	}
	return ""
}

// executableReplaced reports another binary at the path this daemon runs from.
func (s *appServer) executableReplaced() bool {
	if s.execPath == "" || s.execInfo == nil {
		return false
	}
	now, err := os.Stat(s.execPath)
	return err == nil && !os.SameFile(s.execInfo, now)
}

// beginCreate claims the right to build session id, waiting out any build
// already in flight. The returned func releases the claim.
func (s *appServer) beginCreate(id string) func() {
	for {
		s.mu.Lock()
		if inFlight, busy := s.creating[id]; busy {
			s.mu.Unlock()
			<-inFlight
			continue
		}
		done := make(chan struct{})
		s.creating[id] = done
		s.mu.Unlock()
		return func() {
			s.mu.Lock()
			delete(s.creating, id)
			s.mu.Unlock()
			close(done)
		}
	}
}

func (s *appServer) isCreating(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, busy := s.creating[id]
	return busy
}

// liveSession is one hosted agent plus its fan-out state. The daemon owns the
// turn lifecycle; UIs only observe and answer.
type liveSession struct {
	// lastError is why the last turn failed, until the next one starts.
	lastError string
	// signedOut is the message the last turn failed on, unread, because its account on signedOutBackend was signed out, which picking a signed-in one sends again.
	signedOut        *turnPrompt
	signedOutBackend string
	// id and lease move together when /clear switches the live session to a
	// fresh id: both are written only under the server lock plus the session
	// lock, so a reader holding either sees a consistent pair.
	id     string
	server *appServer
	agent  *Agent
	lease  *HeldSessionLease
	// ctx bounds everything the session starts in the background — turns, the
	// heartbeat, MCP connect retries — so teardown stops them instead of leaving
	// a retry to spawn subprocesses onto an agent nobody references any more.
	ctx       context.Context
	cancelCtx context.CancelFunc
	startedAt time.Time
	// untrustedDefs records that the workspace carries settings or definitions
	// the owner has not trusted, left unloaded under the daemon's non-TTY
	// stance; clients print the notice from it.
	untrustedDefs bool

	loginSessionWarned atomic.Bool

	taskControls sync.RWMutex // Acknowledged stops and direction must precede the handoff snapshot.
	mu           sync.Mutex
	turnCancel   context.CancelCauseFunc
	// turnUnattended marks the latest turn as a `piko -p` run's prompt.
	turnUnattended bool
	turnActive     bool
	turnStartedAt  time.Time
	// turnEnded is set once the running turn's last event is out, while finishTurn has yet to free the slot.
	turnEnded            bool
	waitingForUsageLimit bool
	usageLimitResumeAt   *time.Time
	// heldSince is when the handoff first found the session unable to move, zero while it can.
	heldSince       time.Time
	rejectedHandoff *daemonHandoff // Don't interrupt the same wait again on every drain tick.
	timing          turnTiming
	// recapCancel stops the recap being written, and recapGen tells whose it is; recapFailures counts the failed ones since the last turn.
	recapCancel   context.CancelFunc
	recapGen      int64
	recapFailures int
	// turnId names the running turn, so an interrupt aimed at an earlier turn
	// can be told apart from one aimed at this one.
	turnId string
	// held is a model, effort or allocation set mid-turn, for lockSettled to apply; replaced, never edited.
	held *serverapi.SessionSettingsPatch
	// reply is the main conversation's reply as far as its numbered chunks carry it, which no history holds until
	// the reply is whole: a reader resuming the feed past those chunks finds its thinking and text only here.
	reply streamedReply
	// stepStartedAt is when the main conversation's model request under way began, which its thought is timed from.
	stepStartedAt time.Time
	// pumps counts live turn pumps and metadata loads. The agent releases its
	// turn slot when the event channel closes, but the pump keeps running past
	// that to release the slot and emit the boundary state event, which reads
	// settings off disk.
	pumps sync.WaitGroup
	// forking holds new turns off while the fork route copies the session's
	// files: messages queue behind it exactly as behind a turn, and endFork
	// drains them.
	forking      bool
	worktreeExit bool
	// archiveAfterTurn is an archive the running turn's end carries out, by whoever asked for it.
	archiveAfterTurn archiveOrigin
	// archiving is the archive holding the turn slot after that turn's end, so a message is refused rather than queued behind it.
	archiving   bool
	localShells int
	queued      []turnPrompt
	events      []serverapi.StreamEvent
	eventBytes  int
	seq         int64
	// feedReply is the reply the feed last named; a frame naming it again leaves it out.
	feedReply string
	// seqBase is the sequence this generation started at. createSession seeds
	// it from nextSeqSeed so each re-adoption numbers above the last: a stale
	// cursor from an earlier generation then lands below the window and is
	// answered with a truncation marker instead of a silently re-numbered
	// continuation.
	seqBase int64
	// lastCleared is the latest /clear's event, kept past the buffer for a feed followed off a cleared id.
	lastCleared serverapi.StreamEvent
	watchers    map[chan serverapi.StreamEvent]struct{}
	approvals   map[string]*pendingApproval
	lastActive  time.Time
	closed      bool
	// goalGen invalidates earlier pending goal checks so a cleared, replaced, or
	// paused goal cannot have the check it armed start a turn for it.
	goalGen int64
	// goalPending marks a goal between turns: from arming a check until it starts a turn or ends the loop.
	goalPending bool
	// goalWait is the check's wait on background work, which a check-in turn breaks up when it runs long.
	goalWait goalWait
	// goalOutage spaces out the checks a provider outage fails.
	goalOutage outageWait
	// wakeGen invalidates earlier pending auto-wakes so a burst of background
	// completions arms one continuation rather than one per result.
	wakeGen int64
	// lastRemote records the origin of the last turn that actually started so an
	// auto-wake continuation — a turn no origin asked for — runs at the
	// authority of whoever last drove the session rather than defaulting local.
	// Set at turn start, not on submit: a message that only queues (or is
	// rejected) must not redefine the origin of a turn already running.
	lastRemote bool
	schedules  *scheduleManager
	// awaitsOwner marks a session loaded while the computer is signed in to another account than its owner's. Nothing it
	// left unfinished goes on until /auth, as it would run on that sign-in.
	awaitsOwner bool
	// heldCommands are the saved commands a session that awaits its owner takes up then.
	heldCommands []foundCommand

	// stateMu serializes state-snapshot emission (see maybeEmitState) and guards
	// lastState; ls.mu cannot, because emitting takes it.
	stateMu   sync.Mutex
	lastState *serverapi.SessionState

	// childTurns marks subagents with a wire-driven turn in flight, so two
	// clients prompting one child get a conflict instead of interleaved turns.
	childTurns map[string]bool
	// childReplies is reply for each subagent answering a turn the user prompted on it.
	childReplies     map[string]streamedReply
	withdrawnNoteIds map[string][]string
	// lastUserMessageAt is when the newest user_message was numbered; the subagents started since belong to its turn.
	lastUserMessageAt time.Time
}

type pendingApproval struct {
	req    serverapi.ApprovalRequest
	answer chan serverapi.ApprovalAnswer
	// cancelled closes when an interrupt or shutdown resolves the request without
	// an answer; the in-turn confirm path has no other cancellation signal.
	cancelled chan struct{}
	// selfCancels marks a request that already watches its asker's context, so an
	// interrupt must leave it alone: a detached subagent's context survives the
	// interrupted turn, and an inline one's is cancelled with it either way.
	selfCancels bool
	answered    bool
	// stopped is why a stop no person made took the request down.
	stopped string
}

func (s *appServer) get(id string) *liveSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

// hosting is get for a feed resuming from cursor after.
func (s *appServer) hosting(id string, after int64) *liveSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostingLocked(id, after)
}

// hostingLocked also follows a /clear off id, but only for a cursor taken from a live session: a feed from 0 opens id's own transcript, whose viewer must not be moved to the conversation that replaced it.
func (s *appServer) hostingLocked(id string, after int64) *liveSession {
	if ls, ok := s.sessions[id]; ok {
		return ls
	}
	if ls := s.clearedTo[id]; after > 0 && ls != nil && s.sessions[ls.id] == ls {
		return ls
	}
	return nil
}

// unregisterLocked takes ls out of the registry, with the ids a /clear moved it off.
func (s *appServer) unregisterLocked(ls *liveSession) {
	delete(s.sessions, ls.id)
	for old, held := range s.clearedTo {
		if held == ls {
			delete(s.clearedTo, old)
		}
	}
	ls.mu.Lock()
	s.noteActivityLocked(ls.lastActive)
	ls.mu.Unlock()
}

// noteActivityLocked keeps the latest activity of a session leaving the registry, which lastActivityAt can no
// longer ask it for.
func (s *appServer) noteActivityLocked(at time.Time) {
	if at.UnixNano() > s.lastActivity {
		s.lastActivity = at.UnixNano()
	}
}

// currentId is the session's id for readers holding neither lock; /clear can
// move it.
func (ls *liveSession) currentId() string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.id
}

// sdkClient is the client a new session is built on: freshly resolved when the
// server has a resolver, falling back to the startup client when resolution
// fails so a transient credential-store error doesn't refuse the build.
func (s *appServer) sdkClient() *parallelworks.Client {
	if s.newClient != nil {
		if client, err := s.newClient(); err == nil {
			return client
		}
	}
	return s.client
}

// signedInClient is sdkClient with the account it signs in as, resolved again where another account signs in meanwhile.
func (s *appServer) signedInClient() (client *parallelworks.Client, account string) {
	for {
		account = currentPlatformSubject()
		client = s.sdkClient()
		if currentPlatformSubject() == account {
			return client, account
		}
	}
}

// createSession builds and registers a hosted agent for a new or resumed
// session id. It is the single chokepoint for the remote permission ceiling:
// the clamp lands on the mode this actually resolves, whether it came from the
// request or from the user's settings.
func (s *appServer) createSession(id string, req serverapi.CreateSessionRequest, resume, remote bool) (*liveSession, error) {
	release := s.beginCreate(id)
	defer release()
	if existing := s.get(id); existing != nil {
		// A concurrent adoption built it while this one waited for the claim.
		if !remote {
			existing.agent.terminalEnv.Set(req.TerminalEnv)
		}
		return existing, nil
	}

	var resumeSession *Session
	var resumeMessages []parallelworks.ChatMessage
	var resumeActivations []skilldef.Activation
	var err error
	if resume {
		// Another host can archive the session without clearing our pending handoff.
		pending, _ := s.peekUnload(id)
		if readSessionView(id).ArchivedAt != nil {
			s.forgetTaskHandoff(id, pending.taskHandoff)
			return nil, errSessionArchived
		}
		resumeSession, resumeMessages, resumeActivations, err = LoadSession(id)
		if err != nil {
			// The caller's existence check ran before this build won the per-id
			// claim, so a delete finishing in between leaves ENOENT here — a gone
			// session, not a store failure answering 500.
			if errors.Is(err, os.ErrNotExist) {
				return nil, errSessionNotFound
			}
			return nil, err
		}
	}
	if remote && req.AgentsJSON != "" {
		return nil, problems.HostOnly.New("ad-hoc agent definitions can start MCP processes and must be supplied on the hosting machine")
	}
	if resumeSession != nil {
		req.NoTools = req.NoTools || resumeSession.NoTools
		req.Notebook = cmp.Or(req.Notebook, resumeSession.Notebook)
		req.Agent = cmp.Or(req.Agent, resumeSession.MainAgent)
		req.AgentsJSON = cmp.Or(req.AgentsJSON, resumeSession.AgentsJSON)
	}

	// A resumed session keeps the workspace it was started in: the header wins
	// over a request value, since adoption happens on every message and a stray
	// workspace on one must not move the session's root. A request value fills
	// in only when the header records none (a synthesized header, from an
	// interrupted first write), which is the one way such a session can be
	// adopted at all. Only an attach that asks to move it overrides the header.
	workspace := req.Workspace
	fromHeader := resumeSession != nil && resumeSession.Workspace != "" && !req.MoveWorkspace
	if fromHeader {
		workspace = resumeSession.Workspace
	}
	// The daemon is a detached child whose cwd is wherever `daemon start` ran, so
	// it is never the caller's directory: falling back to it would root the agent
	// in an unrelated tree and let it edit there.
	if workspace == "" {
		return nil, invalid(problems.WorkspaceInvalid, `workspace is required; this session's transcript records none, so supply one to adopt it (the message body's "workspace" field)`)
	}
	// resolveWorkspace absolutizes against the process cwd, which for the daemon
	// is wherever `daemon start` ran — a relative path would root the agent there.
	if !filepath.IsAbs(workspace) {
		return nil, invalid(problems.WorkspaceInvalid, "workspace must be an absolute path")
	}
	ws, err := resolveWorkspace(workspace)
	if fromHeader && errors.Is(err, fs.ErrNotExist) {
		return nil, problems.WorkspaceInvalid.Newf("this session's workspace %q no longer exists; pick the session from /resume in piko to continue it in another directory", workspace).WithCause(err)
	}
	if err != nil {
		return nil, err
	}
	signIns := s.signIns.Load()
	client, signedIn := s.signedInClient()
	config.Organization.Refresh(s.ctx, client)
	// Workspace trust is a stdin prompt in the CLI; the daemon has no stdin, so
	// it takes the non-TTY stance: not-yet-trusted workspace settings and
	// definitions stay unloaded until an interactive run approves them.
	// Read once for all that follows, so that nothing applies but what the
	// approval was checked for. Repo-supplied agents, commands and skills become
	// agent instructions — a description reaches the Task tool schema, a body
	// becomes a system prompt, and a command file can shadow a built-in one — so
	// they wait on the same approval as the settings files.
	cfg := config.Read(s.ctx, ws)
	cfgSettings, defs, untrustedDefs := cfg.Settings(), cfg.Files.Definitions(), cfg.Files.Unapproved()

	// The agent definition is resolved per session — the CLI's launch-time
	// global cannot serve a daemon hosting many sessions at once.
	var adhoc map[string]agentdef.Def
	if req.AgentsJSON != "" {
		parsed, err := ParseAgentDefsJSON(req.AgentsJSON)
		if err != nil {
			return nil, err
		}
		adhoc = parsed
	}
	agents := newAgentCatalog(cfg.Files, adhoc)
	agentTypes, _ := agents.listed()
	var mainDef *agentdef.Def
	if req.Agent != "" {
		def, ok := agentTypes[req.Agent]
		if !ok {
			return nil, invalid(problems.AgentInvalid, "unknown agent %q; available: %s", req.Agent, strings.Join(slices.Sorted(maps.Keys(agentTypes)), ", "))
		}
		if def.Isolation != "" {
			return nil, invalid(problems.AgentInvalid, "agent %q declares isolation %q, which is not supported for the main session; use it only as a subagent type", req.Agent, def.Isolation)
		}
		mainDef = &def
	}

	if resumeSession == nil && req.ClaudeAccount == "" {
		req.ClaudeAccount = config.LoadUser().ClaudeAccount
	}
	if resumeSession == nil && req.AntigravityAccount == "" {
		req.AntigravityAccount = config.LoadUser().AntigravityAccount
	}
	antigravityAccount := req.AntigravityAccount
	if resumeSession != nil {
		antigravityAccount = resumeSession.AntigravityAccount
	}
	// Claimed for any model, as the Claude account below is.
	releaseAntigravityAccount, err := antigravityAccountUse.claim(antigravityAccount)
	if err != nil {
		return nil, err
	}
	defer releaseAntigravityAccount()
	if _, known := backends.ForName(req.Backend); req.Backend != "" && !known {
		return nil, invalid(problems.ModelInvalid, "unknown backend %q", req.Backend)
	}
	readyBackend := ""
	if req.Backend == "" && req.Model == "" && req.Allocation == "" && resumeSession == nil && (mainDef == nil || mainDef.Model == "") {
		req.Backend = rememberedBackend(s.ctx, s.sdkClient(), cfgSettings)
		readyBackend = req.Backend
	}

	// A resumed session's own model outranks the user's default: adoption happens
	// on every message to a session that is not live here, so letting the default
	// win would silently move a conversation onto another model.
	model := req.Model
	if model == "" && resumeSession != nil {
		model = resumeSession.Model
	}
	if model == "" && mainDef != nil {
		model = mainDef.Model
	}
	if model == "" {
		model = modelPreference(req.Backend, cfgSettings)
	}
	// A session saved on Claude Code's default keeps it until its next turn names the model; anything else starting on it starts on the model it recommends.
	recommend := model == claudeCodeDefaultModel && (resumeSession == nil || resumeSession.Model != claudeCodeDefaultModel)
	if model == "" && req.Backend == backendClaudeCode {
		model, recommend = claudeCodeDefaultModel, true
	}
	if req.Backend == backendACP && model == "" {
		model, err = antigravityStartModel(s.ctx, s.sdkClient(), antigravityAccount)
		readyBackend = backendACP
	} else {
		model, err = replaceAntigravityOldDefault(s.ctx, s.sdkClient(), antigravityAccount, model)
	}
	if err != nil {
		return nil, err
	}
	if req.Backend == backendNative && runsExternally(model) {
		return nil, invalid(problems.ModelInvalid, "select a platform model for the native backend")
	}
	if req.Backend == backendClaudeCode && !runsOnClaudeCode(model) {
		return nil, invalid(problems.ModelInvalid, "select a Claude Code model for the Claude Code backend")
	}
	if req.Backend == backendACP && !runsOnAntigravity(model) {
		return nil, invalid(problems.ModelInvalid, "select an Antigravity model for the acp backend")
	}
	if model == "" {
		return nil, invalid(problems.ModelInvalid, "model is required: pass one or set a default with the interactive TUI")
	}
	// The CLI rejects this shape up front; without the same check the daemon
	// builds the session, acquires its lease, and only fails on the first turn.
	if !strings.Contains(model, "/") {
		return nil, invalid(problems.ModelInvalid, "invalid model format %q; expected 'owner:provider/model-name'", model)
	}
	if err := validateEndpointModel(model); err != nil {
		return nil, err
	}
	account := req.ClaudeAccount
	if resumeSession != nil {
		account = resumeSession.ClaudeAccount
	}
	// Claimed for any model: a session can switch to Claude Code at any time, so its account counts as in use.
	releaseAccount, err := claudeAccountUse.claim(account)
	if err != nil {
		return nil, err
	}
	defer releaseAccount()
	if runsOnClaudeCode(model) {
		if readyBackend != backendClaudeCode {
			if err := requireClaudeCode(s.ctx, s.sdkClient()); err != nil {
				return nil, err
			}
		}
		if resumeSession == nil {
			if _, err := claudecode.AccountConfig(req.ClaudeAccount); err != nil {
				return nil, err
			}
		}
		if strings.TrimPrefix(model, serverapi.ClaudeModelPrefix) == "" {
			return nil, invalid(problems.ModelInvalid, "a Claude model such as sonnet is required")
		}
		if recommend {
			// Until Claude Code can say, as while the account is signed out, the session holds its default, which the first turn names.
			if recommended := s.claudeModels.recommendedFor(s.ctx, s.sdkClient(), account); recommended != "" {
				model = recommended
			}
		}
	} else {
		if backends.ForModel(model).Name() != readyBackend {
			if err := requireBackend(s.ctx, s.sdkClient(), model); err != nil {
				return nil, err
			}
		}
		if resumeSession == nil && runsOnAntigravity(model) {
			if _, err := antigravityConfig(antigravityAccount); err != nil {
				return nil, err
			}
		}
		if resumeSession == nil || model != resumeSession.Model {
			if err := refuseUnofferedModel(model, antigravityAccount); err != nil {
				return nil, err
			}
		}
	}

	// A session this daemon unloaded for its own reasons comes back on what it
	// was running: falling through to the user's current defaults would widen a
	// read-only session and re-bill an org one the moment eviction re-adopted
	// it. The in-memory record is freshest; the header's copy (written with
	// every header save) is what survives a daemon restart.
	prev, unloaded := s.peekUnload(id)
	taskHandoff := prev.taskHandoff
	recorded := resumeSession != nil && resumeSession.PermissionMode != ""
	// A header written after the unload is another process's doing — the lease
	// was free the whole time — and what it recorded outranks the memory of what
	// ran here before it. Idle eviction's own header save preserves UpdatedAt,
	// so it never outranks its own record.
	// Without the matching header the sender didn't get our reply and kept the waits itself.
	uncommitted := prev.taskHandoff != "" && (resumeSession == nil || resumeSession.TaskHandoff != prev.taskHandoff)
	if uncommitted || unloaded && recorded && resumeSession.UpdatedAt.After(prev.at) {
		prev, unloaded = unloadedSession{}, false
	}

	// A hand-edited settings value falls back to the default level rather than
	// 400ing every turn, but a value the caller passed is reported back to it.
	effort := serverapi.DefaultEffort
	switch {
	case req.Effort != "":
		level, ok := serverapi.ParseEffort(req.Effort)
		if !ok {
			return nil, invalid(problems.EffortInvalid, "invalid effort %q; expected one of: %s", req.Effort, strings.Join(serverapi.EffortLevels(), ", "))
		}
		effort = level
	case unloaded:
		effort = prev.effort
	case recorded:
		if level, ok := serverapi.ParseEffort(resumeSession.Effort); ok {
			effort = level
		}
	default:
		if level, ok := serverapi.ParseEffort(cfgSettings.Effort); ok {
			effort = level
		}
	}

	// Ordered like effort rather than by first non-empty value: a session that ran
	// with no allocation has to come back with none, or eviction quietly moves a
	// personal-model conversation onto whatever budget the user has saved.
	allocation := ""
	switch {
	case req.Allocation != "":
		allocation = req.Allocation
	case unloaded:
		allocation = prev.allocation
	case recorded:
		allocation = resumeSession.Allocation
	default:
		allocation = cfgSettings.Allocation
	}
	if runsExternally(model) && req.Allocation == "" {
		allocation = ""
	}

	// Only a remote caller is refused here: a local create comes from the CLI,
	// whose one-shot path rejects this up front and whose TUI prompts for an
	// allocation before the first turn. A remote client would instead get a
	// session whose every turn fails on the missing X-Allocation header.
	if allocation == "" && remote && serverapi.IsOrgModel(model) {
		return nil, invalid(problems.AllocationRequired, "an allocation is required for org provider models")
	}

	mode := permissions.ModeAcceptEdits
	requested := false
	switch {
	case req.PermissionMode != "":
		parsed, ok := permissions.ParseMode(req.PermissionMode)
		if !ok {
			return nil, invalid(problems.PermissionModeInvalid, "invalid permission mode %q", req.PermissionMode)
		}
		mode, requested = parsed, true
	case unloaded:
		mode = prev.mode
	case recorded:
		if parsed, ok := permissions.ParseMode(resumeSession.PermissionMode); ok {
			mode = parsed
		}
	case cfgSettings.PermissionMode != "":
		if parsed, ok := permissions.ParseMode(cfgSettings.PermissionMode); ok {
			mode = parsed
		}
	}
	// The definition's mode is a request clamped to the authority the caller
	// chose, matching the subagent invariant: a repo-shipped definition can
	// narrow the session but never raise it. A recovered mode was clamped when
	// the session started; clamping it again would undo a mode its owner chose
	// since, such as the one an approved plan switched to.
	if mainDef != nil && mainDef.PermissionMode != "" {
		defMode, ok := permissions.ParseMode(mainDef.PermissionMode)
		if !ok {
			return nil, invalid(problems.AgentInvalid, "agent %q has invalid permissionMode %q", req.Agent, mainDef.PermissionMode)
		}
		if !unloaded && !recorded {
			mode = permissions.Clamp(defMode, mode)
		}
	}
	// A resumed session keeps the reach its owner gave it; only a new one takes
	// the settings default. The --remote flag opens either.
	remoteControl := loadRemotePolicy().newSessionsOn
	switch {
	case req.RemoteControl != nil:
		remoteControl = *req.RemoteControl
	case unloaded:
		remoteControl = prev.remoteControl
	case resumeSession != nil:
		remoteControl = resumeSession.RemoteControl
	case remote:
		remoteControl = true
	}
	if runsOnClaudeCode(model) && allocation != "" {
		return nil, claudeUnsupported("allocations")
	}
	if runsOnAntigravity(model) && allocation != "" {
		return nil, antigravityUnsupported("allocations")
	}
	rules := cfg.PermissionRules()
	if remote {
		// Asking for a mode above the ceiling remotely is refused so the caller
		// learns its request was rejected; inheriting one from the owner's saved
		// default is silently clamped, since that caller never asked for it and
		// erroring would make the daemon unusable remotely for anyone who runs
		// bypass locally.
		if requested && aboveRemoteCeiling(mode) {
			return nil, aboveCeiling(mode)
		}
		// A session the owner runs above the ceiling refuses remote drive while it
		// is live, so neither eviction nor a daemon restart may turn that refusal
		// into a clamp: waiting out either would otherwise both hand the remote
		// origin the session and strip the mode its owner chose.
		if (unloaded || recorded) && aboveRemoteCeiling(mode) {
			return nil, aboveCeiling(mode)
		}
		mode = permissions.Clamp(mode, remoteCeiling())
		// Pre-approved commands are a standing grant, the class an approval's
		// allowRules saves, which remote answers are stripped of. Added
		// directories last the session only, as /add-dir's do.
		if len(req.AllowedTools) > 0 {
			return nil, problems.AboveRemoteCeiling.New("allowedTools pre-approves commands and cannot be set remotely").WithCause(errRemoteAboveCeiling)
		}
	}
	var prevDirs []string
	if unloaded {
		prevDirs = prev.addDirs
	}
	addDirs, err := sessionAddDirs(cfg, req.AddDirs, prevDirs)
	if err != nil {
		return nil, err
	}
	for _, raw := range req.AllowedTools {
		rules = append(rules, permissions.Rule{Raw: raw, Source: permissions.SourceCLI, Kind: permissions.KindAllow})
	}
	// The saved always-allow rules stay on the engine whichever origin builds
	// the session: origin is a property of each turn, not of the build, so the
	// engine's remote-turn ceiling (set per prompt in pumpTurn) is what keeps
	// them from pre-approving on a remote origin's behalf while a local turn on
	// the same session still uses them.

	lease, err := AcquireSessionLease(id)
	if err != nil {
		return nil, err
	}
	// The build below runs user code (hook construction, SessionStart hooks) on
	// the request goroutine, where a panic is recovered per-connection by
	// net/http: without this unwind the lease would survive with no holder,
	// refusing every other process for the whole stale window.
	registered := false
	var cancelUnregistered context.CancelFunc
	var builtAgent *Agent
	var builtLS *liveSession
	var startFired bool
	defer func() {
		if registered {
			return
		}
		// The heartbeat is already running once the session struct exists;
		// claiming the close here stops a takeover it detects mid-unwind from
		// tearing the same agent and lease down a second time. A lost claim means
		// that takeover already ran teardown, so this path must not run it again.
		if builtLS != nil && !builtLS.claimClose() {
			return
		}
		if cancelUnregistered != nil {
			cancelUnregistered()
		}
		// The build got as far as an agent (and possibly SessionStart hooks and
		// MCP subprocesses); released like teardown does, or the hook engine's
		// goroutines and the user's Start/End hook pairing would leak with it.
		if builtAgent != nil {
			if startFired {
				fireSessionEnd(s.ctx, builtAgent, reasonOther)
			}
			_ = builtAgent.Close(context.WithoutCancel(s.ctx))
			if builtAgent.Hooks() != nil {
				builtAgent.Hooks().Shutdown(5 * time.Second)
			}
		}
		lease.Release()
	}()
	// A handoff can commit between LoadSession and the lease claim. Retry rather than spend its record on a stale build.
	if current, _ := s.peekUnload(id); current.taskHandoff != taskHandoff {
		return nil, leaseHeld("session changed during handoff; try again")
	}
	if uncommitted {
		header, err := lastSessionHeader(id)
		if err != nil {
			return nil, err
		}
		if header != nil && header.TaskHandoff == taskHandoff {
			return nil, leaseHeld("session changed during handoff; try again")
		}
	}
	customCmds := skilldef.LoadCommandsFrom(defs)
	skills, skillDiags := skilldef.LoadFrom(defs)
	skilldef.ApplyDisabled(skills)

	schedules := newScheduleManager(nil)
	agentCfg := AgentConfig{
		ClaudeAccount:          req.ClaudeAccount,
		AntigravityAccount:     req.AntigravityAccount,
		ClaudeModels:           &s.claudeModels,
		ClaudeUsage:            s.claudeUsage,
		AntigravityUsage:       s.antigravityUsage,
		Client:                 client,
		Model:                  model,
		Effort:                 effort,
		Allocation:             allocation,
		Workspace:              ws,
		resuming:               resumeSession != nil,
		Mode:                   mode,
		Rules:                  rules,
		AddDirs:                addDirs,
		Notebook:               req.Notebook,
		MainAgent:              req.Agent,
		AgentsJSON:             req.AgentsJSON,
		RemoteControl:          remoteControl,
		DisableTools:           req.NoTools,
		SessionId:              id,
		CompactAt:              cfgSettings.CompactAt,
		AutoCompactWindow:      cfgSettings.AutoCompactWindow,
		MaxTurns:               cfgSettings.MaxTurns,
		MaxTurnTokens:          cfgSettings.MaxTurnTokens,
		DisableSkillShell:      cfgSettings.DisableSkillShellExecution != nil && *cfgSettings.DisableSkillShellExecution,
		CustomCommands:         customCmds,
		Skills:                 skills,
		SkillDiagnostics:       skillDiags,
		Schedules:              schedules,
		DefsWorkspace:          defs.Workspace,
		MCPServers:             cfgSettings.MCPServers,
		MCPConfigPaths:         cfg.MCPConfigPaths(),
		Agents:                 agents,
		MaxSubagentDepth:       cfgSettings.SubagentDepth,
		DisableTask:            cfgSettings.SubagentsDisabled(),
		MaxConcurrentSubagents: cfgSettings.SubagentConcurrency,
		SubagentDailyLimit:     cfgSettings.SubagentDailyLimit,
		SubagentMaxTurns:       cfgSettings.SubagentMaxTurns,
		SubagentTimeoutMinutes: cfgSettings.SubagentTimeoutMinutes,
		LogCtx:                 s.ctx,
	}
	var mainMCPNote string
	if mainDef != nil {
		agentCfg.OnlyTools = mainDef.Tools
		agentCfg.DenyTools = mainDef.Disallowed
		agentCfg.MaxTurns = mainDef.MaxTurns
		var inlineMCP map[string]settings.MCPServerConfig
		inlineMCP, mainMCPNote = resolveAgentMCPServers(func(name string) bool {
			_, ok := cfgSettings.MCPServers[name]
			return ok
		}, mainDef.MCPServers)
		agentCfg.MCPServers = withInlineMCPServers(cfgSettings.MCPServers, inlineMCP)
		agentCfg.InlineMCPServers = inlineMCP
	}
	agent := NewAgent(agentCfg)
	builtAgent = agent
	// Skill preloads run before the first turn sets its permission origin.
	agent.engine.SetRemoteTurn(remote)
	applyOwnerSettings(agent.engine)
	// The recorded owner survives account switches; only a fresh session (or a
	// pre-stamp header) takes the machine's current identity.
	owner := signedIn
	if resumeSession != nil && resumeSession.Owner != "" {
		owner = resumeSession.Owner
	}
	agent.SetOwner(owner)
	if mainDef != nil {
		// MCP servers connect in the background here, so a definition naming
		// only their tools cannot be known wrong yet.
		if err := agentToolMatchError(agent, mainDef, req.Agent, true); err != nil {
			return nil, err
		}
	}

	sessionCtx, cancelSession := context.WithCancel(s.ctx)
	cancelUnregistered = cancelSession
	// Each generation numbers its events above every earlier one, so a
	// reconnecting watcher's cursor can be classified against the current
	// window instead of colliding with a restarted count.
	seqSeed := s.nextSeqSeed()
	ls := &liveSession{
		id:            id,
		server:        s,
		agent:         agent,
		lease:         lease,
		ctx:           sessionCtx,
		cancelCtx:     cancelSession,
		startedAt:     time.Now(),
		seq:           seqSeed,
		seqBase:       seqSeed,
		watchers:      map[chan serverapi.StreamEvent]struct{}{},
		approvals:     map[string]*pendingApproval{},
		childTurns:    map[string]bool{},
		childReplies:  map[string]streamedReply{},
		lastActive:    time.Now(),
		untrustedDefs: untrustedDefs,
		schedules:     schedules,
	}
	foreign := ls.refuseUnlessOwner(signedIn)
	awaitsOwner := resumeSession != nil && foreign != nil
	ls.awaitsOwner = awaitsOwner
	builtLS = ls
	// Started before the build's user code, not after: SessionStart hooks and
	// definition walks can outlast the lease's stale window, and a lease with no
	// heartbeat mid-build invites the takeover it exists to prevent. The unwind
	// defer's cancel stops it when the build fails.
	go ls.heartbeatLoop(sessionCtx)

	agent.remoteLink = s.tunnel
	agent.turnHold = ls
	agent.archiver = ls
	// A panic in the turn goroutine ends a `pw piko` run's own process; here it
	// would end every hosted session on the machine. Contained like
	// guardSession: report, log the stack, drop this session only. The drop
	// runs on its own goroutine because the turn — released only after this
	// handler returns — is exactly what teardown's settle wait covers.
	agent.onTurnPanic = func(r any) {
		defer func() { _ = recover() }()
		fmt.Fprintf(os.Stderr, "session %s: turn panicked: %v\n%s", ls.currentId(), r, debug.Stack())
		ls.emit(serverapi.StreamEvent{Type: "error", Content: fmt.Sprintf("session stopped: piko hit an internal error during the turn: %v", r)})
		go func() {
			defer func() { _ = recover() }()
			ls.dropSelf(reasonPanic)
		}()
	}
	agent.onTurnEnd = ls.turnEnd
	agent.onPullRequest = func(id string) {
		if ls.server != nil {
			ls.server.lists.notify(id)
		}
	}
	agent.onDirsChanged = func() { ls.maybeEmitState() }

	agent.SetInteractiveCallbacks(
		func(ctx context.Context, tool, command, reason string) approval.Answer {
			answer, ok, stopped := ls.awaitApproval(s.ctx, serverapi.ApprovalRequest{
				Kind:     serverapi.ApprovalKindConfirm,
				Tool:     tool,
				Command:  command,
				Reason:   reason,
				Mode:     agent.PermissionModeString(),
				AllowDir: confirmAllowDir(command, reason),
			}, nil)
			r := approval.Answer{Withdrawn: true, Stopped: stopped}
			if ok {
				r = confirmResult(answer)
			}
			agent.applyConfirmAnswer(ctx, command, reason, r)
			return r
		},
		func(ctx context.Context, questions []serverapi.AskQuestion) (AskAnswer, error) {
			answer, ok := ls.requestApproval(ctx, serverapi.ApprovalRequest{Kind: serverapi.ApprovalKindAsk, CallId: approval.ToolCallID(ctx), Questions: questions}, ctx.Done())
			if !ok {
				// A nil ctx error here means the session was torn down, not that the
				// user dismissed the prompt, which is what an empty answer reports.
				if err := ctx.Err(); err != nil {
					return AskAnswer{}, err
				}
				return AskAnswer{}, errSessionClosed
			}
			return AskAnswer{Answers: askAnswers(questions, answer), Chat: answer.Chat, AnsweredBy: answer.AnsweredBy}, nil
		},
		func(ctx context.Context, plan, path string) (PlanDecision, error) {
			answer, ok := ls.requestApproval(ctx, serverapi.ApprovalRequest{
				Kind:     serverapi.ApprovalKindPlan,
				Plan:     plan,
				PlanPath: path,
				Mode:     agent.PermissionModeString(),
			}, ctx.Done())
			if !ok {
				if err := ctx.Err(); err != nil {
					return PlanDecision{}, err
				}
				return PlanDecision{}, errSessionClosed
			}
			decision := PlanDecision{
				Approved: answer.Allowed,
				Mode:     answer.Mode,
				Clear:    answer.Clear,
				Feedback: answer.Feedback,
				Plan:     answer.Plan,
			}
			// The mode is applied here, not left to the answering client, so the
			// tool's "session is now in X mode" result is true for every attached
			// UI; the answering TUI's own SetPermissionModeByName is idempotent.
			// A Clear's mode belongs to the conversation it restarts, so applying
			// it now would let the model build into a context being thrown away.
			// restartFromPlan applies it on the far side of the clear instead.
			if decision.Approved && decision.Mode != "" && !decision.Clear {
				agent.SetPermissionModeByName(ctx, decision.Mode)
				ls.maybeEmitState()
			}
			return decision, nil
		},
	)
	// Out-of-band sends (detached subagents, hook status) flow through the same
	// fan-out as turn events; a full pipe drops rather than blocks, matching
	// the interactive forwarder's deadlock stance.
	agent.SetUISend(ls.handleAgentMessage)

	if unloaded {
		agent.terminalEnv.Set(prev.terminalEnv)
	}
	if !remote {
		agent.terminalEnv.Set(req.TerminalEnv)
	}
	hookEngine, hookWarns := newHookEngine(s.ctx, cfg, agent)
	agent.AttachHooks(hookEngine)

	rebuildPrompt := resumeSession == nil
	goalHeld := false
	if resumeSession != nil {
		agent.resumeLoadedSession(s.ctx, resumeSession, resumeMessages, resumeActivations, prev.taskWaits)
		goalHeld = awaitsOwner && agent.holdGoal()
		if notice := agent.TakeWorktreeNotice(); notice != "" {
			agent.announceOnLoad("notice", notice)
		}
		if resumeSession.Goal != nil && resumeSession.Goal.Remote == nil && agent.goalUnfinished() {
			agent.announceOnLoad("notice", "This saved goal has no record of whether it was set locally or remotely, so it runs under the remote permission limits. To use local permissions, pause and resume it on this machine.")
		}
		// Resuming restores the model recorded in the header, which would silently
		// undo a model the caller asked for on this request. rebuildSystemPrompt
		// replaces the message ResumeLoadedSession just wrote; SetSystemPrompt
		// prepends, which would leave the turn carrying two system messages.
		if model != agent.Model() {
			agent.SetModel(model)
			rebuildPrompt = true
		}
		// A workspace the caller just supplied for a header that recorded none, or
		// moved the session to, is persisted, so the next adoption needs nothing.
		if resumeSession.Workspace == "" || req.MoveWorkspace {
			if err := agent.saveHeader(); err != nil {
				agent.announceAs("warning", "save session header: "+err.Error())
			}
		}
	}
	var skippedPreloads []string
	if mainDef != nil {
		// A preload can run shell commands: use the restored baseline and worktree.
		skippedPreloads = agent.setPromptFraming(s.ctx, specializationSuffix(mainDef.Prompt), mainDef.Skills)
		rebuildPrompt = true
	}
	if rebuildPrompt {
		agent.rebuildSystemPrompt(s.ctx)
	}
	if resumeSession == nil {
		// The caller is handed this id before the first turn writes anything. With
		// no header on disk the session stops existing the moment idle eviction
		// releases it, and the id the caller is holding starts answering 404.
		if err := agent.saveHeader(); err != nil {
			agent.announceAs("warning", "save session header: "+err.Error())
		} else {
			agent.repoBaseline.Flush() // An idle session may be forked or evicted before its first turn.
		}
	}
	// After the resume, which replaces the history in memory with the file's.
	for _, w := range hookWarns {
		agent.announceOnLoad("warning", fmt.Sprintf("hooks: %s", w))
	}
	if note := skippedSkillsNote(skippedPreloads); note != "" {
		agent.announceOnLoad("warning", note)
	}
	if mainMCPNote != "" {
		agent.announceOnLoad("warning", mainMCPNote)
	}
	var savedCrons []SessionCron
	if resumeSession != nil {
		savedCrons = resumeSession.Crons
	}
	schedules.bind(sessionCtx, ls, savedCrons)
	if unloaded {
		schedules.restoreSelf(prev.selfWake)
	}
	if awaitsOwner && prev.limitWait != nil {
		ls.lastRemote = prev.limitWait.Remote
		agent.handedOffWait.Store(&waitHandoff{resumeAt: prev.limitWait.ResumeAt, outage: prev.limitWait.Outage, retry: prev.limitWait.Retry})
	}
	// Settled before anything can take the session, as a sign-in may have it go on from then.
	var commands []foundCommand
	if root := agent.savedCommandsFolder(); resumeSession != nil && root != "" {
		agent.shellTasks.clearSettledCommands(root)
		commands = unreportedCommands(root)
		if len(commands) > 0 && (!unloaded || prev.lastRemote) {
			// With no record of who drove the session last, as after a crash, the turn a result wakes gets the narrower,
			// remote permissions. Set even when the commands aren't taken up here, as the next unload records it.
			ls.mu.Lock()
			ls.lastRemote = true
			ls.mu.Unlock()
		}
	}
	if awaitsOwner {
		// A result would wake the session on another account's sign-in.
		ls.heldCommands = commands
	}
	if awaitsOwner && (goalHeld || schedules.active() || prev.limitWait != nil || len(prev.taskWaits) > 0) {
		agent.announceOnLoad("notice", "Paused: "+foreign.Error())
	}

	// Re-adopting a session this daemon unloaded is not a new session: firing
	// SessionStart again would run the user's hooks once per idle gap, against a
	// SessionEnd eviction deliberately suppressed. An unload whose SessionEnd
	// did fire (a panic drop) starts over, pairing the hooks up again. One still
	// waiting for its first turn goes on waiting, and one that awaits its owner starts to, as a hook can ask the model.
	starts := !unloaded || prev.sessionEnded
	if (req.HoldStartHooks && !resume) || prev.startHooksHeld || awaitsOwner && starts {
		agent.startHooksHeld.Store(true)
		if len(resumeMessages) > 0 {
			agent.heldStartSource = "resume"
		}
	} else if starts {
		startFired = true
		for _, n := range startHooks(s.ctx, agent, resumeSession, false) {
			agent.announceOnLoad("notice", "hook: "+n)
		}
	}
	agent.ConnectMCPBackground(sessionCtx, func(server string, toolCount, promptCount int, err error) {
		// Typed so clients re-merge the prompt palette and update the /mcp
		// browser off it; the human-readable line rides along for watchers that
		// render only text.
		status := serverapi.MCPStatus{Server: server, Tools: toolCount, Prompts: promptCount}
		if err != nil {
			status.Err = err.Error()
			agent.announceOnLoad("warning", fmt.Sprintf("mcp %s: %v", server, err))
		}
		ls.emit(serverapi.StreamEvent{Type: serverapi.EventMCPStatus, Mcp: &status})
	})

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, problem.Status(http.StatusConflict, "session is no longer live: the daemon is shutting down").WithCause(errSessionClosed)
	}
	// Past the last thing that can refuse the build, so the remembered mode is
	// only spent on an adoption that actually happens — a panic in the hook or
	// MCP wiring above must leave it for the retry.
	delete(s.unloaded, id)
	// A cleared conversation resumed under its own id is no longer the way to the session that replaced it.
	delete(s.clearedTo, id)
	// Stop and clear can reach the session while metadata loads, before the waits resume.
	var waitEpoch int
	if unloaded && len(prev.taskWaits) > 0 {
		waitEpoch = agent.stageTaskWaits(prev.taskWaits, !awaitsOwner)
	}
	s.sessions[id] = ls
	s.adoptPendingLocked(ls)
	s.mu.Unlock()
	s.lists.notify(id)
	registered = true
	if s.signIns.Load() != signIns {
		s.followSignIn(s.ctx, ls)
	}
	// Loaded before the first snapshot so it reports the model's real window,
	// which clients size their pastes against; a default the next state then
	// corrects would flip the web's pastes between card and text. Every turn
	// loads it anyway, so a session that goes on to run one waits no longer.
	metaCtx, cancelMeta := context.WithTimeout(ls.ctx, unknownContextRefreshTimeout)
	agent.ensureModelMetadata(metaCtx)
	cancelMeta()
	// Asking Claude Code takes seconds, longer than adoption should wait.
	if runsOnClaudeCode(agent.Model()) {
		ls.loadModelMetadata()
	}
	// `pw piko --remote` is the owner turning remote control on, as /rc and a
	// --remote resume (a settings patch) are.
	s.tunnel.nudge(!remote && req.RemoteControl != nil && *req.RemoteControl)
	if !awaitsOwner {
		agent.resumeSavedCommands(commands)
	}
	// The first state snapshot lands in the replay buffer, so every watcher —
	// parked ones just handed over included — starts with the control surface
	// instead of waiting for something to change it.
	ls.maybeEmitState()
	if awaitsOwner {
		return ls, nil
	}
	// A goal the transcript left running restarts here: adoption is the only
	// point a session with no turn behind it can owe one.
	ls.armGoalCheck()
	if unloaded && prev.limitWait != nil {
		ls.resumeLimitWait(*prev.limitWait)
	}
	if unloaded && len(prev.taskWaits) > 0 {
		agent.resumeTaskWaits(ls.ctx, prev.taskWaits, waitEpoch)
	}
	return ls, nil
}

func (ls *liveSession) waitsForOwner() bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.awaitsOwner
}

// resumeForOwner goes on with what a session left unfinished, once /auth has its owner signed in or gives it to the
// account that is.
func (ls *liveSession) resumeForOwner() {
	if ls.refuseForeignOwner() != nil {
		return
	}
	ls.mu.Lock()
	awaited := ls.awaitsOwner && !ls.closed
	commands := ls.heldCommands
	if awaited {
		ls.awaitsOwner, ls.heldCommands = false, nil
	}
	ls.mu.Unlock()
	if !awaited {
		return
	}
	ls.agent.resumeSavedCommands(commands)
	ls.agent.releaseGoal()
	ls.maybeEmitState()
	ls.armGoalCheck()
	ls.keepHandedOffWaits()
}

func (ls *liveSession) loadModelMetadata() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.closed {
		return
	}
	// Counted under the session lock like a turn pump, so the teardown that
	// interrupts the query waits for it: the CLI keeps writing its config
	// directory while it unwinds.
	ls.pumps.Go(func() {
		ls.agent.ensureModelMetadata(ls.ctx)
		ls.agent.resolveClaudeContextWindow(ls.ctx)
		ls.maybeEmitState()
	})
}

// checkSessionId rejects anything that is not a concrete stored session id;
// "latest" resolves against the caller's store, which the daemon does not share.
func checkSessionId(id string) error {
	if !isSessionRef(id) || id == "latest" {
		return fmt.Errorf("%w %q", errInvalidSessionId, id)
	}
	return nil
}

// ensureLive returns the hosted session, adopting a saved transcript when the
// session is not currently live in this daemon. workspace matters only for a
// transcript whose header records none; a recorded header always wins.
func (s *appServer) ensureLive(id, workspace string, remote bool) (*liveSession, error) {
	return s.adopt(id, serverapi.CreateSessionRequest{Workspace: workspace}, remote)
}

// adopt is ensureLive with the whole adoption request; a hosted session takes only its TerminalEnv.
func (s *appServer) adopt(id string, req serverapi.CreateSessionRequest, remote bool) (*liveSession, error) {
	if ls := s.get(id); ls != nil {
		if !remote {
			ls.agent.terminalEnv.Set(req.TerminalEnv)
		}
		return ls, nil
	}
	if err := checkSessionId(id); err != nil {
		return nil, err
	}
	if exists, err := sessionFileExists(id); err != nil {
		return nil, err
	} else if !exists {
		return nil, errSessionNotFound
	}
	return s.createSession(id, req, true, remote)
}

const (
	msgSessionNotFound      = "session not found"
	msgSessionClosed        = "session is no longer live"
	msgSessionArchived      = "session is archived; open it from the resume picker to restore it"
	msgRemoteControlOff     = "remote control is off for this session; run /rc on the machine hosting it"
	msgClaudeSignInRequired = "Claude Code is not signed in; open /claude-code and press l to sign in"
	msgRemoteStartOff       = "starting sessions remotely is off on this machine; run /rc setup in piko there to turn it on"
	msgRemoteShellOff       = "running ! commands remotely is off on this machine; turn on \"Allow remote shell commands\" under /settings in piko there"
	msgRemoteControlLocal   = "remote control can only be changed from the machine hosting the session"
	msgMachineManaged       = "this machine's administrator sets remote control in /etc/pw/code.json, so it can't be changed here"
	msgInvalidSessionId     = "invalid session id"
	msgQueueFull            = "too many messages queued on this session"
	msgApprovalResolved     = "approval not found or already answered"
)

var (
	errSessionNotFound    = errors.New(msgSessionNotFound)
	errSessionClosed      = errors.New(msgSessionClosed)
	errSessionArchived    = errors.New(msgSessionArchived)
	errRemoteAboveCeiling = errors.New("session runs above the remote permission ceiling")
	errRemoteControlOff   = errors.New(msgRemoteControlOff)
	errRemoteStartOff     = errors.New(msgRemoteStartOff)
	errRemoteShellOff     = errors.New(msgRemoteShellOff)
	errRemoteControlLocal = errors.New(msgRemoteControlLocal)
	errMachineManaged     = errors.New(msgMachineManaged)
	errInvalidSessionId   = errors.New(msgInvalidSessionId)
	errInvalidRequest     = errors.New("invalid request")
	errQueueFull          = errors.New(msgQueueFull)
	errOwnerMismatch      = errors.New("signed-in account changed")
	errHostOnly           = errors.New("only available on the machine hosting the session")
	errApprovalResolved   = errors.New(msgApprovalResolved)
)

// aboveCeiling refuses a remote origin a session in mode, wider than its ceiling.
func aboveCeiling(mode permissions.Mode) error {
	return problems.AboveRemoteCeiling.Newf("session runs in %s, above the remote permission ceiling; drive it from the machine hosting it", mode).WithCause(errRemoteAboveCeiling)
}

// invalid is a problem with the caller's input; errInvalidRequest matches it.
func invalid(t *problem.Type, format string, args ...any) error {
	return t.Newf(format, args...).WithCause(errInvalidRequest)
}

// currentPlatformSubject identifies the machine's signed-in platform identity
// (user:<name>@<server>) from the local credential config; empty disables
// owner checks rather than failing session builds. A var so tests can
// simulate account switches.
var currentPlatformSubject = func() string {
	identity, err := resolvePlatformIdentity()
	if err != nil {
		return ""
	}
	return identity.CanonicalName
}

// resolvePlatformIdentity reads the machine's signed-in identity fresh from the
// credential config, so the daemon follows a `pw auth` in another shell.
func resolvePlatformIdentity() (*parallelworks.Identity, error) {
	cfg, err := parallelworks.LoadCredentialConfig()
	if err != nil {
		return nil, err
	}
	var opts []parallelworks.ResolveOption
	contextName, platformHost := host.Current().Selected()
	if contextName != "" {
		opts = append(opts, parallelworks.WithContext(contextName))
	}
	if platformHost != "" {
		opts = append(opts, parallelworks.WithPlatformHost(platformHost))
	}
	identity, err := cfg.ResolveIdentity(opts...)
	if err != nil {
		return nil, err
	}
	if identity == nil {
		return nil, parallelworks.ErrNoCredentials
	}
	return identity, nil
}

// displaySubject renders an owner stamp for humans: bob@platform.example.com.
func displaySubject(subject string) string {
	return strings.TrimPrefix(subject, "user:")
}

// refuseForeignOwner blocks spending on a session owned by a different
// platform identity than the machine is signed in as: an account switch must
// never silently migrate a conversation's billing and authority. Viewing stays
// allowed (the OS user can read the transcript files regardless), and an
// explicit /auth inside the session re-stamps it deliberately.
func (ls *liveSession) refuseForeignOwner() error {
	return ls.refuseUnlessOwner(currentPlatformSubject())
}

func (ls *liveSession) refuseUnlessOwner(current string) error {
	owner := ls.agent.Owner()
	if owner == "" || ls.agent.HoldsOwnCredential() {
		return nil
	}
	if current == "" || current == owner {
		return nil
	}
	return problems.OwnerMismatch.Newf("this session belongs to %s, but this computer's pw is now signed in as %s; sign in as %s with /auth to continue, or start a new session", displaySubject(owner), displaySubject(current), displaySubject(owner)).WithCause(errOwnerMismatch)
}

// remoteShellBudget leaves ingress's 30s forward room for the turn wait, the hooks and the kill.
var remoteShellBudget = 24 * time.Second

// remoteShellPostHookTime is held back from the command for the owner's PostToolUse hooks.
const remoteShellPostHookTime = 4 * time.Second

const remoteShellStopped = "[stopped: a ! command sent remotely ran out of time; run longer ones from the terminal]"

const msgShellBusy = "session is busy: run the command once the turn or command ahead of it finishes"

// maxRemoteShellCommand matches ingress's cap, in characters as its schema counts them; the terminal's own ! has none.
const maxRemoteShellCommand = 64 << 10

// runRemoteShell refuses mid-turn, as waiting would outlast the forward, and runs in bash, the shell its checks model.
func (ls *liveSession) runRemoteShell(command string) (serverapi.ShellResponse, bool, error) {
	if !loadRemotePolicy().remoteShell {
		return serverapi.ShellResponse{}, false, errRemoteShellOff
	}
	if utf8.RuneCountInString(command) > maxRemoteShellCommand {
		return serverapi.ShellResponse{}, false, shellRefused("it is longer than the 64 KiB a remote ! command may be")
	}
	deadline := time.Now().Add(remoteShellBudget)
	if err := ls.claimQuietWindow(); err != nil {
		if errors.Is(err, ErrTurnBusy) {
			return serverapi.ShellResponse{}, false, problems.SessionBusy.New(msgShellBusy)
		}
		return serverapi.ShellResponse{}, false, err
	}
	defer ls.endFork()
	// Like a turn, the run belongs to the session: a request gone mid-run still records it and meets its PostToolUse hooks.
	hookCtx, cancel := context.WithDeadline(ls.ctx, deadline)
	defer cancel()
	// Checked after the wait, so a mode narrowed while it lasted still applies.
	ceiling := remoteCeiling()
	mode := ls.agent.engine.TurnModeForOrigin(true, ceiling)
	preContext, err := ls.refuseRemoteShell(hookCtx, command, ceiling)
	if err != nil {
		return serverapi.ShellResponse{}, false, err
	}
	var stop string
	run := shortcutRun{shell: "bash", by: deadline, stopped: remoteShellStopped}
	run.sandbox, run.unsandboxed = shellSandboxFor(hookCtx, ls.agent.cwd(), ls.agent.approvedWriteDirs.roots(), shellOrigin{mode: mode, remote: true, engine: ls.agent.engine}, false)
	if sb := run.sandbox; sb != nil && sb.err != nil {
		return serverapi.ShellResponse{}, false, shellRefused("couldn't sandbox the command: %s", sb.err)
	}
	if ls.agent.Hooks().HasHooks(hooks.PostToolUse) {
		run.by = run.by.Add(-remoteShellPostHookTime)
	}
	run.after = func(output string) string {
		result := ls.agent.Tools().postToolUse(hookCtx, "Bash", "", permissions.BashInput(command), TextResult(output))
		ls.warnHookNotices(result.HookNotices)
		if result.EndTurn {
			stop = cmp.Or(result.EndReason, "a PostToolUse hook stopped it")
		}
		return prependContext(result.Text, preContext)
	}
	if time.Until(run.by) < minShortcutTime {
		return serverapi.ShellResponse{}, false, shellRefused("its PreToolUse hooks used the time a remote ! command has")
	}
	res, err := ls.agent.runShortcut(ls.ctx, command, run)
	if errors.Is(err, ErrTurnBusy) {
		return serverapi.ShellResponse{}, false, problems.SessionBusy.New(msgShellBusy)
	}
	return serverapi.ShellResponse{Output: res.output, Stop: stop, ReplyId: res.replyId}, res.recorded, err
}

// shellRefused is a remote `!` command only the hosting machine may run; the reason reaches the web in its own language's sentence.
func shellRefused(format string, args ...any) error {
	reason := fmt.Sprintf(format, args...)
	return problems.ShellRefused.New("this command can only run from the machine hosting the session: "+reason).With("reason", reason).WithCause(errHostOnly)
}

// refuseRemoteShell allows what a remote approval of the same Bash call could; typing it is the approval.
func (ls *liveSession) refuseRemoteShell(ctx context.Context, command string, ceiling permissions.Mode) (preContext []string, err error) {
	// The request was let in before the wait; remote control or remote ! commands turned off since then still refuse.
	if !ls.agent.RemoteControl() {
		return nil, errRemoteControlOff
	}
	if !loadRemotePolicy().remoteShell {
		return nil, errRemoteShellOff
	}
	if err := ls.refuseAboveCeiling(ceiling); err != nil {
		return nil, err
	}
	if err := ls.refuseForeignOwner(); err != nil {
		return nil, err
	}
	if _, ok := ls.agent.Tools().lookup("Bash"); !ok || ls.agent.NoToolsMode() {
		return nil, shellRefused("this session has no Bash tool")
	}
	verdict, reason := checkShellCommand(ls.agent.engine, command, ls.agent.workspace, true, ceiling, true, ls.agent.repositoryBaseline())
	switch verdict {
	case shellAllowed, shellApproved:
	default:
		if engine := ls.agent.Hooks(); engine.HasHooks(hooks.PermissionDenied) {
			engine.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput("Bash", "", permissions.BashInput(command), reason, "mode"))
		}
		if verdict == shellConfig {
			return nil, shellRefused("it %s", reason)
		}
		return nil, shellRefused("%s", reason)
	}
	return ls.refuseByHooks(ctx, command, verdict == shellApproved, reason)
}

// refuseByHooks applies the owner's PreToolUse and PermissionRequest hooks, answering with PreToolUse's context for the model; a rewrite refuses, as what runs must be what was typed.
func (ls *liveSession) refuseByHooks(ctx context.Context, command string, confirmed bool, confirm string) ([]string, error) {
	engine := ls.agent.Hooks()
	args := permissions.BashInput(command)
	var preContext []string
	if engine.HasHooks(hooks.PreToolUse) {
		out, err := engine.Dispatch(ctx, hooks.PreToolUse, hooks.PreToolUseInput("Bash", "", args))
		if err != nil {
			return nil, shellRefused("its PreToolUse hooks did not run: %v", err)
		}
		ls.warnHookNotices(hooks.Notices(out))
		if out.Permission == hooks.PermissionDeny || out.Block || !out.Continue {
			reason := hooks.Reason(out, "blocked")
			engine.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput("Bash", "", args, reason, "hook"))
			return nil, shellRefused("a PreToolUse hook denied it: %s", reason)
		}
		if len(out.UpdatedInput) > 0 {
			return nil, shellRefused("a PreToolUse hook rewrites it")
		}
		preContext = out.AdditionalContext
		// As in the Bash tool, a hook's allow, or its ask that typing answered, skips the confirmation.
		if out.Permission != "" {
			return preContext, nil
		}
	}
	if !confirmed {
		return preContext, nil
	}
	allowed, feedback, resolved, notices := hooks.ResolvePermissionRequest(ctx, engine, "Bash", args, confirm)
	// A PermissionRequest hook that failed to run lets the typed command through, so its failure must show.
	ls.warnHookNotices(notices)
	if resolved && !allowed {
		return nil, shellRefused("a PermissionRequest hook denied it: %s", feedback)
	}
	return preContext, nil
}

// warnHookNotices fans notices out unnumbered: a numbered warning outside a turn opens one in the web transcript that no done event ever closes.
func (ls *liveSession) warnHookNotices(notices []string) {
	for _, notice := range notices {
		ls.emitEphemeral(serverapi.StreamEvent{Type: "warning", Content: notice})
	}
}

// refuseRemoteDrive reports whether a remote origin may not drive this session.
// The ceiling is applied when a session is built, but one already live at a
// wider mode belongs to the local user who chose it: narrowing it would change
// a session out from under them, so the remote request is refused instead.
func (ls *liveSession) refuseRemoteDrive(remote bool) error {
	if !remote {
		return nil
	}
	return ls.refuseAboveCeiling(remoteCeiling())
}

func (ls *liveSession) refuseAboveCeiling(ceiling permissions.Mode) error {
	if mode := ls.agent.engine.Mode(); exceedsCeiling(mode, ceiling) {
		return aboveCeiling(mode)
	}
	return nil
}

// turnPrompt is one queued user message: literal text, or a deferred skill/
// custom-command expansion. Expansion runs shell injections and grants the
// skill's allowed-tools on the session's one permission engine, so it must run
// on the turn it belongs to — expanded at submit time it would arm the turn
// already running (and be wiped by that turn's exit before its own turn
// starts), and a submit retried across an eviction would run the shell twice.
type turnPrompt struct {
	text    string
	resolve func(ctx context.Context) string
	// hostOnly says why a remote origin can't run the skill or command the message
	// names, as its definition stands when called. It is nil for a message that names
	// none, for an MCP prompt, whose text runs no shell, and for a scheduled prompt,
	// whose shell is left to the permission check.
	hostOnly func() error
	// remote marks a prompt submitted from a remote origin; the turn it starts
	// runs with the engine's remote ceiling in force, so the local user's
	// standing grants never execute on a remote origin's behalf.
	remote bool
	// turnId is stamped on every event the turn emits, so a client holding
	// several submissions can attribute the stream to the message that caused
	// it. Auto-wake continuations mint their own.
	turnId     string
	images     []modelimage.Attachment
	pastes     []sessionPaste
	scheduleID string
	wake       bool // the daemon started the turn to deliver background results
	// label names a prompt expanded before its turn, carried with it so no other queued turn takes it.
	label      turnLabel
	unattended bool
	resumeWait waitHandoff
}

func newTurnId() string {
	return "tn-" + textutil.RandomHex(8)
}

// promptless is a turn no message started, as a /goal step or an auto-wake.
func (p turnPrompt) promptless() bool {
	return p.text == "" && len(p.images) == 0
}

// shown is the prompt as its turn's user_message shows it: as typed, when a command expanded it.
func (p turnPrompt) shown() string {
	if p.label.typed {
		return p.label.text
	}
	return p.text
}

func (p turnPrompt) value(ctx context.Context) string {
	if p.resolve == nil {
		return p.text
	}
	return p.resolve(ctx)
}

// submit sends a user message: it starts a turn when the session is idle and
// queues the prompt otherwise, draining in order as turns finish.
func (ls *liveSession) submit(p turnPrompt) (queued bool, err error) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	// A session dropped for a lost lease must never write again, even for a
	// request that grabbed its pointer just before the takeover.
	if ls.closed {
		return false, errSessionClosed
	}
	if ls.archiving {
		return false, errSessionArchived
	}
	if ls.worktreeExit {
		return false, problems.SessionBusy.New("session is leaving its worktree; retry once it settles").WithCause(ErrTurnBusy)
	}
	ls.lastActive = time.Now()
	if p.scheduleID == "" {
		// The user has seen where things stand, so a long wait may check in again,
		// a full interval after this turn ends rather than straight after it. The
		// check polls only while the session is idle, so it restarts the clock then.
		ls.goalWait.unanswered, ls.goalWait.last = 0, time.Time{}
	}
	if ls.turnActive || ls.forking {
		// Bounded because the daemon holds the queue in memory and runs every
		// entry back to back when the turn ends: a retry loop pointed at a busy
		// session would otherwise grow it without limit and then execute all of it.
		if len(ls.queued) >= maxQueuedMessages {
			return false, problems.QueueFull.New(msgQueueFull).WithCause(errQueueFull)
		}
		if p.scheduleID == "" {
			ls.cancelArchiveLocked(archiveCanceledByMessage)
			i := len(ls.queued)
			for i > 0 && ls.queued[i-1].scheduleID != "" {
				i--
			}
			ls.queued = append(ls.queued, turnPrompt{})
			copy(ls.queued[i+1:], ls.queued[i:])
			ls.queued[i] = p
		} else {
			ls.queued = append(ls.queued, p)
		}
		return true, nil
	}
	ls.startTurnLocked(p)
	return false, nil
}

// withdrawQueued drops a queued message before its turn starts, reporting
// false once it has started (or never was queued), which the caller cannot undo.
func (ls *liveSession) withdrawQueued(turnId string) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for i, p := range ls.queued {
		if p.turnId == turnId {
			ls.queued = append(ls.queued[:i:i], ls.queued[i+1:]...)
			return true
		}
	}
	return false
}

func (p turnPrompt) isUserMessage() bool {
	return !p.promptless() && p.scheduleID == ""
}

// queuedMessages is the messages in queued, as each turn's user_message will show it.
func (ls *liveSession) queuedMessages(queued []turnPrompt) []serverapi.PendingMessage {
	var out []serverapi.PendingMessage
	for _, p := range queued {
		if !p.isUserMessage() {
			continue
		}
		m := serverapi.PendingMessage{Text: p.shown(), Pastes: waitingPasteViews(p.pastes), Images: ls.agent.echoedImages.previews(p.images), TurnId: p.turnId}
		m.ImageRefs = ls.resendable(p.images, m.Images)
		out = append(out, m)
	}
	return out
}

// steeredMessages is the direction waiting for the model, as each user_note will show it.
func (ls *liveSession) steeredMessages() []serverapi.PendingMessage {
	var out []serverapi.PendingMessage
	for _, n := range ls.agent.pendingUserNotes() {
		ev := ls.agent.userNoteEvent(n)
		out = append(out, serverapi.PendingMessage{Text: ev.Content, Pastes: ev.Pastes, Images: ev.Images, ImageRefs: ls.resendable(n.images, ev.Images), NoteId: n.id})
	}
	return out
}

// resendable is the uploads a message taken back sends again: none unless each image was an upload with a preview.
func (ls *liveSession) resendable(images []modelimage.Attachment, previews []serverapi.ImageContent) []serverapi.ImageRef {
	if len(images) == 0 || len(previews) != len(images) {
		return nil
	}
	session := ls.currentId()
	refs := make([]serverapi.ImageRef, 0, len(images))
	for _, img := range images {
		if uploaded, err := isUpload(session, img.Path); err != nil || !uploaded {
			return nil
		}
		refs = append(refs, serverapi.ImageRef{Placeholder: img.Placeholder, Path: img.Path, Mime: img.Mime})
	}
	return refs
}

func (ls *liveSession) cancelScheduled(id string) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	kept := ls.queued[:0]
	for _, p := range ls.queued {
		if p.scheduleID != id {
			kept = append(kept, p)
		}
	}
	ls.queued = kept
}

// enqueueScheduled reports whether it took the prompt; one it refuses stays due.
func (ls *liveSession) enqueueScheduled(id, text string, remote bool) bool {
	if ls.waitsForOwner() {
		return false
	}
	p := turnPrompt{text: text, remote: remote, scheduleID: id, turnId: newTurnId()}
	if slashName, slashArgs, ok := serverapi.SplitSlashInvocation(text); ok && ls.agent != nil {
		// Scheduled text may be the model's, so it labels the turn without counting as the user's words.
		p.label = turnLabel{text: text}
		p.resolve = func(ctx context.Context) string {
			return ls.agent.ResolveScheduledPrompt(ctx, slashName, slashArgs, text)
		}
	}
	_, err := ls.submit(p)
	return err == nil
}

func (ls *liveSession) remoteTurn() bool {
	return ls.agent != nil && ls.agent.engine != nil && ls.agent.engine.RemoteTurn()
}

func (ls *liveSession) saveSchedules(jobs []SessionCron) error {
	if ls.agent == nil {
		return nil
	}
	return ls.agent.setSessionCrons(jobs)
}

func isUpload(session, path string) (bool, error) {
	expected, err := appdirs.CachePath("code-images", session, filepath.Base(path))
	return err == nil && path == expected, err
}

// imageAttachments loads message image references from the session's own image
// cache. Each ref must be exactly the path the upload route returned — the
// cache file for this session and the ref's base name — so a message body can
// never read an arbitrary file into the model.
func (ls *liveSession) imageAttachments(refs []serverapi.ImageRef) ([]modelimage.Attachment, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	session := ls.currentId()
	out := make([]modelimage.Attachment, 0, len(refs))
	for _, ref := range refs {
		uploaded, err := isUpload(session, ref.Path)
		if err != nil {
			return nil, err
		}
		if !uploaded {
			return nil, invalid(problems.ImageInvalid, "image %q is not an attachment of this session", ref.Path)
		}
		data, err := os.ReadFile(ref.Path)
		if err == nil {
			data, err = modelimage.Fit(data)
		}
		if err != nil {
			return nil, problems.ImageInvalid.Newf("image %q could not be read", filepath.Base(ref.Path)).WithCause(errors.Join(errInvalidRequest, err))
		}
		out = append(out, modelimage.Attachment{
			Placeholder: ref.Placeholder,
			Path:        ref.Path,
			Mime:        http.DetectContentType(data),
			Data:        data,
		})
	}
	return out, nil
}

// resolveUserPrompt validates a "/skill args" or "/custom-command args"
// invocation the way the one-shot path does — a wire client must not have a
// skill it named silently answered by the model — and refuses interactive-only
// and unknown command names, so those still answer 422 at submit time. The
// expansion itself is deferred into the returned prompt (see turnPrompt).
// Slash-leading prose ("/etc/passwd is...") passes through untouched.
func (ls *liveSession) resolveUserPrompt(ctx context.Context, text string, remote bool) (turnPrompt, error) {
	slashName, slashArgs, isSlash := serverapi.SplitSlashInvocation(text)
	if !isSlash {
		return turnPrompt{text: text, remote: remote}, nil
	}
	agent := ls.agent
	switch {
	case agent.HasSlashPrompt(slashName):
		if err := agent.ValidateSlashPrompt(slashName, slashArgs); err != nil {
			return turnPrompt{}, err
		}
		if next, _, ok := serverapi.SplitSlashInvocation(slashArgs); ok && agent.HasSlashPrompt(next) {
			return turnPrompt{}, invalid(problems.CommandUnavailable, "stacking multiple skill or command invocations is not supported: /%s cannot be an argument to /%s; run them as separate prompts", next, slashName)
		}
		// A dynamic-context placeholder runs shell on this host at expansion; a
		// remote origin has no way to see or approve what that shell does, so the
		// invocation is refused rather than run partially. The args are filled in
		// before expansion, so a placeholder they hold or complete is refused too.
		hostOnly := func() error {
			if skilldef.DeclaresShell(slashArgs) || agent.slashPromptDeclaresShell(slashName, slashArgs) {
				return problems.HostOnly.Newf("/%s runs shell commands when it expands, so it can't be run remotely", slashName).WithCause(errHostOnly)
			}
			return nil
		}
		if remote {
			if err := hostOnly(); err != nil {
				return turnPrompt{}, err
			}
		}
		return turnPrompt{text: text, remote: remote, hostOnly: hostOnly, resolve: func(ctx context.Context) string {
			if p, ok := agent.ResolvePromptCommand(ctx, slashName, slashArgs); ok {
				return p
			}
			if p, ok := agent.ResolveSkill(ctx, slashName, slashArgs); ok {
				return p
			}
			if p, ok := agent.ResolveCustomCommand(ctx, slashName, slashArgs); ok {
				return p
			}
			return text
		}}, nil
	case strings.HasPrefix(slashName, "mcp__"):
		// MCP prompts are a server fetch with no local side effects, so the
		// round trip stays eager and a bad prompt name still answers 422.
		p, err := agent.ResolveMCPPrompt(ctx, slashName, slashArgs)
		if err != nil {
			return turnPrompt{}, err
		}
		return turnPrompt{text: p, remote: remote, label: turnLabel{text: text, typed: true}}, nil
	case plausibleSlashName(slashName):
		if isReservedSlashName(slashName) {
			return turnPrompt{}, invalid(problems.CommandUnavailable, "/%s is an interactive command and cannot be sent as a session message", slashName)
		}
		if diagnostic, found := skillDiagnosticForName(agent.skillDiagnostics, slashName); found {
			return turnPrompt{}, invalid(problems.SkillUnavailable, "skill /%s is unavailable: %s (%s); fix the definition and retry",
				slashName, textutil.SanitizeMetadata(diagnostic.Reason), textutil.SanitizeMetadata(diagnostic.Path))
		}
		return turnPrompt{}, invalid(problems.CommandUnknown, "unknown command /%s: no such skill or custom command in this workspace", slashName)
	}
	return turnPrompt{text: text, remote: remote}, nil
}

// clearSession moves a live session onto a fresh id (/clear), keeping the
// hosted agent — and its MCP connections — alive. Watchers stay attached
// across the switch with unbroken seq numbering; REST callers re-target the
// returned id.
func (s *appServer) clearSession(ctx context.Context, id string, remote bool, client string) (newId, output string, err error) {
	ls, err := s.ensureLive(id, "", remote)
	if err != nil {
		return "", "", err
	}
	if err := ls.refuseRemoteDrive(remote); err != nil {
		return "", "", err
	}
	return s.clearLive(ctx, ls, client, nil)
}

// clearLive clears ls; fresh runs before any turn may start in the fresh conversation.
func (s *appServer) clearLive(ctx context.Context, ls *liveSession, client string, fresh func() error) (newId, output string, err error) {
	id := ls.currentId()
	// Hold the outgoing id's create claim across the switch, as delete does: an
	// adoption already in flight would otherwise finish against the transcript
	// this session is leaving and become a second live session over it.
	release := s.beginCreate(id)
	defer release()
	if s.get(id) != ls {
		return "", "", errSessionClosed
	}
	return ls.clear(ctx, client, fresh)
}

func (ls *liveSession) clear(ctx context.Context, client string, fresh func() error) (newId, output string, err error) {
	// The same quiet window rename and fork use: new turns queue behind it and
	// drain into the fresh conversation when it lifts.
	if err := ls.claimQuietWindow(); err != nil {
		return "", "", err
	}
	defer ls.endFork()

	// The fresh id's lease is taken before anything is destroyed, so a store
	// that cannot take it leaves the conversation, running children included,
	// untouched.
	newId = NewSessionId()
	newLease, err := AcquireSessionLease(newId)
	if err != nil {
		return "", "", fmt.Errorf("cannot claim a new session, conversation left as is: %w", err)
	}
	output, err = clearConversation(ctx, ls.agent, newId, func() error {
		if ls.schedules == nil {
			return nil
		}
		return ls.schedules.clearPersisted()
	})
	if err != nil {
		newLease.Release()
		return "", "", err
	}
	// The goal went with the conversation, so its pending check must not keep the new one working. So did its wait.
	ls.abandonGoalCheck()
	ls.agent.handedOffWait.Store(nil)
	ls.server.closeSessionLogins(ls.currentId())

	s := ls.server
	s.mu.Lock()
	ls.mu.Lock()
	if ls.closed {
		// A teardown won the race; it releases the old lease, and the reset
		// agent is already settled, so only the fresh claim needs undoing.
		ls.mu.Unlock()
		s.mu.Unlock()
		newLease.Release()
		return "", "", errSessionClosed
	}
	oldLease := ls.lease
	oldId := ls.id
	delete(s.sessions, ls.id)
	s.clearedTo[oldId] = ls
	ls.id = newId
	ls.lease = newLease
	// The failure was the outgoing conversation's; the fresh one has run no turn.
	ls.lastError = ""
	ls.signedOut = nil
	ls.heldCommands = nil
	ls.timing = turnTiming{}
	ls.withdrawnNoteIds = nil
	s.sessions[newId] = ls
	ls.mu.Unlock()
	s.mu.Unlock()
	s.lists.notify(oldId, newId)
	// Released only after the swap: detached children were settled by the
	// wind-down, so nothing writes the outgoing transcript past this point.
	oldLease.Release()

	ls.emit(serverapi.StreamEvent{Type: serverapi.EventCleared, NewId: newId, Content: output, Client: client})
	ls.maybeEmitState()
	if fresh != nil {
		if err := fresh(); err != nil {
			return newId, output, err
		}
	}
	return newId, output, nil
}

// claimQuietWindow takes the fork window once the session settles, waiting out
// the gap between a turn's terminal event and finishTurn releasing the slot —
// a client reacting to the done event it just saw must not draw a spurious
// conflict from bookkeeping still in flight. The caller endForks on nil.
func (ls *liveSession) claimQuietWindow() error {
	if !ls.agent.WaitForTurnTimeout(quietWindowWait) {
		return ErrTurnBusy
	}
	deadline := time.Now().Add(quietWindowWait)
	for {
		ls.mu.Lock()
		switch {
		case ls.closed:
			ls.mu.Unlock()
			return errSessionClosed
		case !ls.turnActive && !ls.forking:
			ls.forking = true
			ls.stopRecapLocked()
			ls.mu.Unlock()
			return nil
		case len(ls.queued) > 0 || time.Now().After(deadline):
			// A queued message will start the moment the slot frees; that is a
			// real conflict, not lag.
			ls.mu.Unlock()
			return ErrTurnBusy
		}
		ls.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
}

// forkPoint is the moment a copy of a session is taken as of.
type forkPoint struct {
	at time.Time
	// claimed holds the quiet window until endFork; midTurn leaves out the turn still running.
	claimed, midTurn bool
}

// beginFork picks the moment a copy of the session is taken as of: while a turn runs, the moment it began, so the copy
// ends with the reply before it; otherwise now, claiming the quiet window until endFork. A subagent still working is
// copied as far as it had got then, so neither waits for one.
func (ls *liveSession) beginFork() (forkPoint, error) {
	if p, ok := ls.turnForkPoint(); ok {
		return p, nil
	}
	err := ls.claimQuietWindow()
	if err == nil {
		return forkPoint{at: time.Now(), claimed: true}, nil
	}
	// A queued message can start while the window is awaited.
	if p, ok := ls.turnForkPoint(); ok && errors.Is(err, ErrTurnBusy) {
		return p, nil
	}
	return forkPoint{}, err
}

// turnForkPoint is the moment a copy is taken as of while a turn holds the slot: when it began, or now once its last
// event is out, since a client that saw it end and forked expects the copy to hold it. An archive holding the slot
// after its turn takes the quiet window's verdict instead.
func (ls *liveSession) turnForkPoint() (forkPoint, bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	switch {
	case !ls.turnActive || ls.turnStartedAt.IsZero() || ls.archiving:
		return forkPoint{}, false
	case ls.turnEnded:
		return forkPoint{at: time.Now()}, true
	}
	return forkPoint{at: ls.turnStartedAt, midTurn: true}, true
}

func (ls *liveSession) exitIdleWorktree(ctx context.Context, id string, req serverapi.ExitWorktreeRequest, remote bool) (worktreeExit, error) {
	ls.mu.Lock()
	if ls.closed || ls.id != id {
		ls.mu.Unlock()
		return worktreeExit{}, errSessionClosed
	}
	if ls.workingLocked() {
		ls.mu.Unlock()
		return worktreeExit{}, ErrTurnBusy
	}
	ls.forking = true
	ls.worktreeExit = true
	ls.stopRecapLocked()
	ls.mu.Unlock()
	defer ls.endFork()
	if ls.agent.busy() {
		return worktreeExit{}, ErrTurnBusy
	}
	ls.agent.worktreeMu.Lock()
	defer ls.agent.worktreeMu.Unlock()
	wt := ls.agent.worktree.Load()
	if req.Action == "remove" && wt != nil && wt.Root == req.ExpectedRoot && wt.instance == req.ExpectedInstance && ls.server.worktreeInUse(wt.Root, ls, false) {
		return worktreeExit{"Worktree not removed: another live session may be using it.", serverapi.WorktreeInUse}, nil
	}
	return ls.agent.exitWorktreeLocked(ctx, req.Action, req.Discard, req.ExpectedRoot, req.ExpectedInstance, remote)
}

// workingLocked reports whether anything runs or waits in the session: a turn, a queued message, a fork, a goal, a
// subagent's turn, a `!` command or an unanswered approval.
func (ls *liveSession) workingLocked() bool {
	return ls.runningLocked() || ls.awaitingAnswerLocked(time.Time{})
}

// runningLocked is workingLocked without the approvals.
func (ls *liveSession) runningLocked() bool {
	return ls.turnActive || ls.forking || ls.goalPending || len(ls.queued) > 0 || len(ls.childTurns) > 0 || ls.localShells > 0
}

// awaitingAnswerLocked reports an approval or question asked after since that nobody has answered; one with no time
// counts as recent.
func (ls *liveSession) awaitingAnswerLocked(since time.Time) bool {
	for _, approval := range ls.approvals {
		asked := approval.req.CreatedAt
		if !approval.answered && (asked.IsZero() || asked.After(since)) {
			return true
		}
	}
	return false
}

// unansweredKeepsBusy is how long an unanswered approval or question counts as work, so someone who steps away can
// still answer it, while a prompt nobody will answer doesn't hold a machine up for good.
const unansweredKeepsBusy = 24 * time.Hour

// busy reports work that stopping the machine would cut off: anything runningLocked counts (a goal's pending check
// among it), a schedule, a subagent or detached call, a background command in a session active within
// sessionIdleTimeout, or an approval asked within unansweredKeepsBusy.
func (ls *liveSession) busy(now time.Time) bool {
	// Every approval and question is asked from inside a turn, which runs for as long as it waits, so a session held
	// only by ones nobody answered within unansweredKeepsBusy is idle.
	ls.mu.Lock()
	abandoned := ls.awaitingAnswerLocked(time.Time{}) && !ls.awaitingAnswerLocked(now.Add(-unansweredKeepsBusy))
	ls.mu.Unlock()
	if abandoned {
		return false
	}
	var background []backgroundTask
	// The agent is asked before the session lock, as in status: its locks are never taken under ls.mu.
	if ls.agent != nil {
		if ls.agent.busy() {
			return true
		}
		background = ls.agent.runningBackgroundWork()
	}
	if ls.schedules != nil && ls.schedules.active() {
		return true
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.closed {
		return false
	}
	if ls.runningLocked() || ls.awaitingAnswerLocked(now.Add(-unansweredKeepsBusy)) {
		return true
	}
	// A background command such as a dev server never ends on its own, so it stops holding the machine up once the
	// session has been quiet that long, well before idle eviction.
	quiet := now.Sub(ls.lastActive) >= sessionIdleTimeout
	return slices.ContainsFunc(background, func(t backgroundTask) bool { return t.kind != "command" || !quiet })
}

// activity reports whether any session the daemon hosts is busy, and when one last did or took anything: a message, a
// turn's events or a window opening it among them.
func (s *appServer) activity(now time.Time) (busy bool, last time.Time, hosted int) {
	s.mu.Lock()
	sessions := slices.Collect(maps.Values(s.sessions))
	// A client may replace a daemon that reports zero sessions, even while /adopt is being retried.
	pending := s.pendingTaskHandoffsLocked()
	busy = pending > 0
	last = time.Unix(0, s.lastActivity)
	s.mu.Unlock()
	for _, ls := range sessions {
		busy = busy || ls.busy(now)
		ls.mu.Lock()
		if ls.lastActive.After(last) {
			last = ls.lastActive
		}
		ls.mu.Unlock()
	}
	return busy, last, len(sessions) + pending
}

// worktreeInUse reports whether an agent this daemon hosts works under root, other than skip and, when skipChildren
// is set, skip's subagents. This is a conservative check, not a claim: another session or a handoff peer can enter
// after it.
func (s *appServer) worktreeInUse(root string, skip *liveSession, skipChildren bool) bool {
	s.mu.Lock()
	sessions := slices.Collect(maps.Values(s.sessions))
	s.mu.Unlock()
	worksUnder := func(a *Agent) bool {
		return fspath.UnderRoot(fspath.CanonicalizeAncestor(a.workspace), root) || fspath.UnderRoot(fspath.CanonicalizeAncestor(a.cwd()), root)
	}
	for _, other := range sessions {
		a := other.agent
		if other == skip && skipChildren {
			continue
		}
		if other != skip && worksUnder(a) {
			return true
		}
		a.subagentsMu.Lock()
		children := slices.Collect(maps.Values(a.subagents))
		a.subagentsMu.Unlock()
		if slices.ContainsFunc(children, worksUnder) {
			return true
		}
	}
	return false
}

// endFork lifts the fork window and starts a turn for anything queued behind it.
func (ls *liveSession) endFork() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.forking = false
	ls.worktreeExit = false
	if !ls.closed && !ls.turnActive && len(ls.queued) > 0 {
		next := ls.queued[0]
		ls.queued = ls.queued[1:]
		ls.startTurnLocked(next)
	}
}

// beginHeaderChange excludes /clear and fork, which swap or copy the session
// underneath, but permits a turn in flight. Don't hold the session lock across
// a disk write: the idle sweep takes it under the registry lock.
func (ls *liveSession) beginHeaderChange() error {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.closed {
		return errSessionClosed
	}
	if ls.forking {
		return ErrTurnBusy
	}
	ls.forking = true
	return nil
}

func (ls *liveSession) rename(name string) error {
	if err := ls.beginHeaderChange(); err != nil {
		return err
	}
	defer ls.endFork()
	if err := ls.agent.RenameSavedSession(ls.currentId(), name); err != nil {
		return err
	}
	// Every other attached client is showing the old label until it hears this.
	ls.maybeEmitState()
	return nil
}

func (ls *liveSession) startTurnLocked(p turnPrompt) {
	ls.lastRemote = p.remote
	turnCtx, cancel := context.WithCancelCause(ls.ctx)
	ls.turnCancel = cancel
	ls.turnActive, ls.turnEnded = true, false
	ls.turnUnattended = p.unattended
	ls.turnStartedAt = time.Now()
	ls.waitingForUsageLimit, ls.usageLimitResumeAt = false, nil
	ls.timing.begin(ls.turnStartedAt, ls.agent.pendingBackgroundAgents(), p.wake)
	ls.stopRecapLocked()
	ls.recapFailures = 0
	ls.turnId = p.turnId
	ls.lastError = ""
	ls.signedOut = nil
	ls.notifyList()
	// Sent before the pump starts, so it leads every frame of the turn. A message's
	// turn opens with the user_message the pump sends.
	if p.promptless() {
		ls.emitEventLocked(serverapi.StreamEvent{Type: serverapi.EventTurnStart, TurnId: p.turnId}, true)
	}
	// Counted under the session lock, which claimClose also takes, so a teardown
	// either wins and no pump starts or loses and waits for this one. A pump that
	// chains the next queued turn registers it before returning, so the count
	// cannot reach zero between two turns of the same session.
	ls.pumps.Go(func() { ls.pumpTurn(turnCtx, cancel, p) })
}

// pumpTurn expands the prompt on the turn goroutine (expansion can run skill
// shell, so it must neither hold the session lock nor block a request
// handler), drains the turn's event channel into the watcher fan-out, bridging
// in-turn confirm requests, then starts the next queued turn.
func (ls *liveSession) pumpTurn(ctx context.Context, cancel context.CancelCauseFunc, p turnPrompt) {
	defer ls.guardSession("the turn pump")
	defer cancel(nil)
	if p.scheduleID != "" && ls.schedules != nil {
		defer ls.schedules.complete(p.scheduleID)
	}
	// Set before expansion, not just the turn: p.value can run skill shell
	// through the engine, and turns are serialized so no other turn's decisions
	// can be reading the flag here. A child spawned by this turn pins its own
	// copy at spawn and keeps it after the flag moves with the next turn.
	ls.agent.engine.SetRemoteTurn(p.remote)
	applyOwnerSettings(ls.agent.engine)
	// Sized now rather than at submit, so a queued message goes inline or as a
	// file for the model its turn actually runs on, whose window must be known.
	if len(p.pastes) > 0 {
		ls.agent.ensureModelMetadata(ctx)
	}
	// A paste deleted since the message queued fails the turn rather than reaching the model as its placeholder.
	pastes, err := ls.agent.resolvePastes(p.pastes)
	ls.warnLoginSessionEnded()
	// Emitted before expansion (which can run skill shell) so watchers show the
	// message as it was typed, at the moment the turn starts. Auto-wake
	// continuations have no message and echo nothing.
	if !p.promptless() {
		shown := p.shown()
		// Named here, before the agent records the prompt, so the event and the record name it alike.
		messageId := newMessageId()
		ctx = withPromptMessageId(ctx, messageId)
		views := resolvedPasteViews(pastes)
		if err != nil {
			views = pasteViews(shown, ls.agent.labelRecords(shown, p.pastes))
		}
		ev := serverapi.StreamEvent{Type: serverapi.EventUserMessage, TurnId: p.turnId, Content: shown, Pastes: views, Images: ls.agent.echoedImages.previews(p.images), Scheduled: scheduledRun(p.scheduleID), MessageId: messageId}
		// Announced before the event is numbered: a detail read in between
		// replays the event as a duplicate rather than missing the prompt.
		ls.agent.announcePrompt(serverapi.HistoryItem{Kind: "user", Text: shown, TurnId: ev.TurnId, Pastes: ev.Pastes, Images: ev.Images, Scheduled: ev.Scheduled, MessageId: messageId, ReplyId: messageId})
		ls.emit(ev)
	}
	// Checked when the message was sent too, but skills and commands can be reread
	// while it waits, and a message from the host can be sent again by a remote sign-in.
	if err == nil && p.remote && p.hostOnly != nil {
		err = p.hostOnly()
	}
	if err != nil {
		ls.failUnreadTurn(ctx, p, pastes, err)
		return
	}
	text, records := ls.agent.expandTurnPastes(p.value(ctx), pastes)
	ch := ls.beginTurnStream(withScheduledTurn(withResumedWait(withUnattendedTurn(withTurnLabel(ctx, p.label), p.unattended), p.resumeWait), p.scheduleID, p.label.text), text, records, p.images)
	if ch == nil {
		// A goal turn cancelled before the agent ran still owes its loop the
		// check every other turn end arms.
		ls.armGoalCheck()
		return
	}
	signedOut := ""
	for msg := range ch {
		if ev, ok := msg.(AgentStreamEvent); ok {
			signedOut = cmp.Or(signedOut, ev.SignedOut)
			if ev.ID == "" && (ev.Type == "done" || ev.Type == "error") {
				// A detail read past the terminal event must see only the history the turn kept.
				ls.agent.settleAnnouncedPrompt(p.turnId)
			}
		}
		ls.handleTurnMessage(msg, p.turnId)
	}
	// A stream can also close without sending a terminal event.
	ls.agent.settleAnnouncedPrompt(p.turnId)
	if signedOut != "" && p.text != "" && p.scheduleID == "" && !p.unattended {
		ls.mu.Lock()
		ls.signedOut, ls.signedOutBackend = &p, signedOut
		ls.mu.Unlock()
	}
	ls.finishTurn()
	ls.keepLimitWait()
	// The turn moved usage, iterations, and possibly the model or mode; one
	// state event at the boundary keeps every watcher's status line current.
	ls.maybeEmitState()
	// A standing goal decides whether this turn was the last one. Armed for every
	// turn end, whatever else follows: the checker itself waits out a queued
	// prompt, a fork, or background work.
	ls.armGoalCheck()
}

// failUnreadTurn ends p's turn on err before its agent runs. The history keeps the message and the error as it does
// for any turn that failed before the model read its prompt, out of the conversation.
func (ls *liveSession) failUnreadTurn(ctx context.Context, p turnPrompt, pastes []resolvedPaste, err error) {
	end := AgentStreamEvent{Type: "error", Content: turnErrorText(err), ReplyID: promptMessageId(ctx)}
	ls.mu.Lock()
	closed := ls.closed
	ls.mu.Unlock()
	// A session dropped for a lost lease must never write again.
	if !closed {
		text, records := expandPastes(p.shown(), pastes)
		if len(records) == 0 {
			records = ls.agent.labelRecords(text, p.pastes)
		}
		ls.agent.recordDroppedPrompt(ctx, text, "", records, p.images)
		ls.agent.recordFailure(withTerminalTurn(ctx, p.turnId), err)
		end = ls.agent.withTurnEnd(end)
	}
	// A detail read past the terminal event must see only the history the turn kept.
	ls.agent.settleAnnouncedPrompt(p.turnId)
	ls.handleTurnMessage(end, p.turnId)
	ls.finishTurn()
	ls.maybeEmitState()
	ls.armGoalCheck()
}

// beginTurnStream starts the turn under the session lock behind a closed
// re-check and returns its event channel, or nil when the session closed or the
// context was cancelled first (draining any message queued behind the turn, as
// finishTurn does, so it is not stranded and pinning the session against
// eviction and fork). RunTurnStreaming registers the turn with the agent before
// returning; claimClose takes this same lock, so a teardown either lands first —
// and nothing starts — or finds the turn registered and its settle wait covers
// it. The unlock is deferred so a panic here leaves the lock released:
// guardSession's report goes through emit, which waits on the same lock.
func (ls *liveSession) beginTurnStream(ctx context.Context, text string, pastes []pasteRecord, images []modelimage.Attachment) <-chan any {
	ls.lockSettled()
	defer ls.mu.Unlock()
	if ls.closed || ctx.Err() != nil {
		// Before the next turn starts, so its prompt does not inherit this one's slash invocation.
		ls.agent.discardUnpreparedPrompt(text)
		// No window takes a scheduled prompt back, so it stays where they drew it, ahead of the next turn's.
		if !ls.closed && ls.agent.scheduledPrompt(ctx).id != "" {
			ls.agent.recordDroppedPrompt(ctx, text, "", pastes, images)
		}
		ls.agent.settleAnnouncedPrompt(ls.turnId)
		ls.turnCancel = nil
		// Watchers saw the turn start and must see it end before the next one opens,
		// as one reading the feed without turn ids ends whichever turn is open.
		ls.emitEventLocked(serverapi.StreamEvent{Type: "done", TurnId: ls.turnId, Interrupted: ctx.Err() != nil}, true)
		if !ls.closed && len(ls.queued) > 0 {
			next := ls.queued[0]
			ls.queued = ls.queued[1:]
			ls.startTurnLocked(next)
			return nil
		}
		ls.turnActive = false
		ls.turnStartedAt = time.Time{}
		return nil
	}
	return ls.agent.runTurnStreaming(withTerminalTurn(ctx, ls.turnId), text, pastes, images)
}

// finishTurn releases the turn slot and starts the next queued turn. The
// unlock is deferred so a panic inside startTurnLocked leaves the lock
// released: guardSession's own report goes through emit, which would otherwise
// block on this lock forever and wedge the session instead of dropping it.
func (ls *liveSession) finishTurn() {
	ls.lockSettled()
	defer ls.mu.Unlock()
	// A promptless continuation inherits any remote direction this turn actually received.
	ls.lastRemote = ls.lastRemote || ls.agent.engine.RemoteTurn()
	ls.turnCancel = nil
	ls.turnId = ""
	archive := ls.archiveAfterTurn
	ls.archiveAfterTurn = 0
	if archive != 0 {
		if why := ls.archiveBlockedLocked(); why != "" {
			archive = 0
			ls.emitEventLocked(serverapi.StreamEvent{Type: "notice", Content: why}, true)
		}
	}
	if archive != 0 && !ls.closed {
		// The slot stays taken until the archive shuts the session down, so nothing
		// starts, clears or forks in between; what still queues is scheduled, which
		// an archived session doesn't run.
		ls.archiving = true
		// Off this goroutine, with the id now: the archive's drop waits out this turn's pump.
		go ls.archiveAtTurnEnd(ls.id, archive)
		return
	}
	ls.nextTurnLocked()
}

// nextTurnLocked starts the next queued turn, or frees the turn slot when nothing waits.
func (ls *liveSession) nextTurnLocked() {
	if len(ls.queued) > 0 && !ls.closed {
		next := ls.queued[0]
		ls.queued = ls.queued[1:]
		ls.startTurnLocked(next)
		return
	}
	ls.turnActive = false
	ls.turnStartedAt = time.Time{}
	ls.waitingForUsageLimit, ls.usageLimitResumeAt = false, nil
	ls.notifyList()
}

func (ls *liveSession) failure() string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.lastError
}

// lockSettled takes ls.mu once no held settings are left, applying them unlocked like any settings write.
func (ls *liveSession) lockSettled() {
	ls.agent.claudeAccountSwitchMu.Lock()
	defer ls.agent.claudeAccountSwitchMu.Unlock()
	ls.mu.Lock()
	for ls.held != nil {
		held := ls.held
		ls.mu.Unlock()
		release := claimHeld(held)
		ls.mu.Lock()
		if ls.held != held {
			ls.mu.Unlock()
			release()
			ls.mu.Lock()
			continue
		}
		p := *held
		ls.held = nil
		ls.mu.Unlock()
		applyHeldSettings(ls.agent, p)
		release()
		ls.maybeEmitState()
		if p.Model != nil || p.ClaudeAccount != nil {
			ls.loadModelMetadata()
		}
		ls.mu.Lock()
	}
}

// turnStarted reports when the running turn began, if one is running.
func (ls *liveSession) turnStarted() (time.Time, bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.turnStartedAt, ls.turnActive && !ls.turnStartedAt.IsZero()
}

// usageLimitWait reports whether the running turn waits for a usage limit to
// reset, and when it resets once that is known.
func (ls *liveSession) usageLimitWait() (bool, *time.Time) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if !ls.turnActive || !ls.waitingForUsageLimit {
		return false, nil
	}
	return true, ls.usageLimitResumeAt
}

// handleAgentMessage converts one agent-side value (turn event, out-of-band
// send, or approval request) into wire events. It reports true so SetUISend
// callers treat the sink as always attached.
func (ls *liveSession) handleAgentMessage(msg any) bool {
	return ls.handleTurnMessage(msg, "")
}

// handleTurnMessage is handleAgentMessage for events drained from a turn's own
// channel, stamping that turn's id so clients can attribute the stream; the
// out-of-band SetUISend path carries none.
func (ls *liveSession) handleTurnMessage(msg any, turnId string) bool {
	switch m := msg.(type) {
	case AgentStreamEvent:
		ev := serverapi.StreamEvent{
			Type: m.Type, Content: m.Content, Name: m.Name, Args: m.Args, Images: m.Images,
			Result: m.Result, IsError: m.IsError, Iters: m.Iters, Id: m.ID,
			Background: m.Background, Color: m.Color, AgentType: m.AgentType,
			Notice: m.Notice, StartLine: m.StartLine, TurnId: turnId,
			Interrupted: m.Interrupted, Pastes: m.Pastes, NoteId: m.NoteID, MessageId: m.MessageID, Before: m.Before, ReplyId: m.ReplyID, Decision: m.Decision, CallId: m.CallID,
			TurnEnd: m.TurnEnd, ResumeAt: m.ResumeAt, Recorded: m.Recorded,
		}
		if m.OutsideTurns {
			ev.TurnId = ""
		}
		// The done event carries the turn's outcome summary so one-shot clients
		// and status lines need no follow-up request to price the turn.
		if m.Type == "done" && m.ID == "" {
			ev.Turn = ls.turnResult(m)
		}
		if m.Type == "error" && m.ID == "" && !m.Interrupted {
			ls.mu.Lock()
			ls.lastError = m.Content
			ls.mu.Unlock()
		}
		if (m.Type == "done" || m.Type == "error") && m.ID == "" {
			ls.mu.Lock()
			ls.turnEnded = true
			ls.mu.Unlock()
		}
		switch {
		case m.Type == "chunk" || m.Type == "reasoning":
			ls.emitReplyChunk(ev, m.Replies)
		case (m.Type == "tool_start" || m.Type == "tool_end") && m.InReply && m.ID == "":
			ls.emitReplyCall(ev, m.Replies)
		default:
			ls.emit(ev)
		}
		// Usage, iterations, mode, and tool state only move at request
		// boundaries, and every boundary produces a non-chunk event; chunks and
		// reasoning deltas are the high-frequency types, so they alone skip the
		// state diff.
		if m.Type != "chunk" && m.Type != "reasoning" {
			ls.maybeEmitState()
		}
	case confirmRequestMsg:
		go ls.bridgeConfirm(m)
	case subagentEventMsg:
		ls.emit(serverapi.StreamEvent{
			Type: m.Type, Id: m.ID, CallId: m.CallID, Name: m.Description, Content: m.Action, Args: m.Args,
			Result: m.Summary, IsError: m.IsError, Background: m.Background,
			Color: m.Color, AgentType: m.AgentType, Notice: m.Notice, TurnId: turnId,
			NoteId: m.NoteID, Decision: m.Decision, Interrupted: m.Interrupted, ReplyId: m.ReplyID, Before: m.Before,
		})
		ls.emitSubagentUsage()
	case subagentWorkQueuedMsg:
		ls.scheduleAutoWake()
	case taskWaitKeptMsg:
		ls.keepLimitWait()
	case sessionNameMsg, worktreeChangedMsg:
		ls.maybeEmitState()
	case shellsChangedMsg:
		ls.emitShellsState()
		// A command starting or leaving moves the row between idle and running.
		ls.notifyList()
	case settingsUnsavedMsg:
		log := zerolog.Ctx(ls.server.ctx)
		log.Warn().Err(m.err).Msg("Could not save a piko setting")
		ls.agent.announceAs("warning", "settings could not be saved; the piko daemon log has the details")
	case hookStatusMsg:
		// The TUI renders this as a status line; without it a web client watches
		// the turn stall through a slow hook with no indication why. Empty text
		// means the dispatch finished.
		ls.emit(serverapi.StreamEvent{Type: serverapi.EventHookStatus, Content: m.Text, TurnId: turnId})
	case commandRecordsDeliveredMsg:
		ls.emit(serverapi.StreamEvent{Type: serverapi.EventHistoryChanged, Content: "command"})
	case sessionNoticeMsg:
		kind := "notice"
		if m.warn {
			kind = "warning"
		}
		ls.emit(serverapi.StreamEvent{Type: kind, Content: m.text, Recorded: true, ReplyId: m.replyId})
	}
	return true
}

// turnEnd is the line the running turn ends with, if it gets one; a line the conversation can't keep isn't sent either.
func (ls *liveSession) turnEnd(end AgentStreamEvent) *serverapi.TurnEnd {
	if end.Blocked != "" || end.Interrupted {
		return nil
	}
	pending := ls.agent.pendingBackgroundAgents()
	ls.mu.Lock()
	var te *serverapi.TurnEnd
	if !ls.turnStartedAt.IsZero() {
		te = ls.timing.end(ls.turnStartedAt, time.Now(), pending)
	}
	ls.mu.Unlock()
	if te == nil || !ls.agent.recordTurnEnd(*te) {
		return nil
	}
	return te
}

// mainApprovalWaitingLocked reports an approval the main conversation's own turn waits on; a subagent's carries its id.
func (ls *liveSession) mainApprovalWaitingLocked() bool {
	for _, p := range ls.approvals {
		if p.req.SubagentId == "" {
			return true
		}
	}
	return false
}

// turnResult summarizes a finished root turn from the agent's own counters.
func (ls *liveSession) turnResult(done AgentStreamEvent) *serverapi.TurnResult {
	agent := ls.agent
	input, output := agent.UsageTokens()
	records := agent.skillRuntime.ActiveRecords()
	skills := make([]string, len(records))
	for i, record := range records {
		skills[i] = record.Name
	}
	return &serverapi.TurnResult{
		Iters:         done.Iters,
		InputTokens:   input,
		OutputTokens:  output,
		EstimatedCost: agent.Usage().EstimateCost(),
		Model:         agent.Model(),
		Skills:        skills,
		BlockedByHook: done.Blocked,
	}
}

// stateSnapshot assembles the control-surface snapshot from the hosted agent.
// It takes ls.mu only briefly, to read a held effort, never across an agent call.
func (ls *liveSession) stateSnapshot() serverapi.SessionState {
	agent := ls.agent
	input, output := agent.UsageTokens()
	usage := agent.Usage().Report()
	effective, active := agent.EffectiveEffort()
	name, autoName := agent.sessionLabels()
	shells, monitors := agent.shellTasks.RunningCounts()
	return serverapi.SessionState{
		ClaudeAccount:        agent.ClaudeAccount(),
		AntigravityAccount:   agent.AntigravityAccount(),
		Name:                 name,
		AutoName:             autoName,
		Model:                agent.Model(),
		Effort:               agent.nextEffort(),
		Allocation:           agent.Allocation(),
		EffectiveAllocation:  agent.EffectiveAllocation(),
		PermissionMode:       agent.PermissionModeString(),
		RemoteControl:        agent.RemoteControl(),
		RemotePolicy:         ls.server.remotePolicySnapshot(),
		RemoteURL:            remoteSessionURL(agent),
		RemoteTunnel:         ls.server.remoteTunnelSnapshot(),
		SupportedEfforts:     agent.SupportedEfforts(),
		ModelNames:           agent.modelNames(),
		EffectiveEffort:      effective,
		EffortActive:         active,
		ToolCallingMode:      agent.ToolCallingMode(),
		ToolsDisabled:        agent.ToolsEffectivelyDisabled(),
		UsageStatusLine:      contextLine(usage),
		InputTokens:          input,
		OutputTokens:         output,
		PendingSubagentWork:  agent.PendingSubagentWork(),
		SubagentsDisabled:    agent.SubagentsDisabled(),
		SubagentConcurrency:  agent.SubagentConcurrency(),
		SubagentDailyLimit:   agent.SubagentDailyLimit(),
		SubagentDepth:        agent.SubagentDepthLimit(),
		SubagentModel:        agent.SubagentModel(),
		SessionRetentionDays: agent.SessionRetentionDays(),
		AutoCompactWindow:    agent.AutoCompactWindow(),
		BackgroundShells:     shells,
		BackgroundMonitors:   monitors,
		SubagentUsage:        agent.SubagentUsage(),
		Attribution:          agent.AttributionEnabled(),
		Goal:                 agent.GoalStatus(),
		PasteInlineMaxBytes:  agent.pasteInlineMaxBytes(),
		PasteSessions:        true,
		Worktree:             agent.WorktreeDir(),
		AddDirs:              agent.addedDirectories(),
		AllowedDirs:          agent.allowedDirectories(),
		Context:              agent.contextUsage(usage),
	}
}

func (a *Agent) contextUsage(usage serverapi.SessionUsage) serverapi.ContextUsage {
	return serverapi.ContextUsage{
		Tokens:          usage.ContextTokens,
		TokensEstimated: usage.ContextEstimated,
		Limit:           usage.ContextLimit,
		LimitEstimated:  usage.ContextLimitEstimated,
		CompactAt:       a.compactThreshold(),
	}
}

// maybeEmitState takes a fresh snapshot, pushes it quietly (no idle-eviction pin) when it changed, and returns it; a reader's answer thus becomes the state a shell change patches.
func (ls *liveSession) maybeEmitState() serverapi.SessionState { return ls.emitState(nil) }

// emitShellsState updates only what a shell starting, stopping or exiting moves, so it re-reads no settings.
func (ls *liveSession) emitShellsState() {
	ls.emitState(func(state serverapi.SessionState) serverapi.SessionState {
		state.BackgroundShells, state.BackgroundMonitors = ls.agent.shellTasks.RunningCounts()
		state.PendingSubagentWork = ls.agent.PendingSubagentWork()
		return state
	})
}

// emitSubagentUsage pushes the children's tokens, since a background child's events come outside any turn's state diff; it patches rather than re-reading settings.
func (ls *liveSession) emitSubagentUsage() {
	ls.emitState(func(state serverapi.SessionState) serverapi.SessionState {
		state.SubagentUsage = ls.agent.SubagentUsage()
		return state
	})
}

// emitState applies patch to the last snapshot a watcher saw, or takes a fresh one when there is none or no patch, and returns it.
func (ls *liveSession) emitState(patch func(serverapi.SessionState) serverapi.SessionState) serverapi.SessionState {
	// Its own lock, not ls.mu (emit takes that), held across snapshot and emit so racing callers never publish an older snapshot after a newer one.
	ls.stateMu.Lock()
	defer ls.stateMu.Unlock()
	var state serverapi.SessionState
	if patch != nil && ls.lastState != nil {
		state = patch(*ls.lastState)
	} else {
		state = ls.stateSnapshot()
	}
	if ls.lastState != nil && ls.lastState.Equal(state) {
		return state
	}
	ls.lastState = &state
	ls.emitQuiet(serverapi.StreamEvent{Type: serverapi.EventState, State: &state})
	return state
}

// scheduleAutoWake arms the debounced continuation that delivers a detached
// subagent's result. Without it the result waits for the user's next message
// and, because the agent reports itself busy while it is undelivered, pins the
// session against idle eviction until the daemon exits.
func (ls *liveSession) scheduleAutoWake() {
	ls.mu.Lock()
	if ls.closed {
		ls.mu.Unlock()
		return
	}
	ls.wakeGen++
	gen := ls.wakeGen
	ls.mu.Unlock()
	time.AfterFunc(autoWakeDebounce, func() { ls.autoWake(gen) })
}

// autoWake starts a promptless turn, which delivers queued subagent results at
// its first request boundary. A busy session re-arms rather than skipping: its
// own boundary usually delivers the result, but a turn ending in the same
// instant would strand it.
func (ls *liveSession) autoWake(gen int64) {
	defer ls.guardSession("the background-work wake")
	if !ls.agent.PendingSubagentWork() {
		return
	}
	if ls.wakeNow(gen) {
		ls.scheduleAutoWake()
	}
}

// wakeNow starts the continuation turn, reporting whether the session was busy
// and the wake has to be re-armed instead. Split out so the lock is released by
// defer: a panic in startTurnLocked would otherwise strand it, and
// guardSession's own report goes through emit, which waits on the same lock.
func (ls *liveSession) wakeNow(gen int64) (rearm bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.closed || gen != ls.wakeGen {
		return false
	}
	return !ls.startIfIdleLocked(turnPrompt{remote: ls.lastRemote, turnId: newTurnId(), wake: true})
}

// shellOutputWatcher sends a running `!`'s newest lines to the window that ran it, named by the reply it asked for, whenever they change.
func (ls *liveSession) shellOutputWatcher(client, replyTurnId string) func(tail []string, lines int) {
	var last serverapi.ShellProgress
	return func(tail []string, lines int) {
		if lines == last.Lines && slices.Equal(tail, last.Tail) {
			return
		}
		next := serverapi.ShellProgress{Tail: tail, Lines: lines}
		last = next
		ls.emitEphemeral(serverapi.StreamEvent{Type: serverapi.EventShellProgress, Client: client, TurnId: replyTurnId, ShellProgress: &next})
	}
}

// replyToShell starts the model's reply to a recorded `!` run under turnId, or a fresh id, returning it; a turn already running or waiting delivers the record instead.
func (ls *liveSession) replyToShell(remote bool, turnId string) string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	p := turnPrompt{remote: remote, turnId: cmp.Or(turnId, newTurnId())}
	if ls.closed || !ls.startIfIdleLocked(p) {
		return ""
	}
	return p.turnId
}

// startIfIdleLocked starts a turn unless one runs, waits in the queue, or a fork holds the slot.
func (ls *liveSession) startIfIdleLocked(p turnPrompt) bool {
	if ls.turnActive || len(ls.queued) > 0 || ls.forking {
		return false
	}
	ls.lastActive = time.Now()
	ls.startTurnLocked(p)
	return true
}

// resendSignedOut sends the message a signed-out account on the backend failed on once a signed-in one is picked, at the remote ceiling if either origin was remote.
func (ls *liveSession) resendSignedOut(backend string, remote bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.signedOut == nil || ls.signedOutBackend != backend || ls.closed {
		return
	}
	p := *ls.signedOut
	p.turnId = newTurnId()
	p.remote = p.remote || remote
	ls.startIfIdleLocked(p)
}

// submitChildTurn starts a wire-driven turn on a live subagent, streaming its
// events onto the session feed under the child's id. One wire turn per child
// at a time: the agent serializes overlapping turns internally, but a second
// client's prompt silently queueing behind an invisible turn would be
// indistinguishable from a hang.
func (ls *liveSession) submitChildTurn(subId, text string, refs []serverapi.PasteRef, images []modelimage.Attachment, remote bool) (string, error) {
	child := ls.agent.subagentById(subId)
	if child == nil {
		return "", errSessionNotFound
	}
	pastes, err := ls.agent.sessionPastes(refs, text, remote)
	if err != nil {
		return "", err
	}
	if err := child.checkPasteSizes(pastes); err != nil {
		return "", err
	}
	ls.mu.Lock()
	if ls.closed {
		ls.mu.Unlock()
		return "", errSessionClosed
	}
	if ls.archiving {
		ls.mu.Unlock()
		return "", errSessionArchived
	}
	if ls.worktreeExit || ls.childTurns[subId] {
		ls.mu.Unlock()
		return "", ErrTurnBusy
	}
	// The archive would stop the subagent this prompts.
	ls.cancelArchiveLocked(archiveCanceledByMessage)
	ls.childTurns[subId] = true
	ls.lastActive = time.Now()
	ls.mu.Unlock()
	turnId := newTurnId()
	ctx, cancel := context.WithCancel(ls.ctx)
	// Before the pump starts, so a stop sent as soon as the caller has its answer reaches the turn.
	ls.agent.beginPromptedTurn(subId, cancel)
	go ls.pumpChildTurn(ctx, cancel, child, subId, turnId, text, pastes, images, remote)
	return turnId, nil
}

func (ls *liveSession) pumpChildTurn(ctx context.Context, cancel context.CancelFunc, child *Agent, subId, turnId, text string, pastes []sessionPaste, images []modelimage.Attachment, remote bool) {
	defer ls.guardSession("a subagent turn pump")
	ended := false
	// Called before the turn's last event is numbered, so a list read on that event finds the turn over.
	end := func(status serverapi.SubagentStatus) {
		if !ended {
			ended = true
			ls.agent.endSubagentRun(subId, status)
		}
	}
	defer func() {
		// A stream that closed without a last event was stopped, or lost to a panic.
		end(endedAs(true, ctx.Err() != nil))
		// The cancel goes before the slot, which the next turn's own cancel takes.
		ls.agent.endPromptedTurn(subId)
		cancel()
		ls.mu.Lock()
		delete(ls.childTurns, subId)
		ls.mu.Unlock()
	}()
	if len(pastes) > 0 {
		child.ensureModelMetadata(ctx)
	}
	resolved, err := child.resolvePastes(pastes)
	if err != nil {
		end(serverapi.SubagentFailed)
		ls.handleTurnMessage(AgentStreamEvent{Type: "error", Content: err.Error(), ID: subId}, turnId)
		return
	}
	text, records := expandPastes(text, resolved)
	for msg := range child.runTurnStreamingForOrigin(ctx, text, records, images, &remote) {
		// The child's own events carry no subagent id (it is the root of its own
		// stream); stamping it here is what lets watchers route them to the
		// right transcript.
		switch m := msg.(type) {
		case AgentStreamEvent:
			if m.ID == "" {
				m.ID = subId
				if m.Type == "done" || m.Type == "error" {
					end(endedAs(m.Type == "error", m.Interrupted))
				}
			}
			ls.handleTurnMessage(m, turnId)
		case confirmRequestMsg:
			if m.Session == "" {
				m.Session = subId
			}
			ls.handleTurnMessage(m, turnId)
		default:
			ls.handleTurnMessage(msg, turnId)
		}
	}
}

// bridgeConfirm turns a confirmRequestMsg, whose Result the agent goroutine blocks on, into an approval envelope.
func (ls *liveSession) bridgeConfirm(m confirmRequestMsg) {
	defer ls.guardSession("an approval bridge")
	// Sent even on a panic: an asker its stop woke waits for this answer once the prompt is taken.
	result := approval.Answer{Withdrawn: true}
	defer func() { m.Result <- result }()
	if m.Taken != nil {
		close(m.Taken)
	}
	// The main agent's in-turn confirms carry no mode (only child confirms name
	// theirs), and a UI showing the authority a command would run with must not
	// be left guessing on the common case.
	mode := cmp.Or(m.Mode, ls.agent.PermissionModeString())
	ctx := ls.server.ctx
	if m.Call != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(m.Call, cancel)()
	}
	answer, ok, stopped := ls.awaitApproval(ctx, serverapi.ApprovalRequest{
		Kind:       serverapi.ApprovalKindConfirm,
		Tool:       m.Tool,
		Command:    m.Command,
		Reason:     m.Reason,
		Agent:      m.Agent,
		SubagentId: m.Session,
		CallId:     m.CallId,
		Mode:       mode,
		AllowDir:   confirmAllowDir(m.Command, m.Reason),
	}, m.Done)
	if !ok {
		// The call's end can take the prompt down before the stop's takedown names why.
		if stopped == "" && m.Call != nil {
			stopped, _ = turnstop.Because(m.Call)
		}
		result.Stopped = stopped
		return
	}
	result = confirmResult(answer)
}

func confirmResult(answer serverapi.ApprovalAnswer) approval.Answer {
	return approval.Answer{Allowed: answer.Allowed, AllowDir: answer.AllowDir, AllowRules: answer.AllowRules, DenyMessage: answer.DenyMessage, AnsweredBy: answer.AnsweredBy, Unattended: answer.Unattended}
}

// requestApproval broadcasts an approval envelope and blocks for the first
// answer; done/ctx cancellation resolves it denied so agent goroutines never
// park forever. ok=false means nobody answered before cancellation.
func (ls *liveSession) requestApproval(ctx context.Context, req serverapi.ApprovalRequest, done <-chan struct{}) (serverapi.ApprovalAnswer, bool) {
	answer, ok, _ := ls.awaitApproval(ctx, req, done)
	return answer, ok
}

// awaitApproval is requestApproval that also says why a stop no person made took the request down.
func (ls *liveSession) awaitApproval(ctx context.Context, req serverapi.ApprovalRequest, done <-chan struct{}) (serverapi.ApprovalAnswer, bool, string) {
	req.Id = newApprovalId()
	req.CreatedAt = time.Now()
	if ls.agent != nil {
		req.ReplyId = ls.agent.frameReply()
		defer ls.agent.workClock().beginApproval(req.SubagentId)()
	}
	pending := &pendingApproval{
		req:         req,
		answer:      make(chan serverapi.ApprovalAnswer, 1),
		cancelled:   make(chan struct{}),
		selfCancels: done != nil,
	}

	ls.mu.Lock()
	if ls.closed {
		ls.mu.Unlock()
		return serverapi.ApprovalAnswer{}, false, ""
	}
	ls.approvals[req.Id] = pending
	ls.timing.approvalsWaiting(ls.mainApprovalWaitingLocked(), req.CreatedAt)
	// Names the main session's turn that asked, so a client holding a stopped turn's channel
	// as well puts the prompt on the one it still reads.
	var turnId string
	if req.SubagentId == "" {
		turnId = ls.turnId
	}
	// Numbered as it starts pending, so a read of the pending approvals at a cursor never holds one the feed past that cursor announces again.
	ls.emitEventLocked(serverapi.StreamEvent{Type: serverapi.EventApprovalRequest, Approval: &req, TurnId: turnId, ReplyId: req.ReplyId}, true)
	ls.mu.Unlock()

	viaAnswer := false
	defer func() {
		ls.mu.Lock()
		delete(ls.approvals, req.Id)
		ls.timing.approvalsWaiting(ls.mainApprovalWaitingLocked(), time.Now())
		ls.mu.Unlock()
		resolved := serverapi.StreamEvent{Type: serverapi.EventApprovalResolved, ApprovalId: req.Id}
		if viaAnswer {
			ls.emit(resolved)
			return
		}
		// Resolution by cancellation is housekeeping, not activity.
		ls.emitQuiet(resolved)
	}()

	select {
	case answer := <-pending.answer:
		viaAnswer = true
		return answer, true, ""
	case <-pending.cancelled:
	case <-done:
	case <-ctx.Done():
	}
	// An answer that raced cancellation still has to be honored: answerApproval
	// already told its caller the decision landed, and dropping it would deny a
	// command the user allowed. Claiming the slot here stops a later answer from
	// reporting success into a channel nobody is left to read.
	ls.mu.Lock()
	defer ls.mu.Unlock()
	select {
	case answer := <-pending.answer:
		viaAnswer = true
		return answer, true, ""
	default:
		pending.answered = true
		return serverapi.ApprovalAnswer{}, false, pending.stopped
	}
}

// cancelApprovalsLocked resolves unanswered approvals as cancelled, so nothing
// leaves the session reporting awaiting_approval with nobody left to answer.
// all=false is the interrupt case, which must spare requests whose asker
// watches its own context: cancelling those would deny a detached subagent that
// deliberately outlives the interrupted turn. stopped is why, for a stop no person made.
func (ls *liveSession) cancelApprovalsLocked(all bool, stopped string) {
	for _, p := range ls.approvals {
		if p.answered || (!all && p.selfCancels) {
			continue
		}
		p.answered = true
		p.stopped = stopped
		close(p.cancelled)
	}
}

// answerApproval resolves a pending approval (the first answer wins) and returns the restart a Clear asks for.
func (ls *liveSession) answerApproval(id string, answer serverapi.ApprovalAnswer) (*approvedRestart, error) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	pending, ok := ls.approvals[id]
	if !ok || pending.answered {
		return nil, problems.ApprovalResolved.New(msgApprovalResolved).WithCause(errApprovalResolved)
	}
	pending.answered = true
	var restart *approvedRestart
	if pending.req.Kind == serverapi.ApprovalKindPlan && answer.Allowed && answer.Clear {
		// A client that never edited the plan need not echo it back.
		plan := answer.Plan
		if plan == "" {
			plan = pending.req.Plan
		}
		restart = &approvedRestart{plan: plan, mode: answer.Mode, planPath: pending.req.PlanPath}
	}
	// Published under the lock (the channel is buffered, so this never blocks)
	// so a requester resolving on cancellation sees it in its final check.
	pending.answer <- answer
	return restart, nil
}

func (ls *liveSession) pendingApprovals() []serverapi.ApprovalRequest {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.pendingApprovalsLocked(func(serverapi.ApprovalRequest) bool { return true })
}

// pendingApprovalsLocked lists the unanswered approvals keep takes, oldest first.
func (ls *liveSession) pendingApprovalsLocked(keep func(serverapi.ApprovalRequest) bool) []serverapi.ApprovalRequest {
	out := make([]serverapi.ApprovalRequest, 0, len(ls.approvals))
	for _, p := range ls.approvals {
		if !p.answered && keep(p.req) {
			out = append(out, p.req)
		}
	}
	// Map order would reshuffle the queue on every poll, so a UI could not tell
	// which request is the oldest.
	slices.SortFunc(out, func(a, b serverapi.ApprovalRequest) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.Id, b.Id)
	})
	return out
}

// subagents lists the session's subagents with what only the session knows of each: whether it waits on an
// approval, and whether it belongs to the turn the user's latest message started.
func (ls *liveSession) subagents() []serverapi.Subagent {
	return ls.describeSubagents(ls.agent.Subagents())
}

func (ls *liveSession) describeSubagents(subs []serverapi.Subagent) []serverapi.Subagent {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	waiting := map[string]bool{}
	for _, p := range ls.approvals {
		waiting[p.req.SubagentId] = waiting[p.req.SubagentId] || !p.answered
	}
	for i := range subs {
		sub := &subs[i]
		sub.AwaitingApproval = waiting[sub.ID]
		sub.Current = sub.Status == serverapi.SubagentRunning || sub.StartedAt != nil && sub.StartedAt.After(ls.lastUserMessageAt)
	}
	return subs
}

// subagentRead is a subagent's detail with its whole history, no edit numbered by its start line: a reader of part of
// the history numbers those in that part alone.
type subagentRead struct {
	detail serverapi.SubagentDetail
	child  *Agent
	// recorded is how much of the history the conversation holds; a reply still streaming follows it.
	recorded int
}

// subagentRead pairs a subagent's conversation with the feed cursor it was read at, as sessionDetailWith does the
// session's; ok is false when the session has no such subagent.
func (ls *liveSession) subagentRead(subId string) (subagentRead, bool) {
	child := ls.agent.subagentById(subId)
	if child == nil {
		return subagentRead{}, false
	}
	// The cursor is sampled before everything read after it: what lands in between replays past the cursor as a
	// duplicate rather than vanishing from both. The approvals and the streaming reply are read with it.
	ls.mu.Lock()
	detail := serverapi.SubagentDetail{
		LastSeq:          ls.seq,
		WithdrawnNoteIds: slices.Clone(ls.withdrawnNoteIds[subId]),
		Approvals:        ls.pendingApprovalsLocked(func(req serverapi.ApprovalRequest) bool { return req.SubagentId == subId }),
	}
	reply := ls.childReplies[subId]
	ls.mu.Unlock()
	// A dismissed subagent is off the list, not gone: what links to it still opens it.
	subs := ls.describeSubagents(ls.agent.subagentList(true))
	i := slices.IndexFunc(subs, func(sub serverapi.Subagent) bool { return sub.ID == subId })
	if i < 0 {
		return subagentRead{}, false
	}
	detail.Subagent = subs[i]
	detail.AwaitingApproval = len(detail.Approvals) > 0
	live, replies := child.historyAfter(0)
	// A reader names the turn a subagent runs by the subagent's own id.
	detail.History = wireHistory(reply.withStreamedReply(live, replies, time.Now(), subId))
	return subagentRead{detail: detail, child: child, recorded: len(live)}, true
}

// emit appends to the replay buffer and fans out to watchers, never blocking
// on one of them.
func (ls *liveSession) emit(ev serverapi.StreamEvent) {
	ls.emitEvent(ev, true)
}

// emitEphemeral fans an event out to current watchers without numbering or
// retaining it: a composer draft is only meaningful the instant it is typed,
// and replaying stale drafts to reconnecting watchers would resurrect text the
// author already changed. Seq stays 0, which the wire contract tells clients
// to handle by type before any cursor arithmetic.
func (ls *liveSession) emitEphemeral(ev serverapi.StreamEvent) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for ch := range ls.watchers {
		select {
		case ch <- ev:
		default:
			// Unlike numbered events, dropping loses nothing a later draft
			// doesn't replace; closing the watcher over it would be overkill.
		}
	}
}

// emitQuiet is emit for the daemon's own housekeeping output: it must not
// refresh the idle clock, or a lease write flapping once per half hour would
// pin the session against eviction for the daemon's life.
func (ls *liveSession) emitQuiet(ev serverapi.StreamEvent) {
	ls.emitEvent(ev, false)
}

func (ls *liveSession) emitEvent(ev serverapi.StreamEvent, touch bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.emitEventLocked(ev, touch)
}

func (ls *liveSession) emitEventLocked(ev serverapi.StreamEvent, touch bool) {
	ls.seq++
	if touch {
		ls.lastActive = time.Now()
	}
	ev.Seq = ls.seq
	if ev.Id == "" && ev.ReplyId != "" {
		if ev.ReplyId == ls.feedReply && elidesReply(ev.Type) {
			ev.ReplyId = ""
		}
		ls.feedReply = cmp.Or(ev.ReplyId, ls.feedReply)
	}
	if ev.At == nil && (ev.Type == "tool_start" || ev.Type == serverapi.EventApprovalResolved) {
		at := time.Now()
		ev.At = &at
	}
	if ev.Type == serverapi.EventUsageLimitWait && ev.Id == "" && ev.TurnId == ls.turnId {
		ls.waitingForUsageLimit, ls.usageLimitResumeAt = ev.Content != "", ev.ResumeAt
	}
	if terminalTurnEvent(ev) && ev.Id == "" && ev.TurnId == ls.turnId {
		ls.waitingForUsageLimit, ls.usageLimitResumeAt = false, nil
		// Cleared with the turn's last event, so no detail names a turn whose end its cursor skips.
		ls.turnId = ""
	}
	if endsStreamedReply(ev.Type) {
		if ev.Id == "" {
			ls.reply = streamedReply{}
		} else {
			delete(ls.childReplies, ev.Id)
		}
	}
	if ev.Id == "" && startsStep(ev.Type) {
		ls.stepStartedAt = time.Now()
	}
	if ev.Type == serverapi.EventUserMessage {
		ls.lastUserMessageAt = time.Now()
	}
	if ev.Type == serverapi.EventUserNoteWithdrawn {
		if ls.withdrawnNoteIds == nil {
			ls.withdrawnNoteIds = make(map[string][]string)
		}
		ids := ls.withdrawnNoteIds[ev.Id]
		if len(ids) == maxWithdrawnNoteIds {
			ids = slices.Delete(ids, 0, 1)
		}
		ls.withdrawnNoteIds[ev.Id] = append(ids, ev.NoteId)
	}
	if listChangingEvent(ev.Type) {
		ls.notifyList()
	}
	if ev.Type == serverapi.EventCleared {
		ls.lastCleared = ev
	}
	ls.events = append(ls.events, ev)
	ls.eventBytes += eventPayloadBytes(ev)
	for len(ls.events) > 1 && (len(ls.events) > eventBufferCap || ls.eventBytes > eventBufferBytes) {
		ls.eventBytes -= eventPayloadBytes(ls.events[0])
		// The backing array survives the reslice, so a dropped slot left in place
		// keeps its payload strings reachable past the byte budget.
		ls.events[0] = serverapi.StreamEvent{}
		ls.events = ls.events[1:]
	}
	for ch := range ls.watchers {
		select {
		case ch <- ev:
		default:
			// Skipping the event instead would leave a hole in the watcher's
			// sequence that it is never told about; closing its feed makes it
			// reconnect with ?after=<last seq> and replay what it missed.
			delete(ls.watchers, ch)
			close(ch)
		}
	}
}

// watchSession attaches a watcher to a session whether or not this daemon is
// hosting it. Watching is read-only, so a session that is not live is not
// adopted: the watcher waits in the pending set and is handed over if the
// session is later started. Both paths are resolved under the server lock so a
// concurrent adoption cannot strand the watcher between them.
func (s *appServer) watchSession(id string, after int64) (<-chan serverapi.StreamEvent, []serverapi.StreamEvent, func()) {
	s.mu.Lock()
	if ls := s.hostingLocked(id, after); ls != nil {
		defer s.mu.Unlock()
		return ls.watch(after, id != ls.id)
	}
	// shutdownAll has already drained the pending set it swapped out; a watcher
	// registered after that would sit in the fresh map with nothing left to
	// adopt or close it.
	if s.closed {
		s.mu.Unlock()
		ch := make(chan serverapi.StreamEvent)
		close(ch)
		return ch, nil, func() {}
	}
	ch := make(chan serverapi.StreamEvent, 256)
	if s.pending[id] == nil {
		s.pending[id] = map[chan serverapi.StreamEvent]int64{}
	}
	s.pending[id][ch] = after
	s.mu.Unlock()
	return ch, nil, func() {
		s.mu.Lock()
		if watchers, ok := s.pending[id]; ok {
			delete(watchers, ch)
			if len(watchers) == 0 {
				delete(s.pending, id)
			}
		}
		// A handover moved this channel onto the session and emptied the pending
		// set, so the lookup above finds nothing; without this the watcher stays
		// registered forever and pins the session against idle eviction. That
		// session need not be under id any more: a /clear moves it off, and a
		// resume can register another under it.
		hosted := slices.Collect(maps.Values(s.sessions))
		s.mu.Unlock()
		for _, ls := range hosted {
			ls.mu.Lock()
			delete(ls.watchers, ch)
			ls.mu.Unlock()
		}
	}
}

// closePending closes watchers parked on a session id nothing can ever adopt,
// so a viewer opened on a session that is then deleted learns it is gone
// instead of holding its feed open for the daemon's life.
func (s *appServer) closePending(id string) {
	s.mu.Lock()
	waiting := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	for ch := range waiting {
		close(ch)
	}
}

// announceRestored tells the watchers parked on an archived session that it is back.
func (s *appServer) announceRestored(id string, remote bool) {
	ev := serverapi.StreamEvent{Type: serverapi.EventRestored, Archive: &serverapi.ArchiveChange{At: time.Now(), Remote: remote}}
	// Under the lock: closing or adopting a parked watcher takes it out of the set first.
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.pending[id] {
		select {
		case ch <- ev:
		default:
		}
	}
}

// takePendingLocked detaches every parked watcher; the caller holds the server lock.
func (s *appServer) takePendingLocked() map[string]map[chan serverapi.StreamEvent]int64 {
	pending := s.pending
	s.pending = map[string]map[chan serverapi.StreamEvent]int64{}
	return pending
}

func closeParked(pending map[string]map[chan serverapi.StreamEvent]int64) {
	for _, watchers := range pending {
		for ch := range watchers {
			close(ch)
		}
	}
}

// adoptPendingLocked moves watchers waiting on a session id onto the session
// now hosting it. The caller holds the server lock.
func (s *appServer) adoptPendingLocked(ls *liveSession) {
	waiting := s.pending[ls.id]
	if len(waiting) == 0 {
		return
	}
	delete(s.pending, ls.id)
	ls.mu.Lock()
	for ch, after := range waiting {
		// Adoption emits before it registers (hook warnings, MCP notices), so
		// without this replay a pending watcher silently never sees them. It goes
		// through the same cursor handling as watch, or a watcher resuming an
		// earlier generation would be handed a sequence that restarts under it with
		// no truncation marker. A watcher too far behind to take the replay has its
		// feed closed rather than holed, as in emit.
		if !replayInto(ch, ls.replayFromLocked(after)) {
			close(ch)
			continue
		}
		ls.watchers[ch] = struct{}{}
	}
	ls.mu.Unlock()
}

// replayInto pushes buffered events onto a watcher without blocking, reporting
// whether all of them landed.
func replayInto(ch chan serverapi.StreamEvent, events []serverapi.StreamEvent) bool {
	for _, ev := range events {
		select {
		case ch <- ev:
		default:
			return false
		}
	}
	return true
}

// replayFromLocked returns the buffered events a watcher resuming after the
// given sequence missed. The caller holds the session lock.
func (ls *liveSession) replayFromLocked(after int64) []serverapi.StreamEvent {
	// A cursor outside this generation's window [seqBase+1, seq] — ahead of the
	// high-water mark, or from an earlier generation of the same id — cannot be
	// served contiguously: replay from the start behind a marker. The watcher is
	// told rather than left to infer it, since a re-numbered continuation would
	// read as events it already has (or silently skip the new generation's head).
	// The marker echoes the cursor it answers (the types.go contract), so it
	// carries the caller's value even when the reset discards it for replay.
	cursor := after
	generationReset := after > ls.seq || (after > 0 && after <= ls.seqBase)
	if generationReset {
		after = 0
	}
	var replay []serverapi.StreamEvent
	// A cursor older than the retained window can only be served with a hole in
	// it, which emit refuses to leave silently; say so instead so the watcher
	// refetches rather than trusting a stream that skipped events. after=0 is no
	// exception once the buffer has wrapped: the events before it are just as gone.
	start := max(after, ls.seqBase)
	if generationReset || (len(ls.events) > 0 && ls.events[0].Seq > start+1) {
		replay = append(replay, serverapi.StreamEvent{Type: serverapi.EventReplayTruncated, Seq: cursor})
	}
	// A state event is the session's whole state, which the next one replaces, so a replay
	// carries only the last: on a busy session they are half of what its buffer weighs.
	lastState := int64(-1)
	for _, ev := range slices.Backward(ls.events) {
		if ev.Type == serverapi.EventState {
			lastState = ev.Seq
			break
		}
	}
	for _, ev := range ls.events {
		if ev.Seq > after && (ev.Type != serverapi.EventState || ev.Seq == lastState) {
			replay = append(replay, ev)
		}
	}
	return replay
}

// withLastClearedLocked puts the latest clear back into a replay it aged out of, after the truncation marker: its seq lies between the cursor and the first event kept, so a client takes it in order.
func (ls *liveSession) withLastClearedLocked(replay []serverapi.StreamEvent, after int64) []serverapi.StreamEvent {
	cleared := ls.lastCleared
	if cleared.Seq <= after || len(ls.events) == 0 || ls.events[0].Seq <= cleared.Seq {
		return replay
	}
	at := 0
	if len(replay) > 0 && replay[0].Type == serverapi.EventReplayTruncated {
		at = 1
	}
	return slices.Insert(replay, at, cleared)
}

// A followed feed came off an id a /clear moved this session from, so its replay also carries that clear.
func (ls *liveSession) watch(after int64, followed bool) (<-chan serverapi.StreamEvent, []serverapi.StreamEvent, func()) {
	ch := make(chan serverapi.StreamEvent, 256)
	ls.mu.Lock()
	if ls.closed {
		// shutdown already closed the watcher set it swapped out, so registering
		// here would leave this watcher hanging on a channel nobody ever closes.
		ls.mu.Unlock()
		close(ch)
		return ch, nil, func() {}
	}
	ls.lastActive = time.Now()
	replay := ls.replayFromLocked(after)
	if followed {
		replay = ls.withLastClearedLocked(replay, after)
	}
	ls.watchers[ch] = struct{}{}
	ls.mu.Unlock()
	return ch, replay, func() {
		ls.mu.Lock()
		delete(ls.watchers, ch)
		ls.mu.Unlock()
	}
}

func (ls *liveSession) watched() bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return len(ls.watchers) > 0
}

// summary is the listing row for a session whose transcript does not exist yet:
// the daemon writes it lazily, so until the first message the hosted agent is
// the only source of its metadata.
func (ls *liveSession) summary() SessionSummary {
	return SessionSummary{
		Id:             ls.currentId(),
		Model:          ls.agent.Model(),
		Workspace:      ls.agent.workspace,
		Worktree:       ls.agent.worktreeRecord().root(),
		CreatedAt:      ls.startedAt,
		UpdatedAt:      ls.startedAt,
		PermissionMode: ls.agent.PermissionModeString(),
		Effort:         ls.agent.Effort(),
		Allocation:     ls.agent.Allocation(),
	}
}

func (ls *liveSession) status() string {
	// Sampled before the session lock, matching claimIdle's order (agent locks
	// are never taken under ls.mu). A detached child still working after its
	// parent turn ended must read as running: no other wire field surfaces it,
	// and the idle sweep already refuses to call such a session idle. A command
	// the turn left in the background reads the same way: it is work the session
	// still holds.
	busy := ls.agent != nil && (ls.agent.busy() || ls.agent.shellTasks.Running() > 0)
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for _, p := range ls.approvals {
		if !p.answered {
			return serverapi.SessionStatusAwaitingApproval
		}
	}
	if ls.turnActive || ls.goalPending || busy {
		return serverapi.SessionStatusRunning
	}
	return serverapi.SessionStatusIdle
}

func (ls *liveSession) interrupt() {
	ls.cancelArchive(archiveCanceledByStop)
	if ls.schedules != nil {
		ls.schedules.cancelSelf()
	}
	ls.stopWork()
}

// stop leaves detached children running, as interrupt does.
func (ls *liveSession) stop(remote bool) error {
	if ls.agent.goalRunsOrIsHeld() {
		// Through /goal so the transcript records the pause and a check in flight is stranded.
		if _, err := ls.goalCommand("pause", remote, ""); err != nil {
			return err
		}
	}
	ls.interrupt()
	if ls.waitsForOwner() {
		ls.agent.handedOffWait.Store(nil)
	}
	return nil
}

// interruptTurn is interrupt aimed at one turn. A client relays the end of a
// turn it watched as an interrupt, and by then a queued turn can be running;
// naming the turn keeps that relay from stopping the wrong one.
func (ls *liveSession) interruptTurn(turnId string, retract bool) {
	ls.mu.Lock()
	stale := turnId != "" && ls.turnId != turnId
	cancel := ls.turnCancel
	ls.mu.Unlock()
	if stale {
		return
	}
	// The cause is set first, so the plain cancel that follows leaves it.
	if retract && cancel != nil {
		cancel(errPromptRetracted)
	}
	ls.interrupt()
}

// stopWork cancels the turn, drops the queue, and resolves approvals, sparing
// self-cancelling requests (a detached child's confirm). Every watcher was told
// the dropped messages were queued, so the notice is what clears their queue
// display.
func (ls *liveSession) stopWork() {
	ls.mu.Lock()
	cancel := ls.turnCancel
	droppedQueue := ls.queued
	dropped := len(droppedQueue)
	ls.queued = nil
	ls.cancelApprovalsLocked(false, "")
	ls.mu.Unlock()
	for _, p := range droppedQueue {
		if p.scheduleID != "" && ls.schedules != nil {
			ls.schedules.release(p.scheduleID)
		}
	}
	if cancel != nil {
		cancel(nil)
	}
	if dropped > 0 {
		ls.emit(serverapi.StreamEvent{
			Type:    "notice",
			Content: fmt.Sprintf("interrupted: discarded %d queued message(s)", dropped),
		})
	}
}

func (ls *liveSession) heartbeatLoop(ctx context.Context) {
	defer ls.guardSession("the lease heartbeat")
	ticker := time.NewTicker(LeaseHeartbeatInterval)
	defer ticker.Stop()
	warned := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ls.mu.Lock()
			closed := ls.closed
			lease := ls.lease
			ls.mu.Unlock()
			if closed {
				// A rejected handoff reopens the session. Only teardown cancels ctx.
				continue
			}
			err := lease.Renew()
			switch {
			case err == nil:
				warned = false
			case errors.Is(err, errLeaseReleased):
				// A /clear can swap the session's lease between this tick's
				// snapshot and the renew; the released lease was the old id's, and
				// the loop carries on heartbeating the new one.
				ls.mu.Lock()
				swapped := ls.lease != lease
				ls.mu.Unlock()
				if swapped {
					continue
				}
				return
			case !errors.Is(err, ErrSessionLeaseHeld):
				// A heartbeat that merely failed to write is not a takeover, and the
				// stale window leaves several more attempts before one becomes
				// possible; tearing the session down over a blip on the network home
				// the lease exists for would be the worse outcome.
				// Quiet: this is the daemon's own housekeeping, and on a share
				// that flaps within every idle window an emit that refreshed the
				// idle clock would pin the session against eviction forever.
				if !warned {
					warned = true
					ls.emitQuiet(serverapi.StreamEvent{Type: "warning", Content: "session lease heartbeat: " + err.Error()})
				}
			default:
				// Another host took the session over. This stops the session as
				// fast as it can, but not instantly: cancelling the turn only asks
				// its goroutine to unwind, and trailing writes (an interruption
				// marker, an in-flight tool result) still reach a transcript the
				// other host now owns. Closing that window means gating the appends
				// themselves on lease ownership, in the session writer rather than
				// here.
				ls.emit(serverapi.StreamEvent{Type: "error", Content: err.Error()})
				ls.interrupt()
				ls.dropSelf(reasonLeaseLost)
				return
			}
		}
	}
}

// drop closes whichever session currently holds an id, for a caller that has
// the id rather than the session.
func (s *appServer) drop(id, reason string) {
	if ls := s.get(id); ls != nil {
		ls.dropSelf(reason)
	}
}

// dropHoldingClaim is drop for a caller already holding the id's create claim,
// which dropSelf would deadlock re-acquiring.
func (s *appServer) dropHoldingClaim(id, reason string) {
	if ls := s.get(id); ls != nil {
		ls.dropSelfHoldingClaim(reason)
	}
}

// guardSession turns a panic in one of the daemon's own goroutines into the
// loss of that one session. In a `pw piko` run a panic ends the user's own
// process; here it would end every session on the machine, orphan each one's
// MCP subprocesses, and leave their leases stale until they age out.
//
// It cannot cover the agent's own turn goroutine inside RunTurnStreaming, which
// the TUI shares: guarding that is a change to the agent's crash semantics and
// belongs with the agent, not here.
func (ls *liveSession) guardSession(site string) {
	r := recover()
	if r == nil {
		return
	}
	// The stack goes to stderr — the daemon's log file — not the event stream:
	// without it a daemon-only panic can only be diagnosed by reproducing it.
	fmt.Fprintf(os.Stderr, "session %s: %s panicked: %v\n%s", ls.currentId(), site, r, debug.Stack())
	ls.emit(serverapi.StreamEvent{Type: "error", Content: fmt.Sprintf("session stopped: piko hit an internal error (%s: %v)", site, r)})
	// The drop runs the user's SessionEnd hooks; a second panic there has no
	// recover left above this frame and would end every session on the machine.
	defer func() { _ = recover() }()
	ls.dropSelf(reasonPanic)
}

// recoverDaemonGoroutine contains a panic in one of the daemon's own background
// loops that no single session owns (store housekeeping, the idle sweep) to a
// log line, upholding the same "a panic costs at most one session, never the
// machine" invariant guardSession does.
func recoverDaemonGoroutine(site string) {
	if r := recover(); r != nil {
		fmt.Fprintf(os.Stderr, "daemon %s panicked: %v\n%s", site, r, debug.Stack())
	}
}

// dropSelf closes this session and deregisters it. Only this generation is
// dropped — an evicted session is re-adopted under the same id, and dropping by
// id alone would let a superseded generation tear down its replacement — and
// the close is claimed while the registry is still locked, so a request that
// took its pointer a moment earlier cannot start a turn on it while the next
// adoption builds a second live session over the same transcript.
func (ls *liveSession) dropSelf(reason string) {
	// The create claim spans the teardown and the writers' unwind: teardown
	// only cancels, so the turn and any detached children still append (an
	// interruption marker, a last tool result), and a retrying client could
	// otherwise build a second agent over the transcript in that window — the
	// same-process lease bypass does not stop it.
	release := ls.server.beginCreate(ls.currentId())
	defer release()
	ls.dropSelfHoldingClaim(reason)
}

// dropSettleWait bounds how long a drop holds the id's create claim waiting
// for cancelled writers to unwind before re-adoption is allowed; a var so tests
// can shorten it.
var dropSettleWait = 5 * time.Second

func (ls *liveSession) dropSelfHoldingClaim(reason string) {
	s := ls.server
	s.mu.Lock()
	id, registered := ls.id, s.sessions[ls.id] == ls
	if registered {
		s.unregisterLocked(ls)
	}
	claimed := ls.claimClose()
	if claimed {
		s.noteSeqFloorLocked(ls)
	}
	s.mu.Unlock()
	// Before teardown, which can wait out cancelled writers for seconds.
	if registered {
		s.lists.notify(id)
	}
	if !claimed {
		return
	}
	// teardown itself waits out the cancelled writers before the lease goes,
	// which also covers the delete handler's remove-after-drop.
	ls.teardown(reason)
}

// Teardown reasons. They reach the user's SessionEnd hook verbatim, and
// reasonIdle additionally decides whether that hook fires at all, so they are
// named rather than spelled at each call site.
const (
	reasonIdle      = "idle"
	reasonDelete    = "delete"
	reasonArchive   = "archive"
	reasonLeaseLost = "lease lost"
	reasonPanic     = "panic"
	reasonOther     = "other"
)

// internalUnload reports whether a shutdown reason is the daemon reclaiming
// resources rather than the user's session actually ending.
func internalUnload(reason string) bool {
	return reason == reasonIdle
}

// claimClose marks the session closed, reporting whether this caller won the
// right to tear it down. It takes only the session lock, so a caller holding
// the registry lock can close and deregister in one step.
func (ls *liveSession) claimClose() bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.closed {
		return false
	}
	ls.closed = true
	return true
}

// unloadRecord is what an adoption needs that the transcript does not record.
// Read live, not from what the session was built with: shift+tab, /clear,
// /effort, and /allocation can all move these after it starts.
func (ls *liveSession) unloadRecord() unloadedSession {
	record := unloadedSession{
		mode:           ls.agent.engine.Mode(),
		effort:         ls.agent.Effort(),
		allocation:     ls.agent.Allocation(),
		remoteControl:  ls.agent.RemoteControl(),
		terminalEnv:    ls.agent.terminalEnv.Get(),
		addDirs:        ls.agent.AddedDirs(),
		startHooksHeld: ls.agent.startHooksHeld.Load(),
	}
	ls.mu.Lock()
	record.lastRemote = ls.lastRemote
	ls.mu.Unlock()
	if ls.schedules != nil {
		_, record.selfWake = ls.schedules.list()
	}
	if wait := ls.agent.handedOffWait.Load(); wait != nil {
		ls.mu.Lock()
		record.limitWait = &handedOffLimitWait{ResumeAt: wait.resumeAt, Outage: wait.outage, Remote: ls.lastRemote, Retry: wait.retry}
		ls.mu.Unlock()
	}
	record.taskWaits = ls.agent.handedOffTaskWaits()
	return record
}

// handedOffLimitWait is a usage-limit or outage wait the main turn ended so its daemon could hand the session over.
type handedOffLimitWait struct {
	ResumeAt time.Time        `json:"resumeAt"`
	Retry    waitRetryHistory `json:"retry,omitzero"`
	// Outage marks a wait for the provider to recover rather than for a usage limit to reset.
	Outage bool `json:"outage,omitempty"`
	// Remote is the origin of the turn that waited, whose ceiling the turn resuming it keeps.
	Remote bool `json:"remote,omitempty"`
}

// resumeLimitWait starts the turn that waits on until the limit resets, or the outage's next try, and then goes on with the task, unless the session is already busy.
func (ls *liveSession) resumeLimitWait(wait handedOffLimitWait) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if !ls.closed {
		ls.startIfIdleLocked(turnPrompt{remote: wait.Remote, turnId: newTurnId(), resumeWait: waitHandoff{resumeAt: wait.ResumeAt, outage: wait.Outage, retry: wait.Retry}})
	}
}

// keepLimitWait resumes here the waits the main turn and background tasks handed over for a handoff that no longer runs.
func (ls *liveSession) keepLimitWait() {
	if ls.server == nil || ls.server.handoff.Load() != nil {
		return
	}
	ls.keepHandedOffWaits()
}

// keepHandedOffWaits resumes here every wait the session handed over, and lets its next waits run their course.
func (ls *liveSession) keepHandedOffWaits() {
	if ls.waitsForOwner() {
		return
	}
	ls.agent.limitWaitHandoff.Store(false)
	for _, child := range ls.agent.liveSubagents() {
		child.limitWaitHandoff.Store(false)
	}
	waits, epoch := ls.agent.takeTaskWaits()
	ls.agent.resumeTaskWaits(ls.ctx, waits, epoch)
	wait := ls.agent.handedOffWait.Swap(nil)
	if wait == nil {
		return
	}
	ls.mu.Lock()
	remote := ls.lastRemote
	ls.mu.Unlock()
	ls.resumeLimitWait(handedOffLimitWait{ResumeAt: wait.resumeAt, Outage: wait.outage, Remote: remote, Retry: wait.retry})
}

// teardown releases everything the session holds; the caller has already won
// claimClose.
func (ls *liveSession) teardown(reason string) {
	if ls.server != nil {
		ls.server.closeSessionLogins(ls.currentId())
	}
	// Deferred unlock so a panic here leaves the lock released: guardSession's
	// report goes through emit, which would otherwise block on it forever.
	var cancel context.CancelCauseFunc
	var watchers map[chan serverapi.StreamEvent]struct{}
	func() {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		cancel = ls.turnCancel
		watchers = ls.watchers
		ls.watchers = map[chan serverapi.StreamEvent]struct{}{}
		ls.cancelApprovalsLocked(true, "")
		ls.stopRecapLocked()
	}()

	if cancel != nil {
		cancel(nil)
	}
	// Stops the heartbeat and any scheduled MCP connect retry before the agent is
	// closed, so a retry cannot start a subprocess onto an agent nobody holds.
	// SessionEnd hooks below deliberately run on the server context instead.
	if ls.cancelCtx != nil {
		ls.cancelCtx()
	}
	for ch := range watchers {
		close(ch)
	}
	if ls.agent != nil {
		// A detached subagent runs on a context of its own and outlives the turn
		// that spawned it. Agent.Close only stops children when an isolated
		// worktree needs reaping, and unlike the CLI the daemon does not exit
		// behind this call, so nothing else stops one writing into a session the
		// daemon has just disowned or deleted.
		ls.agent.StopAllSubagents()
		// Unloading a session is not the same as ending it: idle eviction
		// re-adopts transparently, so neither half of the hook pair fires, and the
		// mode it was running at is remembered because the transcript records none.
		if !internalUnload(reason) {
			fireSessionEnd(ls.server.ctx, ls.agent, reason)
		}
		// The mode is remembered for any unload the daemon may re-adopt, not just
		// idle: a panic drop is retried by the messages handler in the same
		// breath, and coming back at the user's saved default would silently
		// widen a session created read-only. A lost lease is not remembered:
		// the transcript belongs to the process that took it over, whose header
		// is the truth for any later adoption, and a record nothing consumes
		// would sit in s.unloaded for the daemon's life.
		if reason != reasonDelete && reason != reasonArchive {
			// The session goes on, here, in the process that took it over or under the next daemon, and so do its
			// commands. `daemon stop` stops them itself.
			ls.agent.shellTasks.leaveSaved()
		}
		switch reason {
		case reasonIdle, reasonPanic:
			ls.server.awaitCommands(ls.currentId())
			if reason == reasonIdle {
				ls.agent.recordCommandsStoppedByUnload()
			}
			record := ls.unloadRecord()
			record.sessionEnded = !internalUnload(reason)
			ls.server.rememberUnload(ls.currentId(), record)
			// The header carries the same state across a daemon restart, which the
			// in-memory record does not survive. Idle only: the session is settled
			// then, while a panic or lease loss can leave writers unwinding — and a
			// lost lease means the transcript is no longer this daemon's to write.
			if reason == reasonIdle {
				_ = ls.agent.saveHeaderPreservingUpdatedAt()
			}
		}
		// A `!` runs on its request's context, which the cancels above miss, and holds the turn slot waited on below.
		ls.agent.shellTasks.KillAllAndWait(context.WithoutCancel(ls.server.ctx))
		// The cancels above only ask the turn and any detached children to
		// unwind, and their trailing appends still target this transcript. Wait
		// for them before Close reaps their worktrees and MCP subprocesses and
		// before the hook engine shuts down, so an unwinding tool call doesn't
		// land on already-torn-down resources; and before the lease is released,
		// so another process adopting cannot become the second writer.
		ls.agent.WaitTurnsSettled(dropSettleWait)
		// The agent's slot frees when the turn's channel closes, while the pump
		// runs on to release the session slot and emit the turn-boundary state,
		// which reads the settings files. Without this the daemon reports a
		// session down with a writer still live in it. A metadata load counts
		// as well: the cancel above only interrupts its Claude Code process,
		// which writes its config directory while it unwinds.
		ls.waitPumpsSettled(dropSettleWait)
		_ = ls.agent.Close(context.WithoutCancel(ls.server.ctx))
		if ls.agent.Hooks() != nil {
			ls.agent.Hooks().Shutdown(5 * time.Second)
		}
	}
	ls.mu.Lock()
	lease := ls.lease
	ls.mu.Unlock()
	if lease != nil {
		lease.Release()
	}
}

// waitPumpsSettled waits out the pumps and metadata loads this session still
// has in flight, bounded so a wedged one delays a shutdown rather than hanging it.
func (ls *liveSession) waitPumpsSettled(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		ls.pumps.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// rotateCredential re-resolves the stored credential for every live session but
// the one /auth ran on, which the caller has already rotated. A daemon hosts
// many sessions off one credential store, so a re-auth that reached only the
// window it was typed in would leave every other session failing on the
// credential the user just replaced.
func (s *appServer) rotateCredential(ctx context.Context, except *liveSession) {
	// Counted before the sessions are read: one registered after that sees the count changed.
	s.signIns.Add(1)
	s.mu.Lock()
	others := make([]*liveSession, 0, len(s.sessions))
	for _, ls := range s.sessions {
		// A session given its own credential keeps it; the store's sign-in is not what it uses.
		if ls != except && !ls.agent.HoldsOwnCredential() {
			others = append(others, ls)
		}
	}
	s.mu.Unlock()
	for _, ls := range others {
		s.followSignIn(ctx, ls)
	}
}

// followSignIn has a session use the computer's new sign-in, unless it is another account's.
func (s *appServer) followSignIn(ctx context.Context, ls *liveSession) {
	// Same-subject rotation only: an account SWITCH must not migrate other
	// sessions' billing and authority. They keep their original credential,
	// refuse turns while mismatched (refuseForeignOwner), and resume the
	// moment their owner signs back in.
	subject := currentPlatformSubject()
	if owner := ls.agent.Owner(); owner != "" && subject != "" && owner != subject {
		ls.agent.announceAs("warning", fmt.Sprintf(
			"this machine signed in as %s; this session belongs to %s and is paused until they sign back in", displaySubject(subject), displaySubject(owner)))
		return
	}
	if _, err := ls.agent.ReauthenticateFromStore(ctx); err != nil {
		ls.agent.announceAs("warning", "this session could not switch to the new sign-in: "+err.Error())
		return
	}
	// A sign-in that names no account may be anyone's: what is held waits for its owner, or for /auth in this session.
	if subject != "" {
		ls.resumeForOwner()
	}
}

// shutdownAll closes every hosted session, for daemon exit.
func (s *appServer) shutdownAll(reason string) {
	s.mu.Lock()
	s.closed = true
	all := make([]*liveSession, 0, len(s.sessions))
	for _, ls := range s.sessions {
		if ls.claimClose() {
			all = append(all, ls)
		}
	}
	s.sessions = map[string]*liveSession{}
	clear(s.clearedTo)
	// Watchers parked on a session this daemon never adopted belong to no
	// session, so nothing else would ever close them; their connections would
	// outlive an in-process server.
	pending := s.takePendingLocked()
	s.mu.Unlock()
	for _, logins := range s.loginServices() {
		logins.close()
	}
	closeParked(pending)
	// Each teardown waits on the session's hooks (up to 5s) and MCP subprocesses,
	// and the caller is the in-flight shutdown request; serialized, a handful of
	// sessions outlasts the client's wait for the socket to go away.
	var wg sync.WaitGroup
	for _, ls := range all {
		wg.Go(func() {
			// Teardown runs the user's SessionEnd hooks; unguarded, a panic there
			// would kill the daemon mid-shutdown with sessions still to release.
			defer ls.guardSession("shutdown")
			ls.cancelTurn(errDaemonStopped)
			ls.teardown(reason)
		})
	}
	wg.Wait()
}

const errDaemonStopped turnstop.Reason = "because the piko daemon stopped"

// cancelTurn stops the running turn with cause, which a later plain cancel, such as teardown's, keeps, and takes down
// every prompt still waiting with it; the turn goes first, so a prompt the takedown wakes finds its call stopped.
func (ls *liveSession) cancelTurn(cause turnstop.Reason) {
	ls.mu.Lock()
	cancel := ls.turnCancel
	ls.mu.Unlock()
	if cancel != nil {
		cancel(cause)
	}
	ls.mu.Lock()
	ls.cancelApprovalsLocked(true, string(cause))
	ls.mu.Unlock()
}

func newApprovalId() string {
	return "ap-" + textutil.RandomHex(8)
}
