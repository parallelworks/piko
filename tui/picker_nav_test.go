package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// The base owns picker navigation, key handling, and layout, so those are
// exercised once through the model picker; each picker's own semantics are tested
// alongside that picker.

func TestModelPickerUpAtTopFocusesSearchDownReturns(t *testing.T) {
	openai := "OpenAI"
	m := fsPickerWithModels(t, &stubAgent{mode: "accept-edits"}, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5", Provider: &openai},
		{ID: "org:OpenAI/gpt-5-codex", Provider: &openai},
	})
	if m.modelPicker.onSearch() {
		t.Fatal("picker opens focused on the list, not the search box")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if !m.modelPicker.onSearch() {
		t.Error("up at the top item should focus the search box")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if m.modelPicker.onSearch() {
		t.Error("down should return focus to the list")
	}
}

func TestModelPickerEnterInSearchLeavesSearchWithoutConfirming(t *testing.T) {
	openai := "OpenAI"
	agent := &stubAgent{mode: "accept-edits"}
	m := fsPickerWithModels(t, agent, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5", Provider: &openai},
	})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.modelPicker.onSearch() {
		t.Error("enter in the search box should move focus back to the list")
	}
	if m.state != stateModelSelect {
		t.Errorf("state = %v, want still in the model picker (enter in search must not confirm)", m.state)
	}
	if agent.setModel != "" {
		t.Errorf("enter in the search box selected model %q; it must not confirm", agent.setModel)
	}
}

func TestModelPickerEscClearsFilterThenDismisses(t *testing.T) {
	openai := "OpenAI"
	agent := &stubAgent{mode: "accept-edits"}
	m := fsPickerWithModels(t, agent, []parallelworks.ModelEntry{
		{ID: "org:OpenAI/gpt-5", Provider: &openai},
	})
	m = fsType(t, m, "gpt")
	if m.modelPicker.query() != "gpt" {
		t.Fatalf("filter = %q, want gpt", m.modelPicker.query())
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.modelPicker.query() != "" {
		t.Errorf("first esc should clear the filter, got %q", m.modelPicker.query())
	}
	if m.state != stateModelSelect {
		t.Errorf("first esc should keep the picker open, state = %v", m.state)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.state != stateReady {
		t.Errorf("second esc should dismiss to ready, state = %v", m.state)
	}
	if agent.setModel != "" {
		t.Errorf("dismissing must not select a model, got %q", agent.setModel)
	}
}

func TestSettingsPickerSearchBoxShowsTypedFilter(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.enterSettings()
	m = fsType(t, m, "auto")
	if m.settingsPicker.query() != "auto" {
		t.Fatalf("settings picker filter = %q, want auto", m.settingsPicker.query())
	}
	if out := ansi.Strip(m.View().Content); !strings.Contains(out, "auto") {
		t.Errorf("typed filter should render in the search box:\n%s", out)
	}
}
