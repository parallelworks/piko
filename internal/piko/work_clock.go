package piko

import (
	"cmp"
	"context"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/piko/serverapi"
	"github.com/rs/zerolog"
)

const slowestToolsShown = 5

type workClock struct {
	mu         sync.Mutex
	now        func() time.Time
	last       time.Time
	sessionID  string
	agents     map[string]*agentWork
	ai         time.Duration
	tools      time.Duration
	waiting    time.Duration
	byTool     map[string]toolWork
	incomplete bool
}

type toolWork struct {
	time  time.Duration
	calls int
}

type agentWork struct {
	turns     int
	approvals int
	calls     map[*workCall]struct{}
}

type workCall struct {
	clock     *workClock
	name      string
	inference int
	delegated int
}

type workState int

const (
	workIdle workState = iota
	workAI
	workTools
	workWaiting
	workDelegated
)

type SessionWorkTime struct {
	SessionID  string                  `json:"session_id"`
	AIMs       int64                   `json:"ai_ms"`
	ToolsMs    int64                   `json:"tools_ms"`
	WaitingMs  int64                   `json:"waiting_ms"`
	Tools      map[string]ToolWorkTime `json:"tools,omitempty"`
	Incomplete bool                    `json:"incomplete,omitempty"`
}

type ToolWorkTime struct {
	Ms    int64 `json:"ms"`
	Calls int   `json:"calls"`
}

func (c *workClock) reset(sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessionID = sessionID
	c.agents, c.byTool = nil, nil
	c.ai, c.tools, c.waiting = 0, 0, 0
	c.incomplete = false
}

func (c *workClock) restore(session *Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved := session.workTime
	if saved == nil {
		c.incomplete = session.UsageVersion == 0 || len(session.usageRecords) > 0
		return
	}
	c.ai = time.Duration(saved.AIMs) * time.Millisecond
	c.tools = time.Duration(saved.ToolsMs) * time.Millisecond
	c.waiting = time.Duration(saved.WaitingMs) * time.Millisecond
	c.incomplete = saved.Incomplete
	c.byTool = make(map[string]toolWork, len(saved.Tools))
	for name, tool := range saved.Tools {
		c.byTool[name] = toolWork{time: time.Duration(tool.Ms) * time.Millisecond, calls: tool.Calls}
	}
}

func (c *workClock) agentLocked(id string) *agentWork {
	agent := c.agents[id]
	if agent == nil {
		if c.agents == nil {
			c.agents = map[string]*agentWork{}
		}
		agent = &agentWork{calls: map[*workCall]struct{}{}}
		c.agents[id] = agent
	}
	return agent
}

func (c *workClock) change(apply func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.advanceLocked()
	apply()
}

func (c *workClock) beginTurn(id string) (end func(context.Context)) {
	var agent *agentWork
	c.change(func() {
		agent = c.agentLocked(id)
		agent.turns++
	})
	return func(ctx context.Context) {
		c.change(func() {
			agent.turns--
			if c.agents[id] == agent {
				c.saveLocked(ctx)
			}
		})
	}
}

func (c *workClock) beginApproval(id string) (end func()) {
	var agent *agentWork
	c.change(func() {
		agent = c.agentLocked(id)
		agent.approvals++
	})
	return func() { c.change(func() { agent.approvals-- }) }
}

func (c *workClock) beginCall(id, name string) (call *workCall, end func()) {
	call = &workCall{clock: c, name: name}
	var agent *agentWork
	c.change(func() {
		agent = c.agentLocked(id)
		agent.calls[call] = struct{}{}
		if name == "" {
			return
		}
		if c.byTool == nil {
			c.byTool = map[string]toolWork{}
		}
		tool := c.byTool[name]
		tool.calls++
		c.byTool[name] = tool
	})
	return call, func() { c.change(func() { delete(agent.calls, call) }) }
}

type workCallKey struct{}

func withWorkCall(ctx context.Context, call *workCall) context.Context {
	return context.WithValue(ctx, workCallKey{}, call)
}

func (a *Agent) timeAsTools(ctx context.Context) (context.Context, func()) {
	if call, _ := ctx.Value(workCallKey{}).(*workCall); call != nil {
		return ctx, func() {}
	}
	call, end := a.workClock().beginCall(a.taskId, "")
	return withWorkCall(ctx, call), end
}

func timeAsInference(ctx context.Context) (end func()) {
	return timeCallAs(ctx, func(call *workCall) *int { return &call.inference })
}

func timeAsDelegated(ctx context.Context) (end func()) {
	return timeCallAs(ctx, func(call *workCall) *int { return &call.delegated })
}

func timeCallAs(ctx context.Context, counter func(*workCall) *int) (end func()) {
	call, _ := ctx.Value(workCallKey{}).(*workCall)
	if call == nil {
		return func() {}
	}
	call.clock.change(func() { *counter(call)++ })
	return func() { call.clock.change(func() { *counter(call)-- }) }
}

func (w *agentWork) state() (workState, []string) {
	if w.turns == 0 {
		return workIdle, nil
	}
	if w.approvals > 0 {
		return workWaiting, nil
	}
	var running []string
	tools, inference, delegated := false, false, false
	for call := range w.calls {
		switch {
		case call.inference > 0:
			inference = true
		case call.delegated > 0:
			delegated = true
		default:
			tools = true
			if call.name != "" {
				running = append(running, call.name)
			}
		}
	}
	switch {
	case tools:
		return workTools, running
	case delegated && !inference:
		return workDelegated, nil
	default:
		return workAI, nil
	}
}

func (c *workClock) advanceLocked() {
	now := time.Now()
	if c.now != nil {
		now = c.now()
	}
	elapsed := now.Sub(c.last)
	c.last = now
	if elapsed <= 0 {
		return
	}
	inferring, waiting, delegated := 0, false, false
	var usingTools [][]string
	for _, agent := range c.agents {
		switch state, running := agent.state(); state {
		case workAI:
			inferring++
		case workTools:
			usingTools = append(usingTools, running)
		case workWaiting:
			waiting = true
		case workDelegated:
			delegated = true
		}
	}
	working := inferring + len(usingTools)
	switch {
	case working > 0:
		tools := elapsed * time.Duration(len(usingTools)) / time.Duration(working)
		c.tools += tools
		c.ai += elapsed - tools
		for _, running := range usingTools {
			for _, name := range running {
				tool := c.byTool[name]
				tool.time += elapsed / time.Duration(working*len(running))
				c.byTool[name] = tool
			}
		}
	case waiting:
		c.waiting += elapsed
	case delegated:
		c.tools += elapsed
	}
}

func (c *workClock) saveLocked(ctx context.Context) {
	if c.sessionID == "" {
		return
	}
	record := SessionWorkTime{
		SessionID: c.sessionID, AIMs: c.ai.Milliseconds(), ToolsMs: c.tools.Milliseconds(), WaitingMs: c.waiting.Milliseconds(),
		Tools: make(map[string]ToolWorkTime, len(c.byTool)), Incomplete: c.incomplete,
	}
	for name, tool := range c.byTool {
		record.Tools[name] = ToolWorkTime{Ms: tool.time.Milliseconds(), Calls: tool.calls}
	}
	path, err := sessionFilePath(c.sessionID)
	if err == nil {
		if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
			return
		}
		err = appendJSONL(path, SessionMessage{Type: "work_time", WorkTime: &record, Timestamp: time.Now()})
	}
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Str("session", c.sessionID).Msg("Could not save the session's time breakdown")
	}
}

func (c *workClock) report() *serverapi.SessionTime {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.advanceLocked()
	if c.ai+c.tools+c.waiting == 0 && !c.incomplete {
		return nil
	}
	report := &serverapi.SessionTime{
		AiMs: c.ai.Milliseconds(), ToolsMs: c.tools.Milliseconds(), WaitingMs: c.waiting.Milliseconds(), Incomplete: c.incomplete,
	}
	for name, tool := range c.byTool {
		if ms := tool.time.Milliseconds(); ms > 0 {
			report.SlowestTools = append(report.SlowestTools, serverapi.ToolTime{Name: name, DurationMs: ms, Calls: tool.calls})
		}
	}
	slices.SortFunc(report.SlowestTools, func(a, b serverapi.ToolTime) int {
		return cmp.Or(cmp.Compare(b.DurationMs, a.DurationMs), cmp.Compare(a.Name, b.Name))
	})
	report.SlowestTools = report.SlowestTools[:min(len(report.SlowestTools), slowestToolsShown)]
	return report
}

func (a *Agent) workClock() *workClock {
	return &a.subagentRoot().sessionClock
}
