package piko

import (
	"errors"
	"maps"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/parallelworks/piko/internal/skilldef"
)

const maxActiveSkillPrompts = 32

// activeSkill is one activation: the rendered prompt (preserved through
// compaction), skill identity used to restore resource access safely, and a
// sequence number for recency-based retention.
type activeSkill struct {
	prompt      string
	marker      string
	invocation  string
	dir         string
	contentHash string
	source      skilldef.Source
	feedback    string
	seq         int
}

type pendingSkillActivation struct {
	record      SessionSkillActivation
	previous    activeSkill
	hadPrevious bool
}

// SkillRuntime holds session-local activation and skill trust state. Only
// personal skills the user placed in their own skill directories are
// implicitly trusted; project skills require an explicit persisted
// trust decision bound to the SKILL.md content hash, so an edited skill needs
// re-approval.
type SkillRuntime struct {
	mu        sync.RWMutex
	sessionID string
	// trustedDirs maps a canonical skill dir to the trusted bundle hash.
	trustedDirs map[string]string
	active      map[string]activeSkill
	pending     map[string]pendingSkillActivation
	seq         int
}

// NewSkillRuntime builds the runtime; trusted maps skill directories to the
// complete-bundle hash approved by the user.
func NewSkillRuntime(_ string, sessionID string, trusted map[string]string) *SkillRuntime {
	trustedDirs := make(map[string]string, len(trusted))
	for dir, hash := range trusted {
		if dir = skilldef.CanonicalDir(dir); dir != "" && hash != "" {
			trustedDirs[dir] = hash
		}
	}
	return &SkillRuntime{
		sessionID:   sessionID,
		trustedDirs: trustedDirs, active: map[string]activeSkill{},
		pending: map[string]pendingSkillActivation{},
	}
}

// IsTrusted reports whether a skill's grants may take effect. Personal and
// built-in skills are implicitly trusted; everything else needs a decision
// bound to the current complete bundle hash.
func (r *SkillRuntime) IsTrusted(skill skilldef.Skill) bool {
	if skill.Source == skilldef.SourceUser || skill.Source == skilldef.SourceBuiltin {
		return true
	}
	if r == nil {
		return false
	}
	dir := skill.ResourceRoot()
	r.mu.RLock()
	savedHash, approved := r.trustedDirs[dir]
	r.mu.RUnlock()
	if !approved || savedHash == "" {
		return false
	}
	hash, err := skilldef.BundleHash(skill.ResourceRoot(), skill.ContentHash)
	if err != nil {
		return false
	}
	return savedHash == hash
}

// HasSavedTrust reports a persisted decision without touching the filesystem.
// Callers that actually grant permissions must use IsTrusted, which verifies
// the complete bundle at the point of invocation.
func (r *SkillRuntime) HasSavedTrust(skill skilldef.Skill) bool {
	if skill.Source == skilldef.SourceUser || skill.Source == skilldef.SourceBuiltin {
		return true
	}
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.trustedDirs[skill.ResourceRoot()] != ""
}

func (r *SkillRuntime) trustedSnapshot() map[string]string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return maps.Clone(r.trustedDirs)
}

func (r *SkillRuntime) replaceTrusted(trusted map[string]string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trustedDirs = maps.Clone(trusted)
}

// IsTrustedCommand applies the same authorship rule to custom commands:
// user-dir commands are implicitly trusted, project-dir ones need an explicit
// decision bound to the command file's content hash.
func (r *SkillRuntime) IsTrustedCommand(cmd skilldef.Command) bool {
	return r.isTrustedContent(cmd.Source, cmd.Path, cmd.ContentHash)
}

func (r *SkillRuntime) isTrustedContent(source skilldef.Source, path, hash string) bool {
	if source == skilldef.SourceUser {
		return true
	}
	if r == nil || hash == "" {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.trustedDirs[skilldef.CanonicalDir(path)] == hash
}

func (r *SkillRuntime) Trust(skill skilldef.Skill) (string, error) {
	if skill.Source == skilldef.SourceUser {
		return "", nil
	}
	hash, err := skilldef.BundleHash(skill.ResourceRoot(), skill.ContentHash)
	if err != nil {
		return "", err
	}
	r.trustContent(skill.Source, skill.ResourceRoot(), hash)
	return hash, nil
}

func (r *SkillRuntime) TrustCommand(cmd skilldef.Command) {
	r.trustContent(cmd.Source, cmd.Path, cmd.ContentHash)
}

func (r *SkillRuntime) trustContent(source skilldef.Source, path, hash string) {
	if r == nil || source == skilldef.SourceUser || hash == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trustedDirs[skilldef.CanonicalDir(path)] = hash
}

func (r *SkillRuntime) Untrust(skill skilldef.Skill) {
	r.untrustContent(skill.Source, skill.ResourceRoot())
}

func (r *SkillRuntime) UntrustCommand(cmd skilldef.Command) {
	r.untrustContent(cmd.Source, cmd.Path)
}

func (r *SkillRuntime) untrustContent(source skilldef.Source, path string) {
	if r == nil || source == skilldef.SourceUser {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.trustedDirs, skilldef.CanonicalDir(path))
}

func (r *SkillRuntime) SetSessionID(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessionID = id
}

// Activate records an activation: the prompt is preserved through compaction,
// the skill dir becomes readable while active, and a structured record is
// appended to the session so resume never parses conversation text. Model
// invocations can request deduplication; explicit slash invocations always
// return the body again.
func (r *SkillRuntime) Activate(name, prompt, dir string, deduplicate bool) bool {
	_, activated := r.activate(SessionSkillActivation{Name: name, Prompt: prompt, Dir: skilldef.CanonicalDir(dir)}, deduplicate, true)
	return activated
}

func (r *SkillRuntime) activate(rec SessionSkillActivation, deduplicate, persist bool) (SessionSkillActivation, bool) {
	rec.Dir = skilldef.CanonicalDir(rec.Dir)
	if rec.Marker == "" {
		rec.Marker = newSkillActivationMarker()
	}
	if r == nil {
		return rec, true
	}
	r.mu.Lock()
	if existing, exists := r.active[rec.Name]; exists && deduplicate &&
		existing.prompt == rec.Prompt && existing.dir == rec.Dir &&
		existing.contentHash == rec.ContentHash && existing.source == rec.Source {
		rec.Marker = existing.marker
		r.mu.Unlock()
		return rec, false
	}
	if _, exists := r.active[rec.Name]; !exists && len(r.active) >= maxActiveSkillPrompts {
		r.mu.Unlock()
		return rec, false
	}
	r.seq++
	r.active[rec.Name] = activeSkill{
		prompt: rec.Prompt, marker: rec.Marker, invocation: rec.Invocation, dir: rec.Dir,
		contentHash: rec.ContentHash, source: rec.Source, feedback: rec.Feedback, seq: r.seq,
	}
	sessionID := r.sessionID
	r.mu.Unlock()
	if persist {
		appendSkillActivation(sessionID, rec)
	}
	return rec, true
}

// activatePending exposes an explicit skill to the pending model request, but
// delays session persistence until the provider accepts that request.
func (r *SkillRuntime) activatePending(rec SessionSkillActivation) (SessionSkillActivation, bool) {
	rec.Dir = skilldef.CanonicalDir(rec.Dir)
	if rec.Marker == "" {
		rec.Marker = newSkillActivationMarker()
	}
	if r == nil {
		return rec, true
	}
	r.mu.Lock()
	pending := pendingSkillActivation{record: rec}
	pending.previous, pending.hadPrevious = r.active[rec.Name]
	if !pending.hadPrevious && len(r.active) >= maxActiveSkillPrompts {
		r.mu.Unlock()
		return rec, false
	}
	r.seq++
	r.active[rec.Name] = activeSkill{
		prompt: rec.Prompt, marker: rec.Marker, invocation: rec.Invocation, dir: rec.Dir,
		contentHash: rec.ContentHash, source: rec.Source, feedback: rec.Feedback, seq: r.seq,
	}
	r.pending[rec.Marker] = pending
	r.mu.Unlock()
	return rec, true
}

// readmitPending stages an explicit invocation again after compaction for its retried request.
func (r *SkillRuntime) readmitPending(rec SessionSkillActivation) (SessionSkillActivation, error) {
	rec, admitted := r.activatePending(rec)
	if !admitted {
		return rec, errors.New("skill activation limit reached while retrying; clear the session or disable an active skill before invoking another")
	}
	return rec, nil
}

// expandPendingEnvelope rewrites the pending activation whose envelope reads
// from so that it reads to instead, keeping its marker suffix.
func (r *SkillRuntime) expandPendingEnvelope(from, to string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for marker, pending := range r.pending {
		if skillActivationEnvelope(pending.record) != from {
			continue
		}
		prompt, ok := strings.CutSuffix(to, strings.TrimPrefix(from, pending.record.Prompt))
		if !ok {
			return
		}
		pending.record.Prompt = prompt
		r.pending[marker] = pending
		if active, ok := r.active[pending.record.Name]; ok && active.marker == marker {
			active.prompt = prompt
			r.active[pending.record.Name] = active
		}
		return
	}
}

// CommitActivation persists a pending explicit activation after its request
// has been accepted. The caller appends the authenticated user message next;
// this ordering makes a crash leave only an inert orphan record. It returns
// the authoritative feedback exactly once.
func (r *SkillRuntime) CommitActivation(marker string) string {
	if r == nil || marker == "" {
		return ""
	}
	r.mu.Lock()
	pending, ok := r.pending[marker]
	if !ok {
		r.mu.Unlock()
		return ""
	}
	delete(r.pending, marker)
	sessionID := r.sessionID
	r.mu.Unlock()
	appendSkillActivation(sessionID, pending.record)
	return pending.record.Feedback
}

// RollbackActivation restores the exact activation state from before a pending
// explicit invocation when its request never reached the provider.
func (r *SkillRuntime) RollbackActivation(marker string) bool {
	if r == nil || marker == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	pending, ok := r.pending[marker]
	if !ok {
		return false
	}
	delete(r.pending, marker)
	if current, exists := r.active[pending.record.Name]; exists && current.marker == marker {
		if pending.hadPrevious {
			r.active[pending.record.Name] = pending.previous
		} else {
			delete(r.active, pending.record.Name)
		}
	}
	return true
}

// ActivePrompts returns the active skill prompts in activation order, oldest
// first, so compaction preserves the most recent ones under a budget.
func (r *SkillRuntime) ActivePrompts() []string {
	records := r.ActiveRecords()
	out := make([]string, len(records))
	for i, rec := range records {
		out[i] = rec.Prompt
	}
	return out
}

// ActiveRecords returns the active skills as session activation records in
// activation order, oldest first; compaction re-appends them after its marker
// so the on-disk activation log stays bounded to the live set.
func (r *SkillRuntime) ActiveRecords() []SessionSkillActivation {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	type namedSkill struct {
		name string
		activeSkill
	}
	ordered := make([]namedSkill, 0, len(r.active))
	for name, a := range r.active {
		ordered = append(ordered, namedSkill{name, a})
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].seq < ordered[j].seq })
	out := make([]SessionSkillActivation, len(ordered))
	for i, a := range ordered {
		out[i] = SessionSkillActivation{
			Name: a.name, Prompt: a.prompt, Marker: a.marker, Invocation: a.invocation, Dir: a.dir,
			ContentHash: a.contentHash, Source: a.source, Feedback: a.feedback,
		}
	}
	return out
}

func (r *SkillRuntime) IsActive(name string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.active[name]
	return ok
}

func (r *SkillRuntime) CanActivate(name string) bool {
	if r == nil {
		return true
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, alreadyActive := r.active[name]
	return alreadyActive || len(r.active) < maxActiveSkillPrompts
}

// ResourceRootForRead returns the most specific active canonical skill root
// containing path. ReadFile uses the root itself for a traversal-resistant
// open, not only as a pre-open string check.
func (r *SkillRuntime) ResourceRootForRead(path string) (string, bool) {
	if r == nil {
		return "", false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	root := ""
	for _, a := range r.active {
		if a.dir != "" && (path == a.dir || strings.HasPrefix(path, a.dir+string(filepath.Separator))) &&
			len(a.dir) > len(root) {
			root = a.dir
		}
	}
	return root, root != ""
}

// Deactivate drops the named activations: their prompts are no longer present
// in the model context (e.g. omitted by compaction), so "active" would lie and
// block the Skill tool from re-injecting them.
func (r *SkillRuntime) Deactivate(names ...string) {
	if r == nil || len(names) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range names {
		delete(r.active, name)
		for marker, pending := range r.pending {
			if pending.record.Name == name {
				delete(r.pending, marker)
			}
		}
	}
}

func (r *SkillRuntime) ResetActive() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active = map[string]activeSkill{}
	r.pending = map[string]pendingSkillActivation{}
}

// Reconcile removes activations whose current discovery winner disappeared,
// changed identity, or was explicitly disabled.
func (r *SkillRuntime) Reconcile(skills map[string]skilldef.Skill) []string {
	if r == nil {
		return nil
	}
	var removed []string
	for _, rec := range r.ActiveRecords() {
		skill, ok := skills[rec.Name]
		if !ok || skill.Disabled || !sameSkillIdentity(rec, skill) {
			removed = append(removed, rec.Name)
		}
	}
	r.DeactivateAndForget(removed...)
	return removed
}

// DeactivateAndForget removes active state and appends a tombstone so a later
// resume cannot resurrect an activation that was disabled, removed, or changed.
func (r *SkillRuntime) DeactivateAndForget(names ...string) {
	if r == nil || len(names) == 0 {
		return
	}
	r.Deactivate(names...)
	r.mu.RLock()
	sessionID := r.sessionID
	r.mu.RUnlock()
	for _, name := range names {
		appendSkillActivation(sessionID, SessionSkillActivation{Name: name})
	}
}

// RestoreActive rebuilds activation state from the session's structured
// activation records. A record whose marker is absent from messages is dropped:
// the activation was persisted but its turn never landed (interrupt before
// acceptance), so "active" would block re-injection. Resource access is restored
// only when the currently resolved skill has the recorded identity.
func (r *SkillRuntime) RestoreActive(records []SessionSkillActivation, skills map[string]skilldef.Skill, messages []ChatMessageAlias) {
	if r == nil {
		return
	}
	r.ResetActive()
	present := func(rec SessionSkillActivation) bool {
		if rec.Marker == "" {
			return false
		}
		for _, m := range messages {
			if messageHasSkillActivation(m, rec) {
				return true
			}
		}
		return false
	}
	for _, rec := range records {
		if rec.Prompt == "" || !skilldef.ValidName(rec.Name) || !present(rec) {
			continue
		}
		s, ok := skills[rec.Name]
		if !ok || s.Disabled || !sameSkillIdentity(rec, s) {
			continue
		}
		restored := SessionSkillActivation{
			Name: rec.Name, Prompt: rec.Prompt, Marker: rec.Marker, Invocation: rec.Invocation,
			Dir: s.ResourceRoot(), ContentHash: s.ContentHash, Source: s.Source,
		}
		_, _ = r.activate(restored, false, false)
	}
}

func sameSkillIdentity(rec SessionSkillActivation, skill skilldef.Skill) bool {
	if rec.ContentHash == "" || rec.Source == "" || rec.Source != skill.Source ||
		rec.ContentHash != skill.ContentHash {
		return false
	}
	// A built-in skill has no directory, so its content hash and source are the
	// whole identity; disk skills must still match the directory they came from.
	if skill.Source == skilldef.SourceBuiltin {
		return rec.Dir == "" && skill.Dir == ""
	}
	return rec.Dir != "" && skill.Dir != "" &&
		skilldef.CanonicalDir(rec.Dir) == skill.ResourceRoot()
}
