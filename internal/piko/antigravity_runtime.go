package piko

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/rs/zerolog"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/bridgetool"
	"github.com/parallelworks/piko/internal/statedirs"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// antigravityRuntime is one session's agy process, the server it reaches piko's tools through, and the conversations agy holds for the session.
type antigravityRuntime struct {
	session string
	home    antigravity.Home
	// temporary marks a home made for a session with no ID, which nothing finds again.
	temporary bool
	ctx       context.Context
	cancel    context.CancelFunc
	// mu is held through a turn, which is the only time agy runs.
	mu      sync.Mutex
	process *antigravity.Process
	// end releases the context process runs on.
	end     context.CancelFunc
	tools   *antigravity.ToolHost
	catalog [32]byte
	prompt  string
	// open is the conversations the running process has open, with their options.
	open  map[string]antigravity.Options
	state antigravityState
	// account is the login process runs as, and signIns the sign-ins it had been through as process started.
	account string
	signIns int
	// release ends process's claim on account.
	release func()
	plan    atomic.Pointer[antigravityAccountPlan]
	turn    atomic.Pointer[antigravityTurn]
}

// antigravityAccountPlan is the plan agy reported while it ran as account.
type antigravityAccountPlan struct{ account, plan string }

// antigravityState is what piko records about a session's conversations, which outlives agy and the daemon.
type antigravityState struct {
	Live antigravityConversation `json:"live"`
	// Checkpoints are copies of the live conversation as each turn ended, oldest first, which rewinding and branching continue from.
	Checkpoints []antigravityConversation `json:"checkpoints,omitempty"`
	// Refused names the images of requests the model refused, any of which could be why.
	Refused []string `json:"refused,omitempty"`
}

type antigravityConversation struct {
	ID string `json:"id"`
	// Digest names the part of pw's history the conversation holds, from antigravityDigests; "" once it may hold something pw didn't record.
	Digest string `json:"digest,omitempty"`
	// Prompt digests the system prompt the conversation started with.
	Prompt string `json:"prompt,omitempty"`
	// Mode is the permission mode instructions it last read.
	Mode string `json:"mode,omitempty"`
}

const antigravityCheckpointLimit = 20

// antigravityHome is a session's folder for agy, temporary for a session with no ID. A subagent's ID is a path under its root session's, so its folder is inside the root's, which goes with the root's.
func antigravityHome(sessionID string) (home antigravity.Home, temporary bool, err error) {
	if !filepath.IsLocal(sessionID) {
		dir, err := appdirs.MkdirStateTemp(statedirs.AntigravityName, "session-")
		return antigravity.Home(dir), true, err
	}
	dir, err := appdirs.StatePath(statedirs.AntigravityName, "sessions", sessionID)
	if err != nil {
		return "", false, err
	}
	return antigravity.Home(dir), false, os.MkdirAll(dir, 0o700)
}

// sweepAntigravityLogins removes the logins a daemon that died left in its sessions' folders.
func sweepAntigravityLogins(ctx context.Context) {
	root, err := appdirs.StatePath(statedirs.AntigravityName)
	if err != nil {
		return
	}
	sessions := filepath.Join(root, "sessions")
	elsewhere := func(dir string) bool {
		return filepath.Dir(dir) == sessions && leaseHeldElsewhere(filepath.Base(dir))
	}
	if err := antigravity.SweepLogins(ctx, root, elsewhere); err != nil && ctx.Err() == nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Could not remove the Antigravity logins an earlier daemon left")
	}
}

func removeAntigravityHome(sessionID string) error {
	if !filepath.IsLocal(sessionID) {
		return nil
	}
	dir, err := appdirs.StatePath(statedirs.AntigravityName, "sessions", sessionID)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// copyRefusedImages carries the images from's model refused over to the session to, which starts on a copy of the conversation that holds them.
func copyRefusedImages(from, to string) {
	if !filepath.IsLocal(from) || !filepath.IsLocal(to) {
		return
	}
	dir, err := appdirs.StatePath(statedirs.AntigravityName, "sessions", from)
	if err != nil {
		return
	}
	data, err := os.ReadFile((&antigravityRuntime{home: antigravity.Home(dir)}).statePath())
	if err != nil {
		return
	}
	var state antigravityState
	if json.Unmarshal(data, &state) != nil || len(state.Refused) == 0 {
		return
	}
	home, _, err := antigravityHome(to)
	if err != nil {
		return
	}
	_ = (&antigravityRuntime{home: home, state: antigravityState{Refused: state.Refused}}).save()
}

// antigravityRuntime is the session's runtime, made on its first turn; it outlives ctx, keeping only its values. An agent that moved to another session, as /clear and resuming one do, closes the runtime of the session it left.
func (a *Agent) antigravityRuntime(ctx context.Context) (*antigravityRuntime, error) {
	session := a.SessionId()
	a.antigravityMu.Lock()
	defer a.antigravityMu.Unlock()
	if rt := a.antigravity; rt != nil {
		if rt.session == session {
			return rt, nil
		}
		a.antigravity = nil
		rt.close()
	}
	home, temporary, err := antigravityHome(session)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	rt := &antigravityRuntime{session: session, home: home, temporary: temporary, ctx: ctx, cancel: cancel}
	if data, err := os.ReadFile(rt.statePath()); err == nil {
		_ = json.Unmarshal(data, &rt.state)
	} else if !errors.Is(err, fs.ErrNotExist) {
		cancel()
		return nil, err
	}
	a.antigravity = rt
	return rt, nil
}

// closeAntigravity stops the agent's agy and its reviewers', removing the folders of those with no session to find them again.
func (a *Agent) closeAntigravity() {
	a.antigravityMu.Lock()
	rt := a.antigravity
	a.antigravity = nil
	a.antigravityMu.Unlock()
	if rt != nil {
		rt.close()
	}
	a.reviewers.close()
}

// stopAntigravity stops the session's agy, keeping its conversations for the next turn to resume.
func (a *Agent) stopAntigravity() {
	a.antigravityMu.Lock()
	rt := a.antigravity
	a.antigravityMu.Unlock()
	if rt == nil {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.stop()
}

// leaveAntigravityAccount stops an agy still running as an account the session left, unless a turn is running it, whose next exchange starts it over.
func (a *Agent) leaveAntigravityAccount() {
	a.antigravityMu.Lock()
	rt := a.antigravity
	a.antigravityMu.Unlock()
	if rt == nil || !rt.mu.TryLock() {
		return
	}
	defer rt.mu.Unlock()
	if rt.account != a.AntigravityAccount() {
		rt.stop()
	}
}

// antigravityPlan is the Google AI plan agy last reported for this session's account.
func (a *Agent) antigravityPlan() string {
	a.antigravityMu.Lock()
	rt := a.antigravity
	a.antigravityMu.Unlock()
	if rt != nil {
		if reported := rt.plan.Load(); reported != nil && reported.account == a.AntigravityAccount() {
			return reported.plan
		}
	}
	return a.antigravityModels().listedPlan()
}

func (rt *antigravityRuntime) statePath() string { return filepath.Join(string(rt.home), "piko.json") }

func (rt *antigravityRuntime) save() error {
	data, err := json.MarshalIndent(rt.state, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(rt.statePath(), data, 0o600)
}

// close ends a running turn by stopping agy, then lets the turn finish.
func (rt *antigravityRuntime) close() {
	rt.cancel()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.stop()
	if rt.temporary {
		_ = os.RemoveAll(string(rt.home))
	}
}

func (rt *antigravityRuntime) stop() {
	if rt.process != nil {
		rt.process.Shutdown()
		rt.end()
		rt.process, rt.end = nil, nil
	}
	if rt.tools != nil {
		rt.tools.Close()
		rt.tools = nil
	}
	if rt.release != nil {
		rt.release()
		rt.release = nil
	}
	rt.open = nil
}

func (rt *antigravityRuntime) running() bool {
	if rt.process == nil {
		return false
	}
	select {
	case <-rt.process.Exited():
		return false
	default:
		return true
	}
}

// ensure runs agy as account with these tools and system prompt, giving up on one still starting when ctx ends. Another account, a sign-in to this one or different tools restart it, as agy reads its login and MCP servers once; a different prompt only rewrites the agent, which a conversation started or forked after reads.
func (rt *antigravityRuntime) ensure(ctx context.Context, account string, tools []bridgetool.Tool, prompt string) error {
	catalog := claudeCatalogDigest(tools)
	signIns := antigravitySignIns.count(account)
	if rt.running() && catalog == rt.catalog && account == rt.account && signIns == rt.signIns {
		if prompt == rt.prompt {
			return nil
		}
		if err := rt.home.Prepare(prompt, rt.server()); err != nil {
			return err
		}
		rt.prompt = prompt
		return nil
	}
	rt.stop()
	// Held while agy runs, as a subagent's can go on as an account its session has left.
	release, err := antigravityAccountUse.claim(account)
	if err != nil {
		return err
	}
	rt.release = release
	var host *antigravity.ToolHost
	if len(tools) > 0 {
		if host, err = antigravity.ServeTools(rt.ctx, tools); err != nil {
			rt.stop()
			return err
		}
	}
	rt.tools = host
	if err := rt.home.Prepare(prompt, rt.server()); err != nil {
		rt.stop()
		return err
	}
	cfg, err := antigravityConfig(account)
	if err != nil {
		rt.stop()
		return err
	}
	cfg.Home = rt.home
	life, end := context.WithCancel(rt.ctx)
	unwatch := context.AfterFunc(ctx, end)
	process, err := antigravity.Start(life, cfg)
	if !unwatch() && err == nil {
		process.Shutdown()
		err = ctx.Err()
	}
	if err != nil {
		end()
		rt.stop()
		return err
	}
	rt.process, rt.end, rt.account, rt.signIns, rt.catalog, rt.prompt, rt.open = process, end, account, signIns, catalog, prompt, map[string]antigravity.Options{}
	return nil
}

func (rt *antigravityRuntime) server() *antigravity.Server {
	if rt.tools == nil {
		return nil
	}
	return rt.tools.Server()
}

func (rt *antigravityRuntime) opened(session antigravity.Session) antigravity.Options {
	rt.open[session.ID] = session.Options
	if session.Plan != "" {
		rt.plan.Store(&antigravityAccountPlan{account: rt.account, plan: session.Plan})
	}
	return session.Options
}

// reopen opens a conversation the running process doesn't have open, as after agy restarted.
func (rt *antigravityRuntime) reopen(ctx context.Context, id string) error {
	if _, ok := rt.open[id]; ok {
		return nil
	}
	session, err := rt.process.Resume(ctx, id)
	if err != nil {
		return err
	}
	rt.opened(session)
	return nil
}

// fork copies a conversation, opening it first when the running process can't copy it as it is.
func (rt *antigravityRuntime) fork(ctx context.Context, id string) (antigravity.Session, error) {
	session, err := rt.process.Fork(ctx, id)
	if err == nil || errors.Is(err, antigravity.ErrSignInRequired) {
		return session, err
	}
	if err := rt.reopen(ctx, id); err != nil {
		return antigravity.Session{}, err
	}
	return rt.process.Fork(ctx, id)
}

func promptDigest(prompt string) string {
	sum := sha256.Sum256([]byte(prompt))
	return hex.EncodeToString(sum[:])
}

// sync picks the conversation to continue history in, and the messages of history it hasn't seen: the live conversation when it holds part of history and read this system prompt, else a copy of the checkpoint holding the most of it, else a new conversation. A missing sign-in ends the search, as every other conversation needs it too and agy can exit right after it says so.
func (rt *antigravityRuntime) sync(ctx context.Context, history []parallelworks.ChatMessage, prompt string) (string, []parallelworks.ChatMessage, error) {
	digests := antigravityDigests(history)
	held := func(digest string) int {
		if digest == "" {
			return -1
		}
		return slices.Index(digests, digest)
	}
	wanted := promptDigest(prompt)
	live := rt.state.Live
	if k := held(live.Digest); k >= 0 && live.Prompt == wanted {
		err := rt.reopen(ctx, live.ID)
		if err == nil {
			return live.ID, history[k:], nil
		}
		if errors.Is(err, antigravity.ErrSignInRequired) {
			return "", nil, err
		}
	}
	type candidate struct {
		conversation antigravityConversation
		held         int
	}
	var candidates []candidate
	if k := held(live.Digest); k >= 0 {
		candidates = append(candidates, candidate{live, k})
	}
	for _, checkpoint := range rt.state.Checkpoints {
		if k := held(checkpoint.Digest); k >= 0 {
			candidates = append(candidates, candidate{checkpoint, k})
		}
	}
	slices.SortStableFunc(candidates, func(x, y candidate) int { return y.held - x.held })
	for _, c := range candidates {
		session, err := rt.fork(ctx, c.conversation.ID)
		if errors.Is(err, antigravity.ErrSignInRequired) {
			return "", nil, err
		}
		if err != nil {
			continue
		}
		rt.opened(session)
		rt.replaceLive(ctx, antigravityConversation{ID: session.ID, Digest: digests[c.held], Prompt: wanted, Mode: c.conversation.Mode})
		return session.ID, history[c.held:], nil
	}
	session, err := rt.process.New(ctx)
	if err != nil {
		return "", nil, err
	}
	rt.opened(session)
	// A new conversation starts on agy's default model.
	antigravityModels.forAccount(rt.account).learnDefault(session.Options.Model)
	rt.replaceLive(ctx, antigravityConversation{ID: session.ID, Digest: digests[0], Prompt: wanted})
	return session.ID, history, nil
}

// replaceLive makes next the live conversation, letting go of the one before unless a checkpoint is it.
func (rt *antigravityRuntime) replaceLive(ctx context.Context, next antigravityConversation) {
	previous := rt.state.Live
	rt.state.Live = next
	if previous.ID == "" || previous.ID == next.ID || slices.ContainsFunc(rt.state.Checkpoints, func(c antigravityConversation) bool { return c.ID == previous.ID }) {
		return
	}
	rt.forget(ctx, previous.ID)
}

func (rt *antigravityRuntime) forget(ctx context.Context, id string) {
	if _, ok := rt.open[id]; ok && rt.running() {
		_ = rt.process.Close(ctx, id)
		delete(rt.open, id)
	}
	_ = rt.home.Forget(id)
}

// settle records how a turn left the live conversation: holding history up to digest when it ended cleanly, with a checkpoint of it; holding something pw didn't record otherwise.
func (rt *antigravityRuntime) settle(ctx context.Context, digest string, clean bool) error {
	if !clean {
		rt.state.Live.Digest = ""
		return rt.save()
	}
	rt.state.Live.Digest = digest
	if rt.running() {
		if checkpoint, err := rt.process.Fork(ctx, rt.state.Live.ID); err == nil {
			// A checkpoint is copied from, never run, so it needn't stay open.
			_ = rt.process.Close(ctx, checkpoint.ID)
			saved := rt.state.Live
			saved.ID = checkpoint.ID
			rt.state.Checkpoints = slices.DeleteFunc(rt.state.Checkpoints, func(c antigravityConversation) bool {
				if c.Digest == digest {
					rt.forget(ctx, c.ID)
					return true
				}
				return false
			})
			rt.state.Checkpoints = append(rt.state.Checkpoints, saved)
			for len(rt.state.Checkpoints) > antigravityCheckpointLimit {
				rt.forget(ctx, rt.state.Checkpoints[0].ID)
				rt.state.Checkpoints = rt.state.Checkpoints[1:]
			}
		}
	}
	return rt.save()
}
