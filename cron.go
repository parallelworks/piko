package code

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

const maxCronJobs = 50
const cronExpiry = 7 * 24 * time.Hour

// selfPacedID is the schedule id of a self-paced loop's wakeup, which no fixed task's 8-hex id can be.
const selfPacedID = "self-paced"

const scheduledRunProperty = "pw_scheduled_run"

// scheduledTextProperty keeps what a schedule sent when its turn expanded it, as a skill or /loop: the stored prompt no longer reads that way.
const scheduledTextProperty = "pw_scheduled_text"

type scheduledTurnKey struct{}

// scheduledTurn is the schedule a turn runs for; sent is what it sent, set only when the turn expands it.
type scheduledTurn struct{ id, sent string }

func withScheduledTurn(ctx context.Context, id, sent string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, scheduledTurnKey{}, scheduledTurn{id: id, sent: sent})
}

// scheduledPrompt is the schedule that sent the main session's prompt for ctx's turn; zero for a person's.
func (a *Agent) scheduledPrompt(ctx context.Context) scheduledTurn {
	if a.parentRoot != nil {
		return scheduledTurn{}
	}
	t, _ := ctx.Value(scheduledTurnKey{}).(scheduledTurn)
	return t
}

// markScheduledPrompt records which schedule sent the main session's prompt, and what it sent, so a reload draws it as the windows did.
func (a *Agent) markScheduledPrompt(ctx context.Context, message *parallelworks.ChatMessage) {
	t := a.scheduledPrompt(ctx)
	if t.id == "" {
		return
	}
	setMessageProperty(message, scheduledRunProperty, t.id)
	if t.sent != "" {
		setMessageProperty(message, scheduledTextProperty, t.sent)
	}
}

func messageScheduledRun(message parallelworks.ChatMessage) *serverapi.ScheduledRun {
	id, _ := message.AdditionalProperties[scheduledRunProperty].(string)
	return scheduledRun(id)
}

func messageScheduledText(message parallelworks.ChatMessage) string {
	text, _ := message.AdditionalProperties[scheduledTextProperty].(string)
	return text
}

// scheduledRun is how the wire names a schedule id; nil for a prompt a person sent.
func scheduledRun(id string) *serverapi.ScheduledRun {
	switch id {
	case "":
		return nil
	case selfPacedID:
		return &serverapi.ScheduledRun{}
	}
	return &serverapi.ScheduledRun{TaskId: id}
}

func cronDisabled() bool { return env.CronDisabled() }

func cronJitter(id string, recurring bool, scheduled, following time.Time) time.Duration {
	sum := sha256.Sum256([]byte(id))
	value := binary.BigEndian.Uint64(sum[:8])
	if !recurring {
		if scheduled.Minute() != 0 && scheduled.Minute() != 30 {
			return 0
		}
		return -time.Duration(value%91) * time.Second
	}
	maximum := 30 * time.Minute
	if !following.IsZero() {
		interval := following.Sub(scheduled)
		if interval > 0 && interval < time.Hour {
			maximum = interval / 2
		}
	}
	return time.Duration(value % uint64(maximum+1))
}

type SessionCron struct {
	ID         string    `json:"id"`
	Expression string    `json:"expression"`
	Prompt     string    `json:"prompt"`
	Recurring  bool      `json:"recurring"`
	Remote     bool      `json:"remote,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at,omitzero"`
	Next       time.Time `json:"next"`
}

type cronField struct {
	any    bool
	values map[int]bool
}
type cronSchedule struct{ minute, hour, dom, month, dow cronField }

func parseCron(expr string) (cronSchedule, error) {
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return cronSchedule{}, errors.New("cron expression must have exactly five fields: minute hour day-of-month month day-of-week")
	}
	bounds := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	fields := make([]cronField, 5)
	for i, p := range parts {
		f, err := parseCronField(p, bounds[i][0], bounds[i][1], i == 4)
		if err != nil {
			return cronSchedule{}, fmt.Errorf("invalid cron field %q: %w", p, err)
		}
		fields[i] = f
	}
	return cronSchedule{fields[0], fields[1], fields[2], fields[3], fields[4]}, nil
}

func parseCronField(text string, min, max int, sunday bool) (cronField, error) {
	f := cronField{any: text == "*", values: map[int]bool{}}
	if text == "" {
		return f, errors.New("empty field")
	}
	for item := range strings.SplitSeq(text, ",") {
		if item == "" {
			return f, errors.New("empty list item")
		}
		base, stepText, stepped := strings.Cut(item, "/")
		step := 1
		if stepped {
			if strings.Contains(stepText, "/") || stepText == "" {
				return f, errors.New("invalid step")
			}
			var err error
			step, err = strconv.Atoi(stepText)
			if err != nil || step <= 0 {
				return f, errors.New("step must be a positive integer")
			}
		}
		lo, hi := min, max
		switch {
		case base == "*":
		case strings.Contains(base, "-"):
			a, b, ok := strings.Cut(base, "-")
			if !ok || strings.Contains(b, "-") {
				return f, errors.New("invalid range")
			}
			var err error
			lo, err = strconv.Atoi(a)
			if err != nil {
				return f, errors.New("values must be integers")
			}
			hi, err = strconv.Atoi(b)
			if err != nil {
				return f, errors.New("values must be integers")
			}
			if lo > hi {
				return f, errors.New("range start exceeds end")
			}
		default:
			if stepped {
				return f, errors.New("steps require a wildcard or range")
			}
			v, err := strconv.Atoi(base)
			if err != nil {
				return f, errors.New("values must be integers")
			}
			lo, hi = v, v
		}
		if lo < min || hi > max {
			return f, fmt.Errorf("value must be between %d and %d", min, max)
		}
		for v := lo; v <= hi; v += step {
			if sunday && v == 7 {
				f.values[0] = true
			} else {
				f.values[v] = true
			}
		}
	}
	return f, nil
}

func (s cronSchedule) matches(t time.Time) bool {
	dom, dow := s.dom.values[t.Day()], s.dow.values[int(t.Weekday())]
	day := dom || dow
	if s.dom.any {
		day = dow
	}
	if s.dow.any {
		day = dom
	}
	if s.dom.any && s.dow.any {
		day = true
	}
	return s.minute.values[t.Minute()] && s.hour.values[t.Hour()] && s.month.values[int(t.Month())] && day
}
func (s cronSchedule) next(after time.Time) time.Time {
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(8, 0, 0)
	for !t.After(limit) {
		if s.matches(t) {
			return t
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}
}

type scheduleManager struct {
	mu              sync.Mutex
	jobs            map[string]SessionCron
	self            *selfPacedWake
	owner           *liveSession
	now             func() time.Time
	wake            chan struct{}
	pending         map[string]bool
	persistOverride func([]SessionCron) error
	dirty           bool
}
type selfPacedWake struct {
	Prompt  string
	Next    time.Time
	Omitted int
	Remote  bool
}

func newScheduleManager(now func() time.Time) *scheduleManager {
	if now == nil {
		now = time.Now
	}
	return &scheduleManager{jobs: map[string]SessionCron{}, now: now, wake: make(chan struct{}, 1), pending: map[string]bool{}}
}
func (m *scheduleManager) bind(ls *liveSession, saved []SessionCron) {
	m.mu.Lock()
	m.owner = ls
	now := m.now()
	if cronDisabled() {
		m.mu.Unlock()
		return
	}
	for _, j := range saved {
		if j.Recurring {
			if !j.ExpiresAt.After(now) {
				continue
			}
		} else if !j.Next.After(now) {
			continue
		}
		s, err := parseCron(j.Expression)
		if err != nil {
			continue
		}
		// Runs missed while nothing hosted the session (archived, unloaded or the
		// daemon down) are skipped, not fired the moment it is opened again.
		if j.Recurring && !j.Next.After(now) {
			nominal := s.next(now)
			j.Next = nominal.Add(cronJitter(j.ID, true, nominal, s.next(nominal)))
		}
		m.jobs[j.ID] = j
	}
	m.mu.Unlock()
	go m.run(ls.ctx)
}
func (m *scheduleManager) run(ctx context.Context) {
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			m.tick()
		case <-m.wake:
			m.tick()
		}
	}
}
func (m *scheduleManager) tick() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cronDisabled() {
		return
	}
	if m.dirty {
		if err := m.persistLocked(); err != nil {
			return
		}
		m.dirty = false
	}
	now := m.now()
	for id, j := range m.jobs {
		if j.Recurring && !j.ExpiresAt.After(now) {
			delete(m.jobs, id)
			delete(m.pending, id)
			if err := m.persistLocked(); err != nil {
				m.dirty = true
				return
			}
			continue
		}
		if j.Next.After(now) || m.pending[id] || m.owner == nil {
			continue
		}
		m.pending[id] = true
		if !m.owner.enqueueScheduled(id, j.Prompt, j.Remote) {
			delete(m.pending, id)
		}
	}
	if m.self != nil && !m.self.Next.IsZero() && !m.self.Next.After(now) && !m.pending[selfPacedID] && m.owner != nil {
		m.pending[selfPacedID] = true
		if m.owner.enqueueScheduled(selfPacedID, m.self.Prompt, m.self.Remote) {
			m.self.Next = time.Time{}
		} else {
			delete(m.pending, selfPacedID)
		}
	}
}
func cronID() string { var b [4]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func (m *scheduleManager) create(expr, prompt string, recurring bool) (SessionCron, error) {
	if cronDisabled() {
		return SessionCron{}, errors.New("scheduled tasks are disabled")
	}
	if strings.TrimSpace(prompt) == "" {
		return SessionCron{}, errors.New("prompt is required")
	}
	s, err := parseCron(expr)
	if err != nil {
		return SessionCron{}, err
	}
	// Scanning for the next occurrence walks up to eight years a minute at a
	// time, so it stays outside the lock: a task the model can ask for and that
	// never matches must not stall the tick loop.
	now := m.now()
	nominal := s.next(now)
	if nominal.IsZero() {
		return SessionCron{}, errors.New("cron expression has no future occurrence")
	}
	following := time.Time{}
	if recurring {
		following = s.next(nominal)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.jobs) >= maxCronJobs {
		return SessionCron{}, fmt.Errorf("scheduled task limit (%d) reached", maxCronJobs)
	}
	id := cronID()
	next := nominal.Add(cronJitter(id, recurring, nominal, following))
	if next.Before(nominal) && next.Before(now) {
		next = nominal
	}
	j := SessionCron{ID: id, Expression: strings.Join(strings.Fields(expr), " "), Prompt: prompt, Recurring: recurring, CreatedAt: now, Next: next}
	if m.owner != nil && m.owner.agent != nil && m.owner.agent.engine != nil {
		j.Remote = m.owner.agent.engine.RemoteTurn()
	}
	if recurring {
		j.ExpiresAt = now.Add(cronExpiry)
	}
	m.jobs[j.ID] = j
	if err := m.persistLocked(); err != nil {
		delete(m.jobs, j.ID)
		return SessionCron{}, err
	}
	return j, nil
}
func (m *scheduleManager) list() ([]SessionCron, *selfPacedWake) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SessionCron, 0, len(m.jobs))
	for _, j := range m.jobs {
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Next.Before(out[j].Next) })
	var self *selfPacedWake
	if m.self != nil {
		v := *m.self
		self = &v
	}
	return out, self
}
func (m *scheduleManager) delete(id string) bool {
	m.mu.Lock()
	job, ok := m.jobs[id]
	if ok {
		delete(m.jobs, id)
		if err := m.persistLocked(); err != nil {
			m.jobs[id] = job
			ok = false
		}
	}
	owner := m.owner
	m.mu.Unlock()
	if ok && owner != nil {
		owner.cancelScheduled(id)
	}
	return ok
}
func (m *scheduleManager) release(id string) {
	m.mu.Lock()
	delete(m.pending, id)
	m.mu.Unlock()
}

func (m *scheduleManager) complete(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.pending, id)
	if id == selfPacedID {
		if m.self != nil && m.self.Next.IsZero() {
			if m.self.Omitted == 0 {
				m.self.Omitted = 1
				m.self.Next = m.now().Add(20 * time.Minute)
			} else {
				m.self = nil
			}
		}
		return
	}
	j, ok := m.jobs[id]
	if !ok {
		return
	}
	if !j.Recurring || !j.ExpiresAt.After(m.now()) {
		delete(m.jobs, id)
	} else {
		s, err := parseCron(j.Expression)
		if err != nil {
			delete(m.jobs, id)
		} else {
			nominal := s.next(m.now())
			j.Next = nominal.Add(cronJitter(j.ID, true, nominal, s.next(nominal)))
			m.jobs[id] = j
		}
	}
	if err := m.persistLocked(); err != nil {
		m.dirty = true
	}
}

// restoreSelf resumes a self-paced loop the session ran before it was unloaded.
func (m *scheduleManager) restoreSelf(self *selfPacedWake) {
	if self == nil || cronDisabled() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.self == nil {
		restored := *self
		m.self = &restored
	}
}

// unbind stops the manager acting for its session, waiting out a tick in
// flight, so it never writes a transcript another daemon has taken over.
func (m *scheduleManager) unbind() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.owner = nil
}

func (m *scheduleManager) active() bool {
	if cronDisabled() {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.jobs) > 0 || m.self != nil
}

func (m *scheduleManager) cancelSelf() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.self == nil {
		return false
	}
	m.self = nil
	delete(m.pending, selfPacedID)
	return true
}

func (m *scheduleManager) clearPersisted() error {
	m.mu.Lock()
	owner := m.owner
	jobs := m.jobs
	self := m.self
	pending := m.pending
	m.jobs = map[string]SessionCron{}
	m.self = nil
	m.pending = map[string]bool{}
	if err := m.persistLocked(); err != nil {
		m.jobs = jobs
		m.self = self
		m.pending = pending
		m.mu.Unlock()
		return err
	}
	ids := make([]string, 0, len(pending))
	for id := range pending {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	if owner != nil {
		for _, id := range ids {
			owner.cancelScheduled(id)
		}
	}
	return nil
}
func (m *scheduleManager) persistLocked() error {
	jobs := make([]SessionCron, 0, len(m.jobs))
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	if m.persistOverride != nil {
		return m.persistOverride(jobs)
	}
	if m.owner == nil || m.owner.agent == nil {
		return nil
	}
	return m.owner.agent.setSessionCrons(jobs)
}
func (m *scheduleManager) wakeup(prompt string, delay time.Duration, stop bool) (string, error) {
	if cronDisabled() {
		return "", errors.New("scheduled tasks are disabled")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if stop {
		if m.self == nil {
			return "No self-paced loop is running.", nil
		}
		m.self = nil
		delete(m.pending, selfPacedID)
		return "Self-paced loop stopped.", nil
	}
	if delay < time.Minute || delay > time.Hour {
		return "", errors.New("delay must be between 1 minute and 1 hour")
	}
	if m.self == nil {
		m.self = &selfPacedWake{Prompt: prompt}
		if m.owner != nil && m.owner.agent != nil && m.owner.agent.engine != nil {
			m.self.Remote = m.owner.agent.engine.RemoteTurn()
		}
	} else if prompt != "" {
		m.self.Prompt = prompt
	}
	if m.self.Prompt == "" {
		return "", errors.New("no self-paced loop is active")
	}
	m.self.Next = m.now().Add(delay)
	m.self.Omitted = 0
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return fmt.Sprintf("Next self-paced iteration scheduled in %s.", delay), nil
}

type CronCreateTool struct{ manager *scheduleManager }

func (*CronCreateTool) Name() string { return "CronCreate" }
func (*CronCreateTool) Description() string {
	return "Schedule a recurring or one-shot prompt in this session using a standard five-field cron expression in local time."
}
func (*CronCreateTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"cron":      map[string]any{"type": "string", "description": "Five-field cron expression (minute hour day-of-month month day-of-week) in local time, e.g. \"*/5 * * * *\"."},
		"prompt":    map[string]any{"type": "string", "description": "The prompt to run when the task fires. Write it for a session with no memory of this turn."},
		"recurring": map[string]any{"type": "boolean", "description": "True to fire on every match until the task expires after seven days; false to fire once and delete the task."},
	}, "required": []string{"cron", "prompt", "recurring"}}
}
func (t *CronCreateTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Cron      string `json:"cron"`
		Prompt    string `json:"prompt"`
		Recurring bool   `json:"recurring"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	j, err := t.manager.create(a.Cron, a.Prompt, a.Recurring)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Scheduled %s task %s for %s (next: %s).", map[bool]string{true: "recurring", false: "one-shot"}[j.Recurring], j.ID, j.Expression, j.Next.Format(time.RFC3339)), nil
}

type CronListTool struct{ manager *scheduleManager }

func (*CronListTool) Name() string { return "CronList" }
func (*CronListTool) Description() string {
	return "List fixed cron tasks and any pending self-paced loop wakeup in this session."
}
func (*CronListTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
func (t *CronListTool) Execute(context.Context, json.RawMessage) (string, error) {
	jobs, self := t.manager.list()
	if len(jobs) == 0 && self == nil {
		return "No scheduled tasks.", nil
	}
	var b strings.Builder
	for _, j := range jobs {
		fmt.Fprintf(&b, "%s fixed %s | %s | next %s | %s\n", j.ID, map[bool]string{true: "recurring", false: "one-shot"}[j.Recurring], j.Expression, j.Next.Format(time.RFC3339), j.Prompt)
	}
	if self != nil {
		fmt.Fprintf(&b, "self-paced wakeup | next %s | %s\n", self.Next.Format(time.RFC3339), self.Prompt)
	}
	return strings.TrimSpace(b.String()), nil
}

type CronDeleteTool struct{ manager *scheduleManager }

func (*CronDeleteTool) Name() string { return "CronDelete" }
func (*CronDeleteTool) Description() string {
	return "Cancel a fixed scheduled task by its 8-character ID."
}
func (*CronDeleteTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"id": map[string]any{"type": "string", "description": "The task ID reported by CronCreate or CronList."},
	}, "required": []string{"id"}}
}
func (t *CronDeleteTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	if !t.manager.delete(a.ID) {
		return "", fmt.Errorf("scheduled task %q not found", a.ID)
	}
	return "Deleted scheduled task " + a.ID + ".", nil
}

type ScheduleWakeupTool struct{ manager *scheduleManager }

func (*ScheduleWakeupTool) Name() string { return "ScheduleWakeup" }
func (*ScheduleWakeupTool) Description() string {
	return "Choose the next self-paced loop delay (1-60 minutes), or stop the loop."
}
func (*ScheduleWakeupTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"delay_minutes": map[string]any{"type": "integer", "minimum": 1, "maximum": 60, "description": "Minutes until the next iteration."},
		"prompt":        map[string]any{"type": "string", "description": "The prompt to run each iteration. Required when starting a loop; omit to keep the running loop's prompt."},
		"stop":          map[string]any{"type": "boolean", "description": "True to end the self-paced loop instead of scheduling another iteration."},
	}}
}
func (t *ScheduleWakeupTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Delay  int    `json:"delay_minutes"`
		Prompt string `json:"prompt"`
		Stop   bool   `json:"stop"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	return t.manager.wakeup(a.Prompt, time.Duration(a.Delay)*time.Minute, a.Stop)
}
