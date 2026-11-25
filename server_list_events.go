package code

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/httpheaders"
)

// listCoalesce batches the changes one feed write carries: a streaming turn
// emits an event per tool call, and the list only needs to hear it once.
const listCoalesce = 100 * time.Millisecond

// listHub fans session-list changes out to /v1/events subscribers. Notify
// never blocks: a subscriber collects ids until its writer drains them.
type listHub struct {
	mu   sync.Mutex
	subs map[*listSub]struct{}
}

type listSub struct {
	mu   sync.Mutex
	ids  map[string]bool
	wake chan struct{}
	// peer marks another daemon following this one, which closeLocal keeps.
	peer bool
	// remote marks the platform following this daemon, which reads the daemon's status with every listing.
	remote bool
	// status is a change to that status since the feed last wrote.
	status bool
	gone   chan struct{}
}

func (h *listHub) subscribe(peer, remote bool) (*listSub, func()) {
	sub := &listSub{ids: map[string]bool{}, wake: make(chan struct{}, 1), peer: peer, remote: remote, gone: make(chan struct{})}
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[*listSub]struct{}{}
	}
	h.subs[sub] = struct{}{}
	h.mu.Unlock()
	return sub, func() {
		h.mu.Lock()
		delete(h.subs, sub)
		h.mu.Unlock()
	}
}

// closeLocal ends every feed but a peer daemon's.
func (h *listHub) closeLocal() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if !sub.peer {
			delete(h.subs, sub)
			close(sub.gone)
		}
	}
}

func (h *listHub) notify(ids ...string) { h.tell(true, ids) }

// notifyStatus tells the platform the daemon's own status changed, which it
// reads with the listing it asks for on hearing any change.
func (h *listHub) notifyStatus() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if !sub.remote {
			continue
		}
		sub.mu.Lock()
		sub.status = true
		sub.mu.Unlock()
		select {
		case sub.wake <- struct{}{}:
		default:
		}
	}
}

// relay passes on a change another daemon reported to every feed but a
// daemon's: those hear that daemon themselves, and two daemons following each
// other would hand one change back and forth without end.
func (h *listHub) relay(ids ...string) { h.tell(false, ids) }

func (h *listHub) tell(peers bool, ids []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.peer && !peers {
			continue
		}
		sub.mu.Lock()
		for _, id := range ids {
			sub.ids[id] = true
		}
		sub.mu.Unlock()
		select {
		case sub.wake <- struct{}{}:
		default:
		}
	}
}

func (sub *listSub) take() []string {
	sub.mu.Lock()
	defer sub.mu.Unlock()
	ids := make([]string, 0, len(sub.ids))
	for id := range sub.ids {
		ids = append(ids, id)
	}
	clear(sub.ids)
	slices.Sort(ids)
	return ids
}

// takeStatus reports whether the daemon's status changed since the last take.
func (sub *listSub) takeStatus() bool {
	sub.mu.Lock()
	defer sub.mu.Unlock()
	status := sub.status
	sub.status = false
	return status
}

// listChangingEvent reports whether a session event can change how the
// session lists. Streamed text, reasoning and tool calls cannot, and they are
// most of a turn: the row's age follows on the next change or resync.
func listChangingEvent(eventType string) bool {
	switch eventType {
	case "images", "chunk", "reasoning", "tool_update", "tool_start", "tool_end", "subagent_action", "subagent_user_note", "subagent_decision", "notice", "warning", "decision":
		return false
	}
	return true
}

// listRows renders the current listing rows of ids, each as GET /v1/sessions
// would; an id it does not list (deleted, or with nothing said in it) has none.
func (s *appServer) listRows(ctx context.Context, ids []string) []serverapi.Session {
	type pick struct {
		sum SessionSummary
		ls  *liveSession
	}
	picks := make(map[string]pick, len(ids))
	leases := map[string]*SessionLease{}
	for _, id := range ids {
		ls := s.get(id)
		sum, hidden, err := cachedListing(id)
		switch {
		case ls != nil && (err != nil || hidden):
			if ls.status() == serverapi.SessionStatusIdle {
				continue
			}
			sum = ls.summary()
		case err != nil || hidden:
			continue
		case ls == nil:
			if lease, ok := ReadSessionLease(id); ok {
				leases[id] = lease
			}
		}
		picks[id] = pick{sum: sum, ls: ls}
	}
	held := s.handedOverRows(ctx, leases)
	var out []serverapi.Session
	for _, id := range ids {
		p, ok := picks[id]
		if !ok {
			continue
		}
		if row, ok := held[id]; ok {
			out = append(out, row)
			continue
		}
		p.sum.View = readSessionView(id)
		out = append(out, s.wireSession(p.sum, p.ls, leases[id]))
	}
	fillBranches(out)
	s.pullRequests.watch(out)
	return out
}

// handleListEventsWS streams the sessions whose listing changed, with their
// current rows, so a client patches its list instead of re-reading it all. A
// remote origin's events name no ids and carry no rows, so they never reveal
// a session the listing would hide from it: it re-reads GET /v1/sessions.
func (s *appServer) handleListEventsWS(w http.ResponseWriter, r *http.Request) {
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	remote := r.Header.Get(httpheaders.UserHeader) != ""
	// A peer daemon reads only the ids; it renders its rows from its own listing.
	peer := !remote && r.Header.Get(daemonForwardedHeader) != ""
	sub, unsubscribe := s.lists.subscribe(peer, remote)
	defer unsubscribe()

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
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	ping := time.NewTicker(wsPingInterval)
	defer ping.Stop()
	for {
		select {
		case <-sub.wake:
			select {
			case <-time.After(listCoalesce):
			case <-disconnected:
				return
			}
			ev := serverapi.SessionsChangedEvent{Ids: sub.take()}
			status := sub.takeStatus()
			// A notify landing during the wait re-arms wake after its ids were
			// already taken with this batch.
			if len(ev.Ids) == 0 && !status {
				continue
			}
			switch {
			case remote:
				ev.Ids = nil
			case !peer:
				ev.Sessions = s.listRows(r.Context(), ev.Ids)
			}
			if conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout)) != nil || conn.WriteJSON(ev) != nil {
				return
			}
		case <-ping.C:
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteTimeout)) != nil {
				return
			}
		case <-disconnected:
			return
		case <-sub.gone:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// notifyList tells list subscribers this session changed; tests build
// sessions with no server.
func (ls *liveSession) notifyList() {
	if ls.server != nil {
		ls.server.lists.notify(ls.id)
	}
}
