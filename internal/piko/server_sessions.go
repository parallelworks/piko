package piko

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// fork runs /fork for every client; a copy whose prompt is refused is kept, and Output says why.
func (s *appServer) fork(ctx context.Context, id string, req serverapi.ForkRequest, remote bool) (serverapi.ForkResponse, error) {
	req.Prompt = strings.TrimSpace(req.Prompt)
	var copied *Session
	var midTurn bool
	var err error
	if req.RequireIdle {
		if req.Prompt != "" || len(req.Pastes) > 0 {
			return serverapi.ForkResponse{}, problems.ArgumentsInvalid.New("branch takes no prompt")
		}
		copied, _, err = s.copyBranch(id, nil, remote)
	} else {
		copied, midTurn, err = s.copySession(id, req.Prompt)
	}
	if err != nil {
		return serverapi.ForkResponse{}, err
	}
	// Held while placed: the copy's id is in the store already, and an adoption or delete meanwhile would race the
	// header placing writes.
	release := s.beginCreate(copied.Id)
	place, err := placeFork(ctx, copied, remote)
	if err != nil {
		discardForkedSession(copied.Id)
		release()
		return serverapi.ForkResponse{}, err
	}
	release()
	// Announced once placed, so nothing opens the copy before it knows where it works.
	s.lists.notify(copied.Id)
	out := serverapi.ForkResponse{Id: copied.Id}
	note := place.note()
	if midTurn {
		note += " The copy ends with the last reply, without the turn still running here."
	}
	if req.Prompt == "" {
		out.Output = "⑂ Forked this conversation into a new session " + place.where() + "." + note
		return out, nil
	}
	// The copy holds the parent's pastes under the same ids.
	pastes := slices.Clone(req.Pastes)
	for i := range pastes {
		if pastes[i].Session == id {
			pastes[i].Session = copied.Id
		}
	}
	// The remote gate let this request through on the parent's id, and the copy
	// carries the parent's remote control, so the copy may take the same origin's prompt.
	if _, err := s.sendMessage(ctx, copied.Id, serverapi.MessageRequest{Text: req.Prompt, Pastes: pastes, TerminalEnv: req.TerminalEnv}, remote); err != nil {
		out.Output = "⑂ Forked this conversation into a new session " + place.where() + "." + note + " Your prompt could not be sent to the copy: " + mapSessionErr(err).Error()
		return out, nil
	}
	out.Output = fmt.Sprintf("⑂ Forked this conversation into %q, which is working on your prompt %s.", copied.Name, place.where()) + note
	return out, nil
}

// Keep eviction and deletion out of the multi-step copy, including its subagent tree.
func (s *appServer) claimCopy(id string, requireIdle bool) (*liveSession, func(), error) {
	if err := checkSessionId(id); err != nil {
		return nil, nil, err
	}
	release := s.beginCreate(id)
	if err := requireNotLiveElsewhere(id); err != nil {
		release()
		return nil, nil, err
	}
	ls := s.get(id)
	if !requireIdle {
		return ls, release, nil
	}
	if ls == nil {
		if prev, ok := s.peekUnload(id); ok && (prev.limitWait != nil || len(prev.taskWaits) > 0) {
			header, _, _, err := LoadSession(id)
			if err == nil && !header.UpdatedAt.After(prev.at) {
				release()
				return nil, nil, problems.SessionBusy.New("wait for the session to finish before branching")
			}
		}
		return nil, release, nil
	}
	if err := ls.beginBranch(id); err != nil {
		release()
		return nil, nil, err
	}
	return ls, func() { ls.endFork(); release() }, nil
}

// A mid-turn fork ends with the previous reply.
func (s *appServer) copySession(id, prompt string) (copied *Session, midTurn bool, err error) {
	ls, release, err := s.claimCopy(id, false)
	if err != nil {
		return nil, false, err
	}
	defer release()
	var asOf time.Time
	if ls != nil && ls.agent != nil {
		point, err := ls.beginFork()
		switch {
		case errors.Is(err, errSessionClosed):
			// A closed session has no writers left, and the create claim keeps
			// re-adoption out for the copy's duration. Its header is left as saved:
			// a session dropped for a lost lease must never write again.
		case errors.Is(err, ErrTurnBusy):
			return nil, false, problems.SessionBusy.New("session is being compacted, cleared or forked; retry once it settles")
		case err != nil:
			return nil, false, err
		default:
			if point.claimed {
				defer ls.endFork()
			}
			asOf, midTurn = point.at, point.midTurn
			// The copy takes its settings from the header, which must not lag a
			// /permissions or /rc since the last turn: a copy left at an older,
			// lower mode is one a remote origin refused on the parent could drive.
			if err := ls.agent.syncHeader(); err != nil {
				return nil, false, err
			}
		}
	}
	copied, err = forkSavedSessionAsOf(id, prompt, asOf)
	if errors.Is(err, errNoReplyYet) {
		return nil, false, problems.SessionBusy.New("the session's first turn is still running, so it has no reply to fork yet; retry once it ends").WithCause(err)
	}
	return copied, midTurn, err
}

// forkPlace is where a copy of a session works: in worktree, one of its own, or in the session's checkout, for the
// reason shared gives.
type forkPlace struct {
	worktree    *SessionWorktree
	shared      string
	uncommitted bool
}

func (p forkPlace) where() string {
	if p.worktree == nil {
		return "in this same checkout, since " + p.shared
	}
	return fmt.Sprintf("in its own worktree at %s, on branch %s", p.worktree.Root, p.worktree.Branch)
}

// note says what the copy's worktree leaves out.
func (p forkPlace) note() string {
	if p.worktree == nil || !p.uncommitted {
		return ""
	}
	return " Your uncommitted changes stay in this checkout: the worktree starts at its last commit."
}

// placeFork gives a new copy of a session a worktree of its own, so the copy doesn't edit
// the checkout the session works in. It keeps sharing that checkout when it can't have one, for the reason it gives.
func placeFork(ctx context.Context, copied *Session, remote bool) (forkPlace, error) {
	if remote {
		// A mode nothing recorded can't show the session may change files.
		mode, ok := permissions.ParseMode(copied.PermissionMode)
		if !ok {
			mode = permissions.ModeReadOnly
		}
		if remoteCantEdit(mode) {
			return forkPlace{shared: "the session can't change files when driven remotely"}, nil
		}
	}
	// Discovery and worktree add run in the original workspace, even after entering another checkout.
	if reason := recordedRepositoryChange(copied, copied.Workspace, remote); reason != "" {
		return forkPlace{shared: "making its worktree " + reason}, nil
	}
	main := mainCheckoutRoot(ctx, copied.Workspace)
	if main == "" {
		return forkPlace{shared: "it isn't in a git repository"}, nil
	}
	dir, root := copied.Workspace, ""
	if w := copied.Worktree; w != nil && lostWorktree(ctx, *w, copied.Workspace) == "" {
		dir, root = w.Dir, w.Root
		if reason := recordedRepositoryChange(copied, dir, remote); reason != "" {
			return forkPlace{shared: "making its worktree " + reason}, nil
		}
	}
	if cfg, _ := loadHookConfig(config.Now(dir), copied.Workspace); !cfg.Disabled && len(cfg.Events[hooks.WorktreeCreate]) > 0 {
		return forkPlace{shared: "this repository makes its worktrees with a WorktreeCreate hook, and /fork does not run that hook"}, nil
	}
	// Without the exclude, a repository that doesn't ignore .agents/ lists the worktrees made there as changes.
	status, _ := gitrepo.Output(ctx, dir, "status", "--porcelain", "--untracked-files=normal", "--", ":(top,exclude).agents/worktrees")
	wt, err := forkWorktree(ctx, copied.Workspace, main, dir)
	if err != nil {
		//nolint:nilerr // A copy that can't have a worktree shares the checkout, and its line says why.
		return forkPlace{shared: "its worktree couldn't be made: " + err.Error()}, nil
	}
	copied.Worktree = wt
	if err := followFork(copied, root); err != nil {
		_ = wt.removal(copied.Workspace).removeChecked(ctx)
		return forkPlace{}, err
	}
	return forkPlace{worktree: wt, uncommitted: strings.TrimSpace(status) != ""}, nil
}

// followFork records the copy's worktree, and moves the copied subagents that worked in root, the session's worktree,
// into it: one with none already works where the copy does.
func followFork(copied *Session, root string) error {
	if err := SaveSession(copied); err != nil {
		return err
	}
	if root == "" {
		return nil
	}
	for _, task := range ListSubagentSessionIds(copied.Id) {
		header, _, _, err := LoadSession(SubagentSessionId(copied.Id, task))
		if err != nil {
			return err
		}
		if header.Worktree == nil || header.Worktree.Root != root {
			continue
		}
		header.Worktree = nil
		if err := SaveSession(header); err != nil {
			return err
		}
	}
	return nil
}

// forkSavedSession copies a session's surviving history into a fresh session
// so the fork can diverge without touching the original transcript.
func forkSavedSession(id, prompt string) (*Session, error) {
	return forkSavedSessionAsOf(id, prompt, time.Time{})
}

// errNoReplyYet is a session copied as of its first turn's start, which holds nothing yet.
var errNoReplyYet = errors.New("the session has no reply yet")

// forkSavedSessionAsOf is forkSavedSession for the session as it stood at asOf, when set.
func forkSavedSessionAsOf(id, prompt string, asOf time.Time) (*Session, error) {
	if err := checkSessionId(id); err != nil {
		return nil, err
	}
	if exists, err := sessionFileExists(id); err != nil {
		return nil, err
	} else if !exists {
		return nil, errSessionNotFound
	}
	session, messages, activations, err := loadSessionAsOf(id, asOf)
	if err != nil {
		// A transcript that vanished since the existence check is a gone
		// session, not a store failure answering 500.
		if errors.Is(err, os.ErrNotExist) {
			return nil, errSessionNotFound
		}
		return nil, err
	}
	if len(messages) == 0 && !asOf.IsZero() {
		if _, all, _, err := LoadSession(id); err == nil && len(all) > 0 {
			return nil, errNoReplyYet
		}
	}

	messages = mergeDisplayHistory(messages, session.displayHistory, 0)
	fork := forkHeader(session, prompt)
	return persistFork(id, session, fork, forkTranscript{segments: []forkSegment{{messages: messages, activations: activations}}, asOf: asOf})
}

type forkSegment struct {
	messages    []parallelworks.ChatMessage
	timestamps  []time.Time
	activations []skilldef.Activation
	marker      *SessionCompaction
}

type forkTranscript struct {
	segments    []forkSegment
	asOf        time.Time
	branch      bool
	partialTurn bool
	draftPastes []serverapi.PasteView
	draftImages []modelimage.Attachment
	// draftText is the prompt a branch hands back, whose attached files it keeps for the client to point at.
	draftText string
}

func forkHeader(session *Session, prompt string) *Session {
	now := time.Now()
	// Suffix whichever label the fork will be listed under; a copy started on
	// a prompt is named for it instead.
	name, autoName := session.Name, session.AutoName
	switch {
	case prompt != "":
		name = forkName(cmp.Or(name, autoName), prompt)
	case name != "":
		name += " (fork)"
	case autoName != "":
		autoName += " (fork)"
	}
	// PermissionMode, Effort, and Allocation carry over: without them the fork
	// of a read-only session adopts at the user's default (silently wider), an
	// org-model fork loses its allocation and fails every turn, and a remote
	// origin refused on the parent could drive the fork instead. RemoteControl
	// does too, so the fork is as reachable as its parent: one made from the
	// web stays open to the web, and no more. So does the worktree, or the copy
	// would work in the checkout its parent left. Fields this binary doesn't know
	// stay with the original: it can't tell which of them a copy should share.
	return &Session{
		UsageVersion: 1,
		Id:           NewSessionId(), Name: name, AutoName: autoName, Model: session.Model, Workspace: session.Workspace,
		Worktree:       session.Worktree.borrowed(),
		PermissionMode: session.PermissionMode, Effort: session.Effort, Allocation: session.Allocation,
		RemoteControl: session.RemoteControl, Owner: session.Owner, ClaudeAccount: session.ClaudeAccount, AntigravityAccount: session.AntigravityAccount,
		NoTools: session.NoTools, Notebook: session.Notebook, MainAgent: session.MainAgent, AgentsJSON: session.AgentsJSON,
		CreatedAt: now, UpdatedAt: now,
	}
}

func persistFork(id string, session, fork *Session, transcript forkTranscript) (*Session, error) {
	if err := SaveSession(fork); err != nil {
		return nil, err
	}
	var keep branchAttachments
	if transcript.branch {
		keep = branchAttachments{}
		for _, paste := range transcript.draftPastes {
			keep[fmt.Sprintf("paste-%d.txt", paste.Id)] = true
		}
		keep.includeFiles(transcript.draftText)
		for _, segment := range transcript.segments {
			for _, msg := range segment.messages {
				keep.include(msg)
			}
			// A kept /compact shows its command as typed, which a branch at it hands back.
			if segment.marker != nil {
				keep.includePaths(segment.marker.Command)
				keep.includePaths(segment.marker.Summary)
			}
		}
	}
	copyRefusedImages(id, fork.Id)
	// Only children and attachments still present at the cut belong in the copy.
	if err := copySessionTree(id, fork.Id, transcript, keep); err != nil {
		discardForkedSession(fork.Id)
		return nil, err
	}
	var attachments [][2]string
	for _, cache := range []string{"code-pastes", "code-images", "code-files"} {
		fromDir, toDir, err := copySessionAttachments(cache, id, fork.Id, keep)
		if err != nil {
			discardForkedSession(fork.Id)
			return nil, err
		}
		if fromDir == "" {
			continue
		}
		attachments = append(attachments, [2]string{fromDir, toDir})
		for _, segment := range transcript.segments {
			for i, msg := range segment.messages {
				segment.messages[i], _ = rebasePastes(msg, fromDir, toDir)
			}
			for i, act := range segment.activations {
				segment.activations[i] = rebaseSkillPrompt(act, fromDir, toDir)
			}
			if m := segment.marker; m != nil {
				m.Command, m.Summary = rebaseDir(m.Command, fromDir, toDir), rebaseDir(m.Summary, fromDir, toDir)
			}
		}
	}
	for _, segment := range transcript.segments {
		if err := appendMessagesAt(fork.Id, segment.messages, segment.timestamps); err != nil {
			discardForkedSession(fork.Id)
			return nil, err
		}
		for _, act := range segment.activations {
			appendSkillActivation(fork.Id, act)
		}
		if segment.marker != nil {
			if err := AppendCompaction(fork.Id, *segment.marker); err != nil {
				discardForkedSession(fork.Id)
				return nil, err
			}
		}
	}
	if err := rebaseSubagentPastes(fork.Id, attachments); err != nil {
		discardForkedSession(fork.Id)
		return nil, err
	}
	// Without them a resumed fork rebuilds from what compaction left and loses what the user said before it.
	if transcript.branch {
		if err := transcript.keepBranchState(fork.Id, session); err != nil {
			discardForkedSession(fork.Id)
			return nil, err
		}
	} else if set, found, err := loadRetainedSet(id, transcript.asOf); err == nil && found {
		if err := AppendRetained(fork.Id, set...); err != nil {
			discardForkedSession(fork.Id)
			return nil, err
		}
	}
	// Without them the fork's calls lose who approved or denied them.
	for _, dec := range session.decisions {
		if err := AppendDecision(fork.Id, dec); err != nil {
			discardForkedSession(fork.Id)
			return nil, err
		}
	}
	// Taken afresh, it would accept what the copied history may have unpacked over the repository.
	if baseline := session.repositoryBaseline; baseline != nil {
		if err := AppendRepositoryBaseline(fork.Id, baseline.Programs); err != nil {
			discardForkedSession(fork.Id)
			return nil, err
		}
		fork.repositoryBaseline = baseline
	}
	if session.PlanPath != "" && !transcript.branch {
		var err error
		fork.PlanPath, err = copyForkPlan(session.PlanPath, fork.Id)
		if err != nil {
			discardForkedSession(fork.Id)
			return nil, err
		}
		if fork.PlanPath != "" {
			if err := SaveSession(fork); err != nil {
				_ = os.Remove(fork.PlanPath)
				discardForkedSession(fork.Id)
				return nil, err
			}
		}
	}
	return fork, nil
}

func copyForkPlan(from, id string) (string, error) {
	plan, err := os.ReadFile(from)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	dir, err := statedirs.Plans()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, id+".md")
	if err := writeNewFile(path, plan); err != nil {
		return "", err
	}
	return path, nil
}

func forkName(title, prompt string) string {
	name := "⑂ " + textutil.Clip(strings.Join(strings.Fields(prompt), " "), 60)
	if title != "" {
		name = title + " " + name
	}
	return name
}

// A timeline switch leaves every child on disk, including ones from discarded turns.
func (t forkTranscript) branchSubagents() map[string]bool {
	if !t.branch {
		return nil
	}
	keep := map[string]bool{}
	for _, segment := range t.segments {
		delegations := map[string]bool{}
		for _, m := range segment.messages {
			switch m.Role {
			case "assistant":
				for _, call := range m.ToolCalls {
					delegations[toolUseID(call)] = call.Function.Name == "Task" || call.Function.Name == "Skill"
				}
				continue
			case "tool":
				if m.ToolCallID == nil || !delegations[*m.ToolCallID] {
					continue
				}
			case "user":
				if !isSubagentNotice(chatcontent.Text(m.Content)) {
					continue
				}
			default:
				continue
			}
			if id := delegatedSubagentID(chatcontent.Text(m.Content)); id != "" {
				keep[id] = true
			}
		}
	}
	return keep
}

func delegatedSubagentID(text string) string {
	for _, prefix := range []string{backgroundStartedPrefix + " ", backgroundMovedPrefix + " ", "[Background subagent ", "[Message from subagent "} {
		if rest, ok := strings.CutPrefix(text, prefix); ok {
			id, _, _ := strings.Cut(rest, " ")
			if _, ok := textutil.ParseSubagentSeq(id); ok {
				return id
			}
		}
	}
	const footer = "\n\n(subagent_id: "
	if _, rest, ok := strings.CutLast(text, footer); ok {
		id, _, _ := strings.Cut(rest, " ")
		if _, ok := textutil.ParseSubagentSeq(id); ok && strings.HasSuffix(text, subagentFollowUpNote(id)) {
			return id
		}
	}
	return ""
}

// A session that spawned nothing has no tree and is not an error.
func copySessionTree(from, to string, transcript forkTranscript, keep branchAttachments) error {
	dir, err := SessionDir()
	if err != nil {
		return err
	}
	src := filepath.Join(dir, from)
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := copyPrivateTree(filepath.Join(dir, to), src, transcript.branchSubagents()); err != nil {
		return err
	}
	if !transcript.asOf.IsZero() {
		if err := cutSessionTree(to, transcript.asOf); err != nil {
			return err
		}
	}
	for _, taskID := range ListSubagentSessionIds(to) {
		id := SubagentSessionId(to, taskID)
		header, messages, _, err := LoadSession(id)
		if err != nil {
			return err
		}
		if keep != nil {
			for _, msg := range messages {
				keep.include(msg)
			}
		}
		copyRefusedImages(SubagentSessionId(from, taskID), id)
		header.Id = id
		header.UsageVersion = 1
		header.Worktree = header.Worktree.borrowed()
		header.clearClaudeRuntime()
		if err := SaveSession(header); err != nil {
			return err
		}
	}
	return nil
}

// copyPrivateTree copies src's directories and regular files to dst, kept 0700 and 0600 like the rest of the store. A
// file gone before it is read, such as a temp file a running turn renamed into place, is left out, as is one still
// being written.
func copyPrivateTree(dst, src string, subagents map[string]bool) error {
	return filepath.WalkDir(src, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			if path != src && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if subagents != nil && filepath.Dir(rel) == "subagents" {
			name, _, _ := strings.Cut(e.Name(), ".")
			if !subagents[strings.TrimPrefix(name, "agent-")] {
				if e.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		target := filepath.Join(dst, rel)
		if e.IsDir() {
			// Commands stay the original session's, or both would report them.
			if rel == filepath.Join("checkpoints", "timelines") || rel == savedCommandsDirName {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o700)
		}
		if !e.Type().IsRegular() || atomicfile.IsTempName(e.Name()) {
			return nil
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return writeNewFile(target, data)
	})
}

// cutSessionTree leaves a fork's copied tree as the session's stood at asOf: each subagent's transcript cut there, one
// started since then dropped, and the checkpoints of turns begun since then dropped.
func cutSessionTree(forkId string, asOf time.Time) error {
	for _, task := range ListSubagentSessionIds(forkId) {
		path, err := sessionFilePath(SubagentSessionId(forkId, task))
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		kept, existed := linesBefore(data, asOf)
		if !existed {
			if err := os.Remove(path); err != nil {
				return err
			}
			continue
		}
		if err := os.WriteFile(path, kept, 0o600); err != nil {
			return err
		}
	}
	return keepCheckpointsBefore(forkId, asOf)
}

// rebaseSubagentPastes points a fork's copied child transcripts at its own attachments.
func rebaseSubagentPastes(forkId string, dirs [][2]string) error {
	if len(dirs) == 0 {
		return nil
	}
	dir, err := SessionDir()
	if err != nil {
		return err
	}
	err = filepath.WalkDir(filepath.Join(dir, forkId), func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		return rebaseTranscriptPastes(path, dirs)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// discardForkedSession removes a half-built fork, whose id the caller never
// learns: left behind it is a session nothing can reach and nothing deletes.
func discardForkedSession(id string) {
	if dir, err := statedirs.Sessions(); err == nil {
		_ = removeSessionFiles(dir, id)
	}
}

func deleteSession(id string) error {
	if err := checkSessionId(id); err != nil {
		return err
	}
	// A delete that removed nothing is a caller error, not a success: answering
	// 200 leaves a client unable to tell a deleted session from a mistyped id.
	if exists, err := sessionFileExists(id); err != nil {
		return err
	} else if !exists {
		// Still reap a leftover subagent tree and lease: the transcript write is
		// lazy and best-effort, so a live session's children can exist without
		// one, and nothing else reclaims them while retention is off.
		if dir, dirErr := statedirs.Sessions(); dirErr == nil {
			_ = removeSessionFiles(dir, id)
		}
		return errSessionNotFound
	}
	dir, err := statedirs.Sessions()
	if err != nil {
		return err
	}
	return removeSessionFiles(dir, id)
}

// worktreeToRemove is how the worktree a delete was asked to remove goes, checked before the session is torn down: the
// worktree at root, which git made for EnterWorktree, still where the session works, and no other agent here in it.
func (s *appServer) worktreeToRemove(ctx context.Context, id string, ls *liveSession, root string) (sessionWorktree, error) {
	var rec *SessionWorktree
	var workspace string
	if ls != nil {
		ls.mu.Lock()
		working := ls.workingLocked()
		ls.mu.Unlock()
		if working || ls.agent.busy() {
			return sessionWorktree{}, problems.SessionBusy.New("session is working; stop it before deleting it with its worktree").WithCause(ErrTurnBusy)
		}
		workspace = ls.agent.workspace
		if rec = ls.agent.worktreeRecord(); rec != nil && lostWorktree(ctx, *rec, workspace) != "" {
			rec = nil
		}
	} else {
		var err error
		if rec, workspace, err = savedWorktree(ctx, id); err != nil {
			return sessionWorktree{}, mapSessionErr(err)
		}
	}
	if rec == nil || rec.Name == "" || rec.Hook || root == "" || rec.Root != root {
		return sessionWorktree{}, problems.WorktreeChanged.New("the session doesn't work in a worktree it can remove at " + root + ", so nothing was deleted")
	}
	if s.worktreeInUse(rec.Root, ls, true) {
		return sessionWorktree{}, problems.WorktreeInUse.New("another session on this computer works in " + rec.Root + ", so nothing was deleted")
	}
	return rec.removal(workspace), nil
}

// requireNotLiveElsewhere refuses a destructive write to a session another live
// process owns, so the lease guards the store and not just adoption. A lease
// that cannot be read fails closed: "cannot determine the holder" must not
// license destroying a session another host may be running.
func requireNotLiveElsewhere(id string) error {
	path, err := leaseFilePath(id)
	if err != nil {
		return err
	}
	lease, err := readLeaseFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read session lease: %w", err)
	}
	if lease.stale() || lease.sameProcess() {
		return nil
	}
	return leaseHeld("held by %s (pid %d)", lease.Host, lease.Pid)
}

// recordedSessionMode reads the permission mode a session's header records,
// with the header's UpdatedAt so callers can rank it against an unload record;
// a missing transcript or an unrecorded header reports none. The cached
// summary carries the header's mode, so an unchanged transcript costs a stat
// instead of a full parse.
func recordedSessionMode(id string) (permissions.Mode, time.Time, bool) {
	summary, err := cachedSummary(id)
	if err != nil || summary.PermissionMode == "" {
		return 0, time.Time{}, false
	}
	mode, ok := permissions.ParseMode(summary.PermissionMode)
	return mode, summary.UpdatedAt, ok
}
