package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func issue(owner, name, status, message string) parallelworks.ProviderIssue {
	i := parallelworks.ProviderIssue{ProviderName: name, Provider: name, Status: status}
	if owner != "" {
		i.ProviderOwner = &owner
	}
	if message != "" {
		i.Message = &message
	}
	return i
}

func ownedModel(id, owner, name string) parallelworks.ModelEntry {
	m := parallelworks.ModelEntry{ID: id, Provider: &name, ProviderName: &name}
	if owner != "" {
		m.ProviderOwner = &owner
	}
	return m
}

func TestModelIssueMatchesOwnerAndName(t *testing.T) {
	issues := newProviderIssueSet([]parallelworks.ProviderIssue{issue("dave", "genai", "unauthorized", "API key locked")})

	if got := issues.forModel(ownedModel("dave:genai/g-3.5", "dave", "genai")); got == nil {
		t.Fatal("model from the reported connection should carry its issue")
	}
	// Same display and stable name, different owner: a distinct connection.
	if got := issues.forModel(ownedModel("other:genai/g-3.5", "other", "genai")); got != nil {
		t.Errorf("another owner's connection = %+v, want no issue", got)
	}
	if got := issues.forModel(ownedModel("dave:azure/gpt-5", "dave", "azure")); got != nil {
		t.Errorf("healthy connection = %+v, want no issue", got)
	}
}

// pickerWithIssues loads the model picker the way a fetch does, issues included.
func pickerWithIssues(t *testing.T, svc *stubModels, models []parallelworks.ModelEntry, issues []parallelworks.ProviderIssue) *modelPickerSurface {
	t.Helper()
	p := newModelPickerSurface(t.Context(), nil, svc, sessionModel, true)
	p.refresh()
	p.update(modelsLoadedMsg{Models: models, Issues: issues})
	var h surfaceHost
	p.view(100, h.budget(30))
	return p
}

func TestIssueForLabelChecksAllModelsUnderTheLabel(t *testing.T) {
	// Two owners share the display name, so the picker collapses them into one
	// group; the healthy connection's model sorting first must not hide the issue.
	p := pickerWithIssues(t, &stubModels{}, []parallelworks.ModelEntry{
		ownedModel("bob:genai/g-3.5", "bob", "genai"),
		ownedModel("alice:genai/g-3.5", "alice", "genai"),
	}, []parallelworks.ProviderIssue{issue("alice", "genai", "unauthorized", "API key locked")})

	if got := p.issueForLabel("genai"); got == nil {
		t.Error("the group heading should carry the broken connection's issue")
	}
	if got := p.issueForLabel("azure"); got != nil {
		t.Errorf("an unrelated label = %+v, want no issue", got)
	}
}

func TestProviderIssueSummary(t *testing.T) {
	if got := providerIssueSummary(issue("me", "genai", "unauthorized", "API key locked")); got != "API key rejected — API key locked" {
		t.Errorf("summary = %q", got)
	}
	if got := providerIssueSummary(issue("me", "genai", "unauthorized", "")); got != "API key rejected" {
		t.Errorf("summary without a message = %q", got)
	}
	if got := providerIssueSummary(issue("", "orgcon", "unreachable", "could not reach the endpoint")); got != "unreachable — could not reach the endpoint" {
		t.Errorf("unreachable summary = %q", got)
	}
}

func TestModelPickerWarnsAndDimsUnavailableProvider(t *testing.T) {
	broken := ownedModel("dave:genai/gemini-3.5-flash", "dave", "genai")
	healthy := ownedModel("dave:azure/gpt-5", "dave", "azure")
	p := pickerWithIssues(t, &stubModels{}, []parallelworks.ModelEntry{broken, healthy},
		[]parallelworks.ProviderIssue{issue("dave", "genai", "unauthorized", "API key locked")})

	var h surfaceHost
	view := p.view(100, h.budget(30))
	if !strings.Contains(view, "⚠ API key rejected — API key locked") {
		t.Errorf("provider header is missing the warning:\n%s", view)
	}
	if !strings.Contains(view, "gemini-3.5-flash") || !strings.Contains(view, "gpt-5") {
		t.Errorf("both models should still be listed:\n%s", view)
	}

	// The unavailable row renders dim, not in the normal or cursor style.
	if got := renderModelItem(broken, true, false, true); got != dimStyle.Render(pickerPointer+"gemini-3.5-flash")+dimStyle.Render("  "+broken.ID) {
		t.Errorf("selected unavailable row = %q, want fully dimmed", got)
	}
}

func TestSelectingUnavailableModelIsRefused(t *testing.T) {
	svc := &stubModels{}
	p := pickerWithIssues(t, svc, []parallelworks.ModelEntry{ownedModel("dave:genai/gemini-3.5-flash", "dave", "genai")},
		[]parallelworks.ProviderIssue{issue("dave", "genai", "unauthorized", "API key locked")})

	res, _ := p.update(tea.KeyPressMsg{Code: tea.KeyEnter})

	if svc.model != "" {
		t.Errorf("model was switched to %q despite the connection being unusable", svc.model)
	}
	if res.close {
		t.Error("the picker should stay open")
	}
	if n, ok := res.intent.(noticeMsg); !ok || !strings.Contains(n.text, "This model is unavailable") {
		t.Errorf("intent = %#v, refusing the pick should say why", res.intent)
	}
}

func TestCombinedPickerRefusesUnavailablePlatformModel(t *testing.T) {
	svc := &combinedTestModels{}
	p := newModelPickerSurface(t.Context(), nil, svc, sessionModel, false)
	p.start(&modelCatalog{})
	p.update(pickerCatalogMsg{
		from:   p,
		gen:    p.gen,
		models: []parallelworks.ModelEntry{ownedModel("dave:genai/gemini-3.5-flash", "dave", "genai")},
		issues: []parallelworks.ProviderIssue{issue("dave", "genai", "unauthorized", "API key locked")},
	})
	defer p.closed()

	var h surfaceHost
	if view := p.view(100, h.budget(30)); !strings.Contains(view, "⚠ API key rejected — API key locked") {
		t.Errorf("provider header is missing the warning:\n%s", view)
	}
	res, _ := p.pick()
	if svc.model != "" || res.close {
		t.Errorf("model = %q, close = %v; the pick should be refused", svc.model, res.close)
	}
}

func TestReopenedModelPickerKeepsIssues(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}})
	m = sizedFS(t, m, 100, 30)
	broken := ownedModel("dave:genai/gemini-3.5-flash", "dave", "genai")
	model, _ := m.Update(modelsLoadedMsg{
		Models: []parallelworks.ModelEntry{broken},
		Issues: []parallelworks.ProviderIssue{issue("dave", "genai", "unauthorized", "API key locked")},
	})
	m = model.(FSModel)

	// The catalog is cached, so /model opens on it without a fetch.
	model, _ = m.openModelPicker(sessionModel)
	m = model.(FSModel)
	p, ok := m.host.owner().(*modelPickerSurface)
	if !ok {
		t.Fatal("/model did not open the model picker")
	}
	if p.issues.forModel(broken) == nil {
		t.Error("the cached catalog's issues were dropped when the picker reopened")
	}
}

func TestActiveModelIssueWarnsAtStartup(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}})
	m = sizedFS(t, m, 100, 30)
	// stubAgent reports "me:test/model" as the session model.
	current := ownedModel("me:test/model", "me", "test")

	model, _ := m.Update(modelMetadataLoadedMsg{
		Models: []parallelworks.ModelEntry{current},
		Issues: []parallelworks.ProviderIssue{issue("me", "test", "unreachable", "could not reach the endpoint")},
	})
	m = model.(FSModel)

	notice := findNotice(m, "unreachable — could not reach the endpoint")
	if notice == nil {
		t.Fatal("startup did not warn that the active model's connection is unusable")
	}
	if notice.style.GetForeground() != warnStyle.GetForeground() {
		t.Error("provider trouble should read as a warning, not an error")
	}
}

// findNotice returns the first transcript notice containing want.
func findNotice(m FSModel, want string) *noticeItem {
	for _, item := range m.cur().items {
		if notice, ok := item.(*noticeItem); ok && strings.Contains(notice.text, want) {
			return notice
		}
	}
	return nil
}

func TestMissingActiveModelWarnsAtStartup(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}})
	m = sizedFS(t, m, 100, 30)
	// The session is pinned to "me:test/model"; the catalog no longer lists it,
	// which is what a renamed or deleted connection leaves behind.
	model, _ := m.Update(modelMetadataLoadedMsg{
		Models: []parallelworks.ModelEntry{ownedModel("dave:daveai/gemini-2.5-pro", "dave", "daveai")},
	})
	m = model.(FSModel)

	if findNotice(m, "no longer in your model list") == nil {
		t.Error("a session pinned to a deleted connection should warn before the first turn")
	}
}

func TestEmptyCatalogDoesNotClaimTheModelIsGone(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}})
	m = sizedFS(t, m, 100, 30)
	// A failed fetch must not be reported as a deleted connection.
	model, _ := m.Update(modelMetadataLoadedMsg{})
	m = model.(FSModel)

	if findNotice(m, "no longer in your model list") != nil {
		t.Error("an empty catalog is a failed fetch, not a missing model")
	}
}
