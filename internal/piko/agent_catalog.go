package piko

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/settings"
	"golang.org/x/sync/singleflight"
)

const (
	changedAgentDefReason = "runs an agent definition added or changed since this session started"
	changedAgentDefDenied = "running an agent definition added or changed since this session started"
)

// agentCatalog owns a session's subagent types and the project definition contents the user approved.
type agentCatalog struct {
	adhoc map[string]agentdef.Def
	fixed bool

	asking        singleflight.Group // spawns waiting on the same content share one question and its answer
	mu            sync.Mutex
	folder        string // where project definitions are read; "" while the workspace has files nobody approved
	launch        string // folder as decided at launch, which leaving a worktree returns to
	stamp         string
	scan          agentdef.Scan
	defs          map[string]agentdef.Def
	version       int
	approved      map[string]bool
	announced     map[string]bool
	listedVersion int
	listedTypes   map[string]agentdef.Def
	listedPending []string
}

type agentEntry struct {
	def     agentdef.Def
	source  agentdef.Source // set only for a project definition
	pending bool
}

// plainAgentName admits the names a definition nobody approved may show the model, so its file can't write prose into the prompt.
var plainAgentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`).MatchString

// newAgentCatalog reads project definitions from the workspace of files, approved where the user approved those.
func newAgentCatalog(files *settings.Snapshot, adhoc map[string]agentdef.Def) *agentCatalog {
	c := &agentCatalog{adhoc: adhoc, approved: map[string]bool{}, announced: map[string]bool{}}
	c.read(files)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.launch = c.folder
	c.listLocked()
	return c
}

func staticAgentCatalog(defs map[string]agentdef.Def) *agentCatalog {
	c := &agentCatalog{fixed: true, defs: agentdef.WithBuiltIn(defs)}
	c.listLocked()
	return c
}

// follow reads project definitions from the worktree of files when it has its own, or else returns to the launch checkout's, approved as at launch.
func (c *agentCatalog) follow(own bool, files *settings.Snapshot) {
	if c.fixed {
		return
	}
	if own {
		c.read(files)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.folder = c.launch
	c.refreshLocked()
}

func (c *agentCatalog) read(files *settings.Snapshot) {
	folder := files.Workspace()
	if files.Unapproved() {
		folder = ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.folder = folder
	c.refreshLocked()
	if !files.Approved() {
		return
	}
	for _, src := range c.scan.Project {
		// One edited since waits for an approval of its own.
		if files.Covers(src.Path, []byte(src.Text)) && !c.approved[src.Key()] {
			c.approved[src.Key()] = true
			c.version++
		}
	}
}

// refreshLocked rereads the files only when one was added, removed, resized or touched.
func (c *agentCatalog) refreshLocked() {
	if c.fixed {
		return
	}
	files, overflowed := agentdef.Files(c.folder)
	stamp := agentDefStamp(files, overflowed)
	if c.defs != nil && stamp == c.stamp {
		return
	}
	c.stamp, c.scan = stamp, agentdef.Read(files, overflowed)
	custom := maps.Clone(c.scan.Defs)
	maps.Copy(custom, c.adhoc)
	c.defs = agentdef.WithBuiltIn(custom)
	c.version++
}

func agentDefStamp(files []agentdef.File, overflowed []string) string {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00%d\x00", f.Path, f.Info.Size(), f.Info.ModTime().UnixNano(), f.Info.Mode())
	}
	for _, dir := range overflowed {
		fmt.Fprintf(h, "overflowed\x00%s\x00", dir)
	}
	return string(h.Sum(nil))
}

// A pending project definition still shadows a same-named user or built-in type, so an override is seen when used.
func (c *agentCatalog) entryLocked(def agentdef.Def) agentEntry {
	e := agentEntry{def: def}
	if src, ok := c.scan.Project[def.Name]; ok && src.Path == def.Source {
		e.source, e.pending = src, !c.approved[src.Key()]
	}
	return e
}

// lookup reads the files first, so a spawn uses what they hold now; a nil catalog has no types.
func (c *agentCatalog) lookup(name string) (agentEntry, bool) {
	if c == nil {
		return agentEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshLocked()
	def, ok := c.defs[name]
	if !ok {
		return agentEntry{}, false
	}
	return c.entryLocked(def), true
}

func (c *agentCatalog) typeNames() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshLocked()
	var names []string
	for name, def := range c.defs {
		if !c.entryLocked(def).pending || plainAgentName(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// errAskerStopped ends a question whose asking spawn stopped before anyone answered it, so the spawns still waiting ask again.
var errAskerStopped = errors.New("the spawn asking to run this agent definition stopped")

// approve records only the approved content, so a later edit is pending again.
func (c *agentCatalog) approve(ctx context.Context, e agentEntry, ask func() (string, error)) (string, error) {
	key := e.source.Key()
	// The question may be another spawn's, whose answer this one waits for too.
	defer turnstop.HoldStall(ctx)()
	for {
		answer := c.asking.DoChan(key, func() (any, error) {
			c.mu.Lock()
			done := c.approved[key]
			c.mu.Unlock()
			if done {
				return "", nil
			}
			deny, err := ask()
			if deny == "" && err == nil {
				c.mu.Lock()
				c.approved[key] = true
				c.version++
				c.mu.Unlock()
				return "", nil
			}
			if ctx.Err() != nil {
				return "", errAskerStopped
			}
			return deny, err
		})
		select {
		case r := <-answer:
			if !errors.Is(r.Err, errAskerStopped) {
				deny, _ := r.Val.(string)
				return deny, r.Err
			}
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (c *agentCatalog) listed() (map[string]agentdef.Def, []string) {
	if c == nil {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listedTypes, c.listedPending
}

func (c *agentCatalog) listLocked() bool {
	if c.listedTypes != nil && c.listedVersion == c.version {
		return false
	}
	types := map[string]agentdef.Def{}
	var pending []string
	for name, def := range c.defs {
		switch {
		case !c.entryLocked(def).pending:
			types[name] = def
		case plainAgentName(name):
			pending = append(pending, name)
		}
	}
	slices.Sort(pending)
	c.listedTypes, c.listedPending, c.listedVersion = types, pending, c.version
	return true
}

// publish runs only at a root turn start: a tool catalog that moves mid-turn restarts a Claude conversation.
func (c *agentCatalog) publish() (bool, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshLocked()
	changed := c.listLocked()
	var notices, unapproved []string
	for _, dir := range c.scan.Overflowed {
		if !c.announced[dir] {
			c.announced[dir] = true
			notices = append(notices, agentdef.OverflowedWarning(promptLine(dir)))
		}
	}
	for _, src := range c.scan.Broken {
		if !c.announced[src.Key()] {
			c.announced[src.Key()] = true
			notices = append(notices, agentdef.BrokenWarning(promptLine(src.Path)))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.defs)) {
		e := c.entryLocked(c.defs[name])
		if !e.pending || c.announced[e.source.Key()] {
			continue
		}
		c.announced[e.source.Key()] = true
		path := e.source.Path
		if rel, err := filepath.Rel(c.folder, path); err == nil {
			path = rel
		}
		unapproved = append(unapproved, promptLine(name)+" ("+promptLine(path)+")")
	}
	if len(unapproved) > 0 {
		notices = append(notices, "Repository agents not approved yet ask before they first run: "+strings.Join(unapproved, ", ")+".")
	}
	return changed, notices
}

// approveAgentType asks before a spawn runs a project definition nobody approved, the way a config-file edit asks.
func (a *Agent) approveAgentType(ctx context.Context, name string) error {
	e, ok := a.agents.lookup(name)
	if !ok || !e.pending {
		return nil
	}
	// A command the web sent carries its origin in ctx, but the question reads the engine's.
	if remote, _ := a.preloadOrigin(ctx); remote {
		a.engine.SetRemoteTurn(true)
	}
	args, err := json.Marshal(map[string]string{"subagent_type": name, "path": e.source.Path, "definition": e.source.Text})
	if err != nil {
		return err
	}
	tools := a.currentTools()
	deny, err := a.agents.approve(ctx, e, func() (string, error) {
		return tools.access.authorizeProtected(ctx, "Task", args, tools.workspace, e.source.Path, changedAgentDefReason, changedAgentDefDenied)
	})
	if deny != "" {
		return errors.New(strings.TrimPrefix(deny, "Error: "))
	}
	return err
}
