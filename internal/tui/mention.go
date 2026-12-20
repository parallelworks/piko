package tui

import (
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/piko/internal/textutil"
)

type mentionTarget struct {
	id        string
	name      string
	agentType string
	color     string
	working   bool
}

func (m FSModel) mentionTargets() []mentionTarget {
	targets := make([]mentionTarget, 0, len(m.sessions))
	for _, s := range m.sessions {
		if s.id == rootSessionID {
			continue
		}
		targets = append(targets, mentionTarget{
			id:        s.id,
			name:      s.name,
			agentType: s.agentType,
			color:     s.color,
			working:   s.taskRunning || s.events != nil,
		})
	}
	return targets
}

func matchMentions(targets []mentionTarget, q string) []mentionTarget {
	if strings.HasPrefix(q, "~") || strings.HasPrefix(q, "/") || strings.HasPrefix(q, ".") {
		return nil
	}
	q = strings.ToLower(q)
	var out []mentionTarget
	for _, t := range targets {
		if q == "" || strings.Contains(strings.ToLower(t.id), q) ||
			strings.Contains(strings.ToLower(t.agentType), q) ||
			strings.Contains(strings.ToLower(t.name), q) {
			out = append(out, t)
		}
	}
	return out
}

func renderMentionRow(t mentionTarget, selected bool) string {
	style := typeaheadStyle(selected, agentColorCodes[t.color])
	row := typeaheadMarker(selected, style) + style.Render(t.id)
	if t.name != "" && t.name != t.id {
		row += dimStyle.Render("  " + t.name)
	}
	if t.agentType != "" {
		row += dimStyle.Render(" · " + t.agentType)
	}
	if t.working {
		row += dimStyle.Render("  working")
	}
	return row
}

func leadingMention(text string) (id, rest string, ok bool) {
	text = strings.TrimSpace(text)
	head := text
	if i := strings.IndexFunc(text, unicode.IsSpace); i >= 0 {
		head, rest = text[:i], strings.TrimSpace(text[i:])
	}
	if !strings.HasPrefix(head, "@") {
		return "", "", false
	}
	id = strings.TrimRight(head[1:], ",.;:!?")
	if id == "" {
		return "", "", false
	}
	return id, rest, true
}

func (m FSModel) mentionedSession(text string) (*agentSession, string, bool) {
	id, rest, ok := leadingMention(text)
	if !ok {
		return nil, "", false
	}
	if s := m.sessionByID[id]; s != nil && s.id != rootSessionID {
		return s, rest, true
	}
	var match *agentSession
	for _, s := range m.sessions {
		if s.id == rootSessionID || !strings.EqualFold(s.agentType, id) {
			continue
		}
		if match != nil {
			return nil, "", false
		}
		match = s
	}
	if match == nil {
		return nil, "", false
	}
	return match, rest, true
}

func (m FSModel) sendToSubagent(s *agentSession, text string) (tea.Model, tea.Cmd) {
	m.idleGen++
	if len(s.queued) == 0 {
		images := m.composer.referencedImages(text)
		_, delivered, err := m.sessions[0].agent.DirectSubagent(m.ctx, s.id, text, m.composer.pasteRefs(text), images)
		if err != nil {
			m.addNotice("Error: "+err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		if delivered {
			m.composer.takeImages(text)
			s.dirty = true
			m.addNotice(mentionSentLine(s, "direction sent to", text), plainStyle)
			m.rebuild()
			return m, nil
		}
		if s == m.cur() && !s.turnInFlight() {
			return m.submitMessage(text)
		}
	}
	s.queued = append(s.queued, text)
	if cmd := m.startQueuedTurn(s); cmd != nil {
		m.addNotice(mentionSentLine(s, "sent to", text), plainStyle)
		m.rebuild()
		return m, cmd
	}
	if s != m.cur() {
		m.addNotice(mentionSentLine(s, "queued for", text), plainStyle)
	}
	m.rebuild()
	return m, nil
}

func mentionSentLine(s *agentSession, verb, text string) string {
	return dimStyle.Render("↳ "+verb+" ") + styledAgentName(s.name, s.id, s.color) + dimStyle.Render(": "+textutil.Clip(sanitizeLabel(text), 60))
}

func (m *FSModel) refreshCompletions() {
	m.composer.refreshAtMatches(m.agent, m.mentionTargets())
	m.composer.refreshEmojiMatches()
}
