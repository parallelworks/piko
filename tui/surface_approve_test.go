package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestApproveApprovesTheChosenDenial(t *testing.T) {
	agent := &stubAgent{mode: "auto", reviewDenials: []ReviewDenial{
		{Id: "2", Action: "rm -rf build", Rationale: "Deletes build output."},
		{Id: "1", Action: "git push", Rationale: "Pushes to an unverified remote."},
	}}
	m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 100, 24), "/approve")
	s := requireSurface[*approveSurface](t, m)
	view := m.View().Content
	for _, want := range []string{"Auto-review Denials", "rm -rf build", "Pushes to an unverified remote."} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	s.update(tea.KeyPressMsg{Code: tea.KeyDown})
	res, _ := s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	intent, ok := res.intent.(approveIntentMsg)
	if !res.close || !ok || intent.denial.Id != "1" {
		t.Fatalf("enter = %+v, want the second denial approved", res)
	}
	next, cmd := m.Update(intent)
	next, _ = next.(FSModel).Update(cmd())
	if agent.approvedDenial != "1" {
		t.Fatalf("approved %q, want 1", agent.approvedDenial)
	}
	if view := next.(FSModel).View().Content; !strings.Contains(view, "Approved one retry of the selected denied action") {
		t.Errorf("approval notice missing:\n%s", view)
	}
}

func TestApproveWithoutDenialsSaysSo(t *testing.T) {
	m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "auto"}}), 100, 24), "/approve")
	if m.host.owner() != nil {
		t.Fatalf("opened %T with nothing to approve", m.host.owner())
	}
	if view := m.View().Content; !strings.Contains(view, "No recent auto-review denials") {
		t.Errorf("empty notice missing:\n%s", view)
	}
}

func TestApproveRunsDuringATurn(t *testing.T) {
	agent := &stubAgent{mode: "auto", reviewDenials: []ReviewDenial{{Id: "1", Action: "git push", Rationale: "no"}}}
	m := submitFS(t, workingFS(t, agent), "/approve")
	requireSurface[*approveSurface](t, m)
	if q := m.cur().queued; len(q) != 0 {
		t.Fatalf("queued = %q, want /approve to open mid-turn", q)
	}
}
