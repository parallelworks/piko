package piko

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/gorilla/websocket"
	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/foundation/problem/humaproblem"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/backend"
	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/process"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
)

// maxUnixSocketPath is the longest bindable socket path: sun_path holds 104
// bytes on macOS (108 on Linux) and must include the terminating NUL.
const maxUnixSocketPath = 103

// quietWindowWait bounds how long clear, and a fork with no turn running, wait for the
// session to settle before reporting it busy.
var quietWindowWait = 2 * time.Second

// currentHostname is the machine's hostname now, which older builds named
// state files and leases by, and what people see it as.
func currentHostname() string {
	return hostkey.HostnameOrLocal(hostkey.Hostname())
}

// DaemonSocketPath returns the app-server's Unix socket path. Binding past the
// kernel's sun_path limit fails as a bare "invalid argument", so refuse early
// with a real explanation.
//
// The name carries the machine because the state dir can be a cluster home
// shared across login nodes: a unix socket file only connects on the host that
// bound it, so with one shared name a second node reads the first's live socket
// as stale, unlinks it, and both daemons end up writing one session store.
func DaemonSocketPath() (string, error) {
	return daemonSocketPathFor(hostkey.Current())
}

func daemonSocketPathFor(key string) (string, error) {
	path, err := appdirs.StatePath("code-" + key + ".sock")
	if err != nil {
		return "", err
	}
	if len(path) > maxUnixSocketPath {
		return "", fmt.Errorf("socket path %q exceeds the unix socket path limit; set XDG_STATE_HOME to a shorter path", path)
	}
	return path, nil
}

// daemonSockets lists where this machine's daemon may be listening: its own
// socket, then the one older builds named after the hostname, which a daemon
// they started keeps serving through updates until it stops, then any this
// process found it on under another name.
func daemonSockets() ([]string, error) {
	path, err := DaemonSocketPath()
	if err != nil {
		return nil, err
	}
	sockets := []string{path}
	if legacy, err := daemonSocketPathFor(currentHostname()); err == nil && legacy != path {
		sockets = append(sockets, legacy)
	}
	foundDaemonSockets.Lock()
	defer foundDaemonSockets.Unlock()
	for _, found := range foundDaemonSockets.paths {
		if filepath.Dir(found) == filepath.Dir(path) && !slices.Contains(sockets, found) {
			sockets = append(sockets, found)
		}
	}
	return sockets, nil
}

// foundDaemonSockets are the sockets strayDaemonSocket found this machine's
// daemon on. They are kept so the daemon is dialed there from then on, and so
// `daemon stop` waits out its teardown: a daemon unlinks its socket as it
// starts to stop, and could not be found there again.
var foundDaemonSockets struct {
	sync.Mutex
	paths []string
}

// dialDaemon connects to this machine's daemon: the first of daemonSockets
// that answers, else one found under another name. Only a socket nothing
// listens on moves it on: a daemon too slow to accept is still the one
// serving this machine.
func dialDaemon(ctx context.Context) (net.Conn, error) {
	sockets, err := daemonSockets()
	if err != nil {
		return nil, err
	}
	var first error
	for _, path := range sockets {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if err == nil {
			return conn, nil
		}
		if !daemonGone(err) {
			return nil, err
		}
		if first == nil {
			first = err
		}
	}
	if path, ok := strayDaemonSocket(ctx, sockets); ok {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if err == nil {
			foundDaemonSockets.Lock()
			if !slices.Contains(foundDaemonSockets.paths, path) {
				foundDaemonSockets.paths = append(foundDaemonSockets.paths, path)
			}
			foundDaemonSockets.Unlock()
			return conn, nil
		}
		if !daemonGone(err) {
			return nil, err
		}
	}
	return nil, first
}

// strayDaemonWait bounds how long the sockets in the state dir are asked who
// answers on them. It stays under the two seconds callers give a status
// probe, so a socket that accepts and never answers cannot turn "no daemon,
// start one" into a timeout.
const strayDaemonWait = time.Second

// strayDaemonSocket finds this machine's daemon on a socket not among named.
// Linux names the socket after the hostname, so a machine renamed under its
// daemon looks for it in the wrong place, as does a process on a Mac that
// could not read the hardware id, and either would start a second daemon on
// the same store. A socket another machine sharing the state dir bound
// refuses the connection, and a daemon in a container sharing it reports
// another hostname, so neither is taken for this machine's.
func strayDaemonSocket(ctx context.Context, named []string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, strayDaemonWait)
	defer cancel()
	// A daemon handing over answers on a peer socket; its successor is the
	// one serving the machine.
	sockets := slices.DeleteFunc(statedirs.Sockets(), func(socket string) bool {
		return slices.Contains(named, socket) || strings.Contains(filepath.Base(socket), ".peer-")
	})
	host, found := currentHostname(), ""
	for socket, status := range daemonsOn(ctx, sockets) {
		if status.Hostname == host && (found == "" || socket < found) {
			found = socket
		}
	}
	return found, found != ""
}

// Trusted bridges must overwrite X-PW-User on every request to this owner-only socket.
func (s *appServer) remoteMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(serverapi.UserHeader) != "" {
			if err := s.remoteGate(r); err != nil {
				writeStatusError(w, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// remoteGate refuses what the owner has not opened to remote drive: starting a
// session needs the remoteStart setting, and touching one needs remote control
// on in it. The listing is not gated; it hides closed sessions.
func (s *appServer) remoteGate(r *http.Request) error {
	// Staging an image is the first half of starting a session.
	if r.URL.Path == "/v1/images" && r.Method == http.MethodPost && !loadRemotePolicy().remoteStart {
		return errRemoteStartOff
	}
	id, ok := sessionPath(r.URL.Path)
	if !ok {
		return nil
	}
	if id == "" {
		if r.Method == http.MethodPost && !loadRemotePolicy().remoteStart {
			return errRemoteStartOff
		}
		return nil
	}
	if enabled, known := s.remoteControlEnabled(id); known && !enabled {
		return errRemoteControlOff
	}
	return nil
}

// remoteControlEnabled reads a session's reach: live from its agent, otherwise
// from the unload record or the header, ranked as createSession ranks the mode.
// known is false for an id nothing records, so its route still answers 404.
func (s *appServer) remoteControlEnabled(id string) (enabled, known bool) {
	if ls := s.get(id); ls != nil {
		return ls.agent.RemoteControl(), true
	}
	if checkSessionId(id) != nil {
		return false, false
	}
	summary, err := cachedSummary(id)
	recorded := err == nil
	if prev, ok := s.peekUnload(id); ok && (!recorded || !summary.UpdatedAt.After(prev.at)) {
		return prev.remoteControl, true
	}
	return summary.RemoteControl, recorded
}

// remoteReplyCompression is the gzip level for replies to the platform: past it a transcript
// shrinks a few percent more for half again the time.
const remoteReplyCompression = 5

// compressRemote gzips a reply the platform asked to have compressed. It crosses the machine's
// tunnel, where a transcript or a long session list is what takes the time; a window on this
// machine reads the socket, where compressing would only cost it.
func compressRemote(next http.Handler) http.Handler {
	compressed := middleware.Compress(remoteReplyCompression)(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(serverapi.UserHeader) == "" || r.Header.Get("Upgrade") != "" {
			next.ServeHTTP(w, r)
			return
		}
		compressed.ServeHTTP(w, r)
	})
}

func (s *appServer) handler() http.Handler {
	router := chi.NewRouter()
	router.Use(compressRemote, s.peerMiddleware, s.remoteMiddleware)
	// The daemon answers only its owner, so a 5xx keeps its cause as the detail
	// for the TUI to show.
	humaproblem.Install(humaproblem.Options{Debug: true})
	config := huma.DefaultConfig("piko app-server", s.version)
	config.DocsPath = ""
	api := humachi.New(router, config)
	s.registerRemotePolicyRoutes(api)
	s.registerRoutes(api)
	s.registerStateRoutes(api)
	s.registerModelRoutes(api)
	s.registerBackendRoutes(api, router)
	s.registerControlRoutes(api)
	router.Get("/v1/sessions/{id}/events", s.handleEventsWS)
	router.Get("/v1/events", s.handleListEventsWS)
	router.Post("/v1/sessions/{id}/handoff", s.handleHandoffRecord)
	router.Post("/v1/sessions/{id}/adopt", s.handleHandoffAdopt)
	router.Post("/v1/daemon/successor", s.handleSuccessor)
	return router
}

type sessionIdPath struct {
	Id string `path:"id"`
}

type archiveInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	// A pointer: huma requires a value-typed body whatever its required tag says.
	Body *serverapi.ArchiveRequest
}

type archiveOutput struct {
	Body serverapi.ArchiveResponse
}

type queuedTurnPath struct {
	Id     string `path:"id"`
	TurnId string `path:"turnId"`
}

// The path param is spelled out: huma drops params on an unexported embed.
type interruptInput struct {
	Id string `path:"id"`
	// A pointer: huma requires a value-typed body whatever its required tag says.
	Body *serverapi.InterruptRequest
}

func (s *appServer) daemonStatus() serverapi.Status {
	policy := loadRemotePolicy()
	health := s.daemonHealth()
	// A client restart also stops draining peers. Check them before counting the sessions they can still send us.
	if health == serverapi.HealthExecutableReplaced {
		for _, socket := range peerSockets() {
			if socketAccepting(s.ctx, socket) {
				health = ""
				break
			}
		}
	}
	busy, lastActivity, sessions := s.activity(time.Now())
	home, _ := os.UserHomeDir()
	status := serverapi.Status{
		Busy:                    busy,
		LastActivityAt:          lastActivity,
		InferenceServers:        true,
		ProtocolVersion:         serverapi.ProtocolVersion,
		Version:                 s.version,
		BuildVersion:            runningPw().build,
		Pid:                     os.Getpid(),
		Hostname:                currentHostname(),
		Os:                      runtime.GOOS,
		Sessions:                sessions,
		Health:                  health,
		RemoteStart:             policy.remoteStart,
		RemoteMaxPermissionMode: policy.ceiling.String(),
		RemoteRewindCode:        true,
		RewindPreview:           true,
		PermissionModes:         permissionModeNames(),
		Backends:                backends.Names(),
		MachineId:               s.machineId(),
		StoreId:                 s.storeId(),
		TerminalEnv:             true,
		SessionImages:           true,
		StagedImages:            true,
		SessionWorktreeRemove:   true,
		SessionWorktreeLeave:    true,
		ArchiveAfterTurn:        true,
		ForkMidTurn:             true,
		BranchMessages:          true,
		SendIds:                 true,
		HoldStartHooks:          true,
		SessionGroups:           true,
		Directories:             true,
		SubagentDismiss:         true,
		Home:                    home,
		Update:                  s.updates.current(),
		Upgrade:                 true,
		HandoffTaskWaits:        true,
		HandoffCommands:         true,
	}
	for _, b := range registeredBackends[statusBackend]() {
		b.reportStatus(&status)
	}
	return status
}

func (s *appServer) registerRoutes(api huma.API) {
	// A window runs /upgrade here, so one with no session yet can; a remote origin runs it on a session it drives.
	huma.Post(api, "/v1/upgrade", func(ctx context.Context, input *struct {
		RemoteUser string `header:"X-PW-User"`
	}) (*struct{ Body serverapi.UpgradeResponse }, error) {
		if input.RemoteUser != "" {
			return nil, problems.HostOnly.New("/upgrade from the web runs in a session on this computer")
		}
		out, err := s.updates.upgradeNow(ctx, nil)
		if err != nil {
			return nil, err
		}
		return &struct{ Body serverapi.UpgradeResponse }{out}, nil
	})

	huma.Get(api, "/v1/status", func(ctx context.Context, _ *struct{}) (*statusOutput, error) {
		return &statusOutput{Body: s.daemonStatus()}, nil
	})

	huma.Get(api, "/v1/sessions", func(ctx context.Context, input *listSessionsInput) (*sessionsOutput, error) {
		summaries, leases, err := ListSessionsAndLeases()
		if err != nil {
			return nil, mapSessionErr(err)
		}
		remote := input.RemoteUser != ""
		// One snapshot of the registry serves every row; looking each id up again
		// would relock the server for each session in the store.
		s.mu.Lock()
		live := maps.Clone(s.sessions)
		s.mu.Unlock()

		var held map[string]serverapi.Session
		if !input.Own {
			held = s.handedOverRows(ctx, leases)
		}
		out := make([]serverapi.Session, 0, len(summaries))
		seen := make(map[string]bool, len(summaries))
		for _, sum := range summaries {
			seen[sum.Id] = true
			row, ok := held[sum.Id]
			if !ok {
				row = s.wireSession(sum, live[sum.Id], leases[sum.Id])
			}
			if remote && !row.RemoteControl {
				continue
			}
			out = append(out, row)
		}
		// summaries leaves out sessions nothing was said in. Locally an idle one
		// stays hidden, or launches walked away from would top the list. A remote
		// origin also sees one a window still has open, since the /rc link
		// resolves here; one nobody has open would read as "Untitled" until the
		// idle sweep deletes it.
		appended := false
		for id, ls := range live {
			if seen[id] || (remote && !ls.agent.RemoteControl()) {
				continue
			}
			if ls.status() == serverapi.SessionStatusIdle && (!remote || !ls.watched()) {
				continue
			}
			sum := ls.summary()
			sum.View = readSessionView(id)
			out = append(out, s.wireSession(sum, ls, leases[id]))
			appended = true
		}
		// ListSessionsAndLeases already sorted; re-sort only when a row landed outside it,
		// or the newest sessions would trail the list in map order.
		if appended {
			slices.SortFunc(out, func(a, b serverapi.Session) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
		}
		fillBranches(out)
		s.pullRequests.Watch(out)
		listed := &sessionsOutput{Status: http.StatusOK, Body: out}
		if remote {
			listed.DaemonStatus = new(serverapi.EncodeStatusHeader(s.daemonStatus()))
			tag := serverapi.ListTag(out)
			listed.ETag = serverapi.QuoteTag(tag)
			// The status still goes with it: it is not part of what the tag names.
			if serverapi.TagHeld(input.IfNoneMatch, tag) {
				listed.Status = http.StatusNotModified
			}
		}
		return listed, nil
	})

	huma.Post(api, "/v1/sessions", func(ctx context.Context, input *createSessionInput) (*createSessionOutput, error) {
		id := NewSessionId()
		ls, err := s.createSession(id, input.Body, false, input.RemoteUser != "")
		if err != nil {
			return nil, mapSessionErr(err)
		}
		// A refusal leaves the caller without this id, so nothing would ever
		// release the agent, its MCP subprocesses, a worktree it made and the
		// lease it just took — nor delete the header createSession already
		// wrote, which retention off (the default) would otherwise keep forever.
		// A worktree it reopened may hold another session's work, so it stays.
		madeWorktree := false
		discard := func() {
			if wt := ls.agent.worktreeRecord(); madeWorktree && wt != nil {
				_ = ls.agent.removeWorktree(ctx, *wt)
			}
			s.drop(id, reasonOther)
			_ = deleteSession(id)
		}
		if input.Body.Worktree {
			if madeWorktree, err = ls.agent.enterNewWorktree(ctx, input.Body.WorktreeName); err != nil {
				discard()
				return nil, invalid(problems.WorkspaceInvalid, "%s", err.Error())
			}
		}
		if input.Body.Prompt != "" {
			prompt, err := ls.resolveUserPrompt(ctx, input.Body.Prompt, input.RemoteUser != "")
			if err != nil {
				discard()
				return nil, mapSessionErr(err)
			}
			prompt.turnId = newTurnId()
			if _, err := ls.submit(prompt); err != nil {
				discard()
				return nil, mapSessionErr(err)
			}
		}
		detail, err := s.sessionDetail(id)
		if err != nil {
			// The session itself is healthy — only the metadata read failed, and
			// the first turn may already be running. Destroying in-flight work
			// over a read blip would be worse than answering from the hosted
			// agent's own state. History stays non-nil: every other path
			// serializes an array, and a client indexes into it.
			detail = &serverapi.SessionDetail{
				Session: s.wireSession(ls.summary(), ls, nil),
				History: []serverapi.HistoryItem{},
			}
		}
		// The turn goroutine stages the user message after hook dispatch, so a
		// detail read this early almost never carries the prompt just submitted;
		// a client rendering the response would show an empty conversation.
		if input.Body.Prompt != "" && len(detail.History) == 0 {
			detail.History = append(detail.History, serverapi.HistoryItem{Kind: "user", Text: input.Body.Prompt})
		}
		return &createSessionOutput{Body: *detail}, nil
	})

	huma.Get(api, "/v1/sessions/{id}", func(ctx context.Context, input *sessionDetailInput) (*sessionReadOutput, error) {
		detail, tag, err := s.readTranscript(input.Id, input.Previews, input.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		read := &sessionReadOutput{Status: http.StatusOK, ETag: serverapi.QuoteTag(tag), Body: *detail}
		if serverapi.TagHeld(input.IfNoneMatch, tag) {
			read.Status = http.StatusNotModified
		}
		return read, nil
	})

	// The platform reads a transcript across the machine's tunnel, where the end of a long one can
	// be shown well before the rest has crossed.
	huma.Get(api, "/v1/sessions/{id}/transcript", func(ctx context.Context, input *transcriptInput) (*transcriptOutput, error) {
		endOnly := input.Older == serverapi.OlderOmit
		var detail *serverapi.SessionDetail
		var tag string
		var err error
		if endOnly {
			detail, tag, err = s.readTranscriptEnd(input)
		} else {
			detail, tag, err = s.readTranscript(input.Id, input.Previews, input.RemoteUser != "")
		}
		if err != nil {
			return nil, err
		}
		out := &transcriptOutput{ETag: serverapi.QuoteTag(tag)}
		if serverapi.TagHeld(input.IfNoneMatch, tag) {
			out.Body = func(hctx huma.Context) { hctx.SetStatus(http.StatusNotModified) }
			return out, nil
		}
		out.Body = func(hctx huma.Context) {
			hctx.SetHeader("Content-Type", "application/json")
			hctx.SetStatus(http.StatusOK)
			if endOnly {
				writeEnd(hctx.BodyWriter(), detail)
				return
			}
			writeTailFirst(hctx.BodyWriter(), detail, serverapi.TailStart(detail.History, input.Tail))
		}
		return out, nil
	})

	// A reader of the end of a transcript reads what came before it a page at a time.
	huma.Get(api, "/v1/sessions/{id}/history", func(ctx context.Context, input *historyPageInput) (*historyPageOutput, error) {
		detail, unread, err := s.pagedRead(input.Id)
		if err != nil {
			return nil, err
		}
		byRef := input.Previews == serverapi.PreviewsByRef
		page, err := historyPage(detail.History, unread, detail.Workspace, input.HistoryPageQuery, byRef)
		if err != nil {
			return nil, err
		}
		if byRef {
			s.addPreviewsToRefs(input.Id, page.Items)
		}
		return &historyPageOutput{Body: page}, nil
	})

	// A search tells a reader of part of a transcript where in the rest it matched.
	huma.Get(api, "/v1/sessions/{id}/search", func(ctx context.Context, input *historySearchInput) (*historySearchOutput, error) {
		detail, unread, err := s.pagedRead(input.Id)
		if err != nil {
			return nil, err
		}
		found, err := searchHistory(detail.History, unread, input.HistorySearchQuery)
		if err != nil {
			return nil, err
		}
		return &historySearchOutput{Body: found}, nil
	})

	// The remote gate covers this as it covers the transcript it is part of.
	huma.Get(api, "/v1/sessions/{id}/images/{ref}", func(ctx context.Context, input *sessionImageInput) (*sessionImageOutput, error) {
		read := s.sessionImage
		if input.Preview {
			read = s.sessionImagePreview
		}
		data, mime, err := read(input.Id, input.Ref)
		if err != nil {
			return nil, err
		}
		return &sessionImageOutput{ContentType: mime, CacheControl: serverapi.OriginalImageCacheControl, ContentTypeOptions: "nosniff", Body: data}, nil
	})

	// An asset id names one upload, so its bytes never change.
	huma.Get(api, "/v1/sessions/{id}/github-images/{asset}", func(ctx context.Context, input *githubImageInput) (*sessionImageOutput, error) {
		data, mime, err := s.githubImage(ctx, input.Id, input.Asset)
		if err != nil {
			return nil, err
		}
		return &sessionImageOutput{ContentType: mime, CacheControl: serverapi.OriginalImageCacheControl, ContentTypeOptions: "nosniff", Body: data}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/messages", func(ctx context.Context, input *messageInput) (*messageOutput, error) {
		input.Body.Unattended = input.Unattended && input.RemoteUser == ""
		out, err := answerOnce(ctx, &s.sends, sendKey{input.Id, "messages", input.Body.SendId}, func() (serverapi.MessageResponse, error) {
			return s.sendMessage(ctx, input.Id, input.Body, input.RemoteUser != "")
		})
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &messageOutput{Body: out}, nil
	}, func(op *huma.Operation) { op.MaxBodyBytes = serverapi.MaxMessageBodyBytes })

	huma.Post(api, "/v1/sessions/{id}/interrupt", func(ctx context.Context, input *interruptInput) (*struct{}, error) {
		ls := s.get(input.Id)
		if ls == nil {
			return nil, problem.Status(http.StatusNotFound, "session is not live")
		}
		// Deliberately not subject to the remote ceiling: interrupting only ever
		// stops work, and the worst session to be unable to stop from the web is
		// exactly the one running above the ceiling.
		//
		// It stops work and nothing else. A client cancels the turn context when a
		// turn ends normally and relays that here, so reading an interrupt as
		// "the user wants the goal stopped" paused every goal after its first turn.
		// Pausing is asked for through /goal.
		var turnId string
		var retract bool
		if input.Body != nil {
			turnId, retract = input.Body.TurnId, input.Body.Retract
		}
		ls.interruptTurn(turnId, retract)
		return &struct{}{}, nil
	})

	// Outside the remote ceiling like interrupt. Unlike interrupt, nothing relays
	// it for a turn that ended normally, so it can pause the goal too.
	huma.Post(api, "/v1/sessions/{id}/stop", func(ctx context.Context, input *clearInput) (*struct{}, error) {
		ls := s.get(input.Id)
		if ls == nil {
			return nil, problem.Status(http.StatusNotFound, "session is not live")
		}
		if err := ls.stop(input.RemoteUser != ""); err != nil {
			return nil, mapSessionErr(err)
		}
		return &struct{}{}, nil
	})

	// Outside the remote ceiling like interrupt: withdrawing a message only ever
	// keeps work from starting.
	huma.Delete(api, "/v1/sessions/{id}/queued/{turnId}", func(ctx context.Context, input *queuedTurnPath) (*struct{}, error) {
		ls := s.get(input.Id)
		if ls == nil {
			return nil, problem.Status(http.StatusNotFound, "session is not live")
		}
		if !ls.withdrawQueued(input.TurnId) {
			return nil, problem.Status(http.StatusConflict, "the message is no longer queued: its turn has started")
		}
		return &struct{}{}, nil
	})

	// Rename and a bare fork stay outside the remote ceiling on purpose: neither
	// runs the agent nor destroys anything, so they are the verified owner
	// labelling and copying their own store, which the web UI has to be able to
	// do. A fork's prompt drives the copy, so it goes through sendMessage.
	huma.Post(api, "/v1/sessions/{id}/rename", func(ctx context.Context, input *renameInput) (*struct{}, error) {
		if err := checkSessionId(input.Id); err != nil {
			return nil, mapSessionErr(err)
		}
		// A blank name marks a header-only session hidden, vanishing it from the
		// listing while its id stays live; the TUI's own rename refuses the same.
		name := strings.TrimSpace(input.Body.Name)
		if name == "" {
			return nil, invalid(problems.SessionNameBlank, "name must not be empty")
		}
		// Held for the whole rename, as in delete: an adoption already in flight
		// has loaded the header but not registered its session, so without this the
		// on-disk path below would look like the right one and the adopted agent
		// would then clobber the new name with its cached header on the next turn.
		release := s.beginCreate(input.Id)
		defer release()
		if err := requireNotLiveElsewhere(input.Id); err != nil {
			return nil, mapSessionErr(err)
		}
		// A session hosted here caches its header in memory and rewrites it at the
		// end of every turn, so a direct on-disk rename is clobbered by the next
		// one; the agent's own path renames in memory too.
		if ls := s.get(input.Id); ls != nil {
			if err := ls.rename(name); err != nil {
				if errors.Is(err, ErrTurnBusy) {
					return nil, problems.SessionBusy.New("session is being compacted, cleared or forked; retry once it settles")
				}
				return nil, mapSessionErr(err)
			}
			return &struct{}{}, nil
		}
		if exists, err := sessionFileExists(input.Id); err != nil {
			return nil, mapSessionErr(err)
		} else if !exists {
			return nil, problem.Status(http.StatusNotFound, "session not found")
		}
		if err := RenameSession(input.Id, name); err != nil {
			return nil, mapSessionErr(err)
		}
		s.lists.notify(input.Id)
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/fork", func(ctx context.Context, input *forkInput) (*forkOutput, error) {
		var req serverapi.ForkRequest
		if input.Body != nil {
			req = *input.Body
		}
		out, err := s.fork(ctx, input.Id, req, input.RemoteUser != "")
		if err != nil {
			return nil, mapSessionErr(err)
		}
		return &forkOutput{Body: out}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/branch", func(ctx context.Context, input *branchInput) (*forkOutput, error) {
		out, err := s.branchSession(input.Id, input.Body, input.RemoteUser != "")
		if err != nil {
			return nil, mapSessionErr(err)
		}
		s.lists.notify(out.Id)
		return &forkOutput{Body: *out}, nil
	})

	huma.Delete(api, "/v1/sessions/{id}", func(ctx context.Context, input *deleteInput) (*struct{}, error) {
		if err := checkSessionId(input.Id); err != nil {
			return nil, mapSessionErr(err)
		}
		// Held for the whole delete: an adoption already in flight has not
		// registered its session yet, so without this it would finish against the
		// transcript this deletes and resurrect the session as a live agent
		// writing a fresh one.
		release := s.beginCreate(input.Id)
		defer release()
		// Destroying a session is strictly wider than sending it a turn, so it is
		// subject to the same ceiling.
		remote := input.RemoteUser != ""
		ls := s.get(input.Id)
		var mode permissions.Mode
		modeKnown := false
		if ls != nil {
			if err := ls.refuseRemoteDrive(remote); err != nil {
				return nil, mapSessionErr(err)
			}
			mode, modeKnown = ls.agent.engine.Mode(), true
		} else if remote {
			// An evicted session keeps its owner's mode in the unload record, and
			// across a daemon restart only in the header; without both checks a
			// session that refuses remote drive while live becomes remotely
			// deletable the moment the idle sweep unloads it or the daemon restarts.
			// A header written after the unload outranks the record, exactly as in
			// createSession: it is another process's fresher word on the mode.
			var updatedAt time.Time
			mode, updatedAt, modeKnown = recordedSessionMode(input.Id)
			if prev, ok := s.peekUnload(input.Id); ok && (!modeKnown || !updatedAt.After(prev.at)) {
				mode, modeKnown = prev.mode, true
			}
			if modeKnown && aboveRemoteCeiling(mode) {
				return nil, aboveCeiling(mode)
			}
		}
		// Refuse before tearing anything down: a lease this daemon holds reads as
		// its own, so this rejects only foreign holders, and a delete that is
		// going to be refused must not first destroy the session running here.
		if err := requireNotLiveElsewhere(input.Id); err != nil {
			return nil, mapSessionErr(err)
		}
		// Resolved before the teardown so an unknown id still 404s without one:
		// a hosted session writes its transcript lazily, so a just-created one is
		// real with no file yet, and reporting "not found" after destroying it
		// would be both wrong and untrue.
		exists, err := sessionFileExists(input.Id)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		if !exists && ls == nil {
			return nil, problem.Status(http.StatusNotFound, "session not found")
		}
		var worktree sessionWorktree
		if input.Worktree == "remove" {
			if remote {
				// A mode nothing recorded can't show the session may change files.
				if !modeKnown {
					mode = permissions.ModeReadOnly
				}
				if err := errWorktreeReadOnly(mode); err != nil {
					return nil, err
				}
			}
			if worktree, err = s.worktreeToRemove(ctx, input.Id, ls, input.WorktreeRoot); err != nil {
				return nil, err
			}
			// Should removing the worktree fail, the kept session comes back from its header, which must not lag a
			// /permissions or /rc since the last turn.
			if ls != nil {
				if err := ls.agent.syncHeader(); err != nil {
					return nil, mapSessionErr(err)
				}
			}
		}
		// The drop waits out the cancelled writers before returning; without that
		// their trailing appends (an interruption marker, a child's last tool
		// result) would recreate (O_CREATE + MkdirAll) the very files this
		// handler is about to remove, leaving a headerless ghost no route can adopt.
		s.dropHoldingClaim(input.Id, reasonDelete)
		// After the drop, so nothing of the session still works in it. Only a worktree still on disk keeps the session:
		// a branch git kept is not worth losing the delete over.
		if err := worktree.removeChecked(ctx); err != nil && isDirectory(worktree.dir) {
			s.lists.notify(input.Id)
			return nil, problems.WorktreeRemoveFailed.New("the worktree could not be removed, so the session was kept").WithCause(err)
		}
		// Nothing re-adopts a deleted session, so the state its eviction parked
		// for the next adoption would otherwise sit there for the daemon's life,
		// and a viewer parked on the id would hold its feed open just as long.
		s.forgetUnload(input.Id)
		delErr := deleteSession(input.Id)
		// After the files are gone, so a watcher registering between the delete
		// and this close fails its own existence re-check instead of parking on
		// an id nothing will ever adopt.
		s.closePending(input.Id)
		if delErr != nil && !errors.Is(delErr, errSessionNotFound) {
			return nil, mapSessionErr(delErr)
		}
		s.lists.notify(input.Id)
		return &struct{}{}, nil
	})

	// Archive and pin stay outside the remote ceiling like interrupt: archiving
	// only stops work, and both only relabel the owner's own store.
	huma.Post(api, "/v1/sessions/{id}/archive", func(ctx context.Context, input *archiveInput) (*archiveOutput, error) {
		if err := s.requireListedSession(input.Id); err != nil {
			return nil, err
		}
		origin := archiveOriginOf(input.RemoteUser != "")
		if input.Body != nil && input.Body.AfterTurn {
			if ls := s.get(input.Id); ls != nil && ls.deferArchive(origin) {
				return &archiveOutput{Body: serverapi.ArchiveResponse{Deferred: true}}, nil
			}
		}
		if err := s.archive(input.Id, origin); err != nil {
			return nil, mapSessionErr(err)
		}
		return &archiveOutput{}, nil
	})

	huma.Delete(api, "/v1/sessions/{id}/archive", func(ctx context.Context, input *archiveInput) (*struct{}, error) {
		if err := s.requireListedSession(input.Id); err != nil {
			return nil, err
		}
		restored, err := unarchiveSessionView(input.Id)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		if restored {
			s.announceRestored(input.Id, input.RemoteUser != "")
			s.awaitCommands(input.Id)
		}
		s.lists.notify(input.Id)
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/pin", func(ctx context.Context, input *sessionIdPath) (*struct{}, error) {
		if err := s.requireListedSession(input.Id); err != nil {
			return nil, err
		}
		if err := pinSessionView(input.Id, true); err != nil {
			return nil, mapSessionErr(err)
		}
		s.lists.notify(input.Id)
		return &struct{}{}, nil
	})

	huma.Delete(api, "/v1/sessions/{id}/pin", func(ctx context.Context, input *sessionIdPath) (*struct{}, error) {
		if err := s.requireListedSession(input.Id); err != nil {
			return nil, err
		}
		if err := pinSessionView(input.Id, false); err != nil {
			return nil, mapSessionErr(err)
		}
		s.lists.notify(input.Id)
		return &struct{}{}, nil
	})

	huma.Put(api, "/v1/sessions/{id}/group", func(ctx context.Context, input *groupInput) (*struct{}, error) {
		if err := s.requireListedSession(input.Id); err != nil {
			return nil, err
		}
		if err := groupSessionView(input.Id, input.Body.Group); err != nil {
			return nil, mapSessionErr(err)
		}
		s.lists.notify(input.Id)
		return &struct{}{}, nil
	})

	huma.Delete(api, "/v1/sessions/{id}/group", func(ctx context.Context, input *sessionIdPath) (*struct{}, error) {
		if err := s.requireListedSession(input.Id); err != nil {
			return nil, err
		}
		if err := groupSessionView(input.Id, ""); err != nil {
			return nil, mapSessionErr(err)
		}
		s.lists.notify(input.Id)
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/sessions/{id}/approvals/{approvalId}", func(ctx context.Context, input *approvalInput) (*struct{}, error) {
		ls := s.get(input.Id)
		if ls == nil {
			return nil, problem.Status(http.StatusNotFound, "session is not live")
		}
		// Answering an approval authorizes the action it guards, so it is subject
		// to the same ceiling as sending a turn.
		if err := ls.refuseRemoteDrive(input.RemoteUser != ""); err != nil {
			return nil, mapSessionErr(err)
		}
		// AllowRules outlive the session; a remote answer keeps the allow and a
		// directory grant for the session, as the engine withholds the saved
		// allowlist from remote turns.
		input.Body.AnsweredBy = input.RemoteUser
		// An unattended answer records no decision, so only a local client may give one.
		input.Body.Unattended = input.Unattended && input.RemoteUser == ""
		if input.RemoteUser != "" {
			input.Body.AllowRules = nil
			// A plan approval names the mode the session leaves plan mode into;
			// a remote answer cannot pick one past the ceiling.
			if input.Body.Mode != "" {
				mode, ok := permissions.ParseMode(input.Body.Mode)
				if !ok {
					return nil, invalid(problems.PermissionModeInvalid, "invalid permission mode %q", input.Body.Mode)
				}
				if aboveRemoteCeiling(mode) {
					return nil, aboveCeiling(mode)
				}
			}
		}
		// The fresh conversation is built in this mode, and without one it would stay in plan mode.
		if input.Body.Allowed && input.Body.Clear {
			if mode, ok := permissions.ParseMode(input.Body.Mode); !ok || mode == permissions.ModePlan {
				return nil, invalid(problems.PermissionModeInvalid, "a plan restart needs a permission mode other than plan, got %q", input.Body.Mode)
			}
		}
		restart, err := ls.answerApproval(input.ApprovalId, input.Body)
		if err != nil {
			return nil, mapSessionErr(err)
		}
		// The session carries the restart out itself, so no client has to live
		// through it or know to ask for it.
		if restart != nil {
			ls.goRestartFromPlan(*restart, input.RemoteUser != "")
		}
		return &struct{}{}, nil
	})

	huma.Post(api, "/v1/shutdown", func(ctx context.Context, input *shutdownInput) (*struct{}, error) {
		// Stopping the daemon takes every session on this machine down with it,
		// which is strictly more than the widest thing a remote origin may drive.
		if input.RemoteUser != "" {
			return nil, problems.HostOnly.New("the daemon can only be stopped from the machine hosting it")
		}
		// A nil cancel means this handler was mounted without serve owning the
		// lifecycle; `go nil()` panics on its own goroutine and takes the daemon down.
		cancel := s.requestShutdown
		if cancel == nil {
			return nil, errors.New("this server does not own its lifecycle")
		}
		go cancel()
		return &struct{}{}, nil
	})
}

type statusOutput struct {
	Body serverapi.Status
}
type listSessionsInput struct {
	RemoteUser string `header:"X-PW-User"`
	// IfNoneMatch is the ETag of the listing a remote lister holds, which is answered 304 while it is the listing still.
	IfNoneMatch string `header:"If-None-Match"`
	// Own is set by another daemon reading this one's rows, which must not
	// send this one back to that daemon for its rows.
	Own bool `query:"own"`
}
type sessionsOutput struct {
	Status int
	// DaemonStatus is serverapi.StatusHeader's value, sent to a remote lister.
	DaemonStatus *string `header:"X-PW-Daemon-Status"`
	// ETag is the listing's serverapi.ListTag, sent to a remote lister.
	ETag string `header:"ETag"`
	Body []serverapi.Session
}
type createSessionInput struct {
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.CreateSessionRequest
}
type createSessionOutput struct {
	Body serverapi.SessionDetail
}
type sessionDetailOutput struct {
	Body serverapi.SessionDetail
}

type sessionImageInput struct {
	Id  string `path:"id"`
	Ref string `path:"ref"`
	// Preview asks for the image's preview, as a transcript carries it, in place of the image.
	Preview bool `query:"preview"`
}

type sessionDetailInput struct {
	Id string `path:"id"`
	// Previews set to serverapi.PreviewsByRef leaves each image that has a ref without its preview.
	Previews   string `query:"previews"`
	RemoteUser string `header:"X-PW-User"`
	// IfNoneMatch is the ETag of the transcript a remote reader holds, which is answered 304 while it is the transcript still.
	IfNoneMatch string `header:"If-None-Match"`
}

type sessionReadOutput struct {
	Status int
	// ETag is the transcript's serverapi.ListTag, sent to a remote reader.
	ETag string `header:"ETag"`
	Body serverapi.SessionDetail
}

type transcriptInput struct {
	Id       string `path:"id"`
	Previews string `query:"previews"`
	// Tail is about how many history items the tail holds; serverapi.TailStart says where it starts.
	Tail int `query:"tail" minimum:"1" default:"200"`
	// Older set to serverapi.OlderOmit sends the tail alone, which serverapi.TailFrom says where
	// starts for a reader that holds the history from Since.
	Older       string `query:"older"`
	Since       int    `query:"since" default:"-1"`
	RemoteUser  string `header:"X-PW-User"`
	IfNoneMatch string `header:"If-None-Match"`
}

// HistoryPageQuery is exported for the inputs that embed it: huma passes over the fields of an unexported struct.
type HistoryPageQuery struct {
	// Before is where the reader holds the history from, and Prefix the serverapi.HistoryPrefix of what came before it.
	Before int    `query:"before" minimum:"1" required:"true"`
	Prefix string `query:"prefix" required:"true"`
	Limit  int    `query:"limit" minimum:"1" maximum:"400" default:"400"`
}

type historyPageInput struct {
	Id string `path:"id"`
	HistoryPageQuery
	Previews string `query:"previews"`
}

type historyPageOutput struct {
	Body serverapi.HistoryPage
}

type HistorySearchQuery struct {
	Q      string `query:"q" minLength:"1" maxLength:"1000" required:"true"`
	Before int    `query:"before" minimum:"0" required:"true"`
	Prefix string `query:"prefix" required:"true"`
}

type historySearchInput struct {
	Id string `path:"id"`
	HistorySearchQuery
}

type historySearchOutput struct {
	Body serverapi.HistorySearch
}

func historyChanged() error {
	return problems.HistoryChanged.New("the session's history before what its reader holds has changed")
}

type transcriptOutput struct {
	ETag string `header:"ETag"`
	Body func(huma.Context)
}

// readTranscript is a session's transcript as a reader reads it, and for a remote reader the tag
// that names it: a page reads a session's transcript again each time the session is opened, and a
// session nobody is driving has not changed since.
func (s *appServer) readTranscript(id, previews string, remote bool) (*serverapi.SessionDetail, string, error) {
	detail, err := s.sessionDetail(id)
	if err != nil {
		return nil, "", err
	}
	if previews == serverapi.PreviewsByRef {
		s.leavePreviewsToRefs(id, detail.History)
	}
	if !remote {
		return detail, "", nil
	}
	return detail, serverapi.TranscriptTag(detail), nil
}

// readTranscriptEnd is readTranscript with the end of the history alone, the prefix of what came
// before it and what its reader needs of that, and the tag of what is sent.
func (s *appServer) readTranscriptEnd(input *transcriptInput) (*serverapi.SessionDetail, string, error) {
	detail, unread, err := s.pagedRead(input.Id)
	if err != nil {
		return nil, "", err
	}
	history := detail.History
	at := serverapi.TailFrom(history, input.Tail, input.Since)
	if unread != nil {
		// The line standing in for what can't be read is left before the end, so its reader still
		// knows history comes before it.
		at = max(at, 1)
	}
	detail.History = withStartLines(history[at:], detail.Workspace)
	detail.HistoryStart = at
	prefixes := serverapi.HistoryPrefixes(history, at, len(history))
	detail.HistoryPrefix, detail.HistoryRevision = prefixes[0], prefixes[1]
	detail.Earlier = serverapi.Earlier(history, at)
	if input.Previews == serverapi.PreviewsByRef {
		s.leavePreviewsToRefs(input.Id, detail.History)
	}
	if input.RemoteUser == "" {
		return detail, "", nil
	}
	return detail, serverapi.TranscriptTag(detail), nil
}

// writeEnd writes a transcript whose history before the tail was left out.
func writeEnd(w io.Writer, end *serverapi.SessionDetail) {
	transcript := serverapi.NewTranscriptWriter(w, false)
	if transcript.Tail(end) != nil {
		return
	}
	_ = transcript.End()
}

// historyPage is the page of history its reader asked for. unread is why what compaction took out of it, which the line
// it begins with stands in for, can't be read.
func historyPage(history []serverapi.HistoryItem, unread error, workspace string, query HistoryPageQuery, previewsByRef bool) (serverapi.HistoryPage, error) {
	if query.Before > len(history) {
		return serverapi.HistoryPage{}, historyChanged()
	}
	at := serverapi.PageStart(history, query.Before, query.Limit, serverapi.MaxHistoryPageBytes, func(item *serverapi.HistoryItem) int {
		return sentSize(item, previewsByRef)
	})
	// What can be read after the line standing in for what can't is sent first; the page of
	// the line alone answers why it can't be read.
	if unread != nil && at == 0 && query.Before > 1 {
		at = 1
	}
	prefixes := serverapi.HistoryPrefixes(history, at, query.Before)
	if prefixes[1] != query.Prefix {
		return serverapi.HistoryPage{}, historyChanged()
	}
	if unread != nil && at == 0 {
		return serverapi.HistoryPage{}, compactedUnread(unread)
	}
	page := withStartLines(history[at:query.Before], workspace)
	return serverapi.HistoryPage{Items: page, Start: at, Prefix: prefixes[0], Prompt: serverapi.PromptBefore(history, at)}, nil
}

// searchHistory is where in history its reader's text is. unread is as historyPage's.
func searchHistory(history []serverapi.HistoryItem, unread error, query HistorySearchQuery) (serverapi.HistorySearch, error) {
	if query.Before > len(history) || serverapi.HistoryPrefix(history[:query.Before]) != query.Prefix {
		return serverapi.HistorySearch{}, historyChanged()
	}
	matches, truncated := serverapi.SearchHistory(history, query.Q, serverapi.MaxSearchMatches)
	if matches == nil {
		matches = []int{}
	}
	// What can't be read is older than every match, and may hold more.
	return serverapi.HistorySearch{Matches: matches, Truncated: truncated || unread != nil}, nil
}

// sentSize is about how many bytes an item takes in an answer.
func sentSize(item *serverapi.HistoryItem, previewsByRef bool) int {
	data, _ := json.Marshal(item)
	size := len(data)
	if previewsByRef {
		for _, image := range item.Images {
			if image.Ref != "" {
				size -= base64.StdEncoding.EncodedLen(len(image.Data))
			}
		}
	}
	return size
}

// writeTailFirst writes detail with its history from at, flushed so compression does not hold it
// back with the rest, then the history before at.
func writeTailFirst(w io.Writer, detail *serverapi.SessionDetail, at int) {
	tail := *detail
	tail.History = detail.History[at:]
	tail.HistoryStart = at
	transcript := serverapi.NewTranscriptWriter(w, false)
	if transcript.Tail(&tail) != nil {
		return
	}
	if rw, ok := w.(http.ResponseWriter); ok {
		_ = http.NewResponseController(rw).Flush()
	}
	for i := range detail.History[:at] {
		if transcript.Older(&detail.History[i]) != nil {
			return
		}
	}
	_ = transcript.End()
}

type githubImageInput struct {
	Id    string `path:"id"`
	Asset string `path:"asset"`
}

type sessionImageOutput struct {
	ContentType        string `header:"Content-Type"`
	CacheControl       string `header:"Cache-Control"`
	ContentTypeOptions string `header:"X-Content-Type-Options"`
	Body               []byte
}

type messageInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Unattended bool   `header:"X-PW-Unattended"`
	Body       serverapi.MessageRequest
}
type messageOutput struct {
	Body serverapi.MessageResponse
}
type groupInput struct {
	Id   string `path:"id"`
	Body serverapi.GroupRequest
}
type renameInput struct {
	Id   string `path:"id"`
	Body serverapi.RenameRequest
}
type deleteInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	// Worktree remove also removes the worktree EnterWorktree made for the session, which WorktreeRoot names as the
	// caller last saw it; the worktree stays otherwise.
	Worktree     string `query:"worktree" enum:"keep,remove"`
	WorktreeRoot string `query:"worktreeRoot"`
}
type shutdownInput struct {
	RemoteUser string `header:"X-PW-User"`
}
type forkInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	// A pointer: huma requires a value-typed body whatever its required tag says.
	Body *serverapi.ForkRequest
}
type branchInput struct {
	Id         string `path:"id"`
	RemoteUser string `header:"X-PW-User"`
	Body       serverapi.BranchRequest
}
type forkOutput struct {
	Body serverapi.ForkResponse
}
type approvalInput struct {
	Id         string `path:"id"`
	ApprovalId string `path:"approvalId"`
	RemoteUser string `header:"X-PW-User"`
	Unattended bool   `header:"X-PW-Unattended"`
	Body       serverapi.ApprovalAnswer
}

func (s *appServer) sendMessage(ctx context.Context, id string, msg serverapi.MessageRequest, remote bool) (serverapi.MessageResponse, error) {
	// A message can land on a session the idle sweep is unloading in the same
	// instant. That session is re-adoptable immediately, so one retry turns a
	// conflict the caller can do nothing about into the adoption it asked for.
	for attempt := range 2 {
		ls, err := s.adopt(id, serverapi.CreateSessionRequest{Workspace: msg.Workspace, TerminalEnv: msg.TerminalEnv}, remote)
		if err != nil {
			return serverapi.MessageResponse{}, err
		}
		if err := ls.refuseRemoteDrive(remote); err != nil {
			return serverapi.MessageResponse{}, err
		}
		if err := ls.refuseForeignOwner(); err != nil {
			return serverapi.MessageResponse{}, err
		}
		prompt, err := ls.resolveUserPrompt(ctx, msg.Text, remote)
		if err != nil {
			return serverapi.MessageResponse{}, err
		}
		prompt.images, err = ls.imageAttachments(msg.Images)
		if err != nil {
			return serverapi.MessageResponse{}, err
		}
		prompt.pastes, err = ls.agent.sessionPastes(msg.Pastes, msg.Text, remote)
		if err != nil {
			return serverapi.MessageResponse{}, err
		}
		if err := ls.agent.checkPasteSizes(prompt.pastes); err != nil {
			return serverapi.MessageResponse{}, err
		}
		prompt.turnId = newTurnId()
		prompt.unattended = msg.Unattended
		queued, err := ls.submit(prompt)
		if errors.Is(err, errSessionClosed) && attempt == 0 {
			continue
		}
		if err != nil {
			return serverapi.MessageResponse{}, err
		}
		return serverapi.MessageResponse{Queued: queued, TurnId: prompt.turnId}, nil
	}
	return serverapi.MessageResponse{}, errSessionClosed
}

func mapSessionErr(err error) error {
	if p, ok := errors.AsType[*problem.Problem](err); ok {
		return p
	}
	switch {
	case errors.Is(err, errSessionNotFound):
		return problem.Status(http.StatusNotFound, msgSessionNotFound).WithCause(err)
	case errors.Is(err, errRemoteControlOff):
		return problems.RemoteControlOff.New(msgRemoteControlOff).WithCause(err)
	case errors.Is(err, errRemoteStartOff):
		return problems.RemoteStartOff.New(msgRemoteStartOff).WithCause(err)
	case errors.Is(err, errRemoteShellOff):
		return problems.RemoteShellOff.New(msgRemoteShellOff).WithCause(err)
	case errors.Is(err, errRemoteControlLocal):
		return problems.HostOnly.New(msgRemoteControlLocal).WithCause(err)
	case errors.Is(err, errInvalidSessionId):
		return problem.Status(http.StatusUnprocessableEntity, msgInvalidSessionId).WithCause(err)
	case errors.Is(err, ErrSessionLeaseHeld):
		return problems.LiveElsewhere.New(msgLeaseHeld).WithCause(err)
	case errors.Is(err, errSessionClosed):
		return problem.Status(http.StatusConflict, msgSessionClosed).WithCause(err)
	case errors.Is(err, antigravity.ErrNotInstalled):
		return errAntigravityNotInstalled(err)
	case errors.Is(err, antigravity.ErrSignInRequired):
		return antigravitySignInErr(err)
	case backend.IsSignInRequired(err):
		return claudeSignInErr(err)
	case errors.Is(err, errSessionArchived):
		return problems.SessionArchived.New(msgSessionArchived).WithCause(err)
	// A torn first write leaves a transcript with no header: a caller problem
	// with one remedy, not a store failure to answer 500 with forever.
	case errors.Is(err, errNoSessionHeader):
		return problems.TranscriptCorrupt.New("session transcript is corrupt (no header); delete the session to recover").WithCause(err)
	}
	// A filesystem error from the store carries its absolute path, which reaches
	// the caller verbatim as the 500 body — including a remote one once the
	// tunnel lands.
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		return problem.Status(http.StatusInternalServerError, "cannot read the session store").WithCause(err)
	}
	return err
}

func claudeSignInErr(err error) error {
	if backend.IsSignInRequired(err) {
		return problems.ClaudeSignInRequired.New(msgClaudeSignInRequired).WithCause(err)
	}
	return err
}

// requireListedSession 404s an id that is neither saved nor hosted here, so a
// view file is never written for a session that does not exist.
func (s *appServer) requireListedSession(id string) error {
	if err := checkSessionId(id); err != nil {
		return mapSessionErr(err)
	}
	if s.get(id) != nil {
		return nil
	}
	exists, err := sessionFileExists(id)
	if err != nil {
		return mapSessionErr(err)
	}
	if !exists {
		return mapSessionErr(errSessionNotFound)
	}
	return nil
}

// summaryRow is a listing row from the store alone: idle, with no live state.
func summaryRow(sum SessionSummary) serverapi.Session {
	return serverapi.Session{
		Id: sum.Id, Name: sum.Name, AutoName: sum.AutoName, Model: sum.Model, Workspace: sum.Workspace, Worktree: sum.Worktree,
		CreatedAt: sum.CreatedAt, UpdatedAt: sum.UpdatedAt,
		Messages: sum.Messages, Preview: sum.Preview,
		PermissionMode: sum.PermissionMode, Effort: sum.Effort, Allocation: sum.Allocation,
		Status:            serverapi.SessionStatusIdle,
		ArchivedAt:        sum.View.ArchivedAt,
		PinnedAt:          sum.View.PinnedAt,
		Group:             sum.View.Group,
		PullRequests:      sum.View.PullRequests,
		PullRequestStates: sum.View.PullRequestStates,
		InputTokens:       sum.InputTokens,
		OutputTokens:      sum.OutputTokens,
	}
}

// wireSession renders one listing row. ls is the session's hosted instance and
// lease its on-disk claim, both resolved by the caller so a listing pays one
// registry snapshot and one lease pass rather than a lookup per row.
func (s *appServer) wireSession(sum SessionSummary, ls *liveSession, lease *SessionLease) serverapi.Session {
	out := summaryRow(sum)
	out.RemoteControl = sum.RemoteControl
	if ls != nil {
		out.Status = ls.status()
		out.LiveHost = currentHostname()
		if startedAt, ok := ls.turnStarted(); ok {
			out.TurnStartedAt = &startedAt
		}
		out.WaitingForUsageLimit, out.UsageLimitResumeAt = ls.usageLimitWait()
		out.RemoteControl = ls.agent.RemoteControl()
		out.Approvals = ls.pendingApprovals()
		out.LastError = ls.failure()
		// Live values, not the header's: the ceiling clamp, the unload record,
		// and a model resolved at adoption are applied in memory, and the caller
		// must see what actually runs.
		if ls.agent != nil {
			out.Name, out.AutoName = ls.agent.sessionLabels()
			out.Model = ls.agent.Model()
			out.Workspace = ls.agent.workspace
			out.Worktree = ls.agent.worktreeRecord().root()
			out.PermissionMode = ls.agent.PermissionModeString()
			out.Effort = ls.agent.Effort()
			out.Allocation = ls.agent.Allocation()
			out.InputTokens, out.OutputTokens = ls.agent.usage.ownSnapshot()
		}
		return out
	}
	// A fresh lease this process holds with no registered session is a create or
	// teardown in flight right here, not a session live somewhere else; reporting
	// live_elsewhere with this daemon's own hostname would send the client to the
	// machine it is already talking to. An empty Host is leasesIn's sentinel for
	// a lease file that could not be read: that fail-closed default belongs to
	// the deletion sweeps, and rendering it here would mark an idle session
	// live_elsewhere with no host to go to over one transient read blip.
	if lease != nil && lease.Host != "" && !lease.stale() && !lease.sameProcess() {
		out.Status = serverapi.SessionStatusLiveElsewhere
		out.LiveHost = lease.Host
	}
	return out
}

func (s *appServer) sessionDetail(id string) (*serverapi.SessionDetail, error) {
	return s.sessionDetailWith(id, true)
}

func (s *appServer) sessionDetailWith(id string, withHistory bool) (*serverapi.SessionDetail, error) {
	detail, err := s.sessionRead(id, withHistory)
	if err == nil && withHistory {
		detail.HistoryRevision = serverapi.HistoryPrefix(detail.History)
		withStartLines(detail.History, detail.Workspace)
	}
	return detail, err
}

// sessionRead is sessionDetailWith with no edit numbered by its start line, which a reader of
// part of the history numbers in that part alone.
func (s *appServer) sessionRead(id string, withHistory bool) (*serverapi.SessionDetail, error) {
	detail, _, err := s.sessionReadAll(id, withHistory)
	return detail, err
}

// pagedRead is sessionRead for a reader of the history a part at a time. A compacted hosted
// session whose file can't be read is read with one compaction line at the start, standing in
// for what compaction took out, and unread says why the file can't be read: the end then still
// says history comes before it, and the page that reaches the line answers why instead.
func (s *appServer) pagedRead(id string) (detail *serverapi.SessionDetail, unread error, err error) {
	detail, unread, err = s.sessionReadAll(id, true)
	if err == nil && unread != nil {
		detail.History = append([]serverapi.HistoryItem{{Kind: "compaction"}}, detail.History...)
	}
	return detail, unread, err
}

// compactedUnread is the problem a reader is answered with when what compaction took out of a
// session can't be read from its file.
func compactedUnread(err error) error {
	if p, ok := errors.AsType[*problem.Problem](mapSessionErr(err)); ok {
		return p
	}
	return problem.Status(http.StatusInternalServerError, "cannot read what compaction took out of the session").WithCause(err)
}

// sessionReadAll is sessionRead, then why what compaction took out of a hosted session, left out
// of its history, can't be read from its file, then why the session can't be read.
func (s *appServer) sessionReadAll(id string, withHistory bool) (*serverapi.SessionDetail, error, error) {
	if err := checkSessionId(id); err != nil {
		return nil, nil, mapSessionErr(err)
	}
	ls := s.get(id)
	var summary SessionSummary
	var claudeAccount, antigravityAccount string
	var saved savedTranscript
	if ls != nil {
		// A hosted session serves its history from memory, so parsing the
		// transcript would buy only the summary — which the listing index
		// already caches, keyed on the file's size and mtime. Nothing is written
		// back: this session's transcript moves every turn, so the entry would be
		// stale before the next poll reads it and the write is pure cost on the
		// busiest sessions.
		cached, err := cachedSummary(id)
		switch {
		case err == nil:
			summary = cached
		case errors.Is(err, os.ErrNotExist):
			summary = ls.summary()
		default:
			return nil, nil, mapSessionErr(err)
		}
	} else {
		var err error
		if saved, err = s.readSavedTranscript(id, withHistory); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, nil, mapSessionErr(err)
			}
			return nil, nil, problem.Status(http.StatusNotFound, "session not found")
		}
		summary, claudeAccount, antigravityAccount = saved.summary, saved.claudeAccount, saved.antigravityAccount
	}
	var lease *SessionLease
	if ls == nil {
		lease, _ = ReadSessionLease(id)
	}
	summary.View = readSessionView(id)
	detail := &serverapi.SessionDetail{Session: s.wireSession(summary, ls, lease), ClaudeAccount: claudeAccount, AntigravityAccount: antigravityAccount}
	detail.Branch = workspaceBranch(cmp.Or(detail.Worktree, detail.Workspace))
	s.pullRequests.Watch([]serverapi.Session{detail.Session})
	if ls != nil {
		detail.ClaudeAccount, detail.AntigravityAccount = ls.agent.ClaudeAccount(), ls.agent.AntigravityAccount()
		// Seq sampled before the history read: a turn finishing in between then
		// replays past the cursor as a duplicate rather than vanishing from both.
		ls.mu.Lock()
		detail.LastSeq = ls.seq
		detail.WithdrawnNoteIds = slices.Clone(ls.withdrawnNoteIds[""])
		detail.TurnId = ls.turnId
		detail.ReplyId = ls.feedReply
		detail.WaitingForUsageLimit = ls.waitingForUsageLimit
		detail.UsageLimitResumeAt = ls.usageLimitResumeAt
		// Read with the seq: the feed past it carries the rest of the reply.
		reply := ls.reply
		// A message still queued at the seq starts its turn, and echoes, past it.
		queued := slices.Clone(ls.queued)
		ls.mu.Unlock()
		detail.Queued = ls.queuedMessages(queued)
		// Read after the seq, so a note listed is handed to the model past it.
		detail.Steered = ls.steeredMessages()
		detail.Goal = ls.agent.GoalStatus()
		detail.AddDirs = ls.agent.addedDirectories()
		detail.AllowedDirs = ls.agent.allowedDirectories()
		detail.Context = ls.agent.contextUsage(ls.agent.Usage().Report())
		var unread error
		if withHistory {
			var history []serverapi.HistoryItem
			skip := 0
			if ls.agent.Compacted() {
				// Only now is the transcript worth reading: it alone holds what
				// compaction took out of the conversation.
				compacted, err := s.readCompacted(id)
				if err != nil {
					unread = err
				} else {
					history = withDecisions(compacted.history, ls.agent.decisions.snapshot())
					skip = compacted.skip
				}
			}
			live, replies := ls.agent.historyAfter(skip)
			detail.History = wireHistory(append(history, reply.withStreamedReply(live, replies, time.Now(), detail.TurnId)...))
		}
		detail.Approvals = ls.pendingApprovals()
		detail.WorkspaceUntrusted = ls.untrustedDefs
		return detail, unread, nil
	}
	detail.Context = saved.context
	if withHistory {
		detail.History = wireHistory(saved.history)
	}
	return detail, nil, nil
}

// readSavedTranscript reads a session nobody hosts from its file, or from what was kept of the file as it still is.
func (s *appServer) readSavedTranscript(id string, withHistory bool) (savedTranscript, error) {
	path, err := sessionFilePath(id)
	if err != nil {
		return savedTranscript{}, err
	}
	info, statErr := os.Stat(path)
	if statErr == nil {
		if kept, ok := s.transcripts.find(path, info); ok {
			showPlansAsTheyReadNow(kept.history)
			return kept, nil
		}
	}
	// One parse serves both the summary and the history; transcripts hold
	// full message bodies, so reading them twice per request is not free.
	var compacted compactionLog
	session, entries, _, hasContent, err := readSessionEntries(id, &compacted)
	if err != nil {
		return savedTranscript{}, err
	}
	read := savedTranscript{claudeAccount: session.ClaudeAccount, antigravityAccount: session.AntigravityAccount, context: session.contextUsage()}
	read.summary, _ = summarizeEntries(session, entries, hasContent)
	if withHistory {
		read.history = append(compactedHistory(compacted.spans, session.decisions), messagesToHistory(entriesToTranscriptMessages(entries[compacted.skip:]), session.decisions)...)
		if statErr == nil {
			s.transcripts.keep(path, info, read)
		}
	}
	return read, nil
}

// readCompacted reads what compaction took out of a hosted session's conversation from its file,
// parsing only what a turn appended to the file since it was last read. Who answered each approval
// is left to the caller, which knows it as it is now.
func (s *appServer) readCompacted(id string) (compactedRead, error) {
	path, err := sessionFilePath(id)
	if err != nil {
		return compactedRead{}, err
	}
	kept, ok := s.compacted.newest(path)
	if !ok {
		kept = &compactedFile{}
	}
	kept.mu.Lock()
	defer kept.mu.Unlock()
	read, info, err := kept.readOn(id, path)
	if info != nil {
		s.compacted.keep(path, info, kept)
	}
	if err != nil {
		return compactedRead{}, err
	}
	showPlansAsTheyReadNow(read.history)
	return read, nil
}

// compactedFromWholeFile reads what compaction took out of a session's conversation from the whole of its file.
func compactedFromWholeFile(id string) (compactedRead, error) {
	var compacted compactionLog
	_, parsed, _, _, err := readSessionEntries(id, &compacted)
	if err != nil {
		return compactedRead{}, err
	}
	return compactedRead{history: compactedHistory(compacted.spans, nil), skip: len(conversationEntries(parsed[:compacted.skip]))}, nil
}

// leavePreviewsToRefs takes the preview out of each image whose ref serves it. Previews are most
// of what a transcript with pictures weighs, and a reader over a slow connection can then show
// the conversation first and load only the previews it draws.
func (s *appServer) leavePreviewsToRefs(id string, history []serverapi.HistoryItem) {
	s.previewsByRef.record(id, previewsLeftOut(history))
}

// addPreviewsToRefs is leavePreviewsToRefs for a page of the history, whose reader still holds
// the previews the rest of what it read left to their refs.
func (s *appServer) addPreviewsToRefs(id string, page []serverapi.HistoryItem) {
	for digest := range previewsLeftOut(page) {
		s.previewsByRef.add(id, digest)
	}
}

// previewsLeftOut takes the preview out of each image whose ref serves it, and names those images.
func previewsLeftOut(history []serverapi.HistoryItem) map[string]struct{} {
	named := map[string]struct{}{}
	for i := range history {
		if len(history[i].Images) == 0 {
			continue
		}
		// A copy: an item the agent holds shares its images with every read of it.
		images := slices.Clone(history[i].Images)
		for j := range images {
			if images[j].Ref == "" {
				continue
			}
			named[serverapi.OriginalRefDigest(images[j].Ref)] = struct{}{}
			images[j].Data = []byte{}
		}
		history[i].Images = images
	}
	return named
}

// previewsLeftToRefs is an event's images without the preview of each whose ref serves it. A
// copy: the event is every other watcher's, and the replay buffer's.
func (s *appServer) previewsLeftToRefs(id string, images []serverapi.ImageContent) []serverapi.ImageContent {
	left := slices.Clone(images)
	for i := range left {
		if left[i].Ref == "" {
			continue
		}
		s.previewsByRef.add(id, serverapi.OriginalRefDigest(left[i].Ref))
		left[i].Data = []byte{}
	}
	return left
}

// sessionImagePreview is the preview of the image a ref names, as the session's transcript
// carries it when it is not left to the ref.
func (s *appServer) sessionImagePreview(id, ref string) ([]byte, string, error) {
	if err := checkSessionId(id); err != nil {
		return nil, "", mapSessionErr(err)
	}
	if !serverapi.OriginalRefPattern.MatchString(ref) {
		return nil, "", problem.Status(http.StatusBadRequest, "invalid image reference")
	}
	digest := serverapi.OriginalRefDigest(ref)
	if s.previewsByRef.names(id, digest) {
		// The session may have been deleted since its transcript was read.
		if exists, err := sessionFileExists(id); s.get(id) == nil && (err != nil || !exists) {
			s.previewsByRef.forget(id)
		} else if preview, ok := fittedPreviews.find(digest); ok {
			return preview, http.DetectContentType(preview), nil
		}
	}
	data, _, err := s.sessionImage(id, ref)
	if err != nil {
		return nil, "", err
	}
	preview, err := fittedPreviews.fit(digest, data)
	if err != nil {
		return nil, "", problem.Status(http.StatusNotFound, "the session has no such image")
	}
	return preview, http.DetectContentType(preview), nil
}

// sessionImage finds the image a ref names in the session's conversation, then
// in its transcript, which alone holds what compaction took out and what a
// stopped session said.
func (s *appServer) sessionImage(id, ref string) ([]byte, string, error) {
	if err := checkSessionId(id); err != nil {
		return nil, "", mapSessionErr(err)
	}
	if !serverapi.OriginalRefPattern.MatchString(ref) {
		return nil, "", problem.Status(http.StatusBadRequest, "invalid image reference")
	}
	digest := serverapi.OriginalRefDigest(ref)
	data, found := []byte(nil), false
	if ls := s.get(id); ls != nil {
		data, found = ls.agent.findImage(digest)
	}
	missing := problem.Status(http.StatusNotFound, "the session has no such image")
	if !found {
		path, err := sessionFilePath(id)
		if err != nil {
			return nil, "", mapSessionErr(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, "", problem.Status(http.StatusNotFound, "session not found")
			}
			return nil, "", mapSessionErr(err)
		}
		if s.imageIndex.lacks(id, info, digest) {
			return nil, "", missing
		}
		var compacted compactionLog
		_, entries, _, _, err := readSessionEntries(id, &compacted)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, "", problem.Status(http.StatusNotFound, "session not found")
			}
			return nil, "", mapSessionErr(err)
		}
		for _, span := range compacted.spans {
			entries = append(entries, span.messages...)
		}
		messages := entriesToTranscriptMessages(entries)
		s.imageIndex.record(id, info, messages)
		data, found = findImage(messages, digest)
	}
	mime, ok := serverapi.ServedImageType(data)
	if !found || !ok {
		return nil, "", missing
	}
	return data, mime, nil
}

// compactedHistory shows what each compaction took out of the conversation,
// so a transcript still reads from the start.
func compactedHistory(spans []compactedSpan, decisions map[string]serverapi.ToolDecision) []serverapi.HistoryItem {
	var items []serverapi.HistoryItem
	for _, span := range spans {
		items = append(items, spanHistory(span, decisions)...)
	}
	return items
}

// spanHistory ends the span with the compaction's line, in the reply it cut, as the live line was: a read starting at
// the line, which names no message of its own, still draws it there.
func spanHistory(span compactedSpan, decisions map[string]serverapi.ToolDecision) []serverapi.HistoryItem {
	messages := entriesToTranscriptMessages(span.messages)
	line := serverapi.HistoryItem{Kind: "compaction", Text: span.marker.Summary, ToolName: span.marker.Command}
	if n := len(messages); n > 0 {
		line.ReplyId = messageReplyId(messages[n-1])
	}
	return append(messagesToHistory(messages, decisions), line)
}

// wireHistory keeps an empty conversation "history":[] rather than null, which a client reads as not yet loaded.
func wireHistory(items []serverapi.HistoryItem) []serverapi.HistoryItem {
	if items == nil {
		return []serverapi.HistoryItem{}
	}
	return items
}

// withStartLines numbers each edit's hunk from the file on this host, which a viewer elsewhere can't read.
func withStartLines(items []serverapi.HistoryItem, workspace string) []serverapi.HistoryItem {
	files := serverapi.EditedFiles{}
	for i := range items {
		if items[i].Kind == "tool_call" {
			items[i].StartLine = files.DiffStartLine(workspace, items[i].ToolName, items[i].ToolArgs)
		}
	}
	return items
}

// wsWriteTimeout bounds one event write; it is generous because a watcher may
// be reached over the platform tunnel, not just the local socket.
const wsWriteTimeout = 30 * time.Second

// A watcher reached over the tunnel can die without closing the connection, and
// an idle session never writes, so nothing would fail: the read side would park
// forever holding a registration that pins the session against eviction.
const (
	wsPingInterval = 30 * time.Second
	wsReadTimeout  = 90 * time.Second
	// wsReadLimit bounds a client frame. Answers arrive over REST, so the read
	// side exists only to notice a disconnect and any payload at all is already
	// unexpected; without a limit one frame is buffered whole in daemon memory.
	wsReadLimit = 4 << 10
)

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  32 * 1024,
	WriteBufferSize: 32 * 1024,
	// The socket is reachable only by the owning user (0600 unix socket or the
	// authenticated platform tunnel), so browser-origin checks don't apply.
	CheckOrigin: func(*http.Request) bool { return true },
}

// feedUpgrader upgrades a session's event feed, and takes a reader's offer to compress it: a
// reader back after a gap is sent hundreds of kilobytes of what it missed.
var feedUpgrader = websocket.Upgrader{
	ReadBufferSize:    wsUpgrader.ReadBufferSize,
	WriteBufferSize:   wsUpgrader.WriteBufferSize,
	CheckOrigin:       wsUpgrader.CheckOrigin,
	EnableCompression: true,
}

// writeStatusError renders an error on a plain http.ResponseWriter with the
// status mapSessionErr assigns, so the websocket route classifies (and
// sanitizes) errors exactly like the huma handlers.
func writeStatusError(w http.ResponseWriter, err error) {
	p, ok := errors.AsType[*problem.Problem](mapSessionErr(err))
	if !ok {
		p = problem.Status(http.StatusInternalServerError, "the session's event stream could not be opened").WithCause(err)
	}
	problem.Write(w, p)
}

func (s *appServer) handleEventsWS(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := checkSessionId(id); err != nil {
		writeStatusError(w, err)
		return
	}
	var after int64
	if v := r.URL.Query().Get("after"); v != "" {
		// Swallowing a bad cursor as 0 replays the whole buffer, which a client
		// tracking sequence numbers reads as a stream it can trust.
		parsed, err := strconv.ParseInt(v, 10, 64)
		if err != nil || parsed < 0 {
			problem.Write(w, problem.Status(http.StatusUnprocessableEntity, "invalid after cursor"))
			return
		}
		after = parsed
	}
	if s.hosting(id, after) == nil {
		exists, err := sessionFileExists(id)
		if err != nil {
			writeStatusError(w, err)
			return
		}
		if !exists {
			writeStatusError(w, errSessionNotFound)
			return
		}
	}

	run := s.followPromptRun(id, r)
	conn, err := feedUpgrader.Upgrade(w, r, nil)
	if err != nil {
		if run != nil {
			run.leave()
		}
		return
	}
	defer conn.Close()
	var exited atomic.Bool
	if run != nil {
		// The default handler answers the run's close at once, and it would exit before its commands were stopped.
		conn.SetCloseHandler(func(int, string) error { return nil })
		defer func() { run.end(conn, exited.Load()) }()
	}

	events, replay, unwatch := s.watchSession(id, after)
	defer unwatch()
	// Re-checked after registering: a delete can land between the existence check
	// above and the registration, and its closePending pass cannot see a watcher
	// that was not yet parked — which would leave this feed open on an id nothing
	// will ever adopt, for as long as the client keeps the tab open.
	if s.hosting(id, after) == nil {
		if exists, err := sessionFileExists(id); err != nil || !exists {
			return
		}
	}
	remote := r.Header.Get(serverapi.UserHeader) != ""
	watchedSession := s.hosting(id, after)
	canWatch := func() bool {
		if !remote {
			return true
		}
		if watchedSession == nil {
			watchedSession = s.hosting(id, after)
		}
		// Keep the agent across /clear, which moves the feed onto a new session ID.
		if watchedSession != nil {
			return watchedSession.agent.RemoteControl()
		}
		enabled, known := s.remoteControlEnabled(id)
		return known && enabled
	}
	// A remote reader that loads previews by their refs is sent none with the images a tool
	// read: a preview is tens of kilobytes, and over a slow connection everything the session
	// says next waits behind it. A message's own images keep theirs, which its sender shows.
	leavePreviews := remote && r.URL.Query().Get("previews") == serverapi.PreviewsByRef
	// A reader that stops draining its socket would otherwise park this goroutine
	// in WriteJSON forever, holding the watcher registration that keeps the
	// session from being evicted.
	writeEvent := func(ev serverapi.StreamEvent) bool {
		if ev.Type == serverapi.EventCleared {
			id = ev.NewId
		}
		if !canWatch() {
			return false
		}
		if leavePreviews && ev.Type == serverapi.EventImages {
			ev.Images = s.previewsLeftToRefs(id, ev.Images)
		}
		if conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout)) != nil {
			return false
		}
		data, err := json.Marshal(ev)
		if err != nil {
			return false
		}
		// Only for a reader that asked: the platform, whose link to this machine may be slow.
		conn.EnableWriteCompression(len(data) >= serverapi.FeedCompressFrom)
		return conn.WriteMessage(websocket.TextMessage, data) == nil
	}
	// A session another live process holds can produce nothing on this feed
	// until that holder exits and something adopts it here, so the parked
	// watcher is told once instead of left to read silence as idleness. Written
	// straight to the conn, not the buffer, so it never perturbs the Seq cursor.
	if s.hosting(id, after) == nil {
		if lease, ok := ReadSessionLease(id); ok && !lease.stale() && !lease.sameProcess() {
			if !writeEvent(serverapi.StreamEvent{
				Type:    "notice",
				Content: fmt.Sprintf("This session is open in another piko on %s (pid %d). Nothing new can be shown here until it is closed there.", lease.Host, lease.Pid),
			}) {
				return
			}
		}
		// Read after the watcher registered, so a restore from here on reaches it as EventRestored.
		if view := readSessionView(id); view.ArchivedAt != nil {
			if !writeEvent(serverapi.StreamEvent{
				Type:    serverapi.EventArchived,
				Archive: &serverapi.ArchiveChange{At: *view.ArchivedAt, Remote: view.ArchivedRemotely, Agent: view.ArchivedByAgent},
			}) {
				return
			}
		}
	}
	for _, ev := range replay {
		if !writeEvent(ev) {
			return
		}
	}
	// Reads only surface client disconnects; answers arrive over REST. net/http
	// stops tracking a hijacked connection, so this read is the only signal that
	// the client went away; without it an idle session leaks this goroutine and
	// its watcher registration forever.
	conn.SetReadLimit(wsReadLimit)
	if conn.SetReadDeadline(time.Now().Add(wsReadTimeout)) != nil {
		return
	}
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
	})
	disconnected := make(chan struct{})
	go func() {
		defer close(disconnected)
		for {
			// Never read into memory: a reader that asked for compression may send a frame
			// that inflates to a thousand times the limit on what it sends.
			_, frame, err := conn.NextReader()
			if err != nil {
				exited.Store(websocket.IsCloseError(err, websocket.CloseNormalClosure))
				return
			}
			if _, err := io.Copy(io.Discard, io.LimitReader(frame, wsReadLimit)); err != nil {
				return
			}
		}
	}()
	ping := time.NewTicker(wsPingInterval)
	defer ping.Stop()
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return
			}
			if !writeEvent(ev) {
				return
			}
		case <-ping.C:
			if !canWatch() {
				return
			}
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteTimeout)) != nil {
				return
			}
			// A session deleted by another process never triggers this daemon's
			// closePending, so a parked watcher re-checks the store itself
			// rather than holding its feed open on an id nothing can ever adopt.
			if s.hosting(id, after) == nil {
				if exists, err := sessionFileExists(id); err == nil && !exists {
					return
				}
			}
		case <-disconnected:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// acquireSocketLock waits out a predecessor still tearing its sessions down:
// the previous daemon holds the lock for up to daemonExitWait after its socket
// disappears, longer than the lock helper's own retry budget, and `stop &&
// start` is the documented flow. A probe that finds the lock free is a
// predecessor that released between the acquire giving up and the probe — the
// retry then wins it; only a probe that itself fails surfaces the acquire
// error at once.
func acquireSocketLock(ctx context.Context, socketPath string) (func(), error) {
	deadline := time.Now().Add(daemonExitWait)
	for {
		unlock, err := appdirs.AcquireFileLock(socketPath)
		if err == nil {
			return unlock, nil
		}
		_, probeErr := appdirs.ProbeFileLock(socketPath)
		if ctxErr := ctx.Err(); ctxErr != nil && probeErr == nil {
			return nil, fmt.Errorf("lock socket %s: %w", socketPath, ctxErr)
		}
		if probeErr != nil || time.Now().After(deadline) {
			return nil, err
		}
	}
}

// serve runs the app-server on the Unix socket until ctx is cancelled or a
// shutdown is requested; the socket is born 0600 via umask so there is no
// permission race between listen and chmod.
func (s *appServer) serve(ctx context.Context) error {
	// Takes the key a daemon handing over passed in before a session's
	// subprocesses could inherit it.
	hostkey.Current()
	socketPath, err := DaemonSocketPath()
	if err != nil {
		return err
	}
	if err := appdirs.EnsureParent(socketPath); err != nil {
		return err
	}
	inherited, err := inheritTakeover()
	if err != nil {
		return err
	}
	var ln net.Listener
	var aliases []net.Listener
	var unlocks []func()
	if inherited != nil {
		own := socketPath
		if inherited.socket != "" {
			socketPath = inherited.socket
		}
		ln, aliases = inherited.listener, inherited.aliases
		// The daemon handing over holds each lock until its last session is down.
		unlocks = append(unlocks, lockWhenFree(ctx, socketPath))
		for _, alias := range aliases {
			unlocks = append(unlocks, lockWhenFree(ctx, alias.Addr().String()))
		}
		// An older build named the socket it handed down after the hostname.
		// Clients look for the daemon under the machine's key first and under
		// the hostname it has now, so once the machine is renamed they find
		// neither and start a second daemon. This one answers on its own socket
		// too, and its successors take that one over with the old one beside it.
		if socketPath != own {
			claimed, unlock, err := claimDaemonSocket(ctx, own)
			if err != nil {
				fmt.Fprintf(os.Stderr, "piko daemon: not serving %s as well: %v\n", own, err)
			} else {
				aliases = append(aliases, ln)
				ln, socketPath = claimed, own
				unlocks = append(unlocks, unlock)
			}
		}
	} else {
		// The lock serializes the stale-socket probe and the bind that follows (two
		// daemons starting at once can each judge the socket stale, and the loser's
		// unlink then deletes the winner's freshly bound socket), and it is held for
		// the daemon's whole life: closing the listener unlinks the socket before
		// the sessions are torn down, so the lock — released by the deferred unlock
		// only after shutdownAll returns — is the liveness signal `daemon stop` and
		// a successor's stale-socket pass wait on while SessionEnd hooks run and
		// leases release.
		unlock, err := acquireSocketLock(ctx, socketPath)
		if err == nil {
			if ln, err = listenDaemonSocket(ctx, socketPath); err != nil {
				unlock()
			}
		}
		// Stopped before it has its socket, a daemon has nothing to tear down.
		if errors.Is(err, context.Canceled) {
			return nil
		}
		if err != nil {
			return err
		}
		unlocks = append(unlocks, unlock)
	}
	unlock := sync.OnceFunc(func() {
		for _, release := range unlocks {
			release()
		}
	})
	defer unlock()

	shutdownCtx, requestShutdown := context.WithCancel(ctx)
	defer requestShutdown()
	s.requestShutdown = requestShutdown
	handler := s.handler()
	server := &socketServer{
		Handler: managedRemote(handler),
		// A connection that opens and never finishes its headers otherwise holds
		// a goroutine for the daemon's life; the platform tunnel makes that
		// reachable by something other than the owning user's own socket.
		ReadHeaderTimeout: 30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	tunnelServer := &http.Server{
		Handler:           forceRemote(handler),
		ReadHeaderTimeout: 30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errCh := make(chan error, 1)
	main := &mainListener{socket: socketPath, aliases: aliases, serve: func(dl *daemonListener) {
		server.start(dl, func(err error) {
			if !dl.handedOver.Load() {
				errCh <- err
			}
		})
	}}
	main.ln = &daemonListener{Listener: ln}
	main.serve(main.ln)
	for _, alias := range aliases {
		server.start(alias, nil)
	}
	go func() { _ = tunnelServer.Serve(s.tunnel.streams) }()
	tunnelDone := make(chan struct{})
	go func() { defer close(tunnelDone); s.tunnel.run(shutdownCtx) }()
	// The tunnel goes first on both paths: a remote request accepted while the
	// sessions are torn down would build one nothing is left to release.
	stopTunnel := func(drainCtx context.Context) {
		requestShutdown()
		<-tunnelDone
		_ = tunnelServer.Shutdown(drainCtx)
	}
	// Joined before shutdownAll below: an in-flight sweep has already
	// deregistered the session it is evicting, so shutdownAll cannot see it —
	// waiting the loop out lets that eviction's teardown and lease release finish
	// before the daemon exits, or the lease is left fresh for the stale window.
	sweepDone := make(chan struct{})
	go func() { defer close(sweepDone); s.sweepIdleLoop(shutdownCtx) }()
	if inherited != nil {
		inherited.signalReady()
		s.followPeerLists(shutdownCtx)
	}
	defer s.handoffRefused.release()
	// Joined before teardown: a successor it is starting must be stopped too, or
	// it keeps serving the socket after the daemon that was asked to stop exits.
	watchDone := make(chan struct{})
	go func() { defer close(watchDone); s.watchForUpdate(shutdownCtx, server, main) }()
	if releaseBuild() {
		go s.updates.run(shutdownCtx)
	}

	// Closing the listener unlinks the socket it created, and it happens first in
	// both paths below. An os.Remove after that would race a successor daemon
	// that has already rebound the path — `stop && start` is the documented flow
	// — and delete its socket out from under it.
	select {
	case <-shutdownCtx.Done():
	case err := <-errCh:
		// Serve returning stops only the accept loop; the same drain as the
		// shutdown path below keeps an already-accepted create from registering a
		// session into the registry shutdownAll has just swapped out, which
		// nothing would ever tear down.
		failCtx, cancelFail := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancelFail()
		stopTunnel(failCtx)
		<-watchDone
		_ = server.Shutdown(failCtx)
		requestShutdown()
		<-sweepDone
		s.shutdownAll(reasonOther)
		return err
	}
	// A daemon that handed everything over leaves its successors running, and
	// waits out the requests it still relays to them; any other shutdown stops
	// the daemons still handing sessions over to this one.
	<-watchDone
	drain := 5 * time.Second
	if h := s.handoff.Load(); h != nil && h.complete.Load() {
		// Nothing is left here for `daemon stop` to wait out, so the successor
		// takes the lock now rather than after the requests this one relays.
		unlock()
		drain = handoffDrainWait
	} else {
		stopPeers(context.WithoutCancel(ctx))
	}
	// Shutdown rather than Close so the in-flight POST /v1/shutdown gets its
	// response; hijacked websockets are untracked and never hold it up. It runs
	// before the sessions go, because releasing them waits on hooks and MCP
	// subprocesses: a request accepted during that wait would build a session
	// nothing is left to tear down, stranding its lease and subprocesses.
	drainCtx, cancelDrain := context.WithTimeout(context.WithoutCancel(ctx), drain)
	defer cancelDrain()
	stopTunnel(drainCtx)
	_ = server.Shutdown(drainCtx)
	<-sweepDone
	s.shutdownAll(reasonOther)
	return nil
}

// listenDaemonSocket binds the daemon socket, unlinking a dead daemon's first;
// the caller holds the socket lock.
func listenDaemonSocket(ctx context.Context, socketPath string) (net.Listener, error) {
	if err := removeStaleSocket(ctx, socketPath); err != nil {
		return nil, err
	}
	restore := process.RestrictiveUmask()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", socketPath)
	restore()
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", socketPath, err)
	}
	return ln, nil
}

// claimDaemonSocket binds this machine's daemon socket for a daemon that took
// over one named another way, and holds its lock like a daemon started on it.
// It fails while another daemon has either.
func claimDaemonSocket(ctx context.Context, socketPath string) (net.Listener, func(), error) {
	unlock, err := appdirs.AcquireFileLock(socketPath)
	if err != nil {
		return nil, nil, err
	}
	ln, err := listenDaemonSocket(ctx, socketPath)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	return ln, unlock, nil
}

// listenOwnerOnly binds a Unix socket without changing the process-wide umask,
// which would affect running sessions. The owner-only state directory protects
// the socket until chmod runs.
func listenOwnerOnly(ctx context.Context, path string) (net.Listener, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// removeStaleSocket unlinks a leftover socket only when nothing answers on it,
// so a live daemon isn't stomped, including one speaking a protocol version
// this build does not but which still owns the store. A check that can't tell,
// as when ctx is done, leaves the file. macOS refuses a dial to a live daemon's
// full backlog as it does one to a dead daemon's socket, so there only the
// socket lock tells them apart. It doesn't for a daemon that was handed the
// socket and still waits for the lock, which a starting daemon and relisten can
// meet.
func removeStaleSocket(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat socket %s: %w", path, err)
	}
	err := dialSocket(ctx, path)
	if err == nil {
		return fmt.Errorf("another daemon is already serving %s", path)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("check socket %s: %w", path, ctxErr)
	}
	if err := socketNotStale(path, err); err != nil {
		return err
	}
	return os.Remove(path)
}

// socketNotStale is why dialErr, from the socket at path, doesn't show that its daemon is dead, or nil if it does.
func socketNotStale(path string, dialErr error) error {
	// The file's own permissions refuse with EACCES. A sandbox that allows no connection says EPERM, also for this
	// user's running daemon, whose file must not be deleted.
	if errors.Is(dialErr, syscall.EACCES) {
		return fmt.Errorf("check socket %s: %w; stop the daemon that made it, such as one started with sudo, and if this error comes back, delete the file", path, dialErr)
	}
	if !daemonGone(dialErr) {
		return fmt.Errorf("check socket %s: %w", path, dialErr)
	}
	return nil
}

// DaemonClient returns an HTTP client that dials the daemon's Unix socket; the
// host in request URLs is cosmetic.
func DaemonClient() (*http.Client, error) {
	if _, err := daemonSockets(); err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialDaemon(ctx)
			},
		},
	}, nil
}

func permissionModeNames() []string {
	names := make([]string, len(permissions.Modes))
	for i, m := range permissions.Modes {
		names[i] = m.String()
	}
	return names
}
